import test from 'node:test';
import assert from 'node:assert/strict';
import {
  adoptKBKeyUpdate,
  applyUnfilteredKBLoad,
  buildExpectedSnippets,
  buildMaterializePayload,
  emptyKBScope,
  hasKBSelectionDrifted,
  restoreKBScopeFromWritten,
  summarizeKBSelection,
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

test('applyUnfilteredKBLoad holds long-rule tail-sentence updates in pendingChangedByKey and blocks blind write until adopted', () => {
  const prefix =
    '所有自动化导出任务必须遵守以下团队口径要求：1. 保留原始列名和 UTF-8 BOM；2. 时间戳统一按 Asia/Shanghai 格式化；3. 每次产出需附带行数校验摘要。';
  const longV1 = {
    id: 'long-1',
    source: 'project_kb',
    title: '长规则导出范围',
    content: `${prefix} 仅已核验的记录可以导出。`,
    version: 1,
    contentSha256: 'longsha1',
  };
  const longV2 = {
    ...longV1,
    content: `${prefix} 导出 A、B、C 全部范围。`,
    version: 2,
    contentSha256: 'longsha2',
  };
  const unchanged = { ...s2 };

  const initial = applyUnfilteredKBLoad(emptyKBScope(), [longV1, unchanged], []);
  assert.deepEqual(initial.selectedKeys, ['project_kb:long-1', 'rule:r2']);

  const refreshed = applyUnfilteredKBLoad(initial, [longV2, unchanged], []);
  // Selected baseline stays at v1 (not silently overwritten to v2); unchanged r2 stays checked with no pending diff.
  assert.equal(refreshed.selectedByKey['project_kb:long-1'].version, 1);
  assert.equal(refreshed.pendingChangedByKey['rule:r2'], undefined);

  const pending = refreshed.pendingChangedByKey['project_kb:long-1'];
  assert.ok(pending);
  assert.match(pending.removedExcerpt, /仅已核验的记录可以导出/);
  assert.match(pending.addedExcerpt, /导出 A、B、C 全部范围/);

  const summary = summarizeKBSelection(refreshed, [longV2, unchanged]);
  assert.equal(summary.pendingChanged, 1);

  const blocked = buildMaterializePayload(refreshed, { loading: false, writing: false, worktreeId: 'wt-1' });
  assert.equal(blocked.ok, false);
  if (!blocked.ok) {
    assert.equal(blocked.reason, 'pending_changes');
  }

  const adopted = adoptKBKeyUpdate(refreshed, 'project_kb:long-1');
  assert.equal(adopted.selectedByKey['project_kb:long-1'].version, 2);
  assert.equal(Object.keys(adopted.pendingChangedByKey).length, 0);

  const allowed = buildMaterializePayload(adopted, { loading: false, writing: false, worktreeId: 'wt-1' });
  assert.equal(allowed.ok, true);
  if (allowed.ok) {
    assert.equal(allowed.snippets.find(s => s.id === 'long-1')?.version, 2);
  }
});
