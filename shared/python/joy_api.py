"""Shared helpers for joy-api programmatic endpoints (FastAPI + Pydantic).

Source: github.com/XGFan/joy-api/shared/python/joy_api.py
Version: v3
Changes from v2:
- `idempotent` / `idempotent_async`: persists a `"pending:"` placeholder before
  running `fn`, preserves it on receipt write failure so retries return 409
  instead of re-executing, and registers in-flight keys before `store.get`
  without holding the lock across store I/O.
- `IdempotencyStore` now requires `delete(store_key)` (implemented by
  `MemoryIdempotencyStore`) to release placeholders on 4xx `ApiError`.
Changes from v1:
- `idempotent` / `idempotent_async`: caches/replays 5xx `ApiError` and unexpected errors
  (as 500 `internal`), releases 4xx `ApiError` for retry, and rejects concurrent in-flight
  same-key requests with 409.
- `decode_cursor`: rejects JSON `null` and non-object values with 422 `invalid_request`.

This file is designed to be copied verbatim into individual service repositories.
"""

from __future__ import annotations

import base64
import hashlib
import hmac
import json
import logging
import re
import threading
import time
import weakref
from collections.abc import Awaitable, Callable, Mapping
from dataclasses import dataclass
from enum import Enum
from typing import Any, Generic, NoReturn, Protocol, TypeVar

from fastapi import FastAPI, Request
from fastapi.exceptions import RequestValidationError
from fastapi.openapi.utils import get_openapi
from fastapi.responses import JSONResponse
from pydantic import BaseModel, Field
from starlette.exceptions import HTTPException as StarletteHTTPException

logger = logging.getLogger("joy_api")

T = TypeVar("T")

# ---------------------------------------------------------------------------
# Client API key authentication
# ---------------------------------------------------------------------------


def parse_client_keys(raw: str) -> dict[str, str]:
    """Parse ``CLIENT_API_KEYS`` formatted as ``name:key,name:key``.

    Splits each entry on the first colon so keys themselves may contain colons.
    Returns an empty dict for empty or whitespace-only input.
    Raises ``ValueError`` on malformed entries (missing ``:``, empty name or
    key) or duplicate caller names; error messages include only entry index and
    name, never key values.
    """
    keys: dict[str, str] = {}
    if not raw or not raw.strip():
        return keys
    for index, part in enumerate(raw.split(","), start=1):
        entry = part.strip()
        if ":" not in entry:
            raise ValueError(
                f"Invalid CLIENT_API_KEYS entry {index}: missing ':' separator"
            )
        name, secret = entry.split(":", 1)
        name = name.strip()
        secret = secret.strip()
        if not name:
            raise ValueError(f"Invalid CLIENT_API_KEYS entry {index}: empty caller name")
        if not secret:
            raise ValueError(
                f"Invalid CLIENT_API_KEYS entry {index} ({name}): empty key"
            )
        if name in keys:
            raise ValueError(
                f"Duplicate CLIENT_API_KEYS entry {index} ({name}): caller name already defined"
            )
        keys[name] = secret
    return keys


def lookup_key(keys: Mapping[str, str], token: str) -> str | None:
    """Look up a bearer token against all configured client keys using constant-time
    comparison (``hmac.compare_digest``), always iterating through every key.

    Returns the caller name if matched, or ``None`` otherwise.
    """
    if not token:
        return None
    token_digest = hashlib.sha256(token.encode("utf-8")).digest()
    matched: str | None = None
    for name, secret in keys.items():
        key_digest = hashlib.sha256(secret.encode("utf-8")).digest()
        if hmac.compare_digest(key_digest, token_digest):
            matched = name
    return matched


_BEARER_RE = re.compile(r"^Bearer\s+(.+)$", re.IGNORECASE)


