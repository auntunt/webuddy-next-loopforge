import assert from 'node:assert/strict';
import test from 'node:test';
import { workItemToCollabTopic } from '../studio/client.ts';
import { isStructuredDispatchEntry, taskState, taskTimeline } from '../studio/state/taskState.ts';
import { taskPresentation } from '../studio/state/taskPresentation.ts';
import {
  resolveExternalPreviewUrl,
  resolvePreviewIframeUrl,
  resolvePreviewLaunchUrl,
} from '../studio/state/studioFocusHelpers.ts';
import { openExternalURL } from './api.ts';

test('only structured AI sessions and metadata-free Studio sessions count as dispatches', () => {
  const session = { kind: 'ai_session', agentName: 'Webuddy Studio' };
  assert.equal(isStructuredDispatchEntry(session), true);
  for (const meta of [
    { kind: 'dispatch' }, { type: 'dispatched' }, { event: 'run.dispatched' },
    { action: 'local_dispatch' }, { dispatch: true }, { dispatched: true },
    { dispatch: { round: 2 } },
    { round: 2, runId: 'run-1', tool: 'codex', requestId: 'req-1' },
    { instanceId: 'loop-1', leaseId: 'lease-1', round: 2, status: 'running' },
  ]) {
    const metaJson = JSON.stringify(meta);
    assert.equal(isStructuredDispatchEntry({ kind: 'ai_session', metaJson }), true, metaJson);
    assert.equal(isStructuredDispatchEntry({ kind: 'comment', metaJson }), false, metaJson);
  }
  for (const metaJson of [
    '{',
    'null',
    '[]',
    '{}',
    '{"event":"progress"}',
    '{"dispatched":false}',
    '{"kind":"status","status":"cancelled","runId":"run-1","round":2,"tool":"codex"}',
    '{"commandId":"cmd-1","status":"applied","runId":"run-1"}',
    '{"source":"fix_receipt","authorName":"alice","commitSha":"abc123"}',
    '{"status":"review","round":2,"runId":"run-1","tool":"codex"}',
    '{"kind":"dispatch","status":"cancelled"}',
    '{"dispatch":true,"commandId":"cmd-1"}',
    '{"round":2,"runId":"run-1"}',
    '{"requestId":"req-1"}',
    '{"executor":"cli"}',
  ]) {
    assert.equal(isStructuredDispatchEntry({ ...session, metaJson }), false, metaJson);
  }
  for (const bodyMarkdown of ['执行项目：example', '已发起第 2 轮', '本机执行器']) {
    assert.equal(isStructuredDispatchEntry({ kind: 'ai_session', summary: '已交给 AI', bodyMarkdown }), false);
  }
});

test('canonical dispatch and entry timestamps supersede only older receipts', () => {
  const first = '2026-12-01T00:00:00Z';
  const second = '2026-12-02T00:00:00Z';
  const third = '2026-12-03T00:00:00Z';
  const fourth = '2026-12-04T00:00:00Z';
  const viewState = { stage: 'running', tone: 'active', lastDispatchedAt: second };
  const topic = workItemToCollabTopic({ status: 'active', activeRound: 2, viewState });
  assert.deepEqual(topic.viewState, viewState);
  const receipt = { kind: 'fix_receipt', createdAt: first, bodyMarkdown: 'Ready' };
  const freshReceipt = { ...receipt, createdAt: third };
  const session = { kind: 'ai_session', metaJson: '{"kind":"dispatch","round":2}', createdAt: third };
  const cancelled = { kind: 'ai_session', metaJson: '{"kind":"status","status":"cancelled","runId":"run-1","round":2}', createdAt: fourth };
  const ack = { kind: 'ai_session', metaJson: '{"commandId":"cmd-1","status":"applied","runId":"run-1"}', createdAt: fourth };
  assert.equal(taskTimeline(topic, [receipt]).dispatch, Date.parse(second));
  assert.equal(taskTimeline(topic, [session, { ...session, createdAt: 'invalid' }]).dispatch, Date.parse(third));
  assert.equal(taskTimeline(topic, [freshReceipt, cancelled, ack]).dispatch, Date.parse(second));
  assert.equal(taskState(topic, { entries: [receipt] }), '讨论中');
  assert.equal(taskState(topic, { entries: [freshReceipt] }), '待验收');
  assert.equal(taskState(topic, { entries: [freshReceipt, cancelled, ack] }), '待验收');
  assert.equal(taskPresentation(topic, { topic, entries: [receipt] }).label, '正在做');
  assert.equal(taskPresentation(topic, { topic, entries: [freshReceipt] }).label, '等你确认');
  const invalid = { ...topic, viewState: { lastDispatchedAt: 'invalid' } };
  assert.equal(taskTimeline(invalid, [session]).dispatch, Date.parse(third));
  assert.equal(taskState(invalid, { entries: [receipt] }), '待验收');
  assert.equal(taskState(invalid, { entries: [receipt, cancelled, ack] }), '待验收');
});

