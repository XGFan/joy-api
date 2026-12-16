/**
 * Shared helpers for joy-api programmatic endpoints (Hono + hono-openapi + Zod).
 *
 * Source: github.com/XGFan/joy-api/shared/ts/joy-api.ts
 * Version: v3
 * Changes from v2:
 * - `idempotent`: persists a `"pending:<bodyHash>"` placeholder before running `fn`,
 *   propagates storage write/delete errors so failed receipts leave the pending marker (409)
 *   instead of allowing re-execution, registers in-flight synchronously before `store.get`,
 *   and requires `delete(storeKey)` on `IdempotencyStore`.
 * - Added `idempotentSync` and `SyncIdempotencyStore` for synchronous transactional stores.
 * Changes from v1:
 * - `idempotent`: caches/replays 5xx `ApiError` and unexpected errors (as 500 `internal`),
 *   releases 4xx `ApiError` for retry, and rejects concurrent in-flight same-key requests with 409.
 * - `decodeCursor`: rejects JSON `null` and non-object values with 422 `invalid_request`.
 *
 * This file is designed to be copied verbatim into individual service repositories.
 */
import { createHash, timingSafeEqual } from 'node:crypto';
import type { ErrorHandler, MiddlewareHandler, NotFoundHandler } from 'hono';
import { HTTPException } from 'hono/http-exception';
import type { ContentfulStatusCode } from 'hono/utils/http-status';
import type { GenerateSpecOptions } from 'hono-openapi';
import { z } from 'zod';

// ---------------------------------------------------------------------------
// Client API key authentication
// ---------------------------------------------------------------------------

/** Hono context variables populated by `clientAuth`. */
export interface JoyApiVariables {
  caller: string;
}

/** Hono environment helper for apps using `clientAuth`. */
export interface JoyApiEnv {
  Variables: JoyApiVariables;
}

/**
 * Parse `CLIENT_API_KEYS` formatted as `name:key,name:key`.
 * Splits each entry on the first colon so keys themselves may contain colons.
 * Returns an empty map for empty/whitespace-only input.
 * Throws on malformed entries (missing `:`, empty name or key) or duplicate
 * caller names; error messages include only entry index and name, never keys.
 */
export function parseClientKeys(raw: string): Map<string, string> {
  const keys = new Map<string, string>();
  if (!raw || !raw.trim()) return keys;
  const parts = raw.split(',');
  for (let i = 0; i < parts.length; i++) {
    const index = i + 1;
    const entry = (parts[i] ?? '').trim();
    const sep = entry.indexOf(':');
    if (sep === -1) {
      throw new Error(`Invalid CLIENT_API_KEYS entry ${index}: missing ':' separator`);
    }
    const name = entry.slice(0, sep).trim();
    const secret = entry.slice(sep + 1).trim();
    if (!name) {
      throw new Error(`Invalid CLIENT_API_KEYS entry ${index}: empty caller name`);
    }
    if (!secret) {
      throw new Error(`Invalid CLIENT_API_KEYS entry ${index} (${name}): empty key`);
    }
    if (keys.has(name)) {
      throw new Error(
        `Duplicate CLIENT_API_KEYS entry ${index} (${name}): caller name already defined`,
      );
    }
    keys.set(name, secret);
  }
  return keys;
}

/**
 * Look up a bearer token against all configured client keys using constant-time
 * comparison (`crypto.timingSafeEqual`), always iterating through every key.
 * Returns the caller name if matched, or `undefined` otherwise.
 */
export function lookupKey(
  keys: ReadonlyMap<string, string>,
  token: string,
): string | undefined {
  if (!token) return undefined;
  const tokenDigest = createHash('sha256').update(token, 'utf8').digest();
  let matched: string | undefined;
  for (const [name, secret] of keys) {
    const keyDigest = createHash('sha256').update(secret, 'utf8').digest();
    if (timingSafeEqual(keyDigest, tokenDigest)) {
      matched = name;
    }
  }
  return matched;
}