def client_auth(keys: Mapping[str, str]) -> Callable[[Request], str]:
    """Return a FastAPI dependency enforcing Bearer key authentication.

    - If no keys are configured, raises 404 ``not_found`` (never leaves open).
    - If ``Authorization: Bearer <key>`` is missing or invalid, raises 401
      ``unauthorized`` with ``WWW-Authenticate: Bearer``.
    - On success, stores the caller name on ``request.state.caller``, logs one
      line with caller, method, and path, and returns the caller name.
    """

    def _verify(request: Request) -> str:
        if not keys:
            raise ApiError(404, "not_found", "Not found")

        auth_header = (request.headers.get("authorization") or "").strip()
        match = _BEARER_RE.match(auth_header)
        token = match.group(1).strip() if match else ""
        caller = lookup_key(keys, token) if token else None

        if not caller:
            raise ApiError(
                401,
                "unauthorized",
                "Missing or invalid bearer token",
                headers={"WWW-Authenticate": "Bearer"},
            )

        request.state.caller = caller
        logger.info(
            "caller=%s method=%s path=%s",
            caller,
            request.method,
            request.url.path,
        )
        return caller

    return _verify


# ---------------------------------------------------------------------------
# Errors
# ---------------------------------------------------------------------------

_STATUS_CODES: dict[int, str] = {
    400: "invalid_request",
    401: "unauthorized",
    403: "forbidden",
    404: "not_found",
    409: "conflict",
    422: "invalid_request",
    429: "rate_limited",
    500: "internal",
    502: "upstream_unavailable",
    503: "upstream_unavailable",
}

_STATUS_MESSAGES: dict[int, str] = {
    400: "Bad request",
    401: "Unauthorized",
    403: "Forbidden",
    404: "Not found",
    409: "Conflict",
    422: "Request validation failed",
    429: "Rate limit exceeded",
    500: "Internal server error",
    502: "Upstream service unavailable",
    503: "Upstream service unavailable",
}


def default_error_code(status: int) -> str:
    """Default status-to-error-code mapping from joy-api spec section 5.2."""
    if status in _STATUS_CODES:
        return _STATUS_CODES[status]
    return "invalid_request" if 400 <= status < 500 else "internal"


def _default_error_message(status: int) -> str:
    if status in _STATUS_MESSAGES:
        return _STATUS_MESSAGES[status]
    return "Request failed" if 400 <= status < 500 else "Internal server error"


class ApiError(Exception):
    """Structured API error rendered as ``{"error": code, "message": message}``."""

    def __init__(
        self,
        status: int,
        code: str,
        message: str,
        *,
        headers: dict[str, str] | None = None,
    ) -> None:
        super().__init__(message)
        self.status = status
        self.code = code or default_error_code(status)
        self.message = message
        self.headers = headers


def _format_validation_error(exc: RequestValidationError) -> str:
    parts: list[str] = []
    for err in exc.errors():
        loc = [str(item) for item in err.get("loc", ())]
        if len(loc) > 1 and loc[0] in ("body", "query", "path", "header", "cookie"):
            loc = loc[1:]
        field = ".".join(loc)
        msg = str(err.get("msg", "Invalid value"))
        parts.append(f"{field}: {msg}" if field else msg)
    return "; ".join(parts) if parts else "Request validation failed"


def install_error_handlers(app: FastAPI) -> None:
    """Install unified ``{"error": ..., "message": ...}`` exception handlers on *app*."""

    @app.exception_handler(ApiError)
    async def _handle_api_error(_request: Request, exc: ApiError) -> JSONResponse:
        return JSONResponse(
            status_code=exc.status,
            content={"error": exc.code, "message": exc.message},
            headers=exc.headers,
        )

    @app.exception_handler(StarletteHTTPException)
    async def _handle_http_exception(
        _request: Request, exc: StarletteHTTPException
    ) -> JSONResponse:
        message = (
            exc.detail
            if isinstance(exc.detail, str) and exc.detail
            else _default_error_message(exc.status_code)
        )
        return JSONResponse(
            status_code=exc.status_code,
            content={"error": default_error_code(exc.status_code), "message": message},
            headers=dict(exc.headers) if exc.headers else None,
        )

    @app.exception_handler(RequestValidationError)
    async def _handle_validation_error(
        _request: Request, exc: RequestValidationError
    ) -> JSONResponse:
        return JSONResponse(
            status_code=422,
            content={
                "error": "invalid_request",
                "message": _format_validation_error(exc),
            },
        )

    @app.exception_handler(Exception)
    async def _handle_unhandled(_request: Request, exc: Exception) -> JSONResponse:
        logger.exception("Unhandled exception: %s", exc)
        return JSONResponse(
            status_code=500,
            content={"error": "internal", "message": "Internal server error"},
        )


# ---------------------------------------------------------------------------
# Pydantic models & cursor pagination
# ---------------------------------------------------------------------------


