import test from 'node:test';
import assert from 'node:assert/strict';
import {readFileSync} from 'node:fs';
import vm from 'node:vm';

const source = readFileSync(new URL('./collab.js', import.meta.url), 'utf8');
const submit = {preventDefault() {}};
const storageKey = 'webuddy:collab:drafts:v1';

function harness(storage = new Map()) {
  const nodes = new Map(), calls = [], messages = [];
  const tabs = ['doc','swipe'].map(centerTab => ({dataset:{centerTab}, classList:{toggle() {}}}));
  const topic = {id:'one', title:'示例', status:'active', docMarkdown:'saved', updatedAt:'v1'};
  const detail = {topic, entries:[], sources:[], sheet:{}};
  function node() {
    const children = new Map();
    return {
      dataset:{}, elements:{}, querySelectorAll:() => [], contains:() => false,
      querySelector(key) {
        if (!children.has(key)) children.set(key, node());
        return children.get(key);
      },
      checkValidity:() => true, reportValidity:() => true, focus() { this.focused = true; }, reset() {},
    };
  }
  function form(fields) {
    return {...node(), elements:Object.fromEntries(Object.entries(fields).map(([name,value]) => [name,{...node(), value}]))};
  }
  const root = {
    querySelectorAll:key => key === '[data-center-tab]' ? tabs : [],
    set innerHTML(html) {
      nodes.clear(); nodes.set('.ct-pill-status', node());
      for (const [,id] of html.matchAll(/ id="(\w+)"/g)) nodes.set('#' + id, node());
      nodes.set('#ctDoc', form({docMarkdown:topic.docMarkdown, status:topic.status}));
      nodes.set('#ctEntry', form({bodyMarkdown:'', kind:'comment', stance:''}));
      nodes.set('#ctFollow', form({text:''}));
    },
  };
  const $ = key => key === '#collabRoot' ? root : nodes.get(key);
  const context = vm.createContext({
    $, crypto, AbortSignal, state:{}, document:{}, toast:m => messages.push(m),
    escapeHTML:v => String(v ?? '').replaceAll('<','&lt;'), renderMarkdown:v => v,
    sessionStorage:{getItem:k => storage.get(k), setItem:(k,v) => storage.set(k,v)},
    FormData:class extends Map {
      constructor(f) { super(Object.entries(f.elements).map(([k,x]) => [k,x.value])); }
    },
    async api(path, options = {}) {
      if (!options.method) {
        if (path.includes('rstack-summary')) return {recentRuns:[]};
        if (path.endsWith('/delivery-sheet')) return detail.sheet;
        return detail;
      }
      const data = JSON.parse(options.body);
      calls.push({path, data});
      if (options.method === 'PUT') return {...topic, ...data, updatedAt:'v2'};
      if (path.endsWith('/candidates')) return {id:'new', ...data};
      return data;
    },
  });
  const ui = vm.runInContext(source + '\ncollabUI', context);
  ui.detail = detail;
  context.collabRender();
  return {context, $, detail, topic, tabs, calls, messages, storage, ui};
}

test('tabs, topic changes, session restore and a document save preserve independent drafts', async () => {
  const {context, $, tabs, storage, ui, detail} = harness();
  $('#ctDoc').elements.docMarkdown.value = '';
  $('#ctDoc').oninput();
  $('#ctEntry').elements.bodyMarkdown.value = 'half';
  $('#ctEntry').oninput();
  $('#ctEntry').elements.stance.value = 'question';
  $('#ctEntry').onchange();
  tabs[1].onclick();
  assert.equal($('#ctDocPane').hidden, true);
  tabs[0].onclick();
  assert.equal($('#ctDoc').elements.docMarkdown.value, '');
  ui.detail = {...detail, topic:{...detail.topic, id:'two'}};
  context.collabRender();
  assert.equal($('#ctEntry').elements.bodyMarkdown.value, '');
  const restored = harness(storage);
  const get = restored.$;
  assert.equal(get('#ctDoc').elements.docMarkdown.value, '');
  assert.equal(get('#ctSaveState').textContent, '有未保存草稿');
  await get('#ctDoc').onsubmit(submit);
  assert.equal(restored.calls[0].data.expectedUpdatedAt, 'v1');
  assert.equal(get('#ctEntry').elements.bodyMarkdown.value, 'half');
  assert.equal(get('#ctEntry').elements.stance.value, 'question');
  assert.deepEqual(JSON.parse(storage.get(storageKey)).docDrafts, {});
  await get('#ctEntry').onsubmit(submit);
  assert.equal(restored.calls[1].data.stance, 'question');
  assert.deepEqual(JSON.parse(storage.get(storageKey)).commentDrafts, {});
});