/**
 * Hono middleware enforcing Bearer key authentication for `/v1/*` routes.
 *
 * - If no keys are configured, responds with 404 `not_found` (never leaves open).
 * - If the `Authorization: Bearer <key>` header is missing or invalid, responds
 *   with 401 `unauthorized` and `WWW-Authenticate: Bearer`.
 * - On success, stores the caller name in `c.set('caller', name)` and logs a
 *   single line with caller, method, and path.
 */
export function clientAuth(
  keys: ReadonlyMap<string, string>,
): MiddlewareHandler {
  return async (c, next) => {
    if (keys.size === 0) {
      return c.json(
        { error: 'not_found', message: 'Not found' },
        404,
      );
    }

    const authHeader = c.req.header('authorization') ?? '';
    const match = /^Bearer\s+(.+)$/i.exec(authHeader.trim());
    const token = match?.[1]?.trim() ?? '';
    const caller = token ? lookupKey(keys, token) : undefined;

    if (!caller) {
      c.header('WWW-Authenticate', 'Bearer');
      return c.json(
        { error: 'unauthorized', message: 'Missing or invalid bearer token' },
        401,
      );
    }

    c.set('caller', caller);
    console.log(`[joy-api] caller=${caller} method=${c.req.method} path=${c.req.path}`);
    await next();
  };
}

// ---------------------------------------------------------------------------
// Errors
// ---------------------------------------------------------------------------

/** Default status-to-error-code mapping from joy-api spec section 5.2. */
export function defaultErrorCode(status: number): string {
  switch (status) {
    case 400:
      return 'invalid_request';
    case 401:
      return 'unauthorized';
    case 403:
      return 'forbidden';
    case 404:
      return 'not_found';
    case 409:
      return 'conflict';
    case 422:
      return 'invalid_request';
    case 429:
      return 'rate_limited';
    case 502:
    case 503:
      return 'upstream_unavailable';
    case 500:
      return 'internal';
    default:
      return status >= 400 && status < 500 ? 'invalid_request' : 'internal';
  }
}

function defaultErrorMessage(status: number): string {
  switch (status) {
    case 400:
      return 'Bad request';
    case 401:
      return 'Unauthorized';
    case 403:
      return 'Forbidden';
    case 404:
      return 'Not found';
    case 409:
      return 'Conflict';
    case 422:
      return 'Request validation failed';
    case 429:
      return 'Rate limit exceeded';
    case 502:
    case 503:
      return 'Upstream service unavailable';
    default:
      return status >= 400 && status < 500 ? 'Request failed' : 'Internal server error';
  }
}

/** Structured API error caught by `onError` and rendered as `{ error, message }`. */
export class ApiError extends Error {
  readonly status: ContentfulStatusCode;
  readonly code: string;
  readonly headers?: Record<string, string>;

  constructor(
    status: ContentfulStatusCode,
    code: string,
    message: string,
    headers?: Record<string, string>,
    options?: ErrorOptions,
  ) {
    super(message, options);
    this.name = 'ApiError';
    this.status = status;
    this.code = code || defaultErrorCode(status);
    this.headers = headers;
  }
}

/** Create a throwable `ApiError` (e.g. `throw apiError(404, 'not_found', 'Item not found')`). */
export function apiError(
  status: ContentfulStatusCode,
  code: string,
  message: string,
  headers?: Record<string, string>,
): ApiError {
  return new ApiError(status, code, message, headers);
}

function formatZodError(err: z.ZodError): string {
  const parts = err.issues.map((issue) => {
    const path = issue.path.map(String).join('.');
    return path ? `${path}: ${issue.message}` : issue.message;
  });
  return parts.length > 0 ? parts.join('; ') : 'Request validation failed';
}

/**
 * Hono `onError` handler producing consistent `{ error, message }` responses:
 * - `ApiError`: uses its status, code, message, and optional headers.
 * - `z.ZodError`: 422 `invalid_request` with joined field errors.
 * - `SyntaxError`: 400 `invalid_request` for malformed JSON bodies.
 * - `HTTPException`: maps status using `defaultErrorCode`.
 * - Anything else: 500 `internal`.
 */
