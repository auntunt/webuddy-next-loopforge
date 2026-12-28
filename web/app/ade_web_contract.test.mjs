import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { execFileSync } from 'node:child_process';
import vm from 'node:vm';
import { fileURLToPath } from 'node:url';

const adeFile = new URL('./ade-workitems.js', import.meta.url);
const collabFile = new URL('./collab.js', import.meta.url);
const adeSource = readFileSync(adeFile, 'utf8');
const collabSource = readFileSync(collabFile, 'utf8');

test('ADE and collaboration scripts parse independently', () => {
  for (const file of [adeFile, collabFile]) execFileSync(process.execPath, ['--check', fileURLToPath(file)]);
});

const topic = { id: 'wi/1', status: 'open', title: '核对交付' };
const candidate = { id: 'cand #2', round: 2 };
const launchPath = '/api/v1/work-items/wi%2F1/candidates/cand%20%232/preview/launch';
const auth = '/app-preview/_cand/wi_1/_auth?code=one_time_123';
const external = 'https://preview.example/launch?code=panel';
const panel = { authBootstrapUrl: auth, externalLaunchUrl: external, originIsolated: true };
const unsafe = [
  'javascript:alert(1)', 'data:text/html,<script>alert(1)</script>', 'vbscript:foo',
  'file:///tmp/test', '//evil.example/x', '/\\evil.example', 'https://', 'http:example.com',
  'https:///example.com', 'https://[broken', 'http://host:99999', 'not-a-url',
  'https://example.com/a b', 'https://example.com/a\tb', 'https://example.com/a\u0000b',
];

// Keep only the controls under test. Replacing innerHTML also replaces the iframe.
function previewHost() {
  let html = '';
  const nodes = new Map();
  return {
    get innerHTML() { return html; },
    set innerHTML(value) {
      html = value;
      nodes.clear();
      for (const attr of ['data-preview-new-tab', 'data-preview-stop', 'data-preview-iframe']) {
        if (html.includes(attr)) nodes.set('[' + attr + ']', {});
      }
      for (const id of ['adeLaunchPreviewBtn', 'adeOpenPreviewNewWindowBtn']) {
        if (html.includes('id="' + id + '"')) {
          nodes.set('#' + id, { addEventListener(event, fn) { this['on' + event] = fn; } });
        }
      }
    },
    querySelector: selector => nodes.get(selector) || null,
    querySelectorAll: selector => selector === 'button' ? [...nodes.values()].filter(n => n.onclick) : [],
    async click(selector) {
      const button = nodes.get(selector);
      assert.ok(button?.onclick && !button.disabled, selector);
      await button.onclick();
    },
  };
}

function harness(source) {
  const host = previewHost();
  const calls = [], opened = [], toasts = [];
  const ctx = vm.createContext({
    URL, state: { currentUser: { id: 9 }, data: {} },
    location: { href: 'https://app.example/work' },
    $: selector => selector === '#ctCandidatePreview' ? host : null,
    escapeHTML: value => String(value ?? '').replaceAll('&', '&amp;').replaceAll('<', '&lt;').replaceAll('"', '&quot;'),
    open: (...args) => opened.push(args),
    toast: (message, kind) => toasts.push({ message, kind }),
    api: async (path, { method, body }) => {
      calls.push({ path, method, body: JSON.parse(body) });
      if (ctx.response instanceof Error) throw ctx.response;
      return ctx.response;
    },
  });
  ctx.window = ctx;
  vm.runInContext(source, ctx);
  return { host, ctx, calls, opened, toasts };
}

function adeHarness() {
  const h = harness(adeSource);
  const ade = h.ctx.WebuddyADE;
  const render = (workItem = topic, subtasks = []) => {
    ade.state.items = [workItem];
    ade.state.sheet = { workItem, currentCandidate: candidate, subtasks };
    ade.renderFocusWorkspace(h.host);
    return h.host.innerHTML;
  };
  return { ...h, state: ade.state, render };
}

