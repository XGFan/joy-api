from __future__ import annotations

import asyncio
import base64
import json
import logging
import threading
from collections.abc import Iterator, Mapping
from typing import Any

import pytest
from fastapi import Depends, FastAPI, HTTPException, Request
from fastapi.testclient import TestClient
from pydantic import BaseModel, Field

from joy_api import (
    DEFAULT_IDEMPOTENCY_TTL_SECONDS,
    Accepted,
    ApiError,
    ErrorBody,
    IdempotencyRecord,
    JobStatus,
    MemoryIdempotencyStore,
    Page,
    client_auth,
    customize_openapi,
    decode_cursor,
    default_error_code,
    encode_cursor,
    idempotent,
    idempotent_async,
    install_error_handlers,
    lookup_key,
    parse_client_keys,
)


class _CreatePayload(BaseModel):
    name: str = Field(min_length=2)
    count: int = Field(ge=1)


class _Item(BaseModel):
    id: str


class _CountingMapping(Mapping[str, str]):
    def __init__(self, data: dict[str, str]) -> None:
        self._data = data
        self.iterations = 0

    def __getitem__(self, key: str) -> str:
        return self._data[key]

    def __iter__(self) -> Iterator[str]:
        for k in self._data:
            self.iterations += 1
            yield k

    def __len__(self) -> int:
        return len(self._data)


def test_parse_client_keys_and_lookup_key() -> None:
    keys = parse_client_keys(" alice : secret-1 , bob:sec:with:colons ")
    assert keys == {"alice": "secret-1", "bob": "sec:with:colons"}
    assert parse_client_keys("") == {}
    assert parse_client_keys("   ") == {}

    tracked = _CountingMapping(
        {"alice": "key-alpha", "bob": "key-beta", "carol": "key-gamma"}
    )
    assert lookup_key(tracked, "key-alpha") == "alice"
    assert tracked.iterations == 3

    assert lookup_key(tracked, "key-beta") == "bob"
    assert lookup_key(tracked, "key-gamma") == "carol"
    assert lookup_key(tracked, "wrong") is None
    assert lookup_key(tracked, "") is None
    assert lookup_key(tracked, "key-alpha-longer") is None


def test_parse_client_keys_errors_never_leak_secrets() -> None:
    with pytest.raises(ValueError) as exc1:
        parse_client_keys("alice:secret-1,raw-secret-no-colon")
    assert "entry 2" in str(exc1.value)
    assert "secret-1" not in str(exc1.value)
    assert "raw-secret-no-colon" not in str(exc1.value)

    with pytest.raises(ValueError) as exc2:
        parse_client_keys(":leaked-secret")
    assert "entry 1" in str(exc2.value)
    assert "leaked-secret" not in str(exc2.value)

    with pytest.raises(ValueError) as exc3:
        parse_client_keys("alice:secret-1,bob:   ")
    assert "entry 2" in str(exc3.value)
    assert "bob" in str(exc3.value)
    assert "secret-1" not in str(exc3.value)

    with pytest.raises(ValueError) as exc4:
        parse_client_keys("alice:secret-1,")
    assert "entry 2" in str(exc4.value)
    assert "secret-1" not in str(exc4.value)

    with pytest.raises(ValueError) as exc5:
        parse_client_keys("alice:first-secret,bob:mid-secret,alice:second-secret")
    assert "entry 3" in str(exc5.value)
    assert "alice" in str(exc5.value)
    assert "first-secret" not in str(exc5.value)
    assert "mid-secret" not in str(exc5.value)
    assert "second-secret" not in str(exc5.value)


def test_client_auth_empty_keys_returns_404() -> None:
    app = FastAPI(docs_url=None, redoc_url=None)
    install_error_handlers(app)
    auth = client_auth({})

    @app.get("/v1/ping", dependencies=[Depends(auth)])
    def ping() -> dict[str, bool]:
        return {"ok": True}

    client = TestClient(app)
    res = client.get("/v1/ping", headers={"Authorization": "Bearer anything"})
    assert res.status_code == 404
    assert res.json() == {"error": "not_found", "message": "Not found"}