export const onError: ErrorHandler = (err, c) => {
  if (err instanceof ApiError) {
    if (err.headers) {
      for (const [k, v] of Object.entries(err.headers)) {
        c.header(k, v);
      }
    }
    return c.json({ error: err.code, message: err.message }, err.status);
  }

  if (err instanceof z.ZodError) {
    return c.json(
      { error: 'invalid_request', message: formatZodError(err) },
      422,
    );
  }

  if (err instanceof SyntaxError) {
    return c.json(
      { error: 'invalid_request', message: 'Invalid JSON body' },
      400,
    );
  }

  if (err instanceof HTTPException) {
    const status = err.status as ContentfulStatusCode;
    const message = err.message || defaultErrorMessage(status);
    if (err.res) {
      for (const headerName of ['WWW-Authenticate', 'Retry-After']) {
        const value = err.res.headers.get(headerName);
        if (value) c.header(headerName, value);
      }
    }
    return c.json({ error: defaultErrorCode(status), message }, status);
  }

  return c.json(
    { error: 'internal', message: 'Internal server error' },
    500,
  );
};

/** Hono `notFound` handler returning 404 `{ error: 'not_found', message: 'Not found' }`. */
export const notFound: NotFoundHandler = (c) => {
  return c.json({ error: 'not_found', message: 'Not found' }, 404);
};

// ---------------------------------------------------------------------------
// Zod schemas & cursor pagination
// ---------------------------------------------------------------------------

/** Standard error response schema (`{ error, message }`). */
export const ErrorSchema = z
  .object({
    error: z.string().meta({
      description: 'Machine-readable snake_case error code.',
    }),
    message: z.string().meta({
      description: 'Human-readable English error message.',
    }),
  })
  .meta({ id: 'Error' });

/** Build a paginated list response schema (`{ items, next_cursor, has_more }`). */
export function pageSchema<T extends z.ZodType>(item: T) {
  return z.object({
    items: z.array(item),
    next_cursor: z.string().nullable().meta({
      description: 'Opaque cursor for fetching the next page, or null when no more pages exist.',
    }),
    has_more: z.boolean().meta({
      description: 'Whether additional items exist beyond this page.',
    }),
  });
}

/** Standard pagination query parameters (`cursor`, `limit` 1-100 defaulting to 20). */
export const PageQuery = z.object({
  cursor: z.string().optional().meta({
    description: 'Opaque pagination cursor from a previous response.',
  }),
  limit: z.coerce
    .number()
    .int()
    .min(1)
    .max(100)
    .default(20)
    .meta({
      description: 'Maximum number of items to return (1-100, default 20).',
    }),
});

/** Status enum for asynchronous long-running jobs. */
export const JobStatus = z
  .enum(['queued', 'running', 'succeeded', 'failed'])
  .meta({ id: 'JobStatus' });

/** Standard 202 Accepted response body for asynchronous jobs. */
export const AcceptedSchema = z
  .object({
    id: z.string().meta({
      description: 'Identifier of the created asynchronous task or resource.',
    }),
    status: JobStatus,
    poll_url: z.string().meta({
      description: 'URL to poll for task status and final result.',
    }),
  })
  .meta({ id: 'Accepted' });

const BASE64URL_RE = /^[A-Za-z0-9_-]+$/;

/** Encode a JSON-serializable cursor payload as base64url. */
export function encodeCursor(data: unknown): string {
  return Buffer.from(JSON.stringify(data), 'utf8').toString('base64url');
}

/**
 * Decode a base64url JSON object cursor.
 * Throws a 422 `invalid_request` `ApiError` if the cursor is malformed or not a JSON object.
 */
