import { createHash } from 'node:crypto';
import { Hono } from 'hono';
import { HTTPException } from 'hono/http-exception';
import { describeRoute, generateSpecs, openAPIRouteHandler, resolver } from 'hono-openapi';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { z } from 'zod';
import {
  AcceptedSchema,
  ApiError,
  DEFAULT_IDEMPOTENCY_TTL_MS,
  ErrorSchema,
  type IdempotencyRecord,
  type IdempotencyStore,
  JobStatus,
  type JoyApiEnv,
  MemoryIdempotencyStore,
  PageQuery,
  type SyncIdempotencyStore,
  apiError,
  clientAuth,
  decodeCursor,
  defaultErrorCode,
  documentation,
  encodeCursor,
  idempotent,
  idempotentSync,
  lookupKey,
  notFound,
  onError,
  pageSchema,
  parseClientKeys,
} from './joy-api.js';

afterEach(() => {
  vi.restoreAllMocks();
});

describe('parseClientKeys & lookupKey', () => {
  it('parses comma-separated name:key pairs including keys with colons', () => {
    const keys = parseClientKeys(' alice : secret-1 , bob:sec:with:colons ');
    expect(keys.size).toBe(2);
    expect(keys.get('alice')).toBe('secret-1');
    expect(keys.get('bob')).toBe('sec:with:colons');
  });

  it('returns empty map for empty input', () => {
    expect(parseClientKeys('').size).toBe(0);
    expect(parseClientKeys('   ').size).toBe(0);
  });

  it('throws on malformed entries or duplicate names without leaking key values', () => {
    expect(() => parseClientKeys('alice:secret-1,raw-secret-no-colon')).toThrowError(
      /entry 2/,
    );
    try {
      parseClientKeys('alice:secret-1,raw-secret-no-colon');
      expect.unreachable();
    } catch (err) {
      const msg = (err as Error).message;
      expect(msg).not.toContain('secret-1');
      expect(msg).not.toContain('raw-secret-no-colon');
    }

    try {
      parseClientKeys(':leaked-secret');
      expect.unreachable();
    } catch (err) {
      const msg = (err as Error).message;
      expect(msg).toContain('entry 1');
      expect(msg).not.toContain('leaked-secret');
    }

    try {
      parseClientKeys('alice:secret-1,bob:   ');
      expect.unreachable();
    } catch (err) {
      const msg = (err as Error).message;
      expect(msg).toContain('entry 2');
      expect(msg).toContain('bob');
      expect(msg).not.toContain('secret-1');
    }

    try {
      parseClientKeys('alice:secret-1,');
      expect.unreachable();
    } catch (err) {
      const msg = (err as Error).message;
      expect(msg).toContain('entry 2');
      expect(msg).not.toContain('secret-1');
    }

    try {
      parseClientKeys('alice:first-secret,bob:mid-secret,alice:second-secret');
      expect.unreachable();
    } catch (err) {
      const msg = (err as Error).message;
      expect(msg).toContain('entry 3');
      expect(msg).toContain('alice');
      expect(msg).not.toContain('first-secret');
      expect(msg).not.toContain('mid-secret');
      expect(msg).not.toContain('second-secret');
    }
  });

  it('matches tokens in constant time and iterates through all keys', () => {
    const keys = parseClientKeys('alice:key-alpha,bob:key-beta,carol:key-gamma');
    let iterations = 0;
    const tracked: ReadonlyMap<string, string> = new Proxy(keys, {
      get(target, prop, receiver) {
        if (prop === Symbol.iterator) {
          return function* (): MapIterator<[string, string]> {
            for (const entry of target) {
              iterations += 1;
              yield entry;
            }
            return undefined;
          };
        }
        return Reflect.get(target, prop, receiver);
      },
    });

    expect(lookupKey(tracked, 'key-alpha')).toBe('alice');
    expect(iterations).toBe(3);

    expect(lookupKey(keys, 'key-beta')).toBe('bob');
    expect(lookupKey(keys, 'key-gamma')).toBe('carol');
    expect(lookupKey(keys, 'wrong')).toBeUndefined();
    expect(lookupKey(keys, '')).toBeUndefined();
    expect(lookupKey(keys, 'key-alpha-longer')).toBeUndefined();
  });
});