test('ADE renders authoritative state and local dispatch time in both card and focus header', () => {
  const { render } = adeHarness();
  const viewState = {
    stage: 'running', displayLabel: '  后台执行  ', tone: 'active', nextActor: '执行人甲',
    isRunning: true, lastDispatchedAt: '2026-12-08T14:05:00+08:00',
  };
  const html = render({ ...topic, deliveryStage: 'returned', viewState }, [
    { id: 'sub', status: 'open', viewState: { stage: 'returned', tone: 'urgent', displayLabel: '子项退回' } },
  ]);
  const card = html.match(/data-ade-wi-select="wi\/1">([\s\S]*?)<\/button>/)[1];
  const header = html.match(/class="ade-card-head">([\s\S]*?)<h2 class="ade-focus-title"/)[1];
  const date = new Date(viewState.lastDispatchedAt);
  const [month, day, hour, minute] = [date.getMonth() + 1, date.getDate(), date.getHours(), date.getMinutes()]
    .map(n => String(n).padStart(2, '0'));
  for (const section of [card, header]) {
    assert.match(section, /data-tone="info"[^>]*><span class="hui-badge-label">(?:待交付 · )?后台执行<\/span>/);
    assert.ok(section.includes(`最近派发 ${month}-${day} ${hour}:${minute}`));
  }
  assert.match(card, /执行人甲 正在执行/);
  assert.match(html, /进行中 · Active/);
  assert.match(html, /data-tone="error"[^>]*><span class="hui-badge-label">子项退回/);
  const paused = render({ ...topic, activeRunId: 'stale', viewState: {
    ...viewState, displayLabel: '讨论中', isRunning: false, lastDispatchedAt: '',
  } });
  assert.match(paused, /讨论中 · 下一步由 执行人甲 处理/);
  assert.doesNotMatch(paused, /正在执行|正在运行|最近派发/);
});

test('ADE groups by tone, stage and user, with legacy labels and gaps when viewState is missing', () => {
  const { render } = adeHarness();
  const cases = [
    [{ stage: 'running', tone: 'done' }, 'success', 'Completed'],
    [{ stage: 'running', tone: 'urgent', displayLabel: '需要你回答' }, 'warn', 'For Me'],
    [{ stage: 'returned', tone: 'urgent' }, 'error', 'For Me'],
    [{ stage: 'not_started', tone: 'draft' }, 'neutral', 'Active'],
    [{ stage: 'deployed' }, 'success', 'Completed'],
    [{ stage: 'awaiting_signoff', displayLabel: '  ' }, 'warn', 'For Me'],
  ];
  for (const [viewState, tone, group] of cases) {
    const list = render({ ...topic, viewState }).split('</aside>')[0];
    assert.ok(list.includes('data-tone="' + tone + '"'), viewState.stage);
    assert.ok(list.includes(' · ' + group), viewState.stage);
    if (viewState.stage === 'awaiting_signoff') assert.match(list, /待业务签收/);
  }
  assert.match(render({ ...topic, status: 'returned', viewState: { tone: 'urgent', stage: 'running' } }),
    /data-tone="error"[^>]*><span class="hui-badge-label">待交付/);
  assert.match(render({ ...topic, status: 'active', viewState: { tone: 'draft', stage: 'not_started' } }),
    /data-tone="neutral"[^>]*><span class="hui-badge-label">待交付/);
  const waiting = render({ ...topic, activeRunId: 'stale', viewState: {
    stage: 'running', tone: 'urgent', displayLabel: '需要你回答', isRunning: false,
    nextActor: '复核人乙', lastDispatchedAt: 'bad-date',
  } });
  assert.match(waiting, /需要你回答 · 复核人乙/);
  assert.doesNotMatch(waiting, /最近派发|Invalid Date|正在执行|正在运行/);
  const legacy = render({ ...topic, deliveryStage: 'awaiting_review' });
  assert.match(legacy, /data-tone="warn".*待独立复核/);
  assert.match(legacy, /待独立复核 \(Writer != Reviewer\)/);
  assert.doesNotMatch(legacy, /最近派发|Invalid Date/);
  assert.match(render({ ...topic, assigneeUserId: 9 }), /待我处理 · For Me/);
  assert.match(render({ ...topic, status: 'archived', signerUserId: 9 }), /已完成 · Completed/);
});