export function decodeCursor<T = Record<string, unknown>>(cursor: string): T {
  if (!cursor || !BASE64URL_RE.test(cursor)) {
    throw apiError(422, 'invalid_request', 'Invalid pagination cursor');
  }
  try {
    const raw = Buffer.from(cursor, 'base64url');
    if (raw.toString('base64url') !== cursor) {
      throw new Error('non-canonical base64url');
    }
    const parsed: unknown = JSON.parse(raw.toString('utf8'));
    if (typeof parsed !== 'object' || parsed === null || Array.isArray(parsed)) {
      throw new Error('cursor must be a JSON object');
    }
    return parsed as T;
  } catch {
    throw apiError(422, 'invalid_request', 'Invalid pagination cursor');
  }
}

// ---------------------------------------------------------------------------
// Idempotency
// ---------------------------------------------------------------------------

export const DEFAULT_IDEMPOTENCY_TTL_MS = 24 * 60 * 60 * 1000;

export interface IdempotencyError {
  readonly status: ContentfulStatusCode;
  readonly code: string;
  readonly message: string;
  readonly headers?: Record<string, string>;
}

export interface IdempotencyRecord<T = unknown> {
  readonly bodyHash: string;
  readonly result: T;
  readonly error?: IdempotencyError;
}

export interface IdempotencyStore {
  get(
    storeKey: string,
  ): IdempotencyRecord | undefined | Promise<IdempotencyRecord | undefined>;
  set(
    storeKey: string,
    record: IdempotencyRecord,
    ttlMs?: number,
  ): void | Promise<void>;
  delete(storeKey: string): void | Promise<void>;
}

export interface SyncIdempotencyStore {
  get(storeKey: string): IdempotencyRecord | undefined;
  set(storeKey: string, record: IdempotencyRecord, ttlMs?: number): void;
  /** Runs fn inside one database transaction; commits on return, rolls back on throw. */
  transaction<R>(fn: () => R): R;
}

export interface MemoryIdempotencyStoreOptions {
  ttlMs?: number;
  now?: () => number;
}

/** In-memory `IdempotencyStore` with a 24-hour default TTL. */
export class MemoryIdempotencyStore implements IdempotencyStore {
  private readonly entries = new Map<
    string,
    { record: IdempotencyRecord; expiresAt: number }
  >();
  private readonly ttlMs: number;
  private readonly now: () => number;

  constructor(options: MemoryIdempotencyStoreOptions = {}) {
    this.ttlMs = options.ttlMs ?? DEFAULT_IDEMPOTENCY_TTL_MS;
    this.now = options.now ?? Date.now;
  }

  get(storeKey: string): IdempotencyRecord | undefined {
    const entry = this.entries.get(storeKey);
    if (!entry) return undefined;
    if (entry.expiresAt <= this.now()) {
      this.entries.delete(storeKey);
      return undefined;
    }
    return entry.record;
  }

  set(storeKey: string, record: IdempotencyRecord, ttlMs?: number): void {
    const current = this.now();
    this.prune(current);
    this.entries.set(storeKey, {
      record,
      expiresAt: current + (ttlMs ?? this.ttlMs),
    });
  }

  delete(storeKey: string): void {
    this.entries.delete(storeKey);
  }

  private prune(current: number): void {
    for (const [k, entry] of this.entries) {
      if (entry.expiresAt <= current) {
        this.entries.delete(k);
      }
    }
  }
}

const STORED_ERROR_MARKER = '__joy_api_idempotency_error__';
const PENDING_HASH_PREFIX = 'pending:';

interface StoredErrorEnvelope {
  readonly [STORED_ERROR_MARKER]: 1;
  readonly status: ContentfulStatusCode;
  readonly code: string;
  readonly message: string;
  readonly headers?: Record<string, string>;
}

interface InFlightEntry {
  readonly bodyHash: string;
}

const inFlightByStore = new WeakMap<
  IdempotencyStore | SyncIdempotencyStore,
  Map<string, InFlightEntry>
>();

