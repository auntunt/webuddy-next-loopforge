import test from 'node:test';
import assert from 'node:assert/strict';
import fs from 'node:fs';
import path from 'node:path';
import vm from 'node:vm';
import {fileURLToPath} from 'node:url';

const dir = path.dirname(fileURLToPath(import.meta.url));
const source = fs.readFileSync(path.join(dir, 'collab.js'), 'utf8');

function makeNode(id = '') {
  const listeners = {};
  return {
    id,
    _html: '',
    value: '',
    textContent: '',
    hidden: false,
    disabled: false,
    dataset: {},
    style: {},
    elements: {},
    childrenMap: new Map(),
    classList: {
      set: new Set(['active']),
      contains(c) { return this.set.has(c); },
      toggle(c, f) { if (f === undefined ? !this.set.has(c) : f) this.set.add(c); else this.set.delete(c); },
      add(c) { this.set.add(c); },
      remove(c) { this.set.delete(c); },
    },
    get innerHTML() { return this._html; },
    set innerHTML(v) { this._html = String(v); },
    addEventListener(ev, fn) { listeners[ev] = fn; },
    setAttribute() {},
    focus() {},
    scrollIntoView() {},
    querySelector(sel) { return this.childrenMap.get(sel) || null; },
    querySelectorAll() { return []; },
  };
}

