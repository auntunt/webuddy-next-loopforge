import test from 'node:test';
import assert from 'node:assert/strict';
import fs from 'node:fs';
import vm from 'node:vm';

const src = fs.readFileSync(new URL('./collab.js', import.meta.url), 'utf8');

function makeEnv({
  projects = [
    {id: 'proj-p', name: 'P', ownerId: 1, defaultRepositoryId: 'repo-p'},
    {id: 'proj-q', name: 'Q', ownerId: 1, defaultRepositoryId: 'repo-q'},
    {id: 'proj-r', name: 'R', ownerId: 1, defaultRepositoryId: 'repo-r'},
  ],
  sharedStorage = new Map(),
  apiOverride = null,
} = {}) {
  const nodes = new Map();
  const apiCalls = [];
  const messages = [];
  const collabRoot = {
    _html: '',
    querySelectorAll() { return []; },
    querySelector(sel) { return nodes.get(sel) || null; },
    get innerHTML() { return this._html; },
    set innerHTML(v) {
      this._html = String(v);
      const bodyMatch = this._html.match(/<textarea id="ctNewBody"[^>]*>([\s\S]*?)<\/textarea>/);
      const noticeMatch = this._html.match(/data-create-error-notice[^>]*>([\s\S]*?)<\/div>/);
      const submitBtnMatch = this._html.match(/<button type="submit"([^>]*)>([\s\S]*?)<\/button>/);
      const projSelMatch = this._html.match(/<select name="projectId" id="ctNewProject">([\s\S]*?)<\/select>/);
      let selectedProj = '';
      if (projSelMatch) {
        const selOpt = projSelMatch[1].match(/<option value="([^"]*)"\s+selected>/);
        selectedProj = selOpt ? selOpt[1] : '';
      }
      const titleInput = {value: '', oninput: null, focus() {}};
      const bodyInput = bodyMatch ? {value: bodyMatch[1], oninput: null, focus() {}} : null;
      const projSelect = projSelMatch ? {value: selectedProj, onchange: null, focus() {}} : null;
      const submitBtn = {
        disabled: !!(submitBtnMatch && /\bdisabled\b/.test(submitBtnMatch[1])),
        textContent: submitBtnMatch ? submitBtnMatch[2] : '',
      };
      const noticeEl = {
        hidden: /data-create-error-notice[^>]*\bhidden\b/.test(this._html),
        innerHTML: noticeMatch ? noticeMatch[1] : '',
        textContent: noticeMatch ? noticeMatch[1].replace(/<[^>]+>/g, '') : '',
        style: {},
        querySelector() { return null; },
      };
      const newForm = {
        dataset: {},
        elements: {
          title: titleInput,
          ...(bodyInput ? {docMarkdown: bodyInput} : {}),
          ...(projSelect ? {projectId: projSelect} : {}),
        },
        querySelector(sel) {
          if (sel === 'button[type="submit"]') return submitBtn;
          if (sel === '#ctNewProject') return projSelect;
          if (sel === '[data-create-error-notice]') return noticeEl;
          return null;
        },
        onsubmit: null,
      };
      nodes.set('#ctNew', newForm);
      nodes.set('#ctNewProject', projSelect);
      nodes.set('#ctNewBody', bodyInput);
      nodes.set('#ctNewTitle', titleInput);
      nodes.set('#ctNewSubmit', submitBtn);
      nodes.set('[data-create-error-notice]', noticeEl);
      nodes.set('#ctProject', {value: '', onchange: null});
      nodes.set('#ctTopicsToggle', {onclick: null, setAttribute() {}});
      nodes.set('#ctTopicsNavWrap', {classList: {toggle() {}}});
      nodes.set('#ctInbox', {hidden: true, innerHTML: ''});
    },
  };
  nodes.set('#collabRoot', collabRoot);

  const sessionStorage = {
    getItem(k) { return sharedStorage.has(k) ? sharedStorage.get(k) : null; },
    setItem(k, v) { sharedStorage.set(k, String(v)); },
    removeItem(k) { sharedStorage.delete(k); },
  };
  const ctx = {
    console, setTimeout, clearTimeout, URLSearchParams, Map, Set, Date, Math, JSON, Number, String, Boolean, Array, Object, RegExp, Error, Promise,
    sessionStorage,
    localStorage: {getItem() { return null; }, setItem() {}, removeItem() {}},
    window: {innerWidth: 1280, location: {hash: '#/collab', origin: 'http://127.0.0.1'}, addEventListener() {}, removeEventListener() {}, postMessage() {}, parent: null},
    document: {hidden: false, activeElement: null, getElementById() { return null; }},
    location: {hash: '#/collab'},
    history: {replaceState() {}},
    fetch: async () => ({ok: true, json: async () => ({})}),
    AbortSignal: {timeout: () => undefined},
    state: {
      currentUser: {id: 2, loginName: 'bob-e2e', name: 'Bob'},
      projectId: projects[0]?.id || '',
      data: {projects},
    },
    $: sel => nodes.get(sel) || null,
    escapeHTML: s => String(s ?? '').replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;'),
    toast: msg => messages.push(String(msg)),
    activeViewName: () => 'collab',
    api: async (path, opts = {}) => {
      const method = (opts.method || 'GET').toUpperCase();
      const body = opts.body ? JSON.parse(opts.body) : null;
      apiCalls.push({method, path, body});
      if (apiOverride) return apiOverride(method, path, body);
      if (method === 'POST' && path === '/api/collab/topics') {
        return {id: 'ct_created_' + apiCalls.length, projectId: body.projectId, title: body.title, docMarkdown: body.docMarkdown || ''};
      }
      if (method === 'GET' && path.startsWith('/api/collab/topics?')) return [];
      if (method === 'GET' && path.startsWith('/api/collab/topics/')) {
        return {topic: {id: 'ct_created_1', projectId: 'proj-r', title: 'ok', docMarkdown: '', status: 'draft', updatedAt: '2026-12-19T00:00:00Z'}, entries: [], sources: [], commands: [], questions: []};
      }
      return {};
    },
    renderNav: () => {},
  };
  vm.createContext(ctx);
  vm.runInContext(src, ctx);
  const collabUI = vm.runInContext('collabUI', ctx);
  return {ctx, collabUI, nodes, apiCalls, messages, sharedStorage};
}