function getInFlightMap(
  store: IdempotencyStore | SyncIdempotencyStore,
): Map<string, InFlightEntry> {
  let map = inFlightByStore.get(store);
  if (!map) {
    map = new Map<string, InFlightEntry>();
    inFlightByStore.set(store, map);
  }
  return map;
}

function isPromiseLike<T>(value: T | PromiseLike<T>): value is PromiseLike<T> {
  return (
    (typeof value === 'object' || typeof value === 'function') &&
    value !== null &&
    typeof (value as PromiseLike<T>).then === 'function'
  );
}

function makeErrorRecord(bodyHash: string, error: IdempotencyError): IdempotencyRecord {
  const copiedHeaders = error.headers ? { ...error.headers } : undefined;
  const envelope: StoredErrorEnvelope = copiedHeaders
    ? {
        [STORED_ERROR_MARKER]: 1,
        status: error.status,
        code: error.code,
        message: error.message,
        headers: copiedHeaders,
      }
    : {
        [STORED_ERROR_MARKER]: 1,
        status: error.status,
        code: error.code,
        message: error.message,
      };
  const storedError: IdempotencyError = copiedHeaders
    ? {
        status: error.status,
        code: error.code,
        message: error.message,
        headers: { ...copiedHeaders },
      }
    : {
        status: error.status,
        code: error.code,
        message: error.message,
      };
  return {
    bodyHash,
    result: envelope,
    error: storedError,
  };
}

function extractStoredError(record: IdempotencyRecord): IdempotencyError | undefined {
  if (record.error) {
    return record.error;
  }
  const value = record.result;
  if (
    typeof value === 'object' &&
    value !== null &&
    (value as Record<string, unknown>)[STORED_ERROR_MARKER] === 1
  ) {
    const obj = value as Record<string, unknown>;
    const status = obj['status'];
    const code = obj['code'];
    const message = obj['message'];
    if (
      typeof status === 'number' &&
      typeof code === 'string' &&
      typeof message === 'string'
    ) {
      const rawHeaders = obj['headers'];
      let headers: Record<string, string> | undefined;
      if (typeof rawHeaders === 'object' && rawHeaders !== null && !Array.isArray(rawHeaders)) {
        headers = {};
        for (const [k, v] of Object.entries(rawHeaders)) {
          if (typeof v === 'string') {
            headers[k] = v;
          }
        }
      }
      return headers
        ? { status: status as ContentfulStatusCode, code, message, headers }
        : { status: status as ContentfulStatusCode, code, message };
    }
  }
  return undefined;
}

function throwIfInFlight(
  inFlight: Map<string, InFlightEntry>,
  storeKey: string,
  bodyHash: string,
): void {
  const pending = inFlight.get(storeKey);
  if (pending !== undefined) {
    if (pending.bodyHash !== bodyHash) {
      throw apiError(
        409,
        'conflict',
        'Idempotency-Key already used with a different request body',
      );
    }
    throw apiError(
      409,
      'conflict',
      'A request with this Idempotency-Key is already in progress',
    );
  }
}

function replayRecord<T>(record: IdempotencyRecord, bodyHash: string): T {
  if (record.bodyHash.startsWith(PENDING_HASH_PREFIX)) {
    const pendingHash = record.bodyHash.slice(PENDING_HASH_PREFIX.length);
    if (pendingHash !== bodyHash) {
      throw apiError(
        409,
        'conflict',
        'Idempotency-Key already used with a different request body',
      );
    }
    throw apiError(
      409,
      'conflict',
      'A request with this Idempotency-Key is already in progress',
    );
  }
  if (record.bodyHash !== bodyHash) {
    throw apiError(
      409,
      'conflict',
      'Idempotency-Key already used with a different request body',
    );
  }
  const storedErr = extractStoredError(record);
  if (storedErr) {
    throw new ApiError(
      storedErr.status,
      storedErr.code,
      storedErr.message,
      storedErr.headers ? { ...storedErr.headers } : undefined,
    );
  }
  return record.result as T;
}

