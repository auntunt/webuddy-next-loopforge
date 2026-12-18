import test from 'node:test';
import assert from 'node:assert/strict';
import {readFileSync} from 'node:fs';
import vm from 'node:vm';

const source = readFileSync(new URL('./collab.js', import.meta.url), 'utf8');

function makeHarness({user = {id: 2, loginName: 'bob', chineseName: '乙'}} = {}) {
  const nodes = new Map();
  const storage = new Map();
  const scrollCalls = [];
  const makeNode = (id = '') => ({
    id, dataset: {}, elements: {}, hidden: false, disabled: false, value: '', textContent: '', title: '', _html: '',
    classList: {add() {}, remove() {}, toggle() {}, contains: () => false},
    get innerHTML() { return this._html; },
    set innerHTML(v) { this._html = String(v ?? ''); },
    querySelector() { return null; },
    querySelectorAll: () => [],
    contains: () => false,
    setAttribute() {},
    checkValidity: () => true, reportValidity: () => true,
    focus() {},
    scrollIntoView(arg) { scrollCalls.push({id, arg}); },
    select() {}, reset() {},
  });
  const root = {
    querySelectorAll: () => [],
    set innerHTML(html) {
      nodes.clear();
      nodes.set('.ct-pill-status', makeNode('pill'));
      for (const [, id] of html.matchAll(/ id="(\w+)"/g)) nodes.set('#' + id, makeNode(id));
      const doc = makeNode('ctDoc');
      doc.elements = {
        title: makeNode(), status: makeNode(), docMarkdown: makeNode(), baseBranch: makeNode(),
        headCommitSha: makeNode(), repositoryId: makeNode(), metricsJson: makeNode(),
        acceptanceCriteria: makeNode(), verifyCmd: makeNode(), maxAttempts: makeNode(), maxDurationSec: makeNode(),
      };
      nodes.set('#ctDoc', doc);
      nodes.set('#ctMarkdown', doc.elements.docMarkdown);
      const entry = makeNode('ctEntry');
      entry.elements = {bodyMarkdown: makeNode(), kind: makeNode(), stance: makeNode(), summary: makeNode(), agentName: makeNode(), commitSha: makeNode()};
      const follow = makeNode('ctFollow');
      follow.elements = {text: makeNode()};
      nodes.set('#ctEntry', entry);
      nodes.set('#ctFollow', follow);
    },
  };
  const $ = k => (k === '#collabRoot' ? root : nodes.get(k));
  const toasts = [];
  const ctx = vm.createContext({
    $, crypto, AbortSignal, URL, CSS: {escape: s => s},
    location: {href: 'http://localhost:8095/#/collab', hash: '#/collab', origin: 'http://localhost:8095', pathname: '/'},
    history: {state: null, pushState() {}, replaceState() {}},
    localStorage: {getItem: k => storage.get(k) ?? null, setItem: (k, v) => storage.set(k, String(v))},
    sessionStorage: {getItem: () => null, setItem() {}},
    state: {
      projectFilter: 'proj-p',
      currentUser: user,
      data: {projects: [{id: 'proj-p', name: 'P', ownerId: 1}]},
    },
    api: async () => ({}),
    fetch: async () => ({ok: true, status: 200, json: async () => ({ok: true})}),
    escapeHTML: s => String(s ?? ''),
    renderMarkdown: s => String(s ?? ''),
    toast: m => toasts.push(m),
    afConfirm: async () => true,
    setInterval: () => 1, clearInterval() {}, setTimeout: () => 1, clearTimeout() {},
    document: {hidden: false, activeElement: null, addEventListener() {}, removeEventListener() {}, querySelectorAll: () => []},
    window: {innerWidth: 1280, addEventListener() {}},
    navigator: {clipboard: {writeText: async () => {}}},
  });
  vm.runInContext(source, ctx);
  ctx.collabUI = vm.runInContext('collabUI', ctx);
  return {ctx, nodes, toasts, scrollCalls};
}