test('ADE preserves the protected link and gates the isolation badge on a valid absolute URL', () => {
  const { state, render, ctx } = adeHarness();
  state.preview = panel;
  ctx.location.href = 'about:blank';
  const html = render();
  assert.ok(html.includes(`href="${auth}" target="_blank" rel="noopener noreferrer"`));
  assert.match(html, /打开受保护预览 ↗<\/a>/);
  assert.match(html, /独立域隔离/);
  assert.match(html, /data-ade-preview-new-window="true">在新窗口打开体验 ↗/);
  state.preview = { ...panel, originIsolated: false };
  assert.doesNotMatch(render(), /独立域隔离/);
  for (const url of [...unsafe, ' https://example.com', 'https://example.com\n', '/a/..//x']) {
    state.preview = { ...panel, running: true, authBootstrapUrl: url, externalLaunchUrl: url };
    assert.doesNotMatch(render(), /打开受保护预览|独立域隔离/, url);
  }
});

function collabHarness() {
  const h = harness(collabSource);
  const { ctx } = h;
  const detail = { topic, entries: [], sheet: { currentCandidate: candidate } };
  vm.runInContext('collabUI', ctx).detail = detail;
  const launch = async response => {
    ctx.response = response;
    await ctx.collabLaunchCandidatePreview(topic, candidate);
  };
  const preview = () => ctx.collabGetCandidatePreviewState(topic.id, candidate.id);
  return { ...h, launch, preview };
}

test('collab validates absolute HTTP(S) URLs without repairing unsafe inputs', () => {
  const { ctx } = collabHarness();
  const safe = ctx.collabSafeExternalPreviewUrl;
  assert.equal(safe('http://localhost:8080/launch'), 'http://localhost:8080/launch');
  assert.equal(safe('HTTPS://PREVIEW.EXAMPLE:443'), 'https://preview.example/');
  for (const url of [...unsafe, undefined, '', auth, '//evil.com', ' ' + external, external + '\n']) {
    assert.equal(safe(url), '', String(url));
  }
});

test('collab checks the page protocol before opening a relative bootstrap URL', async () => {
  const { ctx, host, launch, opened, preview, toasts } = collabHarness();
  await launch(panel);
  ctx.location.href = 'file:///tmp/app.html';
  ctx.response = { authBootstrapUrl: auth };
  await host.click('[data-preview-new-tab]');
  assert.equal(opened.length, 0);
  assert.equal(toasts.at(-1).kind, 'warn');
  assert.equal(preview().busy, false);
});