test('P0-1: second target choice P -> R after Q archived submits to R (not P) and preserves existing P draft', async () => {
  const sharedStorage = new Map();
  const envSeed = makeEnv({sharedStorage});
  // Existing private draft on P + private draft on Q.
  envSeed.ctx.collabStageHomeDraft({
    projectId: 'proj-p',
    targetProjectId: 'proj-p',
    targetProjectName: 'P',
    title: 'P 原草稿',
    text: 'P 自己的私有草稿内容。',
  });
  envSeed.ctx.collabStageHomeDraft({
    projectId: 'proj-q',
    targetProjectId: 'proj-q',
    targetProjectName: 'Q',
    title: 'Q 项目成本复核',
    text: '只限 Q 查看。',
  });

  // Q is archived; P and R remain. First test when P has NO draft (list on P, orphaned Q shown).
  const shared2 = new Map();
  const envSeed2 = makeEnv({sharedStorage: shared2});
  envSeed2.ctx.collabStageHomeDraft({
    projectId: 'proj-q',
    targetProjectId: 'proj-q',
    targetProjectName: 'Q',
    title: 'Q 项目成本复核',
    text: '只限 Q 查看。',
  });

  const env = makeEnv({
    sharedStorage: shared2,
    projects: [
      {id: 'proj-p', name: 'P', ownerId: 1, defaultRepositoryId: 'repo-p'},
      {id: 'proj-r', name: 'R', ownerId: 1, defaultRepositoryId: 'repo-r'},
    ],
  });
  env.collabUI.projectId = 'proj-p';
  env.ctx.collabRender();

  const sel = env.nodes.get('#ctNewProject');
  const body = env.nodes.get('#ctNewBody');
  const submitBtn = env.nodes.get('#ctNewSubmit');
  const form = env.nodes.get('#ctNew');
  assert.ok(sel, 'orphaned Q draft must render target project selector');
  assert.equal(submitBtn.disabled, true);

  // User first picks P, then changes mind to R, then edits body to R-701.
  sel.value = 'proj-p';
  sel.onchange();
  assert.match(submitBtn.textContent, /在 P 创建并共享/);

  sel.value = 'proj-r';
  sel.onchange();
  assert.match(submitBtn.textContent, /在 R 创建并共享/);
  assert.equal(submitBtn.disabled, false);

  body.value = '仅发给 R 的项目交接说明。新口径 R-701。';
  body.oninput();

  // Submit -> MUST POST projectId === 'proj-r' (NEVER 'proj-p'!)
  await form.onsubmit({preventDefault() {}, currentTarget: form});
  const posts = env.apiCalls.filter(c => c.method === 'POST' && c.path === '/api/collab/topics');
  assert.equal(posts.length, 1, 'must submit exactly once');
  assert.equal(posts[0].body.projectId, 'proj-r', 'actual POST projectId must match button promise R, not list P');
  assert.equal(posts[0].body.repositoryId, 'repo-r');
  assert.match(posts[0].body.docMarkdown, /R-701/);

  // Also verify selecting P then R on orphaned Q under "全部项目" does NOT overwrite existing P draft!
  const envBoth = makeEnv({
    sharedStorage,
    projects: [
      {id: 'proj-p', name: 'P', ownerId: 1, defaultRepositoryId: 'repo-p'},
      {id: 'proj-r', name: 'R', ownerId: 1, defaultRepositoryId: 'repo-r'},
    ],
  });
  envBoth.collabUI.projectId = '';
  envBoth.ctx.collabRender();
  const selBoth = envBoth.nodes.get('#ctNewProject');
  selBoth.value = 'proj-p';
  selBoth.onchange();
  selBoth.value = 'proj-r';
  selBoth.onchange();
  const storedP = envBoth.ctx.collabReadHomeDraftStore().byProject['proj-p'];
  assert.equal(storedP?.text, 'P 自己的私有草稿内容。', 'reversible retarget P->R must NEVER overwrite existing P draft');
});