def test_client_auth_missing_or_wrong_returns_401() -> None:
    app = FastAPI(docs_url=None, redoc_url=None)
    install_error_handlers(app)
    auth = client_auth(parse_client_keys("claude-code:top-secret"))

    @app.get("/v1/ping", dependencies=[Depends(auth)])
    def ping() -> dict[str, bool]:
        return {"ok": True}

    client = TestClient(app)
    for headers in [
        {},
        {"Authorization": "Basic dXNlcjpwYXNz"},
        {"Authorization": "Bearer "},
        {"Authorization": "Bearer wrong-secret"},
    ]:
        res = client.get("/v1/ping", headers=headers)
        assert res.status_code == 401
        assert res.headers.get("www-authenticate") == "Bearer"
        body = res.json()
        assert body["error"] == "unauthorized"
        assert isinstance(body["message"], str)


def test_client_auth_success_sets_state_and_logs(caplog: pytest.LogCaptureFixture) -> None:
    app = FastAPI(docs_url=None, redoc_url=None)
    install_error_handlers(app)
    auth = client_auth(parse_client_keys("claude-code:top-secret"))

    @app.get("/v1/items", dependencies=[Depends(auth)])
    def list_items(request: Request) -> dict[str, str]:
        return {"caller": request.state.caller}

    client = TestClient(app)
    with caplog.at_level(logging.INFO, logger="joy_api"):
        res = client.get("/v1/items", headers={"Authorization": "Bearer top-secret"})

    assert res.status_code == 200
    assert res.json() == {"caller": "claude-code"}
    assert len(caplog.records) == 1
    msg = caplog.records[0].getMessage()
    assert "claude-code" in msg
    assert "GET" in msg
    assert "/v1/items" in msg


def test_error_handlers_and_default_error_codes() -> None:
    assert default_error_code(400) == "invalid_request"
    assert default_error_code(401) == "unauthorized"
    assert default_error_code(403) == "forbidden"
    assert default_error_code(404) == "not_found"
    assert default_error_code(409) == "conflict"
    assert default_error_code(422) == "invalid_request"
    assert default_error_code(429) == "rate_limited"
    assert default_error_code(500) == "internal"
    assert default_error_code(502) == "upstream_unavailable"
    assert default_error_code(503) == "upstream_unavailable"

    app = FastAPI(docs_url=None, redoc_url=None)
    install_error_handlers(app)

    @app.get("/api-err")
    def raise_api_err() -> None:
        raise ApiError(429, "rate_limited", "Slow down", headers={"Retry-After": "10"})

    @app.get("/http-err")
    def raise_http_err() -> None:
        raise HTTPException(status_code=403, detail="Access denied")

    @app.post("/validate")
    def validate_body(payload: _CreatePayload) -> dict[str, Any]:
        return payload.model_dump()

    @app.get("/boom")
    def boom() -> None:
        raise RuntimeError("secret db password")

    client = TestClient(app, raise_server_exceptions=False)

    r1 = client.get("/api-err")
    assert r1.status_code == 429
    assert r1.headers.get("retry-after") == "10"
    assert r1.json() == {"error": "rate_limited", "message": "Slow down"}

    r2 = client.get("/http-err")
    assert r2.status_code == 403
    assert r2.json() == {"error": "forbidden", "message": "Access denied"}

    r3 = client.post("/validate", json={"name": "a", "count": 0})
    assert r3.status_code == 422
    b3 = r3.json()
    assert b3["error"] == "invalid_request"
    assert "name:" in b3["message"]
    assert "count:" in b3["message"]

    r4 = client.get("/boom")
    assert r4.status_code == 500
    b4 = r4.json()
    assert b4 == {"error": "internal", "message": "Internal server error"}
    assert "password" not in b4["message"]

    r5 = client.get("/nonexistent")
    assert r5.status_code == 404
    assert r5.json()["error"] == "not_found"