test('reply and revise progress headlines clearly confirm safe-to-close (可以关页) and round 2 after V1 return', () => {
  const {ctx, nodes, scrollCalls} = makeHarness();
  const baseTopic = {
    id: 'ct_1', projectId: 'proj-p', title: '协作验收', status: 'active',
    createdBy: '甲', updatedBy: '甲', executorDeviceId: 'dev_a', executorDeviceName: '甲的 Mac', activeRound: 1,
  };

  // 1) Online reply pending ack
  const replyDetail = {
    topic: baseTopic,
    sources: [],
    entries: [],
    questions: [{questionId: 'q_1', round: 1, prompt: '是否保留空表头？', assignee: '甲', status: 'replied', reply: '保留表头'}],
    commands: [{id: 'cmd_r', kind: 'reply', status: 'queued', targetDeviceId: 'dev_a', targetRound: 1}],
    executorDevice: {id: 'dev_a', name: '甲的 Mac', status: 'online'},
    run: {id: 'run_1', round: 1, status: 'waiting_human', verdict: 'waiting_human'},
  };
  const replyProg = ctx.collabProgress(replyDetail);
  assert.match(replyProg.headline, /答复已保存，可以关页/);

  // 2) Offline reply preserves existing prefix + safe-to-close
  const offlineReplyProg = ctx.collabProgress({
    ...replyDetail,
    executorDevice: {id: 'dev_a', name: '甲的 Mac', status: 'offline'},
  });
  assert.match(offlineReplyProg.headline, /答复已保存，原电脑离线，可以关页/);

  // 3) Returned V1 queues as round 2, hides stale follow button, drops ghost "• 继续修改"
  const returnedDetail = {
    topic: baseTopic,
    sources: [],
    entries: [{id: 'e_fu', kind: 'comment', stance: 'disagree', summary: '继续修改', bodyMarkdown: '请补空表测试', createdAt: '2026-12-17T10:00:00Z'}],
    questions: [],
    commands: [{id: 'cmd_c', kind: 'continue', status: 'queued', targetDeviceId: 'dev_a', targetRound: 1}],
    executorDevice: {id: 'dev_a', name: '甲的 Mac', status: 'online'},
    run: {id: 'run_1', round: 1, status: 'done', verdict: 'done', updatedAt: '2026-12-17T09:55:00Z'},
    sheet: {
      deliveryStage: 'returned',
      currentCandidate: {
        id: 'dc_1', versionLabel: 'V1', verificationStatus: 'passed', latestStage: 'returned',
        isCurrent: true, evidenceSummary: '初版通过', createdAt: '2026-12-17T09:56:00Z',
      },
    },
  };
  const retProg = ctx.collabProgress(returnedDetail);
  assert.equal(retProg.roundNo, 2);
  assert.equal(ctx.collabStatusPillText(returnedDetail.topic, retProg), '第 2 轮已排队');
  assert.match(retProg.headline, /修改已保存，可以关页/);

  const resultHtml = ctx.collabResultHTML(returnedDetail, retProg);
  assert.ok(!resultHtml.includes('data-follow'), 'returned V1 card should not show redundant 继续修改 button');
  assert.ok(!resultHtml.includes('<li>继续修改</li>'), 'should not leak ghost 继续修改 bullet under 需要你看');

  // 4) Teammate question card clarifies owner vs project member delegation
  ctx.collabUI.topics = [baseTopic];
  ctx.collabUI.detail = {
    ...replyDetail,
    questions: [{questionId: 'q_open', round: 1, prompt: '是否保留空表头？', assignee: '甲', status: 'open'}],
  };
  ctx.collabRender();
  const qHtml = nodes.get('#ctQuestions').innerHTML;
  assert.match(qHtml, /同项目成员可代答/);
  assert.match(qHtml, /主责人：甲/);

  // 5) Replied question card confirms safe-to-close
  ctx.collabUI.detail = replyDetail;
  ctx.collabRenderProgress();
  const qRepliedHtml = nodes.get('#ctQuestions').innerHTML;
  assert.match(qRepliedHtml, /可以关页/);

  // 6) collabApplyFocus uses block: nearest to avoid top clipping
  ctx.collabApplyFocus('questions');
  ctx.collabApplyFocus('result');
  assert.ok(scrollCalls.length >= 2);
  assert.equal(scrollCalls[0].arg?.block, 'nearest');
  assert.equal(scrollCalls[1].arg?.block, 'nearest');
});