test('late saves preserve new edits and a failed save stops dispatch', async () => {
  const {context, $, storage, messages} = harness();
  $('#ctDoc').elements.docMarkdown.value = 'first';
  $('#ctDoc').oninput();
  const saving = $('#ctDoc').onsubmit(submit);
  $('#ctDoc').elements.docMarkdown.value = 'next';
  $('#ctDoc').oninput();
  await saving;
  assert.equal($('#ctDoc').elements.docMarkdown.value, 'next');
  context.api = async () => { throw new Error('conflict'); };
  context.fetch = () => assert.fail('must not dispatch');
  await $('#ctStart').onclick();
  assert.deepEqual(messages, ['conflict']);
  assert.equal(JSON.parse(storage.get(storageKey)).docDrafts.one.expectedUpdatedAt, 'v2');
});

test('start saves before handoff and offers a complete clipboard instruction when offline', async () => {
  const {context, $, calls, detail} = harness();
  $('#ctDoc').elements.docMarkdown.value = 'latest';
  $('#ctDoc').oninput();
  $('#ctTool').value = 'codex';
  let copied, sent;
  context.navigator = {clipboard:{writeText:text => { copied = text; }}};
  context.fetch = async (url, opts) => {
    sent = [url, JSON.parse(opts.body).tool, calls[0].data.docMarkdown];
    throw new Error('offline');
  };
  await $('#ctStart').onclick();
  assert.deepEqual(sent, ['http://127.0.0.1:17390/api/collab/topics/one/drop','codex','latest']);
  assert.match(copied, /latest/);
  context.fetch = async () => ({ok:true, json:async () => ({ok:true})});
  await $('#ctStart').onclick();
  assert.notEqual(context.collabProgress(detail).status, '正在处理');
  detail.workspacePath = '/repo';
  context.fetch = async (_, opts) => {
    assert.equal(JSON.parse(opts.body).workspacePath, '/repo');
    return {ok:true, json:async () => ({ok:true, woke:true, loop:{id:'loop_1', status:'queued'}})};
  };
  await $('#ctStart').onclick();
  assert.equal(detail.run.status, 'running');
  assert.equal(context.collabProgress(detail).status, '正在处理');
});

test('progress uses the latest run, decision boundary, verification and session result', () => {
  const {context, detail} = harness();
  const status = () => context.collabProgress(detail).status;
  detail.run = {verdict:'pending', createdAt:'2026-01-01'};
  assert.equal(status(), '正在处理');
  detail.run.verdict = 'rework';
  assert.equal(status(), '处理失败');
  detail.entries.push({kind:'ai_session', summary:'done', createdAt:'2026-01-02'});
  assert.equal(status(), '结果已到');
  detail.entries.push({stance:'question'});
  assert.equal(status(), '需要你补充');
  detail.entries.push({stance:'decision'});
  assert.equal(status(), '结果已到');
  detail.entries.push({stance:'disagree'});
  assert.equal(status(), '需要你补充');
  detail.sheet.currentCandidate = {verificationStatus:'failed'};
  assert.equal(status(), '处理失败');
  context.collabRenderProgress();
  assert.match(context.$('#ctProgress').innerHTML, /重试/);
});