test('P0-1: unselecting target back to placeholder disables submit, sends 0 POSTs, and stays disabled after reload', async () => {
  const sharedStorage = new Map();
  const envSeed = makeEnv({sharedStorage});
  envSeed.ctx.collabStageHomeDraft({
    projectId: 'proj-q',
    targetProjectId: 'proj-q',
    targetProjectName: 'Q',
    title: 'Q 项目成本复核',
    text: '只限 Q 查看。',
  });

  const activeProjects = [
    {id: 'proj-p', name: 'P', ownerId: 1, defaultRepositoryId: 'repo-p'},
    {id: 'proj-r', name: 'R', ownerId: 1, defaultRepositoryId: 'repo-r'},
  ];
  const env = makeEnv({sharedStorage, projects: activeProjects});
  env.collabUI.projectId = 'proj-p';
  env.ctx.collabRender();

  const sel = env.nodes.get('#ctNewProject');
  const submitBtn = env.nodes.get('#ctNewSubmit');
  const form = env.nodes.get('#ctNew');

  // Pick P, then undo back to empty placeholder "".
  sel.value = 'proj-p';
  sel.onchange();
  assert.equal(submitBtn.disabled, false);

  sel.value = '';
  sel.onchange();
  assert.equal(submitBtn.disabled, true, 'undoing target selection back to placeholder must disable submit');
  assert.match(submitBtn.textContent, /请重新选择目标项目/);

  // Programmatic submit attempt MUST NOT send any POST!
  await form.onsubmit({preventDefault() {}, currentTarget: form});
  assert.equal(env.apiCalls.filter(c => c.method === 'POST').length, 0, 'undone target must send 0 POSTs');

  // Reload page -> MUST STILL be disabled with 0 POSTs!
  const envReload = makeEnv({sharedStorage, projects: activeProjects});
  envReload.collabUI.projectId = 'proj-p';
  envReload.ctx.collabRender();
  assert.equal(envReload.nodes.get('#ctNewSubmit').disabled, true, 'after reload, undone target must remain disabled');
  await envReload.nodes.get('#ctNew').onsubmit({preventDefault() {}, currentTarget: envReload.nodes.get('#ctNew')});
  assert.equal(envReload.apiCalls.filter(c => c.method === 'POST').length, 0);
});

test('P0-1: picking R directly while viewing P list creates directly in R without false project-switched block', async () => {
  const sharedStorage = new Map();
  const envSeed = makeEnv({sharedStorage});
  envSeed.ctx.collabStageHomeDraft({
    projectId: 'proj-q',
    targetProjectId: 'proj-q',
    targetProjectName: 'Q',
    title: 'Q 项目成本复核',
    text: '只限 Q 查看。',
  });
  const env = makeEnv({
    sharedStorage,
    projects: [
      {id: 'proj-p', name: 'P', ownerId: 1, defaultRepositoryId: 'repo-p'},
      {id: 'proj-r', name: 'R', ownerId: 1, defaultRepositoryId: 'repo-r'},
    ],
  });
  env.collabUI.projectId = 'proj-p';
  env.ctx.collabRender();
  const sel = env.nodes.get('#ctNewProject');
  const form = env.nodes.get('#ctNew');
  sel.value = 'proj-r';
  sel.onchange();
  await form.onsubmit({preventDefault() {}, currentTarget: form});
  const posts = env.apiCalls.filter(c => c.method === 'POST' && c.path === '/api/collab/topics');
  assert.equal(posts.length, 1, 'direct pick R from P list must create cleanly');
  assert.equal(posts[0].body.projectId, 'proj-r');
});