def test_models_and_cursors() -> None:
    err = ErrorBody(error="not_found", message="Missing")
    assert err.model_dump() == {"error": "not_found", "message": "Missing"}

    page = Page[_Item](items=[_Item(id="item_1")], next_cursor=None, has_more=False)
    assert page.model_dump() == {
        "items": [{"id": "item_1"}],
        "next_cursor": None,
        "has_more": False,
    }

    accepted = Accepted(
        id="job_123", status=JobStatus.queued, poll_url="/v1/jobs/job_123"
    )
    assert accepted.model_dump(mode="json") == {
        "id": "job_123",
        "status": "queued",
        "poll_url": "/v1/jobs/job_123",
    }

    payload = {"id": "msg_42", "ts": "2026-01-01T00:00:00Z"}
    encoded = encode_cursor(payload)
    assert "=" not in encoded
    assert decode_cursor(encoded) == payload

    bad_json_cursor = base64.urlsafe_b64encode(b"{bad").rstrip(b"=").decode("ascii")
    for bad in [
        "",
        "not valid!",
        "!!!",
        bad_json_cursor,
        encode_cursor(None),
        encode_cursor([1, 2]),
        encode_cursor("scalar"),
        encode_cursor(42),
        encode_cursor(True),
    ]:
        with pytest.raises(ApiError) as exc_info:
            decode_cursor(bad)
        assert exc_info.value.status == 422
        assert exc_info.value.code == "invalid_request"


def test_idempotent_sync_and_ttl() -> None:
    now = [1000.0]
    store = MemoryIdempotencyStore(clock=lambda: now[0])
    calls = 0

    def action() -> dict[str, str]:
        nonlocal calls
        calls += 1
        return {"id": f"job_{calls}"}

    first = idempotent(store, "alice", "key-1", '{"amount":10}', action)
    assert first == {"id": "job_1"}
    assert calls == 1

    replay = idempotent(store, "alice", "key-1", '{"amount":10}', action)
    assert replay == {"id": "job_1"}
    assert calls == 1

    with pytest.raises(ApiError) as exc_info:
        idempotent(store, "alice", "key-1", '{"amount":20}', action)
    assert exc_info.value.status == 409
    assert exc_info.value.code == "conflict"

    # Different caller does not collide.
    bob_res = idempotent(store, "bob", "key-1", '{"amount":20}', action)
    assert bob_res == {"id": "job_2"}

    # Missing key bypasses store.
    no_key = idempotent(store, "alice", None, '{"amount":10}', action)
    assert no_key == {"id": "job_3"}

    # After 24h TTL expires, key can be reused with a new body.
    now[0] += DEFAULT_IDEMPOTENCY_TTL_SECONDS + 1.0
    after_expiry = idempotent(store, "alice", "key-1", '{"amount":99}', action)
    assert after_expiry == {"id": "job_4"}


def test_idempotent_async() -> None:
    store = MemoryIdempotencyStore()
    calls = 0

    async def action() -> dict[str, int]:
        nonlocal calls
        calls += 1
        return {"n": calls}

    async def run() -> None:
        r1 = await idempotent_async(store, "alice", "k1", b'{"a":1}', action)
        r2 = await idempotent_async(store, "alice", "k1", b'{"a":1}', action)
        assert r1 == {"n": 1}
        assert r2 == {"n": 1}
        with pytest.raises(ApiError) as exc_info:
            await idempotent_async(store, "alice", "k1", b'{"a":2}', action)
        assert exc_info.value.status == 409

    asyncio.run(run())