class ErrorBody(BaseModel):
    """Standard error response body (``{"error": ..., "message": ...}``)."""

    error: str = Field(description="Machine-readable snake_case error code.")
    message: str = Field(description="Human-readable English error message.")


class Page(BaseModel, Generic[T]):
    """Standard cursor-paginated list response."""

    items: list[T]
    next_cursor: str | None = Field(
        default=None,
        description="Opaque cursor for fetching the next page, or null when no more pages exist.",
    )
    has_more: bool = Field(
        description="Whether additional items exist beyond this page.",
    )


class JobStatus(str, Enum):
    """Status values for asynchronous long-running tasks."""

    queued = "queued"
    running = "running"
    succeeded = "succeeded"
    failed = "failed"


class Accepted(BaseModel):
    """Standard 202 Accepted response body for asynchronous jobs."""

    id: str = Field(description="Identifier of the created asynchronous task or resource.")
    status: JobStatus
    poll_url: str = Field(description="URL to poll for task status and final result.")


_BASE64URL_RE = re.compile(r"^[A-Za-z0-9_-]+$")


def encode_cursor(data: Any) -> str:
    """Encode a JSON-serializable cursor payload as unpadded base64url."""
    raw = json.dumps(data, separators=(",", ":")).encode("utf-8")
    return base64.urlsafe_b64encode(raw).rstrip(b"=").decode("ascii")


def decode_cursor(cursor: str) -> dict[str, Any]:
    """Decode an unpadded base64url JSON object cursor.

    Raises 422 ``invalid_request`` ``ApiError`` if the cursor is malformed or
    does not decode to a JSON object.
    """
    if not cursor or not _BASE64URL_RE.match(cursor):
        raise ApiError(422, "invalid_request", "Invalid pagination cursor")
    try:
        padded = cursor + "=" * (-len(cursor) % 4)
        raw = base64.urlsafe_b64decode(padded.encode("ascii"))
        if base64.urlsafe_b64encode(raw).rstrip(b"=").decode("ascii") != cursor:
            raise ValueError("non-canonical base64url")
        parsed = json.loads(raw.decode("utf-8"))
        if not isinstance(parsed, dict):
            raise ValueError("cursor must be a JSON object")
        return parsed
    except Exception as exc:
        raise ApiError(422, "invalid_request", "Invalid pagination cursor") from exc


# ---------------------------------------------------------------------------
# Idempotency
# ---------------------------------------------------------------------------

DEFAULT_IDEMPOTENCY_TTL_SECONDS: float = 24 * 60 * 60


@dataclass(frozen=True)
class IdempotencyError:
    status: int
    code: str
    message: str
    headers: dict[str, str] | None = None


@dataclass(frozen=True)
class IdempotencyRecord:
    body_hash: str
    result: Any
    error: IdempotencyError | None = None


class IdempotencyStore(Protocol):
    """Storage protocol for idempotency records (v3 requires ``delete``).

    Implementations must preserve ``record.body_hash`` verbatim: in-progress
    placeholders use a ``"pending:"`` prefix.
    """

    def get(self, store_key: str) -> IdempotencyRecord | None: ...

    def set(
        self,
        store_key: str,
        record: IdempotencyRecord,
        ttl_seconds: float | None = None,
    ) -> None: ...

    def delete(self, store_key: str) -> None: ...


class MemoryIdempotencyStore:
    """In-memory ``IdempotencyStore`` with a 24-hour default TTL."""

    def __init__(
        self,
        *,
        ttl_seconds: float = DEFAULT_IDEMPOTENCY_TTL_SECONDS,
        clock: Callable[[], float] = time.monotonic,
    ) -> None:
        self._ttl_seconds = ttl_seconds
        self._clock = clock
        self._entries: dict[str, tuple[IdempotencyRecord, float]] = {}
        self._lock = threading.Lock()

    def get(self, store_key: str) -> IdempotencyRecord | None:
        with self._lock:
            entry = self._entries.get(store_key)
            if entry is None:
                return None
            record, expires_at = entry
            if expires_at <= self._clock():
                self._entries.pop(store_key, None)
                return None
            return record

    def set(
        self,
        store_key: str,
        record: IdempotencyRecord,
        ttl_seconds: float | None = None,
    ) -> None:
        with self._lock:
            now = self._clock()
            self._prune(now)
            ttl = self._ttl_seconds if ttl_seconds is None else ttl_seconds
            self._entries[store_key] = (record, now + ttl)

    def delete(self, store_key: str) -> None:
        with self._lock:
            self._entries.pop(store_key, None)

    def _prune(self, now: float) -> None:
        expired = [k for k, (_, exp) in self._entries.items() if exp <= now]
        for k in expired:
            self._entries.pop(k, None)