/**
 * Execute `fn` with idempotency protection keyed by `(caller, key)`:
 * - If `key` is empty/undefined, `fn` runs directly without caching.
 * - Registers `(caller, key)` in-flight synchronously before `store.get`; concurrent
 *   same-key requests throw a 409 `conflict` `ApiError`.
 * - If `(caller, key)` has a `"pending:"` record in `store`, throws a 409 `conflict`
 *   `ApiError` (in-progress for matching body, mismatch for a different body).
 * - If `(caller, key)` already completed with the same `bodyText`, replays the cached
 *   success value or cached error response without re-running `fn`.
 * - If `(caller, key)` was used with a different `bodyText`, throws a 409 `conflict` `ApiError`.
 * - Before running `fn`, persists a `"pending:<bodyHash>"` placeholder using the store's
 *   default TTL. If writing the placeholder fails, throws that error without running `fn`.
 * - If `fn` throws a 4xx `ApiError`, calls `store.delete(storeKey)` to release the placeholder
 *   so the caller can fix the request and retry with the same key.
 * - If `fn` throws a 5xx `ApiError` or any other error, the error response (500 `internal` /
 *   `"Internal server error"` for non-`ApiError`) is saved and replayed for the TTL.
 * - If finalizing (`set` or `delete`) fails after `fn` runs, propagates the storage error
 *   and leaves the `"pending:"` placeholder until TTL expiry so retries receive 409 instead
 *   of re-running `fn`.
 *
 * Concurrency guarantee: only guarantees single execution within a single process sharing
 * the same `store` instance. Cross-process deduplication requires atomic store operations
 * (not provided by this version).
 */
export async function idempotent<T>(
  store: IdempotencyStore,
  caller: string,
  key: string | undefined | null,
  bodyText: string,
  fn: () => Promise<T> | T,
): Promise<T> {
  if (typeof store?.delete !== 'function') {
    throw new TypeError('IdempotencyStore must implement delete(storeKey) in joy-api v3');
  }

  if (!key) {
    return await fn();
  }

  const storeKey = `${caller}\0${key}`;
  const bodyHash = createHash('sha256').update(bodyText, 'utf8').digest('hex');
  const inFlight = getInFlightMap(store);

  throwIfInFlight(inFlight, storeKey, bodyHash);
  const flightEntry: InFlightEntry = { bodyHash };
  inFlight.set(storeKey, flightEntry);

  try {
    const maybeExisting = store.get(storeKey);
    const existing = isPromiseLike(maybeExisting) ? await maybeExisting : maybeExisting;
    if (existing) {
      return replayRecord<T>(existing, bodyHash);
    }

    const maybePendingSet = store.set(storeKey, {
      bodyHash: `${PENDING_HASH_PREFIX}${bodyHash}`,
      result: null,
    });
    if (isPromiseLike(maybePendingSet)) {
      await maybePendingSet;
    }

    let result: T;
    try {
      result = await fn();
    } catch (err) {
      if (err instanceof ApiError && err.status >= 400 && err.status < 500) {
        await store.delete(storeKey);
        throw err;
      }
      if (err instanceof ApiError) {
        const storedErr: IdempotencyError = err.headers
          ? {
              status: err.status,
              code: err.code,
              message: err.message,
              headers: { ...err.headers },
            }
          : {
              status: err.status,
              code: err.code,
              message: err.message,
            };
        await store.set(storeKey, makeErrorRecord(bodyHash, storedErr));
        throw err;
      }
      const storedErr: IdempotencyError = {
        status: 500,
        code: 'internal',
        message: 'Internal server error',
      };
      await store.set(storeKey, makeErrorRecord(bodyHash, storedErr));
      throw new ApiError(
        storedErr.status,
        storedErr.code,
        storedErr.message,
        undefined,
        { cause: err },
      );
    }

    await store.set(storeKey, { bodyHash, result });
    return result;
  } finally {
    if (inFlight.get(storeKey) === flightEntry) {
      inFlight.delete(storeKey);
    }
  }
}