describe('clientAuth middleware', () => {
  it('returns 404 not_found when no keys are configured', async () => {
    const app = new Hono<JoyApiEnv>();
    app.use('/v1/*', clientAuth(new Map()));
    app.get('/v1/ping', (c) => c.json({ ok: true }));

    const res = await app.request('/v1/ping', {
      headers: { Authorization: 'Bearer anything' },
    });
    expect(res.status).toBe(404);
    expect(await res.json()).toEqual({ error: 'not_found', message: 'Not found' });
  });

  it('returns 401 unauthorized with WWW-Authenticate for missing or wrong tokens', async () => {
    const app = new Hono<JoyApiEnv>();
    app.use('/v1/*', clientAuth(parseClientKeys('claude-code:top-secret')));
    app.get('/v1/ping', (c) => c.json({ caller: c.get('caller') }));

    const badHeaders: HeadersInit[] = [
      {},
      { Authorization: 'Basic dXNlcjpwYXNz' },
      { Authorization: 'Bearer ' },
      { Authorization: 'Bearer wrong-secret' },
    ];
    for (const headers of badHeaders) {
      const res = await app.request('/v1/ping', { headers });
      expect(res.status).toBe(401);
      expect(res.headers.get('WWW-Authenticate')).toBe('Bearer');
      const body = await res.json();
      expect(body.error).toBe('unauthorized');
      expect(typeof body.message).toBe('string');
    }
  });

  it('sets caller on context and logs caller, method, and path', async () => {
    const logSpy = vi.spyOn(console, 'log').mockImplementation(() => {});
    const app = new Hono<JoyApiEnv>();
    app.use('/v1/*', clientAuth(parseClientKeys('claude-code:top-secret')));
    app.get('/v1/items', (c) => c.json({ caller: c.get('caller') }));

    const res = await app.request('/v1/items', {
      headers: { Authorization: 'Bearer top-secret' },
    });
    expect(res.status).toBe(200);
    expect(await res.json()).toEqual({ caller: 'claude-code' });
    expect(logSpy).toHaveBeenCalledTimes(1);
    const logged = String(logSpy.mock.calls[0]?.[0]);
    expect(logged).toContain('claude-code');
    expect(logged).toContain('GET');
    expect(logged).toContain('/v1/items');
  });
});

describe('apiError, defaultErrorCode, onError, and notFound', () => {
  it('maps status codes per spec 5.2', () => {
    expect(defaultErrorCode(400)).toBe('invalid_request');
    expect(defaultErrorCode(401)).toBe('unauthorized');
    expect(defaultErrorCode(403)).toBe('forbidden');
    expect(defaultErrorCode(404)).toBe('not_found');
    expect(defaultErrorCode(409)).toBe('conflict');
    expect(defaultErrorCode(422)).toBe('invalid_request');
    expect(defaultErrorCode(429)).toBe('rate_limited');
    expect(defaultErrorCode(500)).toBe('internal');
    expect(defaultErrorCode(502)).toBe('upstream_unavailable');
    expect(defaultErrorCode(503)).toBe('upstream_unavailable');
  });

  it('formats ApiError, ZodError, JSON parse error, HTTPException, unknown error, and notFound', async () => {
    const app = new Hono();
    app.onError(onError);
    app.notFound(notFound);

    const BodySchema = z.object({
      name: z.string().min(2),
      count: z.number().int().min(1),
    });

    app.get('/api-err', () => {
      throw apiError(429, 'rate_limited', 'Slow down', { 'Retry-After': '10' });
    });
    app.post('/zod', async (c) => {
      const body = await c.req.json();
      BodySchema.parse(body);
      return c.json({ ok: true });
    });
    app.get('/http-exc', () => {
      throw new HTTPException(403, { message: 'Access denied' });
    });
    app.get('/boom', () => {
      throw new Error('database password leaked');
    });

    const r1 = await app.request('/api-err');
    expect(r1.status).toBe(429);
    expect(r1.headers.get('Retry-After')).toBe('10');
    expect(await r1.json()).toEqual({ error: 'rate_limited', message: 'Slow down' });

    const r2 = await app.request('/zod', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ name: 'a', count: 0 }),
    });
    expect(r2.status).toBe(422);
    const b2 = await r2.json();
    expect(b2.error).toBe('invalid_request');
    expect(b2.message).toContain('name:');
    expect(b2.message).toContain('count:');

    const r3 = await app.request('/zod', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: '{invalid-json',
    });
    expect(r3.status).toBe(400);
    expect(await r3.json()).toEqual({
      error: 'invalid_request',
      message: expect.any(String),
    });

    const r4 = await app.request('/http-exc');
    expect(r4.status).toBe(403);
    expect(await r4.json()).toEqual({ error: 'forbidden', message: 'Access denied' });

    const r5 = await app.request('/boom');
    expect(r5.status).toBe(500);
    const b5 = await r5.json();
    expect(b5).toEqual({ error: 'internal', message: 'Internal server error' });
    expect(b5.message).not.toContain('password');

    const r6 = await app.request('/does-not-exist');
    expect(r6.status).toBe(404);
    expect(await r6.json()).toEqual({ error: 'not_found', message: 'Not found' });
  });
});