_PENDING_BODY_HASH_PREFIX = "pending:"
_STORED_ERROR_MARKER = "__joy_api_idempotency_error__"


class _InFlightState:
    __slots__ = ("lock", "keys")

    def __init__(self) -> None:
        self.lock = threading.Lock()
        self.keys: dict[str, tuple[str, object]] = {}


_IN_FLIGHT_LOCK = threading.Lock()
_IN_FLIGHT_STORES: weakref.WeakKeyDictionary[Any, _InFlightState] = (
    weakref.WeakKeyDictionary()
)
_IN_FLIGHT_FALLBACK: dict[int, _InFlightState] = {}


def _get_in_flight_state(store: IdempotencyStore) -> _InFlightState:
    with _IN_FLIGHT_LOCK:
        try:
            state = _IN_FLIGHT_STORES.get(store)
            if state is None:
                state = _InFlightState()
                _IN_FLIGHT_STORES[store] = state
            return state
        except TypeError:
            store_id = id(store)
            state = _IN_FLIGHT_FALLBACK.get(store_id)
            if state is None:
                state = _InFlightState()
                _IN_FLIGHT_FALLBACK[store_id] = state
            return state


def _make_error_record(body_hash: str, error: IdempotencyError) -> IdempotencyRecord:
    copied_headers = dict(error.headers) if error.headers else None
    envelope: dict[str, Any] = {
        _STORED_ERROR_MARKER: 1,
        "status": error.status,
        "code": error.code,
        "message": error.message,
    }
    if copied_headers is not None:
        envelope["headers"] = copied_headers
    stored_error = IdempotencyError(
        status=error.status,
        code=error.code,
        message=error.message,
        headers=dict(copied_headers) if copied_headers is not None else None,
    )
    return IdempotencyRecord(body_hash=body_hash, result=envelope, error=stored_error)


def _extract_stored_error(record: IdempotencyRecord) -> IdempotencyError | None:
    if record.error is not None:
        return record.error
    value = record.result
    if isinstance(value, dict) and value.get(_STORED_ERROR_MARKER) == 1:
        status = value.get("status")
        code = value.get("code")
        message = value.get("message")
        if (
            isinstance(status, int)
            and not isinstance(status, bool)
            and isinstance(code, str)
            and isinstance(message, str)
        ):
            raw_headers = value.get("headers")
            headers: dict[str, str] | None = None
            if isinstance(raw_headers, dict):
                headers = {
                    k: v
                    for k, v in raw_headers.items()
                    if isinstance(k, str) and isinstance(v, str)
                }
            return IdempotencyError(
                status=status,
                code=code,
                message=message,
                headers=headers,
            )
    return None


def _require_delete(store: IdempotencyStore) -> None:
    if not callable(getattr(store, "delete", None)):
        raise TypeError(
            "IdempotencyStore v3 requires a callable delete(store_key) method"
        )


def _conflict_for_hash(expected_hash: str, body_hash: str) -> ApiError:
    if expected_hash != body_hash:
        return ApiError(
            409,
            "conflict",
            "Idempotency-Key already used with a different request body",
        )
    return ApiError(
        409,
        "conflict",
        "A request with this Idempotency-Key is already in progress",
    )


def _replay_record(record: IdempotencyRecord, body_hash: str) -> Any:
    if record.body_hash.startswith(_PENDING_BODY_HASH_PREFIX):
        pending_hash = record.body_hash[len(_PENDING_BODY_HASH_PREFIX) :]
        raise _conflict_for_hash(pending_hash, body_hash)
    if record.body_hash != body_hash:
        raise ApiError(
            409,
            "conflict",
            "Idempotency-Key already used with a different request body",
        )
    stored_err = _extract_stored_error(record)
    if stored_err is not None:
        raise ApiError(
            stored_err.status,
            stored_err.code,
            stored_err.message,
            headers=dict(stored_err.headers) if stored_err.headers else None,
        )
    return record.result


