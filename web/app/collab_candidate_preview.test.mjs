import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import vm from 'node:vm';

const source = readFileSync(new URL('./collab.js', import.meta.url), 'utf8');

function makeNode(selectorNames = []) {
  let html = '';
  const buttons = new Map();
  return {
    hidden: false,
    renderKey: '',
    dataset: {},
    get innerHTML() { return html; },
    set innerHTML(val) {
      html = String(val || '');
      buttons.clear();
      for (const name of selectorNames) {
        if (html.includes(name)) {
          buttons.set(`[${name}]`, { disabled: false, onclick: null });
        }
      }
    },
    querySelector(sel) {
      return buttons.get(sel) || null;
    },
    querySelectorAll() { return []; },
    focus() {},
    scrollIntoView() {},
  };
}

function createPreviewHarness(detail, apiImpl) {
  const calls = [];
  const openedUrls = [];
  const toasts = [];
  const resultHost = makeNode(['data-launch-preview', 'data-accept', 'data-follow', 'data-reverify', 'data-session']);
  const previewHost = makeNode(['data-preview-new-tab', 'data-preview-reset', 'data-preview-refresh', 'data-preview-stop']);
  const barHost = makeNode([]);
  const questionsHost = makeNode([]);
  const pickerHost = makeNode([]);
  const followNoticeHost = makeNode([]);
  const followForm = { hidden: true, dataset: {}, elements: { text: { value: '' } }, querySelector: () => null };

  const nodes = {
    '#ctResult': resultHost,
    '#ctCandidatePreview': previewHost,
    '#ctProgress': barHost,
    '#ctQuestions': questionsHost,
    '#ctDevicePicker': pickerHost,
    '#ctFollowNotice': followNoticeHost,
    '#ctFollow': followForm,
    '#ctStart': null,
  };

  const ctx = vm.createContext({
    $: (sel) => nodes[sel] || null,
    CSS: { escape: (v) => String(v) },
    crypto,
    AbortSignal,
    document: { hidden: false },
    window: {
      open: (u, target, feat) => { openedUrls.push({ url: u, target, feat }); },
    },
    state: { currentUser: { id: 9, loginName: 'yimo', name: '伊默' }, data: { projects: [{ id: 'proj-wexam', name: 'WExam' }] } },
    toast: (m, kind) => toasts.push({ msg: String(m), kind }),
    escapeHTML: (v) => String(v ?? '').replaceAll('&', '&amp;').replaceAll('<', '&lt;').replaceAll('>', '&gt;').replaceAll('"', '&quot;'),
    renderMarkdown: (v) => String(v ?? ''),
    sessionStorage: { getItem: () => null, setItem: () => {} },
    fetch: () => Promise.resolve({ ok: true, json: async () => ({}) }),
    api: async (path, options = {}) => {
      const body = options.body ? JSON.parse(options.body) : null;
      calls.push({ path, method: options.method || 'GET', body });
      return apiImpl(path, options, body);
    },
  });

  const apiBox = vm.runInContext(source + '\n({collabUI, collabProgress, collabResultHTML, collabRenderProgress, collabRenderCandidatePreview, collabSafePreviewAuthUrl})', ctx);
  apiBox.collabUI.detail = detail;
  return { ...apiBox, calls, openedUrls, toasts, resultHost, previewHost };
}

function makeWExamDetail({ candidates, currentCandidate }) {
  return {
    topic: {
      id: 'ct_wexam_1',
      projectId: 'proj-wexam',
      title: '试卷开考前也提示计入绩效',
      status: 'open',
      baseBranch: 'main',
      activeRound: currentCandidate.round,
      signerUserId: 9,
      signerName: '伊默',
    },
    entries: [],
    sheet: {
      deliveryStage: currentCandidate.latestStage || 'ready_for_acceptance',
      currentCandidate,
      candidates,
    },
    run: {
      id: 'loop_1',
      round: currentCandidate.round,
      status: 'done',
      verdict: 'passed',
    },
  };
}

