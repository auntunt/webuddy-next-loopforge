import test from 'node:test';
import assert from 'node:assert/strict';
import { loadApp, settle } from '../lib/load-app.mjs';

function makeCollabSummary(overrides = {}) {
  return {
    issueId: 'issue-collab-1',
    issueKey: 'EXP-1',
    topicId: 'ct_collab_1',
    groupSessionId: 'as_grp_1',
    projectId: 'project-1',
    projectName: '零售运营',
    title: '导出对账结果表',
    round: 2,
    candidateId: 'dc_v2',
    versionLabel: 'V2',
    topicUpdatedAt: '2026-12-20T12:00:00Z',
    state: 'completed',
    stateLabel: '已完成',
    headline: '周悦已签收 V2 · 5 笔',
    primaryAction: '下载结果',
    nextActor: '',
    assigneeName: '林溪',
    reviewerName: '苏宁',
    signerName: '周悦',
    forMe: false,
    progressPct: 100,
    executionTarget: { deviceName: '林溪的电脑', repoName: 'export-sample', branch: 'main' },
    artifact: {
      path: 'result.csv',
      fileName: 'result.csv',
      sha256: 'abc123def4567890',
      downloadUrl: '/api/collab/topics/ct_collab_1/sources/src_v2/raw',
      isTable: true,
      table: { headers: ['id'], rows: [['DD2019'], ['DD2008'], ['DD2042'], ['DD2026'], ['DD2067']], totalRows: 5 },
      diff: { prevVersionLabel: 'V1', curVersionLabel: 'V2', prevRowCount: 6, curRowCount: 5, summary: '6 笔变 5 笔，已移除 DD2031' },
    },
    versions: [
      {
        candidateId: 'dc_v1',
        versionLabel: 'V1',
        returned: true,
        isCurrent: false,
        artifacts: [{ path: 'result.csv', fileName: 'result.csv', sha256: 'v1sha11111111', downloadUrl: '/api/collab/topics/ct_collab_1/sources/src_v1/raw' }],
      },
      {
        candidateId: 'dc_v2',
        versionLabel: 'V2',
        accepted: true,
        isCurrent: true,
        artifacts: [{ path: 'result.csv', fileName: 'result.csv', sha256: 'abc123def4567890', downloadUrl: '/api/collab/topics/ct_collab_1/sources/src_v2/raw' }],
      },
    ],
    review: {
      id: 'crev_1',
      candidateId: 'dc_v2',
      versionLabel: 'V2',
      status: 'approved',
      valid: true,
      reviewerName: '苏宁',
      note: '5 笔核对无误',
      reviewedAt: '2026-12-20T11:58:00Z',
    },
    receipt: {
      candidateId: 'dc_v2',
      versionLabel: 'V2',
      stage: 'business_accepted',
      acceptedBy: '周悦',
      env: 'local_sample',
      acceptedAt: '2026-12-20T11:59:30Z',
    },
    ...overrides,
  };
}