def _acquire_in_flight(
    state: _InFlightState, store_key: str, body_hash: str
) -> object:
    token = object()
    with state.lock:
        entry = state.keys.get(store_key)
        if entry is not None:
            raise _conflict_for_hash(entry[0], body_hash)
        state.keys[store_key] = (body_hash, token)
    return token


def _release_in_flight(
    state: _InFlightState, store_key: str, token: object
) -> None:
    with state.lock:
        entry = state.keys.get(store_key)
        if entry is not None and entry[1] is token:
            state.keys.pop(store_key, None)


def _check_or_reserve(
    store: IdempotencyStore, store_key: str, body_hash: str
) -> tuple[bool, Any]:
    existing = store.get(store_key)
    if existing is not None:
        return True, _replay_record(existing, body_hash)
    store.set(
        store_key,
        IdempotencyRecord(
            body_hash=f"{_PENDING_BODY_HASH_PREFIX}{body_hash}",
            result=None,
        ),
    )
    return False, None


def _handle_execution_error(
    store: IdempotencyStore,
    store_key: str,
    body_hash: str,
    exc: Exception,
) -> NoReturn:
    if isinstance(exc, ApiError):
        if 400 <= exc.status < 500:
            store.delete(store_key)
            raise exc
        stored_err = IdempotencyError(
            status=exc.status,
            code=exc.code,
            message=exc.message,
            headers=dict(exc.headers) if exc.headers else None,
        )
        store.set(store_key, _make_error_record(body_hash, stored_err))
        raise exc
    logger.exception("Unhandled exception in idempotent handler: %s", exc)
    stored_err = IdempotencyError(
        status=500,
        code="internal",
        message="Internal server error",
    )
    store.set(store_key, _make_error_record(body_hash, stored_err))
    raise ApiError(500, "internal", "Internal server error") from exc


def _hash_body(body_text: str | bytes) -> str:
    data = body_text.encode("utf-8") if isinstance(body_text, str) else body_text
    return hashlib.sha256(data).hexdigest()


def idempotent(
    store: IdempotencyStore,
    caller: str,
    key: str | None,
    body_text: str | bytes,
    fn: Callable[[], T],
) -> T:
    """Execute *fn* with idempotency protection keyed by ``(caller, key)``.

    - If *key* is empty or ``None``, runs *fn* directly without caching.
    - Requires *store* to expose a callable ``delete(store_key)`` method
      (raises ``TypeError`` otherwise without executing *fn*).
    - If ``(caller, key)`` is currently in progress (in-flight in this process
      or stored as ``"pending:"``), raises 409 ``conflict``.
    - If ``(caller, key)`` already completed with the same *body_text*, replays
      the cached result or cached error response without re-running *fn*.
    - If ``(caller, key)`` was used with a different *body_text*, raises 409
      ``conflict`` ``ApiError``.
    - Persists a ``"pending:"`` placeholder before invoking *fn*; if writing
      the final receipt or deleting the placeholder fails, the store error is
      raised and the placeholder stays until TTL expiry so retries return 409
      instead of re-executing *fn*.
    - If *fn* raises a 4xx ``ApiError``, deletes the placeholder via
      ``store.delete`` so the caller can fix the request and retry with the
      same key.
    - If *fn* raises a 5xx ``ApiError`` or any other ``Exception``, the error
      response (500 ``internal`` / ``"Internal server error"`` for non-``ApiError``)
      is saved and replayed for the TTL.

    Guarantees at-most-once execution only within a single process sharing the
    same *store* instance; cross-process exclusivity requires atomic operations
    in the backing store (not provided in v3).
    """
    _require_delete(store)
    if not key:
        return fn()

    store_key = f"{caller}\0{key}"
    body_hash = _hash_body(body_text)
    state = _get_in_flight_state(store)
    token = _acquire_in_flight(state, store_key, body_hash)
    try:
        replayed, cached = _check_or_reserve(store, store_key, body_hash)
        if replayed:
            return cached

        try:
            result = fn()
        except Exception as exc:
            _handle_execution_error(store, store_key, body_hash, exc)

        store.set(store_key, IdempotencyRecord(body_hash=body_hash, result=result))
        return result
    finally:
        _release_in_flight(state, store_key, token)