function makeEnv({user, projects, apiHandler} = {}) {
  const nodes = new Map();
  const getNode = sel => {
    if (!nodes.has(sel)) nodes.set(sel, makeNode(sel));
    return nodes.get(sel);
  };
  const ctNew = getNode('#ctNew');
  const titleInput = makeNode('title');
  const bodyInput = makeNode('docMarkdown');
  const projSelect = makeNode('#ctNewProject');
  const submitBtn = makeNode('submit');
  const unavailNotice = makeNode('unavail');
  const createNotice = makeNode('createNotice');
  ctNew.elements = {title: titleInput, docMarkdown: bodyInput, projectId: projSelect};
  ctNew.childrenMap.set('#ctNewProject', projSelect);
  ctNew.childrenMap.set('button[type="submit"]', submitBtn);
  ctNew.childrenMap.set('[data-unavailable-target-notice]', unavailNotice);
  ctNew.childrenMap.set('[data-create-error-notice]', createNotice);

  const ctDoc = getNode('#ctDoc');
  ctDoc.elements = {
    title: makeNode('docTitle'),
    status: makeNode('docStatus'),
    docMarkdown: makeNode('docMarkdown'),
    baseBranch: makeNode('baseBranch'),
    headCommitSha: makeNode('headCommitSha'),
    repositoryId: makeNode('repositoryId'),
    acceptanceCriteria: makeNode('acceptanceCriteria'),
    verifyCmd: makeNode('verifyCmd'),
    maxAttempts: makeNode('maxAttempts'),
    maxDurationSec: makeNode('maxDurationSec'),
    metricsJson: makeNode('metricsJson'),
  };
  const ctEntry = getNode('#ctEntry');
  ctEntry.elements = {stance: makeNode(), kind: makeNode(), agentName: makeNode(), commitSha: makeNode(), summary: makeNode(), bodyMarkdown: makeNode(), sessionTranscript: makeNode()};
  const ctFollow = getNode('#ctFollow');
  ctFollow.elements = {text: makeNode()};

  const sessionMap = new Map();
  const localMap = new Map();
  const toasts = [];
  const calls = [];
  const navMetaNodes = [];
  const state = {
    currentUser: user || {id: 2, loginName: 'bob', name: '乙', isPlatformAdmin: false},
    data: {projects: projects || [
      {id: 'proj-p', name: 'P', defaultRepositoryId: 'repo-p'},
      {id: 'proj-r', name: 'R', defaultRepositoryId: 'repo-r'},
    ]},
    projectFilter: '',
  };
  const ctx = vm.createContext({
    console, setTimeout, clearTimeout, setInterval: () => 0, clearInterval: () => {}, URL, URLSearchParams, AbortSignal,
    state,
    $: sel => getNode(sel),
    escapeHTML: s => String(s ?? '').replace(/[&<>"']/g, c => ({'&':'&amp;','<':'&lt;','>':'&gt;','"':'&quot;',"'":'&#39;'}[c])),
    toast: m => toasts.push(String(m)),
    renderMarkdown: s => String(s ?? ''),
    renderProjectSwitcher: () => {},
    activeViewName: () => 'collab',
    document: {
      hidden: false,
      activeElement: null,
      querySelectorAll(sel) {
        if (sel === '.ct-topic') return navMetaNodes;
        return [];
      },
    },
    window: {innerWidth: 1440},
    location: {href: 'http://127.0.0.1/#/collab', hash: '#/collab', origin: 'http://127.0.0.1'},
    history: {replaceState() {}, state: null},
    localStorage: {
      getItem: k => localMap.get(k) ?? null,
      setItem: (k, v) => localMap.set(k, String(v)),
      removeItem: k => localMap.delete(k),
    },
    sessionStorage: {
      getItem: k => sessionMap.get(k) ?? null,
      setItem: (k, v) => sessionMap.set(k, String(v)),
      removeItem: k => sessionMap.delete(k),
    },
    MutationObserver: class { observe() {} disconnect() {} },
    FormData: class extends Map {},
    async api(url, opts = {}) {
      calls.push({url, method: opts.method || 'GET', body: opts.body ? JSON.parse(opts.body) : null});
      return apiHandler ? apiHandler(url, opts) : {ok: true};
    },
    async fetch() { throw new TypeError('blocked'); },
  });
  const ui = vm.runInContext(source + '\ncollabUI', ctx);
  return {ctx, ui, state, nodes, ctNew, titleInput, bodyInput, projSelect, submitBtn, unavailNotice, createNotice, calls, toasts, navMetaNodes};
}

test('P0-01: restored project Q preserves explicit retarget R and withdrawn empty selection', async () => {
  const env = makeEnv({
    projects: [
      {id: 'proj-p', name: 'P', defaultRepositoryId: 'repo-p'},
      {id: 'proj-r', name: 'R', defaultRepositoryId: 'repo-r'},
    ],
    apiHandler: (url, opts) => {
      if (opts.method === 'POST' && url === '/api/collab/topics') {
        const b = JSON.parse(opts.body);
        return {id: 'ct_new', title: b.title, projectId: b.projectId, repositoryId: b.repositoryId || '', status: 'draft'};
      }
      if (url.startsWith('/api/collab/topics?')) return [];
      return {topic: {id: 'ct_new', title: '新口径 R-701', projectId: 'proj-r', status: 'draft', docMarkdown: ''}, entries: [], sources: [], commands: [], rules: []};
    },
  });
  env.ctx.collabStageHomeDraft({projectId: 'proj-q', targetProjectId: 'proj-q', targetProjectName: 'Q', text: '旧草稿 Q', title: '旧草稿 Q'});
  env.ui.projectId = 'proj-p';
  env.ctx.collabRender();
  assert.equal(env.ctNew.dataset.orphanedDraft, '1');

  // User retargets Q draft -> R and edits body to R-701.
  env.projSelect.value = 'proj-r';
  env.titleInput.value = '新口径 R-701';
  env.bodyInput.value = '改发 R 团队。仅限本期新口径 R-701。';
  env.projSelect.onchange();
  assert.match(env.unavailNotice.textContent, /已选定目标项目「R」/);
  assert.doesNotMatch(env.unavailNotice.textContent, /重新明确选择目标项目前不可发布/);

  // Admin restores Q; user reloads with active project back on proj-q.
  env.state.data.projects.push({id: 'proj-q', name: 'Q', defaultRepositoryId: 'repo-q'});
  env.ui.projectId = 'proj-q';
  env.ctx.collabRender();

  // Retarget mode must stay active with R selected, never silently reverting to Q.
  assert.equal(env.ctNew.dataset.orphanedDraft, '1');
  assert.match(env.nodes.get('#collabRoot').innerHTML, /在 R 创建并共享/);
  assert.doesNotMatch(env.nodes.get('#collabRoot').innerHTML, /在 Q 创建并共享/);

  // Withdraw target back to blank while Q is active; reload must stay disabled and block submit.
  env.projSelect.value = '';
  env.projSelect.onchange();
  assert.equal(env.submitBtn.disabled, true);
  assert.equal(env.submitBtn.textContent, '请重新选择目标项目');

  env.ctx.collabRender();
  assert.match(env.nodes.get('#collabRoot').innerHTML, /请重新选择目标项目/);
  await env.ctNew.onsubmit({preventDefault() {}, currentTarget: env.ctNew});
  const postsAfterUndo = env.calls.filter(c => c.method === 'POST' && c.url === '/api/collab/topics');
  assert.equal(postsAfterUndo.length, 0);

  // Explicitly choose R again -> posts to proj-r with repo-r.
  env.projSelect.value = 'proj-r';
  env.projSelect.onchange();
  await env.ctNew.onsubmit({preventDefault() {}, currentTarget: env.ctNew});
  const posts = env.calls.filter(c => c.method === 'POST' && c.url === '/api/collab/topics');
  assert.equal(posts.length, 1);
  assert.equal(posts[0].body.projectId, 'proj-r');
  assert.equal(posts[0].body.repositoryId, 'repo-r');
});

test('P1-09: crowded buckets exposes direct clickable entry for archived Q draft without clearing unassigned', () => {
  const env = makeEnv({
    projects: [
      {id: 'proj-p', name: 'P'},
      {id: 'proj-r', name: 'R'},
    ],
  });
  env.ctx.collabStageHomeDraft({storageKey: '__unassigned__', projectId: '', targetProjectId: '', text: '未分配稿', title: '未分配稿'});
  env.ctx.collabStageHomeDraft({projectId: 'proj-p', targetProjectId: 'proj-p', targetProjectName: 'P', text: 'P稿', title: 'P稿'});
  env.ctx.collabStageHomeDraft({projectId: 'proj-r', targetProjectId: 'proj-r', targetProjectName: 'R', text: 'R稿', title: 'R稿'});
  env.ctx.collabStageHomeDraft({projectId: 'proj-q', targetProjectId: 'proj-q', targetProjectName: 'Q', text: 'Q归档稿', title: 'Q归档稿'});

  env.ui.projectId = '';
  env.ctx.collabRender();
  const html = env.nodes.get('#collabRoot').innerHTML;
  assert.match(html, /data-open-other-draft="proj-q"/);
  assert.match(html, /打开 Q 草稿（原项目已不可用）/);

  // Focus Q draft directly -> renders Q draft in retarget mode while keeping unassigned/P/R intact.
  env.ui.focusedDraftKey = 'proj-q';
  env.ctx.collabRender();
  assert.equal(env.ctNew.dataset.draftProject, 'proj-q');
  assert.equal(env.ctNew.dataset.orphanedDraft, '1');
  const store = env.ctx.collabReadHomeDraftStore();
  assert.equal(store.byProject.__unassigned__.text, '未分配稿');
  assert.equal(store.byProject['proj-p'].text, 'P稿');
  assert.equal(store.byProject['proj-r'].text, 'R稿');
});

test('P1-10: slow create POST keeps button disabled with feedback when user switches target project', async () => {
  let resolvePost;
  const env = makeEnv({
    apiHandler: (url, opts) => {
      if (opts.method === 'POST' && url === '/api/collab/topics') {
        return new Promise(res => { resolvePost = res; });
      }
      return [];
    },
  });
  env.ctx.collabStageHomeDraft({storageKey: '__unassigned__', projectId: '', targetProjectId: 'proj-r', text: 'R正文', title: 'R标题'});
  env.ui.projectId = '';
  env.ctx.collabRender();
  env.projSelect.value = 'proj-r';
  env.titleInput.value = 'R标题';
  env.bodyInput.value = 'R正文';

  const submitPromise = env.ctNew.onsubmit({preventDefault() {}, currentTarget: env.ctNew});
  assert.equal(env.submitBtn.disabled, true);
  assert.equal(env.submitBtn.textContent, '正在创建，请稍候...');

  // User switches picker to P while R's POST is still in flight -> button must remain disabled with feedback.
  env.projSelect.value = 'proj-p';
  env.projSelect.onchange();
  assert.equal(env.submitBtn.disabled, true);
  assert.equal(env.submitBtn.textContent, '正在创建，请稍候...');
  assert.equal(env.createNotice.hidden, false);

  resolvePost({id: 'ct_r1', title: 'R标题', projectId: 'proj-r', status: 'draft'});
  await submitPromise;
  assert.equal(env.submitBtn.disabled, false);
  assert.equal(env.submitBtn.textContent, '在 P 创建并共享');
});

test('P1-04 & P1-05: waiting_catalog blocks duplicate start; rejected run surfaces upgrade/handoff error', () => {
  const env = makeEnv();
  const waitDetail = {
    topic: {id: 'ct_w', projectId: 'proj-p', title: '目录恢复', status: 'active', activeRound: 1, executorDeviceId: 'dev_c', executorDeviceName: '独立设备 C'},
    entries: [], sources: [], rules: [], availableDevices: [], canHandoff: true,
    commands: [{id: 'cmd_1', kind: 'start', status: 'waiting_catalog', rejectReason: '仓库目录暂时不可用，已延迟待恢复后自动重试'}],
    run: {id: 'r1', status: 'waiting_catalog', round: 1, targetDevice: 'dev_c', targetDeviceName: '独立设备 C'},
  };
  const pWait = env.ctx.collabProgress(waitDetail);
  assert.equal(pWait.status, '等待仓库目录恢复');
  assert.equal(env.ctx.collabStartBlocked(pWait), true);
  assert.equal(env.ctx.collabStartForbidden(pWait), true);

  const rejDetail = {
    topic: {id: 'ct_rej', projectId: 'proj-p', title: '旧端拒绝', status: 'active', activeRound: 1, executorDeviceId: 'dev_old'},
    entries: [], sources: [], rules: [], availableDevices: [], takeoverCandidates: [{id: 3, hasOnlineDevice: true}], canHandoff: true,
    commands: [{id: 'cmd_2', kind: 'start', status: 'rejected', rejectReason: '旧版执行端缺少 repo_provenance_v1，请升级'}],
    run: {id: 'r2', status: 'rejected', round: 1, lastError: '设备 旧端 运行的旧版执行端不支持多仓库来源校验（缺少 repo_provenance_v1）'},
  };
  const pRej = env.ctx.collabProgress(rejDetail);
  assert.equal(pRej.status, '处理失败');
  assert.match(pRej.headline, /repo_provenance_v1/);
  assert.doesNotMatch(pRej.headline, /尚未交给 AI|无本机在线设备/);
});

test('P1-08 & P1-12: saving repo change immediately marks old candidate stale; sidebar updates 待开始 -> 进行中', async () => {
  const env = makeEnv({
    apiHandler: (url, opts) => {
      if (opts.method === 'PUT') {
        return {id: 'ct_s', projectId: 'proj-p', title: '换仓', status: 'active', repositoryId: 'repo-backend', contextVersion: 3, updatedAt: '2026-12-19T12:00:00Z'};
      }
      return {ok: true};
    },
  });
  const topic = {id: 'ct_s', projectId: 'proj-p', title: '换仓', status: 'draft', repositoryId: 'repo-p', docMarkdown: 'old', contextVersion: 2, updatedAt: '2026-12-19T11:00:00Z'};
  env.ui.detail = {
    topic,
    entries: [], sources: [], commands: [], rules: [],
    sheet: {deliveryStage: 'tech_ready', currentCandidate: {id: 'c1', versionLabel: 'V1', verificationStatus: 'passed', stale: false, needsReverify: false}},
  };
  env.ui.topics = [{id: 'ct_s', title: '换仓', status: 'draft', sourceCount: 0, auditCount: 0}];
  const metaSpan = {textContent: '待开始 · 0 素材 · 0 评审'};
  env.navMetaNodes.push({
    dataset: {topic: 'ct_s'},
    querySelector: sel => (sel === '[data-topic-meta]' ? metaSpan : null),
  });

  // P1-12: sidebar meta transitions cleanly from 待开始 -> 进行中.
  env.ctx.collabSyncTopicNavMeta({id: 'ct_s', status: 'active', sourceCount: 0});
  assert.equal(metaSpan.textContent, '进行中 · 0 素材 · 0 评审');

  // P1-08: saving repositoryId immediately marks existing V1 candidate stale/needsReverify.
  vm.runInContext('docDrafts["ct_s"] = {title:"换仓", status:"active", docMarkdown:"old", repositoryId:"repo-backend", baseBranch:"", headCommitSha:"", acceptanceCriteria:"", verifyCmd:"", maxAttempts:3, maxDurationSec:1800, metricsJson:"", expectedUpdatedAt:"2026-12-19T11:00:00Z", expectedContextVersion:2};', env.ctx);
  await env.ctx.collabSave(topic);
  assert.equal(env.ui.detail.sheet.currentCandidate.stale, true);
  assert.equal(env.ui.detail.sheet.currentCandidate.needsReverify, true);
});