test('issues list and drawer render unified collabSummary without 未开始/0% distortion', async (t) => {
  const app = await loadApp();
  t.after(app.close);

  const runningIssue = {
    id: 'issue-collab-run',
    projectId: 'project-1',
    number: 81,
    title: '渠道导出进行中',
    description: '请导出已核验结果',
    status: 'in_progress',
    priority: 'medium',
    source: 'local',
    updatedAt: '2026-12-20T11:40:00Z',
    deletionAllowed: true,
    closureAllowed: true,
    collabSummary: makeCollabSummary({
      issueId: 'issue-collab-run',
      topicId: 'ct_collab_run',
      state: 'waiting_review',
      stateLabel: '待苏宁复核',
      headline: 'V1 待你复核 · 6 笔',
      primaryAction: '复核通过',
      nextActor: '苏宁',
      forMe: true,
      progressPct: 70,
      versionLabel: 'V1',
      review: { status: 'pending', valid: false, reviewerName: '苏宁' },
      receipt: null,
    }),
  };

  const doneIssue = {
    id: 'issue-collab-1',
    projectId: 'project-1',
    number: 82,
    title: '导出对账结果表',
    description: '只要已核验订单，剔除 DD2031',
    status: 'done',
    priority: 'high',
    source: 'local',
    updatedAt: '2026-12-20T12:00:00Z',
    deletionAllowed: true,
    closureAllowed: true,
    collabSummary: makeCollabSummary(),
  };

  const sopIssue = {
    ...app.evaluate('structuredClone(state.data.issues[0])'),
    id: 'issue-sop-plain',
    number: 83,
    title: '普通 SOP 需求',
    status: 'backlog',
    collabSummary: undefined,
  };

  app.evaluate(`
    state.data.issues = ${JSON.stringify([runningIssue, doneIssue, sopIssue])};
    state.data.tasks = [];
    state.data.runs = [];
    renderIssues();
  `);
  await settle(2);

  // 1. Running/review collab issue row must NOT show 尚未执行 or SOP 触发 button.
  const runRow = app.document.querySelector('.issue-table-row[data-id="issue-collab-run"]');
  assert.ok(runRow, 'running collab issue row should render');
  assert.match(runRow.textContent, /待苏宁复核/);
  assert.match(runRow.textContent, /70%/);
  assert.doesNotMatch(runRow.textContent, /等待执行|尚未执行/);
  assert.doesNotMatch(runRow.querySelector('.issue-actions-cell').textContent, /触发/);

  // 2. Completed collab issue row shows 已完成 & 100% (never 0%).
  const doneRow = app.document.querySelector('.issue-table-row[data-id="issue-collab-1"]');
  assert.ok(doneRow, 'completed collab issue row should render');
  assert.match(doneRow.textContent, /已完成/);
  assert.match(doneRow.textContent, /100%/);
  assert.doesNotMatch(doneRow.textContent, /\b0%/);

  // 3. Non-collab SOP issue keeps standard 等待执行 / 触发 behavior untouched.
  const sopRow = app.document.querySelector('.issue-table-row[data-id="issue-sop-plain"]');
  assert.ok(sopRow, 'non-collab SOP issue row should render');
  assert.match(sopRow.textContent, /等待执行/);
  assert.match(sopRow.querySelector('.issue-actions-cell').textContent, /触发/);

  // 4. Open issue drawer for completed collab issue -> defaults to overview, renders artifacts & acceptance!
  app.router.get('/api/issues/issue-collab-1', { issue: doneIssue, comments: [] });
  app.router.get('/api/issues/issue-collab-1/requirement', {});
  await app.evaluate(`openIssueDetail('issue-collab-1')`);
  await settle(4);

  assert.equal(app.evaluate('state.issueDetailTab'), 'overview', 'collab issue drawer must default to overview tab');
  const subtitleText = app.document.querySelector('#issueDetailSubtitle').textContent;
  assert.match(subtitleText, /进入讨论/);
  assert.match(subtitleText, /协作议题/);

  const overviewHTML = app.document.querySelector('#issueDetailBody').innerHTML;
  assert.match(overviewHTML, /周悦已签收 V2/);
  assert.match(overviewHTML, /6 笔变 5 笔，已移除 DD2031/);
  assert.match(overviewHTML, /DD2019/);
  assert.doesNotMatch(overviewHTML, /尚未执行/);

  // Artifacts tab shows V1/V2 downloads without target="_blank" and never "尚未产生交付物".
  app.evaluate(`state.issueDetailTab='artifacts';renderIssueDetailTab()`);
  await settle(2);
  const artBody = app.document.querySelector('#issueDetailBody');
  assert.doesNotMatch(artBody.textContent, /尚未产生交付物/);
  const dlLinks = [...artBody.querySelectorAll('a[download]')];
  assert.equal(dlLinks.length, 2, 'should render direct download links for V1 and V2');
  for (const a of dlLinks) {
    assert.notEqual(a.getAttribute('target'), '_blank', 'download link must not open blank tab');
  }
  assert.match(artBody.textContent, /已退回/);
  assert.match(artBody.textContent, /已签收/);

  // Acceptance tab shows formal review + business signoff receipt (never "尚未执行，暂无验收信息").
  app.evaluate(`state.issueDetailTab='acceptance';renderIssueDetailTab()`);
  await settle(2);
  const accBody = app.document.querySelector('#issueDetailBody');
  assert.doesNotMatch(accBody.textContent, /尚未执行，暂无验收信息/);
  assert.match(accBody.textContent, /正式复核/);
  assert.match(accBody.textContent, /苏宁/);
  assert.match(accBody.textContent, /复核通过/);
  assert.match(accBody.textContent, /业务签收/);
  assert.match(accBody.textContent, /周悦/);

  app.evaluate('closeIssueDrawer()');
});

test('refreshIssues preserves completed collabSummary under stale reads and transient 503', async (t) => {
  const app = await loadApp();
  t.after(app.close);

  const completedIssue = {
    id: 'issue-collab-1',
    projectId: 'project-1',
    number: 82,
    title: '导出对账结果表',
    status: 'done',
    priority: 'high',
    source: 'local',
    updatedAt: '2026-12-20T12:00:00Z',
    deletionAllowed: true,
    closureAllowed: true,
    collabSummary: makeCollabSummary({ state: 'completed', progressPct: 100, topicUpdatedAt: '2026-12-20T12:00:00Z' }),
  };

  app.evaluate(`state.data.issues = ${JSON.stringify([completedIssue])}; renderIssues();`);

  // Stale response with older timestamp and non-completed state must NOT regress completed -> running!
  const staleIssue = {
    ...completedIssue,
    status: 'in_progress',
    collabSummary: makeCollabSummary({
      state: 'running',
      stateLabel: '执行中',
      progressPct: 50,
      topicUpdatedAt: '2026-12-20T11:55:00Z',
    }),
  };
  app.router.get('/api/issues', [staleIssue]);
  app.router.get('/api/tasks', []);
  app.router.get('/api/runs', []);
  await app.evaluate('refreshIssues()');
  await settle(2);

  const afterStale = app.evaluate('state.data.issues.find(i => i.id === "issue-collab-1")');
  assert.equal(afterStale.collabSummary.state, 'completed', 'stale read must not regress completed state');
  assert.equal(afterStale.status, 'done');

  // Partial 503 on /api/issues preserves previously rendered issues list instead of wiping cards.
  app.router.get('/api/issues', { status: 503, body: { error: 'service unavailable' } });
  await app.evaluate('refreshIssues()');
  await settle(2);
  const after503 = app.evaluate('state.data.issues.length');
  assert.equal(after503, 1, 'transient 503 must preserve existing issues list');
});