test('renders frozen version identity, V1->V2 trajectory, and launches isolated preview with fresh one-time new-tab code', async () => {
  let codeSeq = 0;
  const candV1 = {
    id: 'dc_v1', versionLabel: 'V1', round: 1, latestStage: 'returned',
    verificationStatus: 'passed', evidenceComplete: true,
    frozenCommitSha: '1111aaaa2222bbbb3333cccc4444dddd5555eeee',
    frozenTreeSha: 'aaaa1111bbbb2222cccc3333dddd4444eeee5555',
    evidenceSummary: 'V1 仅改了正式考，试考未屏蔽提示',
  };
  const candV2 = {
    id: 'dc_v2', versionLabel: 'V2', round: 2, latestStage: 'ready_for_acceptance',
    verificationStatus: 'passed', evidenceComplete: true, isCurrent: true,
    frozenCommitSha: '9999ffff8888eeee7777dddd6666cccc5555bbbb',
    frozenTreeSha: 'ffff9999eeee8888dddd7777cccc6666bbbb5555',
    evidenceSummary: 'V2 已区分试考不计成绩与正式考保留绩效提醒',
  };
  const detail = makeWExamDetail({ candidates: [candV1, candV2], currentCandidate: candV2 });

  const h = createPreviewHarness(detail, async (path) => {
    if (path.endsWith('/launch')) {
      codeSeq += 1;
      return {
        ok: true,
        state: 'running',
        running: true,
        candidateId: 'dc_v2',
        frozenCommitSha: candV2.frozenCommitSha,
        frozenTreeSha: candV2.frozenTreeSha,
        authBootstrapUrl: `/app-preview/_cand/dc_v2/_auth?code=otc_${codeSeq}`,
        message: '隔离候选预览已启动',
      };
    }
    if (path.endsWith('/reset')) {
      return { ok: true, message: '已重置你在 V2 的体验数据' };
    }
    if (path.endsWith('/stop')) {
      return { ok: true, state: 'stopped' };
    }
    return {};
  });

  h.collabRenderProgress(detail);
  assert.match(h.resultHost.innerHTML, /版本 V2 · 当前待验收/);
  assert.match(h.resultHost.innerHTML, /提交 9999ffff/);
  assert.match(h.resultHost.innerHTML, /树 ffff9999/);
  assert.match(h.resultHost.innerHTML, /同单版本轨迹/);
  assert.match(h.resultHost.innerHTML, /V1 · 已退回 \(aaaa1111\)/);
  assert.match(h.resultHost.innerHTML, /V2 · 当前待验收 \(ffff9999\)/);
  assert.match(h.resultHost.innerHTML, /立即体验（隔离预览）/);

  // Launch preview inline
  const launchBtn = h.resultHost.querySelector('[data-launch-preview]');
  assert.ok(launchBtn && typeof launchBtn.onclick === 'function');
  await launchBtn.onclick();
  assert.equal(h.previewHost.hidden, false);
  assert.match(h.previewHost.innerHTML, /src="\/app-preview\/_cand\/dc_v2\/_auth\?code=otc_1"/);
  assert.match(h.previewHost.innerHTML, /独立测试数据，不影响生产/);

  // Background poll with unchanged state must preserve previewHost renderKey (no iframe reload)
  const rkBefore = h.previewHost.renderKey;
  h.collabRenderProgress(detail);
  assert.equal(h.previewHost.renderKey, rkBefore);

  // Open in new tab must mint a FRESH one-time code (otc_2), never reusing otc_1
  const newTabBtn = h.previewHost.querySelector('[data-preview-new-tab]');
  await newTabBtn.onclick();
  assert.equal(h.openedUrls.length, 1);
  assert.equal(h.openedUrls[0].url, '/app-preview/_cand/dc_v2/_auth?code=otc_2');

  // Reset must call /reset then re-launch fresh code (otc_3)
  const resetBtn = h.previewHost.querySelector('[data-preview-reset]');
  await resetBtn.onclick();
  assert.ok(h.calls.some(c => c.path === '/api/webuddy/preview/candidates/dc_v2/reset' && c.method === 'POST'));
  assert.match(h.previewHost.innerHTML, /code=otc_3/);

  // Stop must call /stop and hide panel
  const stopBtn = h.previewHost.querySelector('[data-preview-stop]');
  await stopBtn.onclick();
  assert.ok(h.calls.some(c => c.path === '/api/webuddy/preview/candidates/dc_v2/stop' && c.method === 'POST'));
  assert.equal(h.previewHost.hidden, true);
});

test('handles queued preview, offline cache error truthfully, rejects unsafe redirect URLs, and hides stale V1 preview on V2', async () => {
  const candV1 = {
    id: 'dc_v1', versionLabel: 'V1', round: 1, latestStage: 'ready_for_acceptance',
    verificationStatus: 'passed', evidenceComplete: true, isCurrent: true,
    frozenCommitSha: '1111aaaa2222bbbb', frozenTreeSha: 'aaaa1111bbbb2222',
  };
  const detail = makeWExamDetail({ candidates: [candV1], currentCandidate: candV1 });
  let mode = 'queued';
  const h = createPreviewHarness(detail, async (path) => {
    if (path.endsWith('/launch')) {
      if (mode === 'queued') {
        return { ok: true, state: 'queued', queued: true, queuePosition: 2, message: '已有活跃预览，排队第 2 位' };
      }
      if (mode === 'error') {
        const e = new Error('离线 Docker 隔离预览缺少预构建的隔离依赖缓存 node_modules');
        e.status = 400;
        throw e;
      }
      return { ok: true, state: 'running', authBootstrapUrl: '/app-preview/_cand/dc_v1/_auth?code=v1code' };
    }
    return {};
  });

  // Safe URL validation rejects external / javascript URLs
  assert.equal(h.collabSafePreviewAuthUrl('https://evil.example/_auth?code=1'), '');
  assert.equal(h.collabSafePreviewAuthUrl('javascript:alert(1)'), '');
  assert.equal(h.collabSafePreviewAuthUrl('/app-preview/_cand/dc_v1/_auth?code=abc'), '/app-preview/_cand/dc_v1/_auth?code=abc');

  h.collabRenderProgress(detail);
  await h.resultHost.querySelector('[data-launch-preview]').onclick();
  assert.match(h.previewHost.innerHTML, /已排队第 2 位/);

  mode = 'error';
  await h.previewHost.querySelector('[data-preview-refresh]').onclick();
  assert.match(h.previewHost.innerHTML, /隔离体验暂不可用/);
  assert.match(h.previewHost.innerHTML, /缺少预构建的隔离依赖缓存 node_modules/);

  mode = 'running';
  await h.previewHost.querySelector('[data-preview-refresh]').onclick();
  assert.match(h.previewHost.innerHTML, /code=v1code/);

  // Advance topic to V2 -> V1 preview panel MUST automatically hide so V1 is never confused for V2
  const candV2 = {
    id: 'dc_v2', versionLabel: 'V2', round: 2, latestStage: 'ready_for_acceptance',
    verificationStatus: 'passed', evidenceComplete: true, isCurrent: true,
    frozenCommitSha: '9999ffff8888eeee', frozenTreeSha: 'ffff9999eeee8888',
  };
  const detailV2 = makeWExamDetail({ candidates: [{ ...candV1, latestStage: 'returned' }, candV2], currentCandidate: candV2 });
  h.collabUI.detail = detailV2;
  h.collabRenderProgress(detailV2);
  assert.equal(h.previewHost.hidden, true);
});
