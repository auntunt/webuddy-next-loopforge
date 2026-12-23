import test from 'node:test';
import assert from 'node:assert/strict';
import { companionApi } from './api.ts';

function withMockBrowser(fetchImpl, fn) {
  const origWindow = globalThis.window;
  const origFetch = globalThis.fetch;
  globalThis.window = {
    setTimeout: (...args) => setTimeout(...args),
    clearTimeout: (id) => clearTimeout(id),
  };
  globalThis.fetch = fetchImpl;
  return Promise.resolve()
    .then(fn)
    .finally(() => {
      globalThis.window = origWindow;
      globalThis.fetch = origFetch;
    });
}

test('P1-2 (31e2a709 statelag): fetchState MUST reject when HTTP 200 body aborts or truncates, reject missing worktrees, accept empty worktrees[], and recover on next 200', async () => {
  // 1. Exact statelag reproduction: HTTP 200 headers arrive immediately, then res.json() rejects with AbortError mid-body!
  await withMockBrowser(
    async () => ({
      ok: true,
      status: 200,
      json: async () => {
        const err = new Error('The operation was aborted.');
        err.name = 'AbortError';
        throw err;
      },
    }),
    async () => {
      await assert.rejects(
        () => companionApi.fetchState(),
        /超时|失败|abort|incomplete|invalid/i,
        'P1-2 REPRODUCED [statelag body]: HTTP 200 body abort returned {} instead of rejecting, causing s.worktrees.some crash!',
      );
    },
  );

  // 2. HTTP 200 with missing worktrees field -> MUST reject so prior UI state is preserved!
  await withMockBrowser(
    async () => ({
      ok: true,
      status: 200,
      json: async () => ({ config: { serverUrl: 'http://127.0.0.1:8080' } }),
    }),
    async () => {
      await assert.rejects(
        () => companionApi.fetchState(),
        /不完整|worktrees|invalid|incomplete/i,
        'P1-2 REPRODUCED [statelag missing worktrees]: missing worktrees must reject instead of overwriting UI state!',
      );
    },
  );

  // 3. Positive control + recovery: HTTP 200 with empty worktrees: [] MUST succeed!
  await withMockBrowser(
    async () => ({
      ok: true,
      status: 200,
      json: async () => ({
        config: { serverUrl: 'http://127.0.0.1:8080', worktreeRoot: '/tmp', listenAddr: '127.0.0.1:17390' },
        tokenConfigured: true,
        tools: [],
        worktrees: [],
        sessions: [],
        runner: { running: false },
        protocolInstalled: true,
        tmhAvailable: false,
      }),
    }),
    async () => {
      const state = await companionApi.fetchState();
      assert.ok(Array.isArray(state.worktrees) && state.worktrees.length === 0, 'empty worktrees[] must remain valid');
    },
  );
});
