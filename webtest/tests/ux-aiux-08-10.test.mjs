import test from 'node:test';
import assert from 'node:assert/strict';
import { readFile } from 'node:fs/promises';
import { JSDOM } from 'jsdom';

test('AIUX 10: autotest.js create modal has dialog ARIA, label/for bindings, Escape close, focus restore, and keyboard-selectable list items', async () => {
  const src = await readFile(new URL('../../web/app/autotest.js', import.meta.url), 'utf8');
  const dom = new JSDOM('<!doctype html><html><head></head><body><div id="autotestRoot"></div></body></html>', {
    url: 'http://localhost/',
    runScripts: 'dangerously',
  });
  const { window } = dom;
  const { document } = window;
  window.state = { projectFilter: 'proj-1' };
  window.fetch = async (url) => {
    if (String(url).includes('/api/webuddy/autotest/overview')) {
      return {
        ok: true,
        status: 200,
        json: async () => ({
          chromeAvailable: true,
          metrics: { totalCases: 2, zeroTokenRuns: 1, passRate: 100, healedRuns: 0, precedentsCount: 0 },
          cases: [
            { id: 'c1', title: '结算基线', baseUrl: 'http://example.com', currentRevision: 1, lastStatus: 'passed', steps: [] },
            { id: 'c2', title: '审批基线', baseUrl: 'http://example.com', currentRevision: 1, lastStatus: 'passed', steps: [] },
          ],
          recentRuns: [],
          precedents: [],
        }),
      };
    }
    return { ok: true, status: 200, json: async () => ({}) };
  };

  window.eval(src);
  window.loadAutoTestView();
  await new Promise(r => setTimeout(r, 30));

  // Keyboard-selectable case list items
  const items = [...document.querySelectorAll('.wb-at-item')];
  assert.equal(items.length, 2);
  assert.equal(items[0].getAttribute('tabindex'), '0');
  assert.equal(items[0].getAttribute('role'), 'button');
  items[1].dispatchEvent(new window.KeyboardEvent('keydown', { key: 'Enter', bubbles: true }));
  assert.equal(document.querySelectorAll('.wb-at-item')[1].getAttribute('aria-pressed'), 'true');

  // Open create modal -> ARIA dialog, labels paired with ids, first input focused
  document.querySelector('#wbAtOpenCreateBtn').click();
  const dialog = document.querySelector('[role="dialog"]');
  assert.ok(dialog, 'create modal must have role="dialog"');
  assert.equal(dialog.getAttribute('aria-modal'), 'true');
  assert.equal(dialog.getAttribute('aria-labelledby'), 'wbAtCreateModalTitle');
  assert.ok(document.querySelector('#wbAtCreateModalTitle'));
  assert.equal(document.activeElement?.id, 'wbAtTitle', 'opening modal must focus first input');

  for (const id of ['wbAtTitle', 'wbAtBaseUrl', 'wbAtPreconditionUrl', 'wbAtNaturalReq', 'wbAtToggleSteps']) {
    assert.ok(document.querySelector(`label[for="${id}"]`), `label[for="${id}"] must exist`);
    assert.ok(document.querySelector(`#${id}`), `#${id} must exist`);
  }

  // Enter values, toggle advanced steps -> values preserved and textarea focused
  const titleEl = document.querySelector('#wbAtTitle');
  titleEl.value = '登录回归';
  titleEl.dispatchEvent(new window.Event('input', { bubbles: true }));
  const toggle = document.querySelector('#wbAtToggleSteps');
  toggle.checked = true;
  toggle.dispatchEvent(new window.Event('change', { bubbles: true }));
  assert.equal(document.querySelector('#wbAtTitle').value, '登录回归', 'draft title must survive advanced toggle');
  assert.equal(document.activeElement?.id, 'wbAtCustomSteps', 'enabling advanced steps should focus custom steps textarea');

  // Escape closes modal and restores focus to trigger button
  document.querySelector('#wbAtModalMask').dispatchEvent(new window.KeyboardEvent('keydown', { key: 'Escape', bubbles: true }));
  assert.equal(document.querySelector('[role="dialog"]'), null, 'Escape must close create modal');
  assert.equal(document.activeElement?.id, 'wbAtOpenCreateBtn', 'closing modal must restore focus to trigger button');
  dom.window.close();
});