describe('Zod schemas and cursor helpers', () => {
  it('validates ErrorSchema, pageSchema, PageQuery, JobStatus, and AcceptedSchema', () => {
    expect(ErrorSchema.parse({ error: 'not_found', message: 'Missing' })).toEqual({
      error: 'not_found',
      message: 'Missing',
    });

    const ItemPage = pageSchema(z.object({ id: z.string() }));
    expect(
      ItemPage.parse({ items: [{ id: 'item_1' }], next_cursor: null, has_more: false }),
    ).toEqual({
      items: [{ id: 'item_1' }],
      next_cursor: null,
      has_more: false,
    });

    expect(PageQuery.parse({})).toEqual({ limit: 20 });
    expect(PageQuery.parse({ cursor: 'abc', limit: '50' })).toEqual({
      cursor: 'abc',
      limit: 50,
    });
    expect(() => PageQuery.parse({ limit: '0' })).toThrow(z.ZodError);
    expect(() => PageQuery.parse({ limit: '101' })).toThrow(z.ZodError);

    for (const s of ['queued', 'running', 'succeeded', 'failed']) {
      expect(JobStatus.parse(s)).toBe(s);
    }
    expect(() => JobStatus.parse('cancelled')).toThrow(z.ZodError);

    expect(
      AcceptedSchema.parse({
        id: 'job_123',
        status: 'queued',
        poll_url: '/v1/jobs/job_123',
      }),
    ).toEqual({
      id: 'job_123',
      status: 'queued',
      poll_url: '/v1/jobs/job_123',
    });
  });

  it('encodes and decodes base64url JSON cursors and throws 422 on bad cursors', () => {
    const payload = { id: 'msg_42', ts: '2026-01-01T00:00:00Z' };
    const encoded = encodeCursor(payload);
    expect(encoded).toMatch(/^[A-Za-z0-9_-]+$/);
    expect(decodeCursor<typeof payload>(encoded)).toEqual(payload);

    for (const bad of [
      '',
      'not valid!',
      '!!!',
      Buffer.from('{bad').toString('base64url'),
      encodeCursor(null),
      encodeCursor([1, 2]),
      encodeCursor('scalar'),
      encodeCursor(42),
      encodeCursor(true),
    ]) {
      try {
        decodeCursor(bad);
        expect.unreachable(`expected decodeCursor(${JSON.stringify(bad)}) to throw`);
      } catch (err) {
        expect(err).toBeInstanceOf(ApiError);
        expect((err as ApiError).status).toBe(422);
        expect((err as ApiError).code).toBe('invalid_request');
      }
    }
  });
});