test('accept signs the displayed candidate and resolves without submitting the document draft', async () => {
  const {context, detail, $, calls, topic} = harness();
  detail.sheet.currentCandidate = {id:'v2', versionLabel:'V2', verificationStatus:'passed', evidenceSummary:'<done>'};
  context.collabRenderProgress();
  const result = $('#ctResult');
  assert.match(result.innerHTML, /V2 · 验证通过/);
  assert.match(result.innerHTML, /&lt;done>/);
  $('#ctDoc').elements.docMarkdown.value = 'unpublished';
  $('#ctDoc').oninput();
  const button = result.querySelector('[data-accept]');
  await button.onclick({currentTarget:button});
  assert.equal(calls[0].path, '/api/collab/topics/one/accept');
  assert.equal(calls[0].data.candidateId, 'v2');
  assert.equal(calls[0].data.stage, 'business_accepted');
  assert.deepEqual(calls[1].data, {status:'resolved', expectedUpdatedAt:'v1'});
  assert.equal(topic.status, 'resolved');
  assert.equal($('#ctDoc').elements.docMarkdown.value, 'unpublished');
});

test('continue editing preserves the comment and retries a linked follow-up with the same return receipt key', async () => {
  const {context, detail, $, calls, storage} = harness();
  detail.sheet.currentCandidate = {id:'v1'};
  context.collabRenderProgress();
  $('#ctEntry').elements.bodyMarkdown.value = 'independent';
  $('#ctEntry').oninput();
  $('#ctResult').querySelector('[data-follow]').onclick();
  const form = $('#ctFollow');
  assert.ok(form.elements.text.focused);
  form.elements.text.value = 'revise';
  form.oninput();
  const api = context.api;
  context.api = (url, options) => url.endsWith('/entries') ? Promise.reject(new Error('offline')) : api(url, options);
  await form.onsubmit(submit);
  assert.equal(JSON.parse(storage.get(storageKey)).followUps.one.text, 'revise');
  context.api = api;
  await form.onsubmit(submit);
  assert.equal(calls[0].data.stage, 'returned');
  assert.equal(calls[0].data.requestId, calls[1].data.requestId);
  assert.equal(calls[2].path, '/api/collab/topics/one/entries');
  assert.equal(calls[2].data.parentEntryId, 'v1');
  assert.equal(calls[2].data.bodyMarkdown, 'revise');
  assert.equal($('#ctEntry').elements.bodyMarkdown.value, 'independent');
});

test('six-second polling pauses when hidden, patches results without replacing forms, and stops on exit', async () => {
  const {context, $, detail} = harness();
  let active = true, tick, observer, cleared = false, disconnected = false;
  context.$ = key => key === '#collabView' ? {classList:{contains:() => active}} : $(key);
  context.MutationObserver = class {
    constructor(callback) { observer = callback; }
    observe() {}
    disconnect() { disconnected = true; }
  };
  context.setInterval = (fn, delay) => { assert.equal(delay, 6000); tick = fn; return 42; };
  context.clearInterval = id => { assert.equal(id, 42); cleared = true; };
  const editor = $('#ctEntry').elements.bodyMarkdown;
  editor.value = 'still typing';
  $('#ctEntry').oninput();
  context.document.activeElement = editor;
  context.document.hidden = true;
  context.api = async path => {
    if (path.endsWith('/delivery-sheet')) return {currentCandidate:{id:'c', versionLabel:'V3'}};
    if (path.includes('rstack-summary')) return {recentRuns:[]};
    return {...detail, entries:[{id:'new',kind:'comment',bodyMarkdown:'hello'}]};
  };
  context.collabPoll('one');
  await tick();
  assert.equal(detail.entries.length, 0);
  context.document.hidden = false;
  await tick();
  assert.equal(detail.entries[0].id, 'new');
  assert.match($('#ctResult').innerHTML, /V3/);
  assert.equal($('#ctEntry').elements.bodyMarkdown, editor);
  assert.equal(editor.value, 'still typing');
  active = false;
  observer();
  assert.ok(cleared && disconnected);
});

test('session-only acceptance binds a receipt to an unverified candidate, and rejection never resolves', async () => {
  const {context, topic, calls} = harness();
  const api = context.api;
  context.api = async (path, options) => {
    const response = await api(path, options);
    if (path.endsWith('/accept')) throw new Error('rejected');
    return response;
  };
  await assert.rejects(context.collabAccept(topic, null, {id:'ai', summary:'done'}), /rejected/);
  assert.equal(calls[0].path, '/api/collab/topics/one/candidates');
  assert.equal(calls[0].data.verificationStatus, 'unverified');
  assert.equal(calls[0].data.supersedePrevious, false);
  assert.equal(calls[1].data.candidateId, 'new');
  assert.equal(topic.status, 'active');
});