test('AIUX 08: floating live bar aggregates SOP runs, uses dark-safe theme tokens, and filters dismissedDone inside expanded panel', async () => {
  const src = await readFile(new URL('../../web/app/webuddy-floating.js', import.meta.url), 'utf8');
  const dom = new JSDOM('<!doctype html><html><head></head><body></body></html>', {
    url: 'http://localhost/',
    runScripts: 'dangerously',
  });
  const { window } = dom;
  const { document } = window;
  window.setInterval = () => 0;
  window.setTimeout = () => 0;
  window.fetch = async (url) => {
    const u = String(url);
    if (u.includes('/api/webuddy/tasks/active')) {
      return {
        ok: true,
        status: 200,
        json: async () => ({
          tasks: [
            { id: 't-run', kind: 'kb_update', title: '知识库增量更新', status: 'running', elapsedSec: 12, projectId: 'p1' },
            { id: 't-done', kind: 'kb_update', title: '旧任务已完成', status: 'done', elapsedSec: 0, projectId: 'p1' },
          ],
        }),
      };
    }
    if (u.includes('/api/runs')) {
      return {
        ok: true,
        status: 200,
        json: async () => ([
          { id: 'run-wait-1', status: 'waiting', workflowName: '需求交付 SOP', projectId: 'p1' },
          { id: 'run-ws-1', status: 'waiting', kind: 'workspace', workflowId: 'conversation-workspace', workflowName: 'conversation-workspace', projectId: 'p2' },
        ]),
      };
    }
    return { ok: true, status: 200, json: async () => ({ sessions: [] }) };
  };

  window.eval(src);
  await window.WebuddyFloating.open();
  const panelText = document.querySelector('#wbFloatingDock')?.textContent || '';
  assert.match(panelText, /知识库增量更新/);
  assert.match(panelText, /需求交付 SOP/, 'floating bar must surface waiting SOP runs');
  assert.doesNotMatch(panelText, /conversation-workspace/, 'floating bar must exclude chat workspace runs from waiting approvals');
  assert.match(panelText, /旧任务已完成/);

  // Click clear done while running task is still active -> done item must disappear from expanded panel
  document.querySelector('#wbLiveClearDone').click();
  const afterClear = document.querySelector('#wbFloatingDock')?.textContent || '';
  assert.match(afterClear, /知识库增量更新/);
  assert.doesNotMatch(afterClear, /旧任务已完成/, 'dismissedDone item must be filtered out of expanded panel');

  // Style uses theme variables rather than hardcoded white
  const css = document.querySelector('#wbLiveTaskPillStyle')?.textContent || '';
  assert.match(css, /var\(--hui-surface/);
  assert.match(css, /var\(--hui-canvas/);
  dom.window.close();
});

test('AIUX 08: approvals.js uses honest bypass wording + awaited renderApprovals(), and runs.js preserves human-context textarea across redraws', async () => {
  const approvalsSrc = await readFile(new URL('../../web/app/approvals.js', import.meta.url), 'utf8');
  const runsSrc = await readFile(new URL('../../web/app/runs.js', import.meta.url), 'utf8');

  assert.match(approvalsSrc, /跳过这项检查并继续（例外放行）/);
  const passFn = approvalsSrc.slice(approvalsSrc.indexOf('async function passFailedNode'), approvalsSrc.indexOf('function restoredSOPResumeNode'));
  assert.match(passFn, /await renderApprovals\(\)/);
  assert.doesNotMatch(passFn, /renderApprovals\(true\)/);
  assert.match(runsSrc, /savedHumanContext/);
  assert.match(runsSrc, /textarea\[data-human-context\]/);
});

test('Pstack Scene Skills: sops.js provides 5 scene filters, read-only stage preview, conversational Workbench edit, and 1-click quick run', async () => {
  const sopsSrc = await readFile(new URL('../../web/app/sops.js', import.meta.url), 'utf8');
  assert.match(sopsSrc, /需求澄清定型/);
  assert.match(sopsSrc, /存量功能开发交付/);
  assert.match(sopsSrc, /线上缺陷定位与速修/);
  assert.match(sopsSrc, /架构减法与安全重构/);
  assert.match(sopsSrc, /发版前独立体检/);
  assert.match(sopsSrc, /在工作台口头调整/);
  assert.match(sopsSrc, /用此 Skill 立即执行/);
  assert.match(sopsSrc, /agentflow-chat-skill-prompt/);
});