describe('idempotent & MemoryIdempotencyStore', () => {
  it('returns cached result on same key+body, throws 409 on different body, and expires after 24h', async () => {
    let clock = 1_000_000;
    const store = new MemoryIdempotencyStore({ now: () => clock });
    let calls = 0;

    const first = await idempotent(store, 'alice', 'key-1', '{"amount":10}', () => {
      calls += 1;
      return { id: `job_${calls}` };
    });
    expect(first).toEqual({ id: 'job_1' });
    expect(calls).toBe(1);

    const replay = await idempotent(store, 'alice', 'key-1', '{"amount":10}', () => {
      calls += 1;
      return { id: `job_${calls}` };
    });
    expect(replay).toEqual({ id: 'job_1' });
    expect(calls).toBe(1);

    await expect(
      idempotent(store, 'alice', 'key-1', '{"amount":20}', () => ({ id: 'nope' })),
    ).rejects.toMatchObject({
      status: 409,
      code: 'conflict',
    });

    // Different caller does not collide with alice's key.
    const bobRes = await idempotent(store, 'bob', 'key-1', '{"amount":20}', () => {
      calls += 1;
      return { id: `job_${calls}` };
    });
    expect(bobRes).toEqual({ id: 'job_2' });

    // Empty key bypasses store.
    const noKey = await idempotent(store, 'alice', undefined, '{"amount":10}', () => {
      calls += 1;
      return { id: `job_${calls}` };
    });
    expect(noKey).toEqual({ id: 'job_3' });

    // Advance clock past 24 hours: key expires and fn runs again.
    clock += DEFAULT_IDEMPOTENCY_TTL_MS + 1;
    const afterExpiry = await idempotent(store, 'alice', 'key-1', '{"amount":99}', () => {
      calls += 1;
      return { id: `job_${calls}` };
    });
    expect(afterExpiry).toEqual({ id: 'job_4' });
  });

  it('releases 4xx ApiError without saving so caller can fix and retry with same key', async () => {
    const store = new MemoryIdempotencyStore();
    let calls = 0;

    await expect(
      idempotent(store, 'alice', 'key-4xx', '{"amount":-1}', () => {
        calls += 1;
        throw apiError(422, 'invalid_request', 'amount must be positive');
      }),
    ).rejects.toMatchObject({
      status: 422,
      code: 'invalid_request',
      message: 'amount must be positive',
    });
    expect(calls).toBe(1);

    // Retry with corrected body and the same Idempotency-Key succeeds.
    const fixed = await idempotent(store, 'alice', 'key-4xx', '{"amount":10}', () => {
      calls += 1;
      return { id: 'order_1' };
    });
    expect(fixed).toEqual({ id: 'order_1' });
    expect(calls).toBe(2);

    // Subsequent replay returns the saved success.
    const replay = await idempotent(store, 'alice', 'key-4xx', '{"amount":10}', () => {
      calls += 1;
      return { id: 'order_2' };
    });
    expect(replay).toEqual({ id: 'order_1' });
    expect(calls).toBe(2);
  });

  it('saves and replays 5xx ApiError and unexpected errors, rejecting different body with 409', async () => {
    let clock = 1_000_000;
    const store = new MemoryIdempotencyStore({ now: () => clock });
    let upstreamCalls = 0;

    // 5xx ApiError is saved and replayed with same status/code/message/headers.
    await expect(
      idempotent(store, 'alice', 'key-502', '{"x":1}', () => {
        upstreamCalls += 1;
        throw apiError(502, 'upstream_unavailable', 'Upstream timed out', {
          'Retry-After': '5',
        });
      }),
    ).rejects.toMatchObject({
      status: 502,
      code: 'upstream_unavailable',
      message: 'Upstream timed out',
      headers: { 'Retry-After': '5' },
    });
    expect(upstreamCalls).toBe(1);

    await expect(
      idempotent(store, 'alice', 'key-502', '{"x":1}', () => {
        upstreamCalls += 1;
        return { ok: true };
      }),
    ).rejects.toMatchObject({
      status: 502,
      code: 'upstream_unavailable',
      message: 'Upstream timed out',
      headers: { 'Retry-After': '5' },
    });
    expect(upstreamCalls).toBe(1);

    // Different body on saved 5xx key still returns 409 conflict.
    await expect(
      idempotent(store, 'alice', 'key-502', '{"x":2}', () => ({ ok: true })),
    ).rejects.toMatchObject({
      status: 409,
      code: 'conflict',
    });

    // Unexpected error is saved as 500 internal / "Internal server error" without leaking details.
    let boomCalls = 0;
    await expect(
      idempotent(store, 'alice', 'key-boom', '{"y":1}', () => {
        boomCalls += 1;
        throw new Error('database password leaked');
      }),
    ).rejects.toMatchObject({
      status: 500,
      code: 'internal',
      message: 'Internal server error',
    });
    expect(boomCalls).toBe(1);

    await expect(
      idempotent(store, 'alice', 'key-boom', '{"y":1}', () => {
        boomCalls += 1;
        return { ok: true };
      }),
    ).rejects.toMatchObject({
      status: 500,
      code: 'internal',
      message: 'Internal server error',
    });
    expect(boomCalls).toBe(1);

    await expect(
      idempotent(store, 'alice', 'key-boom', '{"y":2}', () => ({ ok: true })),
    ).rejects.toMatchObject({
      status: 409,
      code: 'conflict',
    });

    // After 24h TTL expires, the saved error expires and fn runs again.
    clock += DEFAULT_IDEMPOTENCY_TTL_MS + 1;
    const recovered = await idempotent(store, 'alice', 'key-502', '{"x":1}', () => {
      upstreamCalls += 1;
      return { ok: true };
    });
    expect(recovered).toEqual({ ok: true });
    expect(upstreamCalls).toBe(2);
  });

  it('rejects concurrent in-flight requests with 409 conflict and replays once complete', async () => {
    const store = new MemoryIdempotencyStore();
    let calls = 0;
    let resolveFirst: ((value: { id: string }) => void) | undefined;

    const firstPromise = idempotent(
      store,
      'alice',
      'key-concurrent',
      '{"a":1}',
      () =>
        new Promise<{ id: string }>((resolve) => {
          calls += 1;
          resolveFirst = resolve;
        }),
    );

    // Same key + same body while in-flight -> 409 conflict mentioning in-progress.
    await expect(
      idempotent(store, 'alice', 'key-concurrent', '{"a":1}', () => {
        calls += 1;
        return { id: 'duplicate' };
      }),
    ).rejects.toMatchObject({
      status: 409,
      code: 'conflict',
      message: expect.stringMatching(/in progress/i),
    });

    // Same key + different body while in-flight -> 409 conflict.
    await expect(
      idempotent(store, 'alice', 'key-concurrent', '{"a":2}', () => {
        calls += 1;
        return { id: 'different' };
      }),
    ).rejects.toMatchObject({
      status: 409,
      code: 'conflict',
    });

    expect(calls).toBe(1);
    resolveFirst?.({ id: 'job_1' });
    expect(await firstPromise).toEqual({ id: 'job_1' });

    // Once completed, replay returns cached result.
    const replay = await idempotent(store, 'alice', 'key-concurrent', '{"a":1}', () => {
      calls += 1;
      return { id: 'should_not_run' };
    });
    expect(replay).toEqual({ id: 'job_1' });
    expect(calls).toBe(1);
  });

  it('works with v1-compatible stores that only persist bodyHash and JSON-serialized result', async () => {
    // Mirrors chatrooms' SqliteIdempotencyStore: stores only bodyHash and JSON.stringify(result).
    const rows = new Map<string, { bodyHash: string; resultJson: string }>();
    const legacyStore: IdempotencyStore = {
      get(storeKey: string): IdempotencyRecord | undefined {
        const row = rows.get(storeKey);
        if (!row) return undefined;
        return { bodyHash: row.bodyHash, result: JSON.parse(row.resultJson) };
      },
      set(storeKey: string, record: IdempotencyRecord): void {
        rows.set(storeKey, {
          bodyHash: record.bodyHash,
          resultJson: JSON.stringify(record.result),
        });
      },
      delete(storeKey: string): void {
        rows.delete(storeKey);
      },
    };

    const app = new Hono();
    app.onError(onError);
    let calls = 0;

    app.post('/v1/orders', async (c) => {
      const bodyText = await c.req.text();
      const key = c.req.header('Idempotency-Key');
      const data = await idempotent(legacyStore, 'alice', key, bodyText, () => {
        calls += 1;
        const parsed = JSON.parse(bodyText) as { mode: string };
        if (parsed.mode === 'bad') {
          throw apiError(400, 'invalid_request', 'bad mode');
        }
        if (parsed.mode === '503') {
          throw apiError(503, 'upstream_unavailable', 'Try later');
        }
        if (parsed.mode === 'crash') {
          throw new Error('unexpected crash');
        }
        return { ok: true, calls };
      });
      return c.json(data);
    });

    // 503 saved and replayed through JSON-only store
    const r1 = await app.request('/v1/orders', {
      method: 'POST',
      headers: { 'Idempotency-Key': 'k-503' },
      body: JSON.stringify({ mode: '503' }),
    });
    expect(r1.status).toBe(503);
    expect(await r1.json()).toEqual({
      error: 'upstream_unavailable',
      message: 'Try later',
    });

    const r2 = await app.request('/v1/orders', {
      method: 'POST',
      headers: { 'Idempotency-Key': 'k-503' },
      body: JSON.stringify({ mode: '503' }),
    });
    expect(r2.status).toBe(503);
    expect(await r2.json()).toEqual({
      error: 'upstream_unavailable',
      message: 'Try later',
    });
    expect(calls).toBe(1);

    // Unexpected crash saved and replayed as 500 internal
    const c1 = await app.request('/v1/orders', {
      method: 'POST',
      headers: { 'Idempotency-Key': 'k-crash' },
      body: JSON.stringify({ mode: 'crash' }),
    });
    expect(c1.status).toBe(500);
    expect(await c1.json()).toEqual({
      error: 'internal',
      message: 'Internal server error',
    });

    const c2 = await app.request('/v1/orders', {
      method: 'POST',
      headers: { 'Idempotency-Key': 'k-crash' },
      body: JSON.stringify({ mode: 'crash' }),
    });
    expect(c2.status).toBe(500);
    expect(await c2.json()).toEqual({
      error: 'internal',
      message: 'Internal server error',
    });
    expect(calls).toBe(2);

    // 400 is not saved and can be retried with corrected body
    const b1 = await app.request('/v1/orders', {
      method: 'POST',
      headers: { 'Idempotency-Key': 'k-400' },
      body: JSON.stringify({ mode: 'bad' }),
    });
    expect(b1.status).toBe(400);
    const b2 = await app.request('/v1/orders', {
      method: 'POST',
      headers: { 'Idempotency-Key': 'k-400' },
      body: JSON.stringify({ mode: 'ok' }),
    });
    expect(b2.status).toBe(200);
    expect(await b2.json()).toEqual({ ok: true, calls: 4 });
  });
});

