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
  JobStatus,
  type JoyApiEnv,
  MemoryIdempotencyStore,
  PageQuery,
  apiError,
  clientAuth,
  decodeCursor,
  defaultErrorCode,
  documentation,
  encodeCursor,
  idempotent,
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

    for (const bad of ['', 'not valid!', '!!!', Buffer.from('{bad').toString('base64url')]) {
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
