import test from 'node:test';
import assert from 'node:assert/strict';
import {
  adoptKBKeyUpdate,
  applyUnfilteredKBLoad,
  buildExpectedSnippets,
  buildMaterializePayload,
  emptyKBScope,
  hasKBSelectionDrifted,
  inferUniqueAuthorizedProject,
  isKBSnippetExecutable,
  recordKBWritten,
  restoreKBScopeFromWritten,
  summarizeKBSelection,
  toggleKBKey,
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

test('P1-B reopen: reopening desktop hydrates pendingChangedByKey from contextStale.revisedItems, blocks blind write, allows adopt, and catches v3 rollover', () => {
  const prefix =
    '针对所有计划任务，请检查日期是否按上海时区处理，导出文件第一列必须保留唯一标识，所有记录先按工单编号去重。缺少必填值时写入缺陷清单，保持界面展示的记录顺序。保存成功后需在交接文档中附测试结果、文件路径、生成时间、执行环境和验收责任人信息。有效记录范围如下。';
  const v1Text = `${prefix}只导出 A、C 两条已核验记录。`;
  const v2Text = `${prefix}改为导出 A、B、C 全部记录。`;
  const v3Text = `${prefix}仅导出 B、C 且附带复核签名。`;

  const v2CatalogItem = {
    id: 'skb-long',
    source: 'project_kb',
    title: '导出范围',
    content: v2Text,
    version: 2,
    contentSha256: 'sha-v2',
    executable: true,
  };
  const staleFromServer = {
    hasStale: true,
    staleCount: 1,
    staleKeys: ['project_kb:skb-long'],
    status: 'stale',
    hasManagedFile: true,
    hasWrittenHistory: true,
    writtenKeys: ['project_kb:skb-long'],
    revisedKeys: ['project_kb:skb-long'],
    revisedCount: 1,
    revisedItems: [
      {
        key: 'project_kb:skb-long',
        source: 'project_kb',
        id: 'skb-long',
        title: '导出范围',
        previousTitle: '导出范围',
        previousContent: v1Text,
        previousVersion: 1,
        previousSha256: 'sha-v1',
        currentVersion: 2,
        currentSha256: 'sha-v2',
      },
    ],
  };

  // Fresh window after close & reopen starts from emptyKBScope().
  const reopened = applyUnfilteredKBLoad(emptyKBScope(), [v2CatalogItem], [], staleFromServer);
  assert.deepEqual(reopened.selectedKeys, ['project_kb:skb-long']);
  assert.equal(reopened.selectedByKey['project_kb:skb-long'].version, 1, 'must NOT silently advance baseline to v2 on reopen');
  const pc = reopened.pendingChangedByKey['project_kb:skb-long'];
  assert.ok(pc, 'pendingChangedByKey must be hydrated from revisedItems on reopen');
  assert.match(pc.removedExcerpt, /只导出 A、C 两条已核验记录/);
  assert.match(pc.addedExcerpt, /改为导出 A、B、C 全部记录/);

  // Blind write is blocked both right after reopen AND after clicking "核对并更新" (guard).
  const blocked1 = buildMaterializePayload(reopened, { loading: false, writing: false, worktreeId: 'wt-1' });
  assert.equal(blocked1.ok, false);
  const afterSync = restoreKBScopeFromWritten(reopened, [v2CatalogItem], [], staleFromServer);
  const blocked2 = buildMaterializePayload(afterSync, { loading: false, writing: false, worktreeId: 'wt-1' });
  assert.equal(blocked2.ok, false, '核对并更新 must NOT bypass pending adoption');

  // Explicit adopt clears pending for v2 digest and allows writing v2.
  const adopted = adoptKBKeyUpdate(afterSync, 'project_kb:skb-long');
  const allowedV2 = buildMaterializePayload(adopted, { loading: false, writing: false, worktreeId: 'wt-1' });
  assert.equal(allowedV2.ok, true);
  if (allowedV2.ok) assert.equal(allowedV2.snippets[0].version, 2);

  // Rollover: v3 arrives before writing v2 -> adoption of v2 digest MUST NOT carry over to v3!
  const v3CatalogItem = { ...v2CatalogItem, content: v3Text, version: 3, contentSha256: 'sha-v3' };
  const rollover = applyUnfilteredKBLoad(adopted, [v3CatalogItem], [], {
    ...staleFromServer,
    revisedItems: [{ ...staleFromServer.revisedItems[0], currentVersion: 3, currentSha256: 'sha-v3' }],
  });
  const pc3 = rollover.pendingChangedByKey['project_kb:skb-long'];
  assert.ok(pc3, 'v3 arrival after adopting v2 must re-trigger pending confirmation');
  assert.match(pc3.addedExcerpt, /仅导出 B、C 且附带复核签名/);
  assert.equal(buildMaterializePayload(rollover, { loading: false, writing: false, worktreeId: 'wt-1' }).ok, false);

  // After successful write, adopted/pending caches clear cleanly.
  const adoptedV3 = adoptKBKeyUpdate(rollover, 'project_kb:skb-long');
  const afterWrite = recordKBWritten(adoptedV3, {
    snippetCount: 1,
    requestedCount: 1,
    omittedCount: 0,
    writtenKeys: ['project_kb:skb-long'],
    at: '2026-12-18T14:00:00Z',
  });
  assert.equal(Object.keys(afterWrite.pendingChangedByKey).length, 0);
});

test('P0-C desktop: non-executable draft snippets are excluded from default top-6 and toggle selection', () => {
  const approved = { id: 'p-1', source: 'project_kb', title: '已批准', content: 'P-ONLY', version: 1, approvalStatus: 'approved', executable: true };
  const draft = { id: 'p-draft', source: 'project_kb', title: '待审批', content: 'P-PENDING', version: 1, approvalStatus: 'draft', executable: false };
  assert.equal(isKBSnippetExecutable(approved), true);
  assert.equal(isKBSnippetExecutable(draft), false);

  const initial = applyUnfilteredKBLoad(emptyKBScope(), [approved, draft], []);
  assert.deepEqual(initial.selectedKeys, ['project_kb:p-1']);
  const afterToggle = toggleKBKey(initial, draft);
  assert.deepEqual(afterToggle.selectedKeys, ['project_kb:p-1'], 'draft snippet must not be selectable');
});

test('P1-D desktop: inferUniqueAuthorizedProject only binds unique exact authorized mapping, never basename or ambiguous', () => {
  const remote = {
    reachable: true,
    authOk: true,
    user: { isGuest: false },
    projects: [
      { id: 'proj-p', key: 'P', name: 'P' },
      { id: 'proj-q', key: 'Q', name: 'Q' },
    ],
  };
  const repoPaths = {
    'proj-p': '/tmp/P/orders',
    'proj-q': '/tmp/Q/orders',
    'proj-secret': '/tmp/R/orders',
  };

  // Unique exact match for Q binds proj-q (not proj-p).
  const qRes = inferUniqueAuthorizedProject('/tmp/Q/orders/', repoPaths, remote);
  assert.equal(qRes.projectId, 'proj-q');
  assert.equal(qRes.ambiguous, false);

  // Unmapped or unauthorized repo with same basename "orders" never guesses by short name.
  const rRes = inferUniqueAuthorizedProject('/tmp/R/orders', repoPaths, remote);
  assert.equal(rRes.projectId, '');

  // Ambiguous mapping (two authorized projects pointing to same dir) stays empty.
  const ambig = inferUniqueAuthorizedProject(
    '/tmp/shared',
    { 'proj-p': '/tmp/shared', 'proj-q': '/tmp/shared' },
    remote,
  );
  assert.equal(ambig.projectId, '');
  assert.equal(ambig.ambiguous, true);

  // Offline / unauthenticated never guesses.
  const offline = inferUniqueAuthorizedProject('/tmp/Q/orders', repoPaths, { ...remote, authOk: false });
  assert.equal(offline.projectId, '');
});

test('UI rollover: disk v1 with adopted unwritten v2 followed by remote v3 records diskVersion=1 alongside previous v2', () => {
  const v1 = {
    id: 'r-roll',
    source: 'shared_kb',
    title: '导出约定',
    content: '版本一口径 V1-OLD',
    version: 1,
    contentSha256: 'sha-v1',
  };
  const v2 = {
    id: 'r-roll',
    source: 'shared_kb',
    title: '导出约定',
    content: '版本二口径 V2-ADOPTED',
    version: 2,
    contentSha256: 'sha-v2',
  };
  const v3 = {
    id: 'r-roll',
    source: 'shared_kb',
    title: '导出约定',
    content: '版本三口径 V3-LATEST',
    version: 3,
    contentSha256: 'sha-v3',
  };
  const staleV1vsV2 = {
    hasManagedFile: true,
    hasWrittenHistory: true,
    writtenKeys: ['shared_kb:r-roll'],
    revisedKeys: ['shared_kb:r-roll'],
    revisedItems: [
      {
        key: 'shared_kb:r-roll',
        id: 'r-roll',
        source: 'shared_kb',
        title: '导出约定',
        previousVersion: 1,
        previousSha256: 'sha-v1',
        previousContent: v1.content,
        currentVersion: 2,
      },
    ],
  };
  let scope = restoreKBScopeFromWritten(emptyKBScope(), [v2], [], staleV1vsV2);
  assert.equal(scope.pendingChangedByKey['shared_kb:r-roll']?.diskVersion, undefined);
  // Adopt v2 in UI without writing to disk yet.
  scope = adoptKBKeyUpdate(scope, 'shared_kb:r-roll');
  assert.equal(scope.pendingChangedByKey['shared_kb:r-roll'], undefined);
  assert.equal(scope.selectedByKey['shared_kb:r-roll']?.version, 2);

  // Remote advances to v3 while disk still holds v1!
  const staleV1vsV3 = {
    ...staleV1vsV2,
    revisedItems: [{ ...staleV1vsV2.revisedItems[0], currentVersion: 3 }],
  };
  scope = applyUnfilteredKBLoad(scope, [v3], [], staleV1vsV3);
  const change = scope.pendingChangedByKey['shared_kb:r-roll'];
  assert.ok(change, 'expected pending change when remote advances to v3');
  assert.equal(change.previous.version, 2);
  assert.equal(change.latest.version, 3);
  assert.equal(change.diskVersion, 1);
  assert.ok(change.removedExcerpt.includes('V2-ADOPTED'));
  assert.ok(change.addedExcerpt.includes('V3-LATEST'));
});

test('R23 crossbindrepo: inferUniqueAuthorizedProject resolves repoId-keyed repoPaths via remote.repositories before submit', () => {
  const remote = {
    reachable: true,
    authOk: true,
    user: { id: 1, loginName: 'alice' },
    projects: [
      { id: 'proj-p', key: 'P', name: 'P' },
      { id: 'proj-q', key: 'Q', name: 'Q' },
    ],
    repositories: [
      { id: 'repo-p', projectId: 'proj-p', name: 'orders' },
      { id: 'repo-q', projectId: 'proj-q', name: 'orders' },
    ],
  };
  const repoPaths = { 'repo-p': '/tmp/P/orders' };
  const inferred = inferUniqueAuthorizedProject('/tmp/P/orders', repoPaths, remote);
  assert.equal(inferred.projectId, 'proj-p', 'repoId-only mapping must resolve to proj-p before submit');
  assert.equal(inferred.ambiguous, false);
  assert.match(inferred.reason, /P/);
});