describe('idempotent v3 & idempotentSync', () => {
  interface FakeSyncStore extends SyncIdempotencyStore {
    readonly entries: Map<string, IdempotencyRecord>;
    readonly txCalls: number;
    readonly inTransaction: boolean;
  }

  function createFakeSyncStore(): FakeSyncStore {
    let map = new Map<string, IdempotencyRecord>();
    let txCalls = 0;
    let inTransaction = false;

    return {
      get entries() {
        return map;
      },
      get txCalls() {
        return txCalls;
      },
      get inTransaction() {
        return inTransaction;
      },
      get(storeKey: string): IdempotencyRecord | undefined {
        return map.get(storeKey);
      },
      set(storeKey: string, record: IdempotencyRecord): void {
        map.set(storeKey, record);
      },
      transaction<R>(fn: () => R): R {
        txCalls += 1;
        const snapshot = new Map(map);
        const prevInTx = inTransaction;
        inTransaction = true;
        try {
          return fn();
        } catch (err) {
          map = snapshot;
          throw err;
        } finally {
          inTransaction = prevInTx;
        }
      },
    };
  }

  it('prevents slow async store.get race by registering in-flight synchronously', async () => {
    const backing = new MemoryIdempotencyStore();
    let resolveSlowGet: ((value: IdempotencyRecord | undefined) => void) | undefined;
    let getCount = 0;
    const slowStore: IdempotencyStore = {
      get(storeKey: string) {
        getCount += 1;
        if (getCount === 1) {
          return new Promise<IdempotencyRecord | undefined>((resolve) => {
            resolveSlowGet = resolve;
          });
        }
        return backing.get(storeKey);
      },
      set(storeKey: string, record: IdempotencyRecord, ttlMs?: number) {
        backing.set(storeKey, record, ttlMs);
      },
      delete(storeKey: string) {
        backing.delete(storeKey);
      },
    };

    let calls = 0;
    const reqA = idempotent(slowStore, 'alice', 'key-slow-get', '{"a":1}', () => {
      calls += 1;
      return { id: `job_${calls}` };
    });

    // While A is blocked in store.get, B with same key+body immediately gets 409 in progress.
    await expect(
      idempotent(slowStore, 'alice', 'key-slow-get', '{"a":1}', () => {
        calls += 1;
        return { id: 'should_not_run' };
      }),
    ).rejects.toMatchObject({
      status: 409,
      code: 'conflict',
      message: expect.stringMatching(/in progress/i),
    });
    expect(calls).toBe(0);

    resolveSlowGet?.(undefined);
    expect(await reqA).toEqual({ id: 'job_1' });
    expect(calls).toBe(1);
  });

  it('keeps pending marker on success receipt write failure until TTL expires', async () => {
    let clock = 1_000_000;
    const backing = new MemoryIdempotencyStore({ now: () => clock });
    let failReceipt = true;
    const store: IdempotencyStore = {
      get(storeKey: string) {
        return backing.get(storeKey);
      },
      set(storeKey: string, record: IdempotencyRecord, ttlMs?: number) {
        if (failReceipt && !record.bodyHash.startsWith('pending:')) {
          throw new Error('receipt write failed');
        }
        backing.set(storeKey, record, ttlMs);
      },
      delete(storeKey: string) {
        backing.delete(storeKey);
      },
    };

    let calls = 0;
    await expect(
      idempotent(store, 'alice', 'key-receipt-fail', '{"amount":10}', () => {
        calls += 1;
        return { id: `order_${calls}` };
      }),
    ).rejects.toThrow('receipt write failed');
    expect(calls).toBe(1);

    // Retry while pending marker is still live -> 409 in progress, fn does not re-run.
    await expect(
      idempotent(store, 'alice', 'key-receipt-fail', '{"amount":10}', () => {
        calls += 1;
        return { id: `order_${calls}` };
      }),
    ).rejects.toMatchObject({
      status: 409,
      code: 'conflict',
      message: expect.stringMatching(/in progress/i),
    });
    expect(calls).toBe(1);

    // After TTL expires, pending marker is gone and fn can run again.
    clock += DEFAULT_IDEMPOTENCY_TTL_MS + 1;
    failReceipt = false;
    const recovered = await idempotent(store, 'alice', 'key-receipt-fail', '{"amount":10}', () => {
      calls += 1;
      return { id: `order_${calls}` };
    });
    expect(recovered).toEqual({ id: 'order_2' });
    expect(calls).toBe(2);
  });

  it('keeps pending marker when writing a 5xx error receipt fails', async () => {
    const backing = new MemoryIdempotencyStore();
    const store: IdempotencyStore = {
      get(storeKey: string) {
        return backing.get(storeKey);
      },
      set(storeKey: string, record: IdempotencyRecord, ttlMs?: number) {
        if (!record.bodyHash.startsWith('pending:')) {
          throw new Error('error receipt write failed');
        }
        backing.set(storeKey, record, ttlMs);
      },
      delete(storeKey: string) {
        backing.delete(storeKey);
      },
    };

    let calls = 0;
    await expect(
      idempotent(store, 'alice', 'key-5xx-receipt-fail', '{"x":1}', () => {
        calls += 1;
        throw apiError(503, 'upstream_unavailable', 'Try later');
      }),
    ).rejects.toThrow('error receipt write failed');
    expect(calls).toBe(1);

    await expect(
      idempotent(store, 'alice', 'key-5xx-receipt-fail', '{"x":1}', () => {
        calls += 1;
        return { ok: true };
      }),
    ).rejects.toMatchObject({
      status: 409,
      code: 'conflict',
      message: expect.stringMatching(/in progress/i),
    });
    expect(calls).toBe(1);
  });

  it('does not execute fn when pending placeholder write fails, and succeeds once store recovers', async () => {
    const backing = new MemoryIdempotencyStore();
    let failPending = true;
    const store: IdempotencyStore = {
      get(storeKey: string) {
        return backing.get(storeKey);
      },
      set(storeKey: string, record: IdempotencyRecord, ttlMs?: number) {
        if (failPending && record.bodyHash.startsWith('pending:')) {
          throw new Error('store temporarily down');
        }
        backing.set(storeKey, record, ttlMs);
      },
      delete(storeKey: string) {
        backing.delete(storeKey);
      },
    };

    let calls = 0;
    await expect(
      idempotent(store, 'alice', 'key-pending-fail', '{"x":1}', () => {
        calls += 1;
        return { ok: true };
      }),
    ).rejects.toThrow('store temporarily down');
    expect(calls).toBe(0);

    failPending = false;
    const result = await idempotent(store, 'alice', 'key-pending-fail', '{"x":1}', () => {
      calls += 1;
      return { ok: true };
    });
    expect(result).toEqual({ ok: true });
    expect(calls).toBe(1);
  });

  it('calls store.delete on 4xx ApiError so the same key can be reused with a corrected body', async () => {
    const backing = new MemoryIdempotencyStore();
    const deleteSpy = vi.fn((storeKey: string) => {
      backing.delete(storeKey);
    });
    const store: IdempotencyStore = {
      get(storeKey: string) {
        return backing.get(storeKey);
      },
      set(storeKey: string, record: IdempotencyRecord, ttlMs?: number) {
        backing.set(storeKey, record, ttlMs);
      },
      delete: deleteSpy,
    };

    let calls = 0;
    await expect(
      idempotent(store, 'alice', 'key-422-release', '{"amount":-5}', () => {
        calls += 1;
        throw apiError(422, 'invalid_request', 'amount must be positive');
      }),
    ).rejects.toMatchObject({
      status: 422,
      code: 'invalid_request',
      message: 'amount must be positive',
    });
    expect(deleteSpy).toHaveBeenCalledTimes(1);
    expect(deleteSpy).toHaveBeenCalledWith('alice\0key-422-release');
    expect(calls).toBe(1);

    const retried = await idempotent(store, 'alice', 'key-422-release', '{"amount":50}', () => {
      calls += 1;
      return { id: 'order_ok' };
    });
    expect(retried).toEqual({ id: 'order_ok' });
    expect(calls).toBe(2);
  });

  it('rejects requests when store already contains a pending record from another execution', async () => {
    const store = new MemoryIdempotencyStore();
    const bodyHash = createHash('sha256').update('{"x":1}', 'utf8').digest('hex');
    store.set('alice\0key-other-pending', {
      bodyHash: `pending:${bodyHash}`,
      result: null,
    });

    let calls = 0;
    await expect(
      idempotent(store, 'alice', 'key-other-pending', '{"x":1}', () => {
        calls += 1;
        return { ok: true };
      }),
    ).rejects.toMatchObject({
      status: 409,
      code: 'conflict',
      message: expect.stringMatching(/in progress/i),
    });

    await expect(
      idempotent(store, 'alice', 'key-other-pending', '{"x":2}', () => {
        calls += 1;
        return { ok: true };
      }),
    ).rejects.toMatchObject({
      status: 409,
      code: 'conflict',
      message: expect.stringMatching(/different request body/i),
    });
    expect(calls).toBe(0);
  });

  it('throws TypeError without running fn when store is missing delete', async () => {
    const storeWithoutDelete = {
      get: () => undefined,
      set: () => {},
    } as unknown as IdempotencyStore;

    let calls = 0;
    await expect(
      idempotent(storeWithoutDelete, 'alice', 'key-no-delete', '{"x":1}', () => {
        calls += 1;
        return { ok: true };
      }),
    ).rejects.toThrow(TypeError);
    expect(calls).toBe(0);
  });

  it('idempotentSync saves and replays on success', () => {
    const store = createFakeSyncStore();
    let calls = 0;

    const first: { id: string } = idempotentSync(store, 'alice', 'sync-ok', '{"a":1}', () => {
      expect(store.inTransaction).toBe(true);
      calls += 1;
      return { id: `item_${calls}` };
    });
    expect(first).toEqual({ id: 'item_1' });
    expect(calls).toBe(1);

    const replay: { id: string } = idempotentSync(store, 'alice', 'sync-ok', '{"a":1}', () => {
      calls += 1;
      return { id: `item_${calls}` };
    });
    expect(replay).toEqual({ id: 'item_1' });
    expect(calls).toBe(1);

    expect(() =>
      idempotentSync(store, 'alice', 'sync-ok', '{"a":2}', () => ({ id: 'other' })),
    ).toThrow(ApiError);
  });

  it('idempotentSync rolls back without saving on 5xx ApiError and ordinary Error so retries execute', () => {
    const store = createFakeSyncStore();
    let calls5xx = 0;

    try {
      idempotentSync(store, 'alice', 'sync-5xx', '{"a":1}', () => {
        calls5xx += 1;
        throw apiError(503, 'upstream_unavailable', 'Try later');
      });
      expect.unreachable();
    } catch (err) {
      expect(err).toBeInstanceOf(ApiError);
      expect(err).toMatchObject({
        status: 503,
        code: 'upstream_unavailable',
        message: 'Try later',
      });
    }
    expect(store.entries.size).toBe(0);

    const retry5xx = idempotentSync(store, 'alice', 'sync-5xx', '{"a":1}', () => {
      calls5xx += 1;
      return { ok: true };
    });
    expect(retry5xx).toEqual({ ok: true });
    expect(calls5xx).toBe(2);

    const store2 = createFakeSyncStore();
    let callsErr = 0;
    const rawBoom = new Error('boom secret');

    try {
      idempotentSync(store2, 'alice', 'sync-err', '{"b":1}', () => {
        callsErr += 1;
        throw rawBoom;
      });
      expect.unreachable();
    } catch (err) {
      expect(err).toBeInstanceOf(ApiError);
      expect(err).toMatchObject({
        status: 500,
        code: 'internal',
        message: 'Internal server error',
        cause: rawBoom,
      });
    }
    expect(store2.entries.size).toBe(0);

    const retryErr = idempotentSync(store2, 'alice', 'sync-err', '{"b":1}', () => {
      callsErr += 1;
      return { recovered: true };
    });
    expect(retryErr).toEqual({ recovered: true });
    expect(callsErr).toBe(2);
  });

  it('idempotentSync rejects Promise return value with TypeError and saves nothing', () => {
    const store = createFakeSyncStore();

    expect(() =>
      idempotentSync(
        store,
        'alice',
        'sync-promise',
        '{"a":1}',
        // @ts-expect-error idempotentSync rejects Promise-returning callbacks
        async () => ({ ok: true }),
      ),
    ).toThrow(TypeError);
    expect(store.entries.size).toBe(0);
  });

  it('idempotentSync returns 409 when store has a pending record', () => {
    const store = createFakeSyncStore();
    const bodyHash = createHash('sha256').update('{"a":1}', 'utf8').digest('hex');
    store.set('alice\0sync-pending', {
      bodyHash: `pending:${bodyHash}`,
      result: null,
    });

    let calls = 0;
    try {
      idempotentSync(store, 'alice', 'sync-pending', '{"a":1}', () => {
        calls += 1;
        return { ok: true };
      });
      expect.unreachable();
    } catch (err) {
      expect(err).toBeInstanceOf(ApiError);
      expect(err).toMatchObject({
        status: 409,
        code: 'conflict',
        message: expect.stringMatching(/in progress/i),
      });
    }

    try {
      idempotentSync(store, 'alice', 'sync-pending', '{"a":2}', () => {
        calls += 1;
        return { ok: true };
      });
      expect.unreachable();
    } catch (err) {
      expect(err).toBeInstanceOf(ApiError);
      expect(err).toMatchObject({
        status: 409,
        code: 'conflict',
        message: expect.stringMatching(/different request body/i),
      });
    }
    expect(calls).toBe(0);
  });

  it('idempotentSync executes fn inside store.transaction when key is empty', () => {
    const store = createFakeSyncStore();
    let seenInTx = false;

    const result = idempotentSync(store, 'alice', undefined, '{"a":1}', () => {
      seenInTx = store.inTransaction;
      return { ok: true };
    });
    expect(result).toEqual({ ok: true });
    expect(seenInTx).toBe(true);
    expect(store.txCalls).toBe(1);
    expect(store.entries.size).toBe(0);
  });
});

