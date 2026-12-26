import test from 'node:test';
import assert from 'node:assert/strict';
import { loadApp, settle } from '../lib/load-app.mjs';

test('ADE mode switch toggles Focus and Engineering Governance without removing views', async (t) => {
  const app = await loadApp();
  t.after(app.close);

  const doc = app.document;
  assert.ok(doc.body.classList.contains('ade-mode-focus'), 'should boot into restrained focus delivery mode');

  // Switch to governance via topbar button -> exposes engineering/governance rail buttons
  doc.querySelector('#adeModeSwitch [data-ade-mode="governance"]').click();
  await settle(2);
  assert.ok(doc.body.classList.contains('ade-mode-governance'));
  assert.equal(doc.body.classList.contains('wb-simple-mode'), false);
  assert.equal(doc.querySelector('#adeModeSwitch [data-ade-mode="governance"]').getAttribute('aria-selected'), 'true');

  // Switch back to focus
  doc.querySelector('#adeModeSwitch [data-ade-mode="focus"]').click();
  await settle(2);
  assert.ok(doc.body.classList.contains('ade-mode-focus'));

  // Command palette exposes Focus/Governance/Taste/SmartEntry + Engineering & Governance views
  app.evaluate('openCommandPalette()');
  await settle(2);
  const cmdText = doc.querySelector('#commandResults').textContent;
  assert.match(cmdText, /交付视图/);
  assert.match(cmdText, /工程治理/);
  assert.match(cmdText, /品味图谱/);
  assert.match(cmdText, /CodeReview/);
  assert.match(cmdText, /Autotest/);
  assert.match(cmdText, /知识库与品味图谱/);
  doc.querySelector('#commandSearch').value = '平台';
  app.evaluate('renderCommandResults()');
  await settle(1);
  assert.match(doc.querySelector('#commandResults').textContent, /平台与租户管理/);
});

test('ADE Focus view mounts SmartEntry & WorkItem DeliverySheet via /api/v1/work-items', async (t) => {
  const app = await loadApp({
    routes: [
      {
        method: 'GET',
        path: /^\/api\/v1\/work-items\?/,
        body: {
          items: [{
            id: 'wi_shell_1',
            title: '全链路交付视图联调',
            status: 'reviewing',
            activeRound: 1,
            projectId: 'project-1',
            assigneeName: '林溪',
            reviewerName: '苏宁',
          }],
        },
      },
      {
        method: 'GET',
        path: '/api/v1/work-items/wi_shell_1/delivery-sheet',
        body: {
          workItem: {
            id: 'wi_shell_1',
            title: '全链路交付视图联调',
            intentMarkdown: '验证前后端契约一致',
            status: 'reviewing',
            activeRound: 1,
            contextVersion: 2,
            decisionRevision: 1,
            projectId: 'project-1',
            assigneeName: '林溪',
            reviewerName: '苏宁',
          },
          currentCandidate: {
            id: 'cand_1',
            versionLabel: 'V1',
            treeSha: '998877665544',
            writerId: 'codex',
            reviewerExecutor: 'claude',
            verificationStatus: 'passed',
            evidenceSummary: '验证通过',
          },
          candidates: [],
          entries: [],
          reviews: [],
          signoffs: [],
          subtasks: [],
          traceReplay: [],
          evidence: { blindSpots: [], tmhRiskLevel: 'low' },
          roi: { tokensUsed: 2048, tokenLimit: 50000 },
        },
      },
    ],
  });
  t.after(app.close);

  app.evaluate("switchView('collab')");
  await settle(6);

  const rootHTML = app.document.querySelector('#collabRoot').innerHTML;
  assert.match(rootHTML, /全链路交付视图联调/);
  assert.match(rootHTML, /998877665544/);
  assert.match(rootHTML, /adeSmartPrompt/);
});

test('KnowledgeBase Taste Graph tab renders 6-dimension SVG radar via /api/v1/taste/report', async (t) => {
  const app = await loadApp({
    routes: [
      {
        method: 'GET',
        path: /^\/api\/v1\/taste\/report/,
        body: {
          overallScore: 76,
          dimensions: [
            { id: 'architecture', label: '架构整洁', saturation: 80, status: 'distilled', distilledCount: 3, candidateCount: 4 },
            { id: 'coding_taste', label: '编码品味', saturation: 70, status: 'partial', distilledCount: 2, candidateCount: 3 },
            { id: 'anti_pattern', label: '避坑红线', saturation: 90, status: 'distilled', distilledCount: 4, candidateCount: 4 },
            { id: 'workflow', label: '研发协作', saturation: 75, status: 'partial', distilledCount: 2, candidateCount: 3 },
            { id: 'domain_rule', label: '业务规则', saturation: 85, status: 'distilled', distilledCount: 3, candidateCount: 4 },
            { id: 'tooling', label: '工具链', saturation: 65, status: 'partial', distilledCount: 1, candidateCount: 2 },
          ],
          atoms: [],
        },
      },
    ],
  });
  t.after(app.close);

  app.evaluate("switchView('knowledgebase')");
  await settle(4);
  const tasteBtn = app.document.querySelector('[data-kb-tab="taste"]');
  assert.ok(tasteBtn, 'KB should expose taste graph tab');
  tasteBtn.click();
  await settle(6);

  assert.ok(app.document.querySelector('#wbKbTasteHost svg.ade-taste-svg'), 'Taste Graph SVG should mount inside KB');
});