def test_idempotent_sync_failure_semantics() -> None:
    now = [1000.0]
    store = MemoryIdempotencyStore(clock=lambda: now[0])

    # 4xx ApiError is NOT saved; caller can fix and retry with same key.
    calls_4xx = 0

    def fail_4xx() -> dict[str, str]:
        nonlocal calls_4xx
        calls_4xx += 1
        raise ApiError(422, "invalid_request", "amount must be positive")

    with pytest.raises(ApiError) as exc_4xx:
        idempotent(store, "alice", "k-4xx", '{"amount":-1}', fail_4xx)
    assert exc_4xx.value.status == 422
    assert exc_4xx.value.code == "invalid_request"
    assert calls_4xx == 1

    def succeed_after_4xx() -> dict[str, str]:
        nonlocal calls_4xx
        calls_4xx += 1
        return {"id": "order_1"}

    assert idempotent(store, "alice", "k-4xx", '{"amount":10}', succeed_after_4xx) == {
        "id": "order_1"
    }
    assert calls_4xx == 2
    assert idempotent(store, "alice", "k-4xx", '{"amount":10}', succeed_after_4xx) == {
        "id": "order_1"
    }
    assert calls_4xx == 2

    # 5xx ApiError IS saved and replayed with same status, code, message, headers.
    calls_5xx = 0

    def fail_502() -> dict[str, str]:
        nonlocal calls_5xx
        calls_5xx += 1
        raise ApiError(
            502,
            "upstream_unavailable",
            "Upstream timed out",
            headers={"Retry-After": "5"},
        )

    with pytest.raises(ApiError) as exc_502_first:
        idempotent(store, "alice", "k-502", '{"x":1}', fail_502)
    assert exc_502_first.value.status == 502
    assert exc_502_first.value.code == "upstream_unavailable"
    assert exc_502_first.value.message == "Upstream timed out"
    assert exc_502_first.value.headers == {"Retry-After": "5"}
    assert calls_5xx == 1

    with pytest.raises(ApiError) as exc_502_replay:
        idempotent(store, "alice", "k-502", '{"x":1}', fail_502)
    assert exc_502_replay.value.status == 502
    assert exc_502_replay.value.code == "upstream_unavailable"
    assert exc_502_replay.value.message == "Upstream timed out"
    assert exc_502_replay.value.headers == {"Retry-After": "5"}
    assert calls_5xx == 1

    with pytest.raises(ApiError) as exc_502_diff:
        idempotent(store, "alice", "k-502", '{"x":2}', fail_502)
    assert exc_502_diff.value.status == 409
    assert exc_502_diff.value.code == "conflict"

    # Unexpected exception IS saved and replayed as 500 internal / "Internal server error".
    calls_boom = 0

    def boom() -> dict[str, str]:
        nonlocal calls_boom
        calls_boom += 1
        raise RuntimeError("secret db password")

    with pytest.raises(ApiError) as exc_boom_first:
        idempotent(store, "alice", "k-boom", '{"y":1}', boom)
    assert exc_boom_first.value.status == 500
    assert exc_boom_first.value.code == "internal"
    assert exc_boom_first.value.message == "Internal server error"
    assert calls_boom == 1

    with pytest.raises(ApiError) as exc_boom_replay:
        idempotent(store, "alice", "k-boom", '{"y":1}', boom)
    assert exc_boom_replay.value.status == 500
    assert exc_boom_replay.value.code == "internal"
    assert exc_boom_replay.value.message == "Internal server error"
    assert calls_boom == 1

    with pytest.raises(ApiError) as exc_boom_diff:
        idempotent(store, "alice", "k-boom", '{"y":2}', boom)
    assert exc_boom_diff.value.status == 409
    assert exc_boom_diff.value.code == "conflict"

    # After 24h TTL expires, saved 5xx error expires and fn runs again.
    now[0] += DEFAULT_IDEMPOTENCY_TTL_SECONDS + 1.0
    assert idempotent(store, "alice", "k-502", '{"x":1}', lambda: {"ok": True}) == {
        "ok": True
    }