async def idempotent_async(
    store: IdempotencyStore,
    caller: str,
    key: str | None,
    body_text: str | bytes,
    fn: Callable[[], Awaitable[T]],
) -> T:
    """Async counterpart to :func:`idempotent` for ``async def`` FastAPI routes.

    Shares in-flight tracking per *store* with :func:`idempotent` and provides
    the same single-process guarantee (cross-process exclusivity requires
    atomic operations in the backing store, not provided in v3). If *fn* is
    cancelled (``asyncio.CancelledError``), clears the in-flight registration
    and re-raises without modifying the stored ``"pending:"`` placeholder.
    """
    _require_delete(store)
    if not key:
        return await fn()

    store_key = f"{caller}\0{key}"
    body_hash = _hash_body(body_text)
    state = _get_in_flight_state(store)
    token = _acquire_in_flight(state, store_key, body_hash)
    try:
        replayed, cached = _check_or_reserve(store, store_key, body_hash)
        if replayed:
            return cached

        try:
            result = await fn()
        except Exception as exc:
            _handle_execution_error(store, store_key, body_hash, exc)

        store.set(store_key, IdempotencyRecord(body_hash=body_hash, result=result))
        return result
    finally:
        _release_in_flight(state, store_key, token)


# ---------------------------------------------------------------------------
# OpenAPI customization
# ---------------------------------------------------------------------------


def _contains_ref(node: Any, target_ref: str) -> bool:
    if isinstance(node, dict):
        if node.get("$ref") == target_ref:
            return True
        return any(_contains_ref(v, target_ref) for v in node.values())
    if isinstance(node, list):
        return any(_contains_ref(item, target_ref) for item in node)
    return False


def _rewrite_validation_responses(schema: dict[str, Any]) -> None:
    components = schema.setdefault("components", {})
    schemas = components.setdefault("schemas", {})
    if "Error" not in schemas:
        error_schema = ErrorBody.model_json_schema()
        error_schema["title"] = "Error"
        schemas["Error"] = error_schema

    for section in ("paths", "webhooks"):
        items = schema.get(section)
        if not isinstance(items, dict):
            continue
        for path_item in items.values():
            if not isinstance(path_item, dict):
                continue
            for operation in path_item.values():
                if not isinstance(operation, dict):
                    continue
                responses = operation.get("responses")
                if not isinstance(responses, dict):
                    continue
                resp_422 = responses.get("422")
                if isinstance(resp_422, dict):
                    resp_422["description"] = "Request validation failed"
                    content = resp_422.setdefault("content", {})
                    app_json = content.setdefault("application/json", {})
                    app_json["schema"] = {"$ref": "#/components/schemas/Error"}

    for name in ("HTTPValidationError", "ValidationError"):
        if name not in schemas:
            continue
        saved = schemas.pop(name)
        if _contains_ref(schema, f"#/components/schemas/{name}"):
            schemas[name] = saved


def customize_openapi(
    app: FastAPI,
    *,
    summary: str,
    public_url: str,
    conventions: bool = True,
    extensions: dict[str, Any] | None = None,
) -> None:
    """Override ``app.openapi`` to emit a joy-api v1 compliant OpenAPI 3.1 document."""
    app.openapi_schema = None

    def _custom_openapi() -> dict[str, Any]:
        if app.openapi_schema:
            return app.openapi_schema

        schema = get_openapi(
            title=app.title,
            version="1",
            openapi_version="3.1.0",
            summary=summary,
            description=app.description,
            routes=app.routes,
        )
        schema["openapi"] = "3.1.0"
        schema["info"]["summary"] = summary
        schema["info"]["version"] = "1"
        schema["servers"] = [{"url": public_url}]

        components = schema.setdefault("components", {})
        schemes = components.setdefault("securitySchemes", {})
        schemes["BearerAuth"] = {
            "type": "http",
            "scheme": "bearer",
            "description": "Client API key sent as a Bearer token.",
        }
        schema["security"] = [{"BearerAuth": []}]

        _rewrite_validation_responses(schema)

        if conventions:
            schema["x-conventions"] = "joy-v1"
        if extensions:
            schema.update(extensions)

        app.openapi_schema = schema
        return schema

    app.openapi = _custom_openapi  # type: ignore[method-assign]
