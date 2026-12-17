import test from 'node:test';
import assert from 'node:assert/strict';
import {
  applyFilteredKBLoad,
  applyMaterializeMissingError,
  applyUnfilteredKBLoad,
  buildMaterializePayload,
  emptyKBScope,
  kbScopeKey,
  kbSnippetKey,
  markKBMissingKeys,
  recordKBWritten,
  removeKBKeys,
  summarizeKBSelection,
  toggleKBKey,
} from './src/lib/kbSelection.ts';

const ruleBoundary = {
  id: 'a1',
  source: 'taste',
  title: '验收空表约定',
  content: '交付前必须验证空表不会触发异常（KB-BOUNDARY-09）。',
};

const ruleTimezone = {
  id: 'a2',
  source: 'taste',
  title: '验收时区约定',
  content: '所有交付日期必须标注 Asia/Shanghai（KB-LOCAL-04）。',
};

const remoteRule = {
  id: 'r1',
  source: 'rule',
  title: '远端权限规则',
  content: '禁止跳过鉴权检查。',
};

test('auto-selects on first unfiltered load and stays empty after user unchecks all', () => {
  let sc = emptyKBScope();
  sc = applyUnfilteredKBLoad(sc, [ruleBoundary, ruleTimezone]);
  assert.equal(sc.initialized, true);
  assert.deepEqual(sc.selectedKeys, ['taste:a1', 'taste:a2']);

  sc = toggleKBKey(sc, ruleBoundary);
  sc = toggleKBKey(sc, ruleTimezone);
  assert.deepEqual(sc.selectedKeys, []);

  // Reloading catalog must NOT silently re-select default items once initialized.
  sc = applyUnfilteredKBLoad(sc, [ruleBoundary, ruleTimezone]);
  assert.deepEqual(sc.selectedKeys, []);
});

test('initial empty load with warnings does not lock initialized=true', () => {
  let sc = emptyKBScope();
  sc = applyUnfilteredKBLoad(sc, [], ['shared_kb: connection refused']);
  assert.equal(sc.initialized, false);

  sc = applyUnfilteredKBLoad(sc, [ruleBoundary, ruleTimezone], []);
  assert.equal(sc.initialized, true);
  assert.deepEqual(sc.selectedKeys, ['taste:a1', 'taste:a2']);
});

test('search filtering preserves hidden selected items and counts both total and visible', () => {
  let sc = emptyKBScope();
  sc = applyUnfilteredKBLoad(sc, [ruleBoundary, ruleTimezone]);

  // Filtered to Shanghai -> only ruleTimezone visible, ruleBoundary remains selected (hidden).
  sc = applyFilteredKBLoad(sc, [ruleTimezone]);
  const summaryFiltered = summarizeKBSelection(sc, [ruleTimezone]);
  assert.equal(summaryFiltered.total, 2);
  assert.equal(summaryFiltered.visible, 1);
  assert.equal(summaryFiltered.hidden, 1);

  const payload = buildMaterializePayload(sc, { loading: false, writing: false, worktreeId: 'wt-1' });
  assert.equal(payload.ok, true);
  assert.deepEqual(payload.selectedKeys, ['taste:a1', 'taste:a2']);
  assert.deepEqual(payload.snippets.map(s => s.id), ['a1', 'a2']);

  // Zero-match search still preserves both hidden selections.
  sc = applyFilteredKBLoad(sc, []);
  const summaryZero = summarizeKBSelection(sc, []);
  assert.equal(summaryZero.total, 2);
  assert.equal(summaryZero.visible, 0);
  assert.equal(summaryZero.hidden, 2);
});

test('toggling during search only mutates toggled item without dropping hidden selections', () => {
  let sc = emptyKBScope();
  sc = applyUnfilteredKBLoad(sc, [ruleBoundary, ruleTimezone]);
  sc = applyFilteredKBLoad(sc, [ruleTimezone]);

  sc = toggleKBKey(sc, ruleTimezone);
  assert.deepEqual(sc.selectedKeys, ['taste:a1']);
  sc = toggleKBKey(sc, ruleTimezone);
  assert.deepEqual(sc.selectedKeys, ['taste:a1', 'taste:a2']);
});

test('detects missing/revoked items cleanly while ignoring failed sources in warnings', () => {
  let sc = emptyKBScope();
  sc = applyUnfilteredKBLoad(sc, [ruleBoundary, remoteRule]);
  assert.deepEqual(sc.selectedKeys, ['taste:a1', 'rule:r1']);

  // If rules endpoint warned (offline), remoteRule is NOT flagged permanently missing.
  sc = applyUnfilteredKBLoad(sc, [ruleBoundary], ['rules: timeout']);
  assert.deepEqual(sc.missingKeys, []);

  // Without a warning on rules, remoteRule disappearing marks it missing and blocks writing.
  sc = applyUnfilteredKBLoad(sc, [ruleBoundary], []);
  assert.deepEqual(sc.missingKeys, ['rule:r1']);
  const blocked = buildMaterializePayload(sc, { loading: false, writing: false, worktreeId: 'wt-1' });
  assert.equal(blocked.ok, false);
  assert.equal(blocked.reason, 'missing');

  // Removing missing key unblocks writing for remaining taste:a1.
  sc = removeKBKeys(sc, sc.missingKeys);
  const okPayload = buildMaterializePayload(sc, { loading: false, writing: false, worktreeId: 'wt-1' });
  assert.equal(okPayload.ok, true);
  assert.deepEqual(okPayload.selectedKeys, ['taste:a1']);
});