/**
 * Synchronous transactional variant of `idempotent` for stores (such as `node:sqlite`)
 * that can commit business mutations and the idempotency receipt in one transaction:
 * - If `key` is empty/undefined, executes `fn` inside `store.transaction` without caching.
 * - If `key` is non-empty, checks the shared in-process in-flight map first, then runs
 *   lookup, `fn`, and receipt persistence inside a single `store.transaction`.
 * - Rejects async/thenable return values from `fn` with `TypeError` (rolling back the
 *   transaction).
 * - On error, the transaction rolls back so nothing is saved and the key is released:
 *   `ApiError` is rethrown as-is, and non-`ApiError` is wrapped as 500 `internal` with
 *   `cause`. Because failures roll back, 5xx errors are not cached and retries will
 *   re-execute `fn`.
 * - External side effects (push notifications, emails, outbound API calls) must be
 *   performed after `idempotentSync` returns, not inside `fn`.
 */
export function idempotentSync<T>(
  store: SyncIdempotencyStore,
  caller: string,
  key: string | undefined | null,
  bodyText: string,
  fn: () => T extends PromiseLike<unknown> ? never : T,
): T {
  if (!key) {
    return store.transaction(() => {
      const result = fn();
      if (isPromiseLike(result)) {
        throw new TypeError(
          'idempotentSync callback must be synchronous and not return a Promise',
        );
      }
      return result;
    });
  }

  const storeKey = `${caller}\0${key}`;
  const bodyHash = createHash('sha256').update(bodyText, 'utf8').digest('hex');
  const inFlight = getInFlightMap(store);

  throwIfInFlight(inFlight, storeKey, bodyHash);
  const flightEntry: InFlightEntry = { bodyHash };
  inFlight.set(storeKey, flightEntry);

  try {
    return store.transaction(() => {
      const existing = store.get(storeKey);
      if (existing) {
        return replayRecord<T>(existing, bodyHash);
      }

      let result: T;
      try {
        result = fn();
      } catch (err) {
        if (err instanceof ApiError) {
          throw err;
        }
        throw new ApiError(500, 'internal', 'Internal server error', undefined, {
          cause: err,
        });
      }

      if (isPromiseLike(result)) {
        throw new TypeError(
          'idempotentSync callback must be synchronous and not return a Promise',
        );
      }

      store.set(storeKey, { bodyHash, result });
      return result;
    });
  } finally {
    if (inFlight.get(storeKey) === flightEntry) {
      inFlight.delete(storeKey);
    }
  }
}

// ---------------------------------------------------------------------------
// OpenAPI documentation helper (hono-openapi)
// ---------------------------------------------------------------------------

export interface DocumentationOptions {
  title: string;
  summary: string;
  description: string;
  publicUrl: string;
  conventions?: boolean;
  extensions?: Record<string, unknown>;
}

/**
 * Build the `documentation` object for `hono-openapi` (`openAPIRouteHandler` / `generateSpecs`).
 * Sets OpenAPI 3.1.0, info (version `"1"`), servers, HTTP bearer security scheme
 * and global security, optional `x-conventions: joy-v1`, and custom root extensions.
 */
export function documentation(
  opts: DocumentationOptions,
): GenerateSpecOptions['documentation'] {
  const doc: Record<string, unknown> = {
    openapi: '3.1.0',
    info: {
      title: opts.title,
      summary: opts.summary,
      description: opts.description,
      version: '1',
    },
    servers: [{ url: opts.publicUrl }],
    components: {
      securitySchemes: {
        BearerAuth: {
          type: 'http',
          scheme: 'bearer',
          description: 'Client API key sent as a Bearer token.',
        },
      },
    },
    security: [{ BearerAuth: [] }],
  };

  if (opts.conventions !== false) {
    doc['x-conventions'] = 'joy-v1';
  }

  if (opts.extensions) {
    for (const [k, v] of Object.entries(opts.extensions)) {
      doc[k] = v;
    }
  }

  return doc as GenerateSpecOptions['documentation'];
}
