import test from 'node:test';
import assert from 'node:assert/strict';
import {readFileSync} from 'node:fs';
import vm from 'node:vm';

const source = readFileSync(new URL('./collab.js', import.meta.url), 'utf8');

function harness({canHandoff = true, replyStatus = 409, replyCode = 'run_cancelled', replyError = '当前任务已取消，无法继续答复'} = {}) {
  const nodes = new Map();
  const calls = [];
  const messages = [];
  const storage = new Map();
  const topic = {id:'t_cancel', title:'取消闭环验证', status:'active', docMarkdown:'goal', createdBy:'甲', executorDeviceId:'dev_a', executorDeviceName:'设备 A', activeRound:1};
  const stateRef = {
    detail: {
      topic,
      canHandoff,
      entries: [
        {id:'e_q', stance:'question', summary:'需要保留表头吗？', bodyMarkdown:'需要保留表头吗？', createdAt:'2026-12-17T10:00:00Z', metaJson:JSON.stringify({questionId:'q_1', round:1, status:'open', prompt:'需要保留表头吗？'})},
      ],
      questions: [
        {questionId:'q_1', round:1, status:'open', prompt:'需要保留表头吗？', assignee:'乙'},
      ],
      commands: [],
      sources: [],
      rules: [],
      availableDevices: [{id:'dev_a', name:'设备 A', status:'online', tools:['codex']}],
      sheet: {},
      run: {id:'run_1', round:1, status:'waiting_human', verdict:'waiting_human', humanQuestion:'需要保留表头吗？', updatedAt:'2026-12-17T10:01:00Z'},
      latestRun: {id:'run_1', round:1, status:'waiting_human', verdict:'waiting_human', humanQuestion:'需要保留表头吗？', updatedAt:'2026-12-17T10:01:00Z'},
    },
  };
  function makeNode(tag = 'div') {
    const el = {
      tag, dataset:{}, elements:{}, style:{}, disabled:false, hidden:false, value:'', _html:'', _text:'',
      classList:{add(){}, remove(){}, toggle(){}},
      setAttribute(){},
      focus(){},
      scrollIntoView(){},
      checkValidity:() => true,
      reportValidity:() => true,
      querySelectorAll(sel) {
        if (sel === '[data-reply-form]' && el._form) return [el._form];
        if (sel === '[data-reply-form] textarea' && el._textarea) return [el._textarea];
        return [];
      },
      querySelector(sel) {
        if (sel === 'button[data-primary-action="retry"]' && el._html.includes('data-primary-action="retry"')) {
          el._retryBtn ||= makeNode('button');
          return el._retryBtn;
        }
        if (sel === '[data-copy-preserved]') return makeNode('button');
        if (sel === '[data-clear-preserved]') return makeNode('button');
        if (sel === 'button') {
          el._submitBtn ||= makeNode('button');
          return el._submitBtn;
        }
        return null;
      },
      set innerHTML(v) {
        el._html = v;
        if (v.includes('data-reply-form="q_1"')) {
          const ta = makeNode('textarea');
          const form = makeNode('form');
          form.dataset.replyForm = 'q_1';
          form.elements = {reply: ta};
          el._textarea = ta;
          el._form = form;
        } else {
          el._form = null;
          el._textarea = null;
        }
      },
      get innerHTML() { return el._html; },
      set textContent(v) { el._text = v; },
      get textContent() { return el._text; },
    };
    return el;
  }
  const root = {
    querySelectorAll:() => [],
    set innerHTML(html) {
      nodes.clear();
      for (const [, id] of html.matchAll(/ id="(\w+)"/g)) nodes.set('#' + id, makeNode());
      nodes.set('#ctTool', {...makeNode('select'), value:'codex'});
      nodes.set('#ctDoc', {...makeNode('form'), elements:{docMarkdown:makeNode('textarea'), status:makeNode('select')}});
    },
  };
  const $ = key => {
    if (key === '#collabRoot') return root;
    if (!nodes.has(key)) nodes.set(key, makeNode());
    return nodes.get(key);
  };
  nodes.set('#ctTool', {...makeNode('select'), value:'codex'});
  nodes.set('#ctDoc', {...makeNode('form'), elements:{docMarkdown:makeNode('textarea'), status:makeNode('select')}});
  const context = vm.createContext({
    $, crypto, AbortSignal, CSS:{escape:x => x},
    navigator:{clipboard:{async writeText(){}}},
    state:{currentUser:{id:2, name:'乙'}},
    document:{},
    fetch:async () => ({ok:true, json:async () => ({ok:true})}),
    toast:m => messages.push(m),
    escapeHTML:v => String(v ?? '').replaceAll('<','&lt;'),
    renderMarkdown:v => v,
    sessionStorage:{getItem:k => storage.get(k), setItem:(k, v) => storage.set(k, v)},
    async api(path, options = {}) {
      if (!options.method) {
        if (path.includes('rstack-summary')) return {recentRuns:[]};
        if (path.endsWith('/delivery-sheet')) return stateRef.detail.sheet;
        return stateRef.detail;
      }
      const data = options.body ? JSON.parse(options.body) : {};
      calls.push({method:options.method, path, data});
      if (path.endsWith('/reply')) {
        const nextRun = {id:'run_1', round:1, status:'cancelled', verdict:'cancelled', summary:'已由 甲 取消第 1 轮任务；如需继续请重新开始。', updatedAt:'2026-12-17T10:02:00Z'};
        stateRef.detail = {
          ...stateRef.detail,
          questions: [{questionId:'q_1', round:1, status:'closed', prompt:'需要保留表头吗？'}],
          run: nextRun,
          latestRun: nextRun,
        };
        const err = new Error(replyError);
        err.status = replyStatus;
        err.code = replyCode;
        throw err;
      }
      if (path.endsWith('/dispatch')) {
        return {topic:{...topic, activeRound:2}, run:{id:'run_2', round:2, status:'queued'}};
      }
      return stateRef.detail;
    },
    apiJSON:async (p, payload) => ({}),
    afConfirm:async () => true,
    loadProjects:async () => [],
  });
  vm.runInContext(source, context);
  const exports = vm.runInContext('({collabUI, collabProgress, collabRenderProgress})', context);
  exports.collabUI.detail = stateRef.detail;
  return {context: exports, nodes, calls, messages, stateRef};
}