test('blocks write when loading, empty, or marked missing by backend 409', () => {
  let sc = emptyKBScope();
  sc = applyUnfilteredKBLoad(sc, [ruleBoundary]);

  assert.equal(buildMaterializePayload(sc, { loading: true, writing: false, worktreeId: 'wt-1' }).reason, 'loading');
  assert.equal(buildMaterializePayload(sc, { loading: false, writing: true, worktreeId: 'wt-1' }).reason, 'writing');

  sc = markKBMissingKeys(sc, ['taste:a1']);
  assert.equal(buildMaterializePayload(sc, { loading: false, writing: false, worktreeId: 'wt-1' }).reason, 'missing');

  sc = removeKBKeys(sc, ['taste:a1']);
  assert.equal(buildMaterializePayload(sc, { loading: false, writing: false, worktreeId: 'wt-1' }).reason, 'empty');
});

test('scopes isolate projects/worktrees and track lastWritten vs current selection', () => {
  const kA = kbScopeKey('proj-a', 'wt-a');
  const kB = kbScopeKey('proj-b', 'wt-b');
  assert.notEqual(kA, kB);
  assert.equal(kbSnippetKey({ id: '1', source: 'taste' }), 'taste:1');
  assert.notEqual(kbSnippetKey({ id: '1', source: 'taste' }), kbSnippetKey({ id: '1', source: 'rule' }));

  let sc = emptyKBScope();
  sc = applyUnfilteredKBLoad(sc, [ruleBoundary, ruleTimezone]);
  sc = recordKBWritten(sc, {
    snippetCount: 2,
    requestedCount: 2,
    omittedCount: 0,
    writtenKeys: ['taste:a1', 'taste:a2'],
    at: '2026-12-17T08:00:00Z',
  });
  assert.equal(summarizeKBSelection(sc, [ruleBoundary]).dirtySinceWrite, false);

  sc = toggleKBKey(sc, ruleBoundary);
  assert.equal(summarizeKBSelection(sc, [ruleBoundary]).dirtySinceWrite, true);
});

test('strips revoked remote content/title and separates transient unavailability', () => {
  const secretRemote = {
    id: 'secret-1',
    source: 'shared_kb',
    title: 'SECRET-TITLE-888',
    content: 'SECRET-BODY-999',
  };
  let sc = emptyKBScope();
  sc = applyUnfilteredKBLoad(sc, [ruleBoundary, secretRemote], []);

  // Transient outage keeps selection out of missingKeys and marks unavailableKeys.
  sc = applyUnfilteredKBLoad(sc, [ruleBoundary], ['shared_kb: 503 service unavailable']);
  assert.deepEqual(sc.missingKeys, []);
  assert.deepEqual(sc.unavailableKeys, ['shared_kb:secret-1']);
  const transientBlocked = buildMaterializePayload(sc, { loading: false, writing: false, worktreeId: 'wt-1' });
  assert.equal(transientBlocked.ok, false);
  assert.equal(transientBlocked.reason, 'unavailable');

  // Once shared_kb recovers without secretRemote, it becomes confirmed missing and its sensitive text is purged.
  sc = applyUnfilteredKBLoad(sc, [ruleBoundary], []);
  assert.deepEqual(sc.unavailableKeys, []);
  assert.deepEqual(sc.missingKeys, ['shared_kb:secret-1']);
  assert.equal(sc.selectedByKey['shared_kb:secret-1'], undefined);
  const summary = summarizeKBSelection(sc, [ruleBoundary]);
  assert.equal(summary.valid, 1);
  assert.equal(summary.missing, 1);
  assert.equal(summary.missingItems[0].title, 'shared_kb:secret-1');
  assert.equal(JSON.stringify(sc).includes('SECRET-BODY-999'), false);
  assert.equal(JSON.stringify(sc).includes('SECRET-TITLE-888'), false);

  // Materialize 409 confirmedMissingKeys also scrubs cached remote snippets immediately.
  let sc2 = emptyKBScope();
  sc2 = applyUnfilteredKBLoad(sc2, [ruleBoundary, secretRemote], []);
  sc2 = applyMaterializeMissingError(sc2, {
    confirmedMissingKeys: ['shared_kb:secret-1'],
    transientUnavailableKeys: [],
    warnings: [],
  });
  assert.deepEqual(sc2.missingKeys, ['shared_kb:secret-1']);
  assert.equal(sc2.selectedByKey['shared_kb:secret-1'], undefined);
  assert.equal(sc2.catalogByKey['shared_kb:secret-1'], undefined);
  assert.equal(JSON.stringify(sc2).includes('SECRET-BODY-999'), false);
  assert.equal(JSON.stringify(sc2).includes('SECRET-TITLE-888'), false);
});