test('collab keeps same-origin frames under CSP, rejects untrimmed external URLs, and clears isolation on stop', async () => {
  const { ctx, host, launch, preview } = collabHarness();
  await launch({ ...panel, quickPaths: ['/', '/login'], message: '环境可用' });
  assert.equal(preview().state, 'running');
  assert.equal(preview().originIsolated, true);
  assert.equal(preview().externalLaunchUrl, external);
  assert.match(host.innerHTML, /独立域隔离/);
  assert.match(host.innerHTML, /data-preview-new-tab[^>]*>在新窗口打开体验 ↗/);
  assert.match(host.innerHTML, /data-preview-reset/);
  assert.match(host.innerHTML, /data-preview-path="\/login"/);
  assert.match(host.innerHTML, /ct-preview-notice">环境可用/);
  assert.ok(host.innerHTML.includes(`src="${auth}"`), 'iframe must stay same-origin under platform frame-src CSP');
  assert.match(host.innerHTML, /referrerpolicy="same-origin"/);
  assert.doesNotMatch(host.innerHTML, /src="https:\/\/preview\.example/);
  const update = patch => {
    ctx.collabSetCandidatePreviewState(topic.id, candidate.id, patch);
    ctx.collabRenderCandidatePreview({ topic }, { candidate });
  };
  update({ authBootstrapUrl: auth + '2' });
  assert.ok(host.innerHTML.includes(`src="${auth}2"`));
  update({ originIsolated: false });
  assert.doesNotMatch(host.innerHTML, /独立域隔离/);
  assert.ok(host.innerHTML.includes(`src="${auth}2"`));
  // External-only response must NOT render a CSP-blocked cross-origin iframe.
  await launch({ originIsolated: true, externalLaunchUrl: external, quickPaths: ['/', '/login'], message: '仅新窗口' });
  assert.equal(preview().originIsolated, true);
  assert.equal(preview().externalLaunchUrl, external);
  assert.match(host.innerHTML, /独立域隔离/);
  assert.match(host.innerHTML, /data-preview-new-tab[^>]*>在新窗口打开体验 ↗/);
  assert.match(host.innerHTML, /ct-preview-notice">仅新窗口/);
  assert.doesNotMatch(host.innerHTML, /<iframe|data-preview-reset|data-preview-path/);
  for (const patch of [
    { originIsolated: false },
    { externalLaunchUrl: undefined },
    { externalLaunchUrl: 'javascript:foo' },
    { externalLaunchUrl: ' ' + external },
    { externalLaunchUrl: external + '\n' },
  ]) {
    await launch({ ...panel, ...patch });
    assert.equal(preview().originIsolated, false);
    assert.equal(preview().externalLaunchUrl, patch.originIsolated === false ? external : '');
    assert.ok(host.innerHTML.includes(`src="${auth}"`));
    assert.match(host.innerHTML, /referrerpolicy="same-origin"/);
    assert.doesNotMatch(host.innerHTML, /独立域隔离|preview\.example/);
  }
  await launch(panel);
  await host.click('[data-preview-stop]');
  assert.equal(preview().externalLaunchUrl, '');
  assert.equal(preview().originIsolated, false);
  assert.equal(preview().authBootstrapUrl, '');
  assert.equal(host.hidden, true);
});

for (const app of ['ADE', 'collab']) {
  test(`${app} new window always requests a fresh code, fails closed and preserves the panel`, async () => {
    const ade = app === 'ADE';
    const h = ade ? adeHarness() : collabHarness();
    const { ctx, host, calls, opened, toasts } = h;
    const popups = [];
    const events = [];
    if (ade) {
      const origApi = ctx.api;
      ctx.api = async (...args) => {
        events.push('api');
        return origApi(...args);
      };
      ctx.open = (...args) => {
        events.push('open');
        opened.push(args);
        if (ctx.blockPopup) return null;
        const headNodes = [];
        const popup = {
          opener: ctx,
          closed: false,
          replaced: [],
          headNodes,
          document: {
            createElement: tag => ({ tag }),
            head: { appendChild: node => headNodes.push(node) },
          },
          location: { replace: url => popup.replaced.push(url) },
          close() { popup.closed = true; },
        };
        popups.push(popup);
        return popup;
      };
      h.render();
      ctx.response = panel;
      await host.click('#adeLaunchPreviewBtn');
    } else {
      await h.launch(panel);
    }
    const frame = host.querySelector('[data-preview-iframe]');
    if (!ade) assert.ok(frame);
    const click = async response => {
      events.length = 0;
      ctx.response = response;
      const before = calls.length;
      await host.click(ade ? '#adeOpenPreviewNewWindowBtn' : '[data-preview-new-tab]');
      assert.equal(calls.length, before + 1);
      const { path, method, body } = calls.at(-1);
      assert.equal(path, launchPath);
      assert.equal(method, 'POST');
      if (ade) {
        assert.deepEqual(body, {});
        assert.deepEqual(events.slice(0, 2), ['open', 'api'], 'popup must open synchronously before launch POST');
        assert.equal(popups.at(-1).opener, null);
        assert.deepEqual(popups.at(-1).headNodes, [{ tag: 'meta', name: 'referrer', content: 'no-referrer' }]);
      } else {
        assert.equal(body.topicId, topic.id);
      }
      const current = ade ? h.state.preview : h.preview();
      assert.equal(current.authBootstrapUrl, auth);
      assert.equal(current.externalLaunchUrl, external);
      if (!ade) {
        assert.equal(current.busy, false);
        assert.equal(host.querySelector('[data-preview-iframe]'), frame);
      }
    };

    const freshAuth = auth.replace('one_time_123', 'fresh');
    await click({ externalLaunchUrl: 'HTTPS://PREVIEW.EXAMPLE:443/launch?code=new', authBootstrapUrl: freshAuth });
    await click({ externalLaunchUrl: 'http://localhost:8080/launch?code=new2' });
    await click({ authBootstrapUrl: freshAuth });
    if (ade) {
      assert.deepEqual(opened.slice(0, 3), [
        ['about:blank', '_blank'],
        ['about:blank', '_blank'],
        ['about:blank', '_blank'],
      ]);
      assert.deepEqual(popups.map(p => ({ replaced: p.replaced, closed: p.closed })), [
        { replaced: ['https://preview.example/launch?code=new'], closed: false },
        { replaced: ['http://localhost:8080/launch?code=new2'], closed: false },
        { replaced: [freshAuth], closed: false },
      ]);
    } else {
      assert.deepEqual(opened, [
        ['https://preview.example/launch?code=new', '_blank', 'noopener,noreferrer'],
        ['http://localhost:8080/launch?code=new2', '_blank', 'noopener,noreferrer'],
        [freshAuth, '_blank', 'noopener,noreferrer'],
      ]);
    }
    for (const response of [
      ...unsafe.map(externalLaunchUrl => ({ externalLaunchUrl, authBootstrapUrl: freshAuth })),
      { externalLaunchUrl: ' ' + external, authBootstrapUrl: freshAuth },
      { externalLaunchUrl: external + '\n', authBootstrapUrl: freshAuth },
      { externalLaunchUrl: freshAuth, authBootstrapUrl: freshAuth },
      { authBootstrapUrl: 'javascript:alert(1)' },
      { state: 'queued', externalLaunchUrl: external },
      { queued: true, authBootstrapUrl: freshAuth },
      new Error('launch unavailable'),
    ]) {
      const count = toasts.length;
      const openCount = opened.length;
      await click(response);
      if (ade) {
        assert.equal(popups.at(-1).closed, true, JSON.stringify(response));
        assert.deepEqual(popups.at(-1).replaced, [], JSON.stringify(response));
      } else {
        assert.equal(opened.length, openCount, JSON.stringify(response));
      }
      assert.equal(toasts.length, count + 1);
      assert.equal(toasts.at(-1).kind, ade && !response.queued && !response.state ? 'err' : 'warn');
    }
    const retry = auth.replace('one_time_123', 'retry');
    await click({ externalLaunchUrl: '', authBootstrapUrl: retry });
    if (ade) {
      assert.equal(popups.at(-1).closed, false);
      assert.deepEqual(popups.at(-1).replaced, [retry]);
    } else {
      assert.deepEqual(opened.at(-1), [retry, '_blank', 'noopener,noreferrer']);
    }
    if (ade) {
      ctx.blockPopup = true;
      const callsBefore = calls.length;
      const toastsBefore = toasts.length;
      await host.click('#adeOpenPreviewNewWindowBtn');
      assert.equal(calls.length, callsBefore, 'blocked popup must not fire a wasted launch request');
      assert.equal(toasts.length, toastsBefore + 1);
      assert.equal(toasts.at(-1).kind, 'warn');
    }
  });
}