test('P0-2 cancelled run renders terminal state, suppresses old questions, and unlocks restart by permission', () => {
  const h = harness({canHandoff:true});
  const cancelledRun = {
    id:'run_1', round:1, status:'cancelled', verdict:'cancelled',
    summary:'已由 甲（设备 A）取消第 1 轮任务；如需继续请重新开始。', updatedAt:'2026-12-17T10:02:00Z',
  };
  h.stateRef.detail.run = cancelledRun;
  h.stateRef.detail.latestRun = cancelledRun;
  h.stateRef.detail.questions = [{questionId:'q_1', round:1, status:'open', prompt:'需要保留表头吗？'}];
  h.context.collabUI.detail = h.stateRef.detail;
  const p = h.context.collabProgress(h.stateRef.detail);
  assert.equal(p.status, '已取消');
  assert.equal(p.waitingForReply, false);
  assert.equal(p.openBlocking.length, 0);
  assert.equal(p.questions.length, 0);
  assert.equal(p.primaryAction, '重新开始');

  h.context.collabRenderProgress();
  const bar = h.nodes.get('#ctProgress');
  assert.equal(bar.dataset.status, '已取消');
  assert.ok(bar.innerHTML.includes('已由 甲（设备 A）取消第 1 轮任务'));
  assert.ok(bar.innerHTML.includes('data-primary-action="retry"'));
  assert.equal(h.nodes.get('#ctQuestions').innerHTML, '');
  const start = h.nodes.get('#ctStart');
  assert.equal(start.hidden, true);
  assert.ok(bar.innerHTML.includes('class="ct-btn-primary" data-primary-action="retry">重新开始</button>'));

  // Member without handoff permission sees owner guidance instead of broken reply/restart buttons.
  const noPerm = harness({canHandoff:false});
  noPerm.stateRef.detail.run = {...cancelledRun};
  noPerm.stateRef.detail.latestRun = {...cancelledRun};
  noPerm.context.collabUI.detail = noPerm.stateRef.detail;
  const pNo = noPerm.context.collabProgress(noPerm.stateRef.detail);
  assert.equal(pNo.status, '已取消');
  assert.ok(pNo.headline.includes('联系 甲 重新开始'));
  noPerm.context.collabRenderProgress();
  assert.equal(noPerm.nodes.get('#ctStart').hidden, true);
  assert.ok(!noPerm.nodes.get('#ctProgress').innerHTML.includes('data-primary-action="retry"'));
});

test('P0-2 stale page submitting reply gets 409 run_cancelled, preserves user draft, and restart dispatches once', async () => {
  const h = harness({canHandoff:true});
  h.context.collabRenderProgress();
  const qHost = h.nodes.get('#ctQuestions');
  assert.ok(qHost._form);
  qHost._textarea.value = '请保留完整表头并按 ID 排序';
  await qHost._form.onsubmit({preventDefault(){}});

  assert.ok(h.messages.some(m => m.includes('已取消')));
  assert.ok(qHost.innerHTML.includes('data-preserved-reply-draft'));
  assert.ok(qHost.innerHTML.includes('请保留完整表头并按 ID 排序'));
  assert.equal(h.nodes.get('#ctProgress').dataset.status, '已取消');

  // Clicking primary restart button dispatches once.
  const retryBtn = h.nodes.get('#ctProgress').querySelector('button[data-primary-action="retry"]');
  await retryBtn.onclick();
  assert.equal(h.calls.filter(c => c.path.endsWith('/dispatch')).length, 1);
});