test('Astra review posts the local workspace, refreshes cards and handles offline Companion', async () => {
  const {context, $, detail, messages} = harness();
  context.afPrompt = async () => '/local/repo';
  const button = $('#ctAstraReview');
  context.fetch = async (url, options) => {
    assert.equal(url, 'http://127.0.0.1:17390/api/collab/topics/one/astra-review');
    assert.equal(options.method, 'POST');
    assert.deepEqual(JSON.parse(options.body), {workspacePath:'/local/repo', uncommitted:true});
    assert.equal(button.disabled, true);
    const api = context.api;
    context.api = async path => path.endsWith('/one') ?
      {...detail, entries:[{kind:'ai_review', bodyMarkdown:'review content'}]} : api(path);
    return {ok:true, json:async () => ({ok:true})};
  };
  await button.onclick();
  assert.match($('#ctEntries').innerHTML, /review content/);
  assert.equal($('#ctReviewCount').textContent, '1 评审');
  context.fetch = async () => { throw new TypeError('offline'); };
  await button.onclick();
  assert.match(messages.at(-1), /无法连接本机 Companion/);
  assert.equal(button.disabled, false);
});

test('continue dispatches once via Companion and newer runs supersede feedback', async () => {
  const {context, detail, $, calls, messages} = harness();
  detail.sheet.currentCandidate = {id:'v1'};
  detail.entries.push({stance:'disagree', summary:'继续修改', createdAt:'2026-01-02'});
  detail.run = {status:'running', createdAt:'2026-01-01'};
  assert.equal(context.collabProgress(detail).status, '需要你补充');
  detail.run.updatedAt = '2026-01-03';
  assert.equal(context.collabProgress(detail).status, '正在处理');
  detail.run = null;
  context.collabRenderProgress();
  $('#ctResult').querySelector('[data-follow]').onclick();
  const form = $('#ctFollow');
  form.elements.text.value = 'revise';
  form.oninput();
  let sent;
  context.fetch = async (url, opts) => {
    sent = {url, method:opts.method, ...JSON.parse(opts.body)};
    return {ok:true, json:async () => ({ok:true, loop:{id:'loop_2',status:'running'}})};
  };
  await form.onsubmit(submit);
  assert.equal(sent.url, 'http://127.0.0.1:17390/api/collab/topics/one/loop/continue');
  assert.equal(sent.method, 'POST');
  assert.equal(sent.candidateId, 'v1');
  assert.ok(sent.requestId);
  assert.equal(sent.feedback, 'revise');
  assert.equal(calls.length, 0);
  assert.equal(detail.run.id, 'loop_2');
  assert.equal($('#ctProgress').dataset.status, '正在处理');
  assert.match(messages.at(-1), /已启动后台持续处理/);
});

test('Companion refusal preserves the draft and does not double-post to the platform', async () => {
  const {context, detail, $, calls, messages, storage} = harness();
  detail.sheet.currentCandidate = {id:'v1'};
  context.collabRenderProgress();
  $('#ctResult').querySelector('[data-follow]').onclick();
  const form = $('#ctFollow');
  form.elements.text.value = 'change';
  form.oninput();
  context.fetch = async () => ({ok:false, json:async () => ({error:'Loop 已取消'})});
  await form.onsubmit(submit);
  assert.equal(calls.length, 0);
  assert.equal(messages.at(-1), 'Loop 已取消');
  assert.equal(JSON.parse(storage.get(storageKey)).followUps.one.text, 'change');
});

test('polling reconciles local completion with an earlier dispatch', async () => {
  const {context, topic, detail} = harness();
  context.collabMarkRunning(topic, {id:'loop_3',status:'queued'});
  context.fetch = async () => ({ok:true, json:async () => ({loop:{id:'loop_3',status:'done',updatedAt:'2026-02-02'}})});
  await context.collabRefreshCards(topic.id);
  assert.equal(context.collabProgress(detail).status, '结果已到');
});