describe('documentation (hono-openapi)', () => {
  it('generates OpenAPI 3.1 spec with bearer auth, x-conventions, and custom extensions', async () => {
    const app = new Hono();
    const ItemPage = pageSchema(z.object({ id: z.string() }));

    app.get(
      '/v1/items',
      describeRoute({
        operationId: 'listItems',
        summary: 'List items',
        responses: {
          200: {
            description: 'A page of items.',
            content: { 'application/json': { schema: resolver(ItemPage) } },
          },
          401: {
            description: 'Unauthorized.',
            content: { 'application/json': { schema: resolver(ErrorSchema) } },
          },
        },
      }),
      (c) => c.json({ items: [], next_cursor: null, has_more: false }),
    );

    app.post(
      '/v1/jobs',
      describeRoute({
        operationId: 'createJob',
        summary: 'Create async job',
        responses: {
          202: {
            description: 'Job accepted.',
            content: { 'application/json': { schema: resolver(AcceptedSchema) } },
          },
        },
      }),
      (c) => c.json({ id: 'job_1', status: 'queued', poll_url: '/v1/jobs/job_1' }, 202),
    );

    const docConfig = documentation({
      title: 'Demo API',
      summary: 'Short summary for llms.txt.',
      description: 'Programmatic API for demo tasks.',
      publicUrl: 'https://demo.test4x.com',
      extensions: {
        'x-mcp': {
          url: 'https://demo.test4x.com/mcp',
          transport: 'streamable-http',
          auth: 'bearer',
          tools: [{ name: 'ping', description: 'Check service health' }],
        },
      },
    });

    app.get('/openapi.json', openAPIRouteHandler(app, { documentation: docConfig }));

    const res = await app.request('/openapi.json');
    expect(res.status).toBe(200);
    const spec = (await res.json()) as Record<string, unknown>;

    expect(spec.openapi).toBe('3.1.0');
    expect(spec.info).toEqual({
      title: 'Demo API',
      summary: 'Short summary for llms.txt.',
      description: 'Programmatic API for demo tasks.',
      version: '1',
    });
    expect(spec.servers).toEqual([{ url: 'https://demo.test4x.com' }]);
    expect(spec.security).toEqual([{ BearerAuth: [] }]);
    expect((spec.components as Record<string, unknown>).securitySchemes).toEqual({
      BearerAuth: {
        type: 'http',
        scheme: 'bearer',
        description: 'Client API key sent as a Bearer token.',
      },
    });
    expect(spec['x-conventions']).toBe('joy-v1');
    expect(spec['x-mcp']).toEqual({
      url: 'https://demo.test4x.com/mcp',
      transport: 'streamable-http',
      auth: 'bearer',
      tools: [{ name: 'ping', description: 'Check service health' }],
    });

    // conventions: false omits x-conventions
    const compatSpec = (await generateSpecs(app, {
      documentation: documentation({
        title: 'Compat API',
        summary: 'Protocol-compatible API.',
        description: 'Follows upstream protocol.',
        publicUrl: 'https://compat.test4x.com',
        conventions: false,
      }),
    })) as Record<string, unknown>;
    expect(compatSpec['x-conventions']).toBeUndefined();
  });
});