test('server stage supersedes stale topic stage and falls back for missing or unknown values', () => {
  const topic = { status: 'active', deliveryStage: 'returned' };
  for (const stage of [' RUNNING ', 'verifying']) {
    const active = { ...topic, viewState: { stage } };
    assert.equal(taskState(active), '讨论中');
    assert.equal(taskPresentation(active).label, '正在做');
  }
  const running = { ...topic, deliveryStage: 'running' };
  const returned = { ...running, viewState: { stage: ' Returned ' } };
  assert.equal(taskState(returned), '待修改');
  assert.equal(taskPresentation(returned).label, '没有完成');
  for (const viewState of [undefined, {}, { stage: '' }, { stage: '  ' }, { stage: 'future' }, { stage: 1 }]) {
    assert.equal(taskState({ ...topic, viewState }), '待修改');
    assert.equal(taskPresentation({ ...running, viewState }).label, '正在做');
  }
});

test('delivery sheet takes precedence over conflicting server stages', () => {
  for (const stage of ['running', 'returned', 'signed_off', 'merged', 'deployed']) {
    const topic = { status: 'active', viewState: { stage } };
    for (const [deliveryStage, label] of [
      ['tech_ready', '等你确认'], ['business_accepted', '已完成'],
      ['returned', '没有完成'], ['in_verification', '正在做'],
    ]) {
      const detail = { topic, entries: [], deliverySheet: { deliveryStage } };
      assert.equal(taskPresentation(topic, detail).label, label, stage + ' / ' + deliveryStage);
    }
  }
});

test('iframe uses only a running, explicitly isolated absolute HTTP(S) launch or a safe fallback', () => {
  const base = 'http://localhost:9000';
  const externalLaunchUrl = 'https://preview.example.org/auth?code=one';
  const state = { state: 'running', originIsolated: true, externalLaunchUrl };
  const fallback = resolvePreviewLaunchUrl(base, { ...state, authBootstrapUrl: '/auth?code=two' });
  assert.equal(fallback, base + '/auth?code=two');
  assert.equal(resolvePreviewIframeUrl(state, fallback), externalLaunchUrl);
  assert.equal(resolvePreviewIframeUrl(state, ''), externalLaunchUrl);
  assert.equal(resolvePreviewIframeUrl({ ...state, state: 'queued' }, fallback), '');
  for (const originIsolated of [false, undefined, 'true']) {
    assert.equal(resolvePreviewIframeUrl({ ...state, originIsolated }, fallback), fallback);
  }
  for (const unsafe of [
    undefined, '', 42, 'javascript:alert(1)', 'data:text/html,test', 'file:///a',
    '/relative', '//other.example/path', 'https://[', 'http:bad', 'invalid',
  ]) {
    assert.equal(resolvePreviewIframeUrl({ ...state, externalLaunchUrl: unsafe }, fallback), fallback);
    assert.equal(resolvePreviewIframeUrl({ running: true }, unsafe), '');
  }
  for (const authUrl of ['data:text/html,test', 'javascript:alert(1)', 'file:///a', 'https://[', '//other.example']) {
    assert.equal(resolvePreviewLaunchUrl(base, { running: true, authUrl }), '');
  }
  assert.equal(resolvePreviewLaunchUrl('file:///local', { running: true, previewUrl: '/app' }), '');
});

test('external previews prefer the browser URL and allow only HTTP(S)', () => {
  const preview = resolvePreviewLaunchUrl('http://localhost:9000', { running: true, previewUrl: '/app' });
  const external = 'https://preview.example.org/demo';
  assert.equal(resolveExternalPreviewUrl(external, preview), external);
  assert.equal(resolveExternalPreviewUrl(external, ''), external);
  assert.equal(resolveExternalPreviewUrl(42, preview), '');
  assert.equal(resolveExternalPreviewUrl(undefined, preview), 'http://localhost:9000/app');
  assert.equal(resolveExternalPreviewUrl('/external', preview), 'http://localhost:9000/external');
  for (const unsafe of ['javascript:alert(1)', 'data:text/plain,test', 'file:///local', 'https://[', 'invalid']) {
    assert.equal(resolveExternalPreviewUrl(unsafe, preview), '');
    assert.equal(resolveExternalPreviewUrl(undefined, unsafe), '');
  }
});

test('a rejected Wails launch falls back to one isolated browser tab', async () => {
  const original = globalThis.window;
  const calls = [];
  const url = 'https://preview.example.org/demo';
  try {
    globalThis.window = {
      go: { main: { App: { OpenExternalURL: async () => { throw new Error('offline'); } } } },
      open: (...args) => calls.push(args),
    };
    await openExternalURL(url);
    assert.deepEqual(calls, [[url, '_blank', 'noopener,noreferrer']]);
  } finally {
    if (original === undefined) delete globalThis.window;
    else globalThis.window = original;
  }
});
