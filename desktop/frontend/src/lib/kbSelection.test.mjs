import test from 'node:test';
import assert from 'node:assert/strict';
import {
  applyUnfilteredKBLoad,
  buildExpectedSnippets,
  emptyKBScope,
  hasKBSelectionDrifted,
  restoreKBScopeFromWritten,
} from './kbSelection.ts';

const s1 = { id: 'r1', source: 'rule', title: 'R1', content: 'old content', version: 1, contentSha256: 'sha1' };
const s2 = { id: 'r2', source: 'rule', title: 'R2', content: 'other 2', version: 1, contentSha256: 'sha2' };
const s3 = { id: 'r3', source: 'rule', title: 'R3', content: 'other 3', version: 1, contentSha256: 'sha3' };

test('applyUnfilteredKBLoad restores writtenKeys on worktree reopen instead of top-6', () => {
  const next = applyUnfilteredKBLoad(
    emptyKBScope(),
    [s2, s3, { ...s1, version: 2, content: 'new content', contentSha256: 'sha1b' }],
    [],
    { hasStale: true, staleCount: 1, staleKeys: ['rule:r1'], hasManagedFile: true, hasWrittenHistory: true, writtenKeys: ['rule:r1'] },
  );
  assert.deepEqual(next.selectedKeys, ['rule:r1']);
  assert.equal(next.selectedByKey['rule:r1'].version, 2);
});

test('applyUnfilteredKBLoad starts empty when managed file lacks written history', () => {
  const next = applyUnfilteredKBLoad(
    emptyKBScope(),
    [s1, s2, s3],
    [],
    { hasStale: false, staleCount: 0, staleKeys: [], hasManagedFile: true, hasWrittenHistory: false },
  );
  assert.deepEqual(next.selectedKeys, []);
});

test('applyUnfilteredKBLoad defaults to top-6 only on brand-new worktree without context file', () => {
  const next = applyUnfilteredKBLoad(emptyKBScope(), [s1, s2], [], { hasStale: false, staleCount: 0, staleKeys: [], hasManagedFile: false });
  assert.deepEqual(next.selectedKeys, ['rule:r1', 'rule:r2']);
});

test('restoreKBScopeFromWritten restores exact written scope on sync stale review', () => {
  const dirty = applyUnfilteredKBLoad(emptyKBScope(), [s1, s2, s3], []);
  const restored = restoreKBScopeFromWritten(
    dirty,
    [s2, s3, { ...s1, version: 2, contentSha256: 'sha1b' }],
    [],
    { hasStale: true, staleCount: 1, staleKeys: ['rule:r1'], hasManagedFile: true, hasWrittenHistory: true, writtenKeys: ['rule:r1'] },
  );
  assert.deepEqual(restored.selectedKeys, ['rule:r1']);
});

test('hasKBSelectionDrifted detects version or digest change cleanly', () => {
  const exp = buildExpectedSnippets([s1]);
  const res = hasKBSelectionDrifted(exp, { 'rule:r1': s1 }, [{ ...s1, version: 2, contentSha256: 'sha1b' }]);
  assert.equal(res.drifted, true);
  assert.deepEqual(res.changedKeys, ['rule:r1']);
});