def test_idempotent_async_failure_and_concurrency() -> None:
    store = MemoryIdempotencyStore()

    async def run() -> None:
        # 4xx is released for retry.
        calls_4xx = 0

        async def fail_4xx() -> dict[str, str]:
            nonlocal calls_4xx
            calls_4xx += 1
            raise ApiError(400, "invalid_request", "bad payload")

        with pytest.raises(ApiError) as exc_4xx:
            await idempotent_async(store, "alice", "ak-4xx", b'{"bad":1}', fail_4xx)
        assert exc_4xx.value.status == 400
        assert calls_4xx == 1

        async def ok_after_4xx() -> dict[str, str]:
            nonlocal calls_4xx
            calls_4xx += 1
            return {"ok": "yes"}

        res = await idempotent_async(
            store, "alice", "ak-4xx", b'{"good":1}', ok_after_4xx
        )
        assert res == {"ok": "yes"}
        assert calls_4xx == 2

        # 5xx and unexpected exceptions are cached and replayed.
        calls_5xx = 0

        async def fail_503() -> dict[str, str]:
            nonlocal calls_5xx
            calls_5xx += 1
            raise ApiError(503, "upstream_unavailable", "Try again")

        with pytest.raises(ApiError) as exc_503_1:
            await idempotent_async(store, "alice", "ak-503", b'{"a":1}', fail_503)
        assert exc_503_1.value.status == 503
        with pytest.raises(ApiError) as exc_503_2:
            await idempotent_async(store, "alice", "ak-503", b'{"a":1}', fail_503)
        assert exc_503_2.value.status == 503
        assert exc_503_2.value.code == "upstream_unavailable"
        assert exc_503_2.value.message == "Try again"
        assert calls_5xx == 1

        calls_boom = 0

        async def fail_boom() -> dict[str, str]:
            nonlocal calls_boom
            calls_boom += 1
            raise ValueError("secret crash")

        with pytest.raises(ApiError) as exc_b1:
            await idempotent_async(store, "alice", "ak-boom", b'{"a":1}', fail_boom)
        assert exc_b1.value.status == 500
        assert exc_b1.value.code == "internal"
        assert exc_b1.value.message == "Internal server error"

        with pytest.raises(ApiError) as exc_b2:
            await idempotent_async(store, "alice", "ak-boom", b'{"a":1}', fail_boom)
        assert exc_b2.value.status == 500
        assert exc_b2.value.code == "internal"
        assert exc_b2.value.message == "Internal server error"
        assert calls_boom == 1

        # Concurrent in-flight request returns 409 conflict.
        started = asyncio.Event()
        release = asyncio.Event()
        calls_conc = 0

        async def slow_action() -> dict[str, str]:
            nonlocal calls_conc
            calls_conc += 1
            started.set()
            await release.wait()
            return {"id": "job_1"}

        first_task = asyncio.create_task(
            idempotent_async(store, "alice", "ak-conc", b'{"x":1}', slow_action)
        )
        await started.wait()

        with pytest.raises(ApiError) as exc_in_flight:
            await idempotent_async(store, "alice", "ak-conc", b'{"x":1}', slow_action)
        assert exc_in_flight.value.status == 409
        assert exc_in_flight.value.code == "conflict"
        assert "in progress" in exc_in_flight.value.message.lower()

        with pytest.raises(ApiError) as exc_in_flight_diff:
            await idempotent_async(store, "alice", "ak-conc", b'{"x":2}', slow_action)
        assert exc_in_flight_diff.value.status == 409
        assert exc_in_flight_diff.value.code == "conflict"

        assert calls_conc == 1
        release.set()
        assert await first_task == {"id": "job_1"}

        # After completion, replay returns cached value.
        assert await idempotent_async(
            store, "alice", "ak-conc", b'{"x":1}', slow_action
        ) == {"id": "job_1"}
        assert calls_conc == 1

    asyncio.run(run())


def test_idempotent_sync_concurrent_in_flight_and_v1_store_compat() -> None:
    # Minimal v1-compatible store persisting only body_hash and json-serialized result.
    class _LegacyJsonStore:
        def __init__(self) -> None:
            self._rows: dict[str, tuple[str, str]] = {}

        def get(self, store_key: str) -> IdempotencyRecord | None:
            row = self._rows.get(store_key)
            if row is None:
                return None
            return IdempotencyRecord(body_hash=row[0], result=json.loads(row[1]))

        def set(
            self,
            store_key: str,
            record: IdempotencyRecord,
            ttl_seconds: float | None = None,
        ) -> None:
            self._rows[store_key] = (record.body_hash, json.dumps(record.result))

    store = _LegacyJsonStore()
    started = threading.Event()
    release = threading.Event()
    results: list[dict[str, str]] = []

    def slow() -> dict[str, str]:
        started.set()
        release.wait(timeout=5.0)
        return {"id": "sync_1"}

    t = threading.Thread(
        target=lambda: results.append(
            idempotent(store, "alice", "k-sync-conc", '{"a":1}', slow)
        )
    )
    t.start()
    assert started.wait(timeout=5.0)

    with pytest.raises(ApiError) as exc_in_flight:
        idempotent(store, "alice", "k-sync-conc", '{"a":1}', slow)
    assert exc_in_flight.value.status == 409
    assert exc_in_flight.value.code == "conflict"
    assert "in progress" in exc_in_flight.value.message.lower()

    release.set()
    t.join(timeout=5.0)
    assert results == [{"id": "sync_1"}]
    assert idempotent(store, "alice", "k-sync-conc", '{"a":1}', slow) == {
        "id": "sync_1"
    }

    # Verify 5xx and unexpected error replay via FastAPI + JSON-only v1 store.
    app = FastAPI(docs_url=None, redoc_url=None)
    install_error_handlers(app)
    calls = 0

    @app.post("/v1/orders")
    async def create_order(request: Request) -> dict[str, Any]:
        nonlocal calls
        raw_body = await request.body()
        key = request.headers.get("Idempotency-Key")

        def _run() -> dict[str, Any]:
            nonlocal calls
            calls += 1
            mode = json.loads(raw_body)["mode"]
            if mode == "502":
                raise ApiError(502, "upstream_unavailable", "Upstream down")
            if mode == "crash":
                raise RuntimeError("secret crash")
            return {"ok": True, "calls": calls}

        return idempotent(store, "alice", key, raw_body, _run)

    client = TestClient(app)

    r1 = client.post(
        "/v1/orders", headers={"Idempotency-Key": "http-502"}, json={"mode": "502"}
    )
    assert r1.status_code == 502
    assert r1.json() == {"error": "upstream_unavailable", "message": "Upstream down"}

    r2 = client.post(
        "/v1/orders", headers={"Idempotency-Key": "http-502"}, json={"mode": "502"}
    )
    assert r2.status_code == 502
    assert r2.json() == {"error": "upstream_unavailable", "message": "Upstream down"}
    assert calls == 1

    c1 = client.post(
        "/v1/orders", headers={"Idempotency-Key": "http-crash"}, json={"mode": "crash"}
    )
    assert c1.status_code == 500
    assert c1.json() == {"error": "internal", "message": "Internal server error"}

    c2 = client.post(
        "/v1/orders", headers={"Idempotency-Key": "http-crash"}, json={"mode": "crash"}
    )
    assert c2.status_code == 500
    assert c2.json() == {"error": "internal", "message": "Internal server error"}
    assert calls == 2


def test_customize_openapi() -> None:
    app = FastAPI(
        title="Demo API",
        description="Programmatic API for demo tasks.",
        docs_url=None,
        redoc_url=None,
    )

    @app.get("/v1/items", response_model=Page[_Item], operation_id="listItems")
    def list_items(limit: int = 20) -> Page[_Item]:
        return Page[_Item](items=[], next_cursor=None, has_more=False)

    @app.post("/v1/jobs", status_code=202, response_model=Accepted, operation_id="createJob")
    def create_job(payload: _CreatePayload) -> Accepted:
        return Accepted(id="job_1", status=JobStatus.queued, poll_url="/v1/jobs/job_1")

    customize_openapi(
        app,
        summary="Short summary for llms.txt.",
        public_url="https://demo.test4x.com",
        extensions={
            "x-mcp": {
                "url": "https://demo.test4x.com/mcp",
                "transport": "streamable-http",
                "auth": "bearer",
                "tools": [{"name": "ping", "description": "Check service health"}],
            }
        },
    )

    client = TestClient(app)
    res = client.get("/openapi.json")
    assert res.status_code == 200
    spec = res.json()

    assert spec["openapi"] == "3.1.0"
    assert spec["info"]["title"] == "Demo API"
    assert spec["info"]["summary"] == "Short summary for llms.txt."
    assert spec["info"]["description"] == "Programmatic API for demo tasks."
    assert spec["info"]["version"] == "1"
    assert spec["servers"] == [{"url": "https://demo.test4x.com"}]
    assert spec["security"] == [{"BearerAuth": []}]
    assert spec["components"]["securitySchemes"]["BearerAuth"] == {
        "type": "http",
        "scheme": "bearer",
        "description": "Client API key sent as a Bearer token.",
    }
    assert spec["x-conventions"] == "joy-v1"
    assert spec["x-mcp"]["url"] == "https://demo.test4x.com/mcp"
    assert "/v1/items" in spec["paths"]
    assert "/v1/jobs" in spec["paths"]

    schemas = spec["components"]["schemas"]
    assert "Error" in schemas
    assert schemas["Error"]["title"] == "Error"
    assert set(schemas["Error"]["required"]) == {"error", "message"}
    assert "HTTPValidationError" not in schemas
    assert "ValidationError" not in schemas
    assert "HTTPValidationError" not in res.text

    for path, method in (("/v1/items", "get"), ("/v1/jobs", "post")):
        resp_422 = spec["paths"][path][method]["responses"]["422"]
        assert resp_422["description"] == "Request validation failed"
        assert resp_422["content"]["application/json"]["schema"] == {
            "$ref": "#/components/schemas/Error"
        }

    # conventions=False omits x-conventions
    compat_app = FastAPI(title="Compat API", docs_url=None, redoc_url=None)
    customize_openapi(
        compat_app,
        summary="Protocol-compatible API.",
        public_url="https://compat.test4x.com",
        conventions=False,
    )
    assert "x-conventions" not in compat_app.openapi()
