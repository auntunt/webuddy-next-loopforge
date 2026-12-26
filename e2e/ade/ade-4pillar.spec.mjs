import { test, expect } from '../node_modules/@playwright/test/index.mjs';
import { execFileSync } from 'node:child_process';

const BASE_URL = process.env.ADE_BASE_URL;
const REPO_DIR = process.env.ADE_REPO_DIR;
const PASSWORD = process.env.ADE_TEST_PASSWORD || 'ade-test-pass-2026';

function attachMonitors(page) {
  const consoleErrors = [];
  const pageErrors = [];
  const server5xx = [];
  page.on('console', (msg) => {
    if (msg.type() === 'error') {
      consoleErrors.push(msg.text());
    }
  });
  page.on('pageerror', (err) => {
    pageErrors.push(String(err));
  });
  page.on('response', (res) => {
    if (res.status() >= 500) {
      server5xx.push(`${res.status()} ${res.url()}`);
    }
  });
  return {
    assertClean(label) {
      expect(consoleErrors, `${label} console.error`).toEqual([]);
      expect(pageErrors, `${label} pageerror`).toEqual([]);
      expect(server5xx, `${label} HTTP 5xx`).toEqual([]);
    },
  };
}

async function loginViaUI(page, login, nextPath = '/?view=collab') {
  await page.goto(`${BASE_URL}/login.html?next=${encodeURIComponent(nextPath)}`);
  await page.locator('input[name="login"]').fill(login);
  await page.locator('input[name="password"]').fill(PASSWORD);
  await page.locator('#loginSubmit').click();
  await page.waitForSelector('#collabView.active #adeSmartEntryCard', { timeout: 20_000 });
}

async function assertNoHorizontalOverflow(page, label) {
  await page.evaluate(() => new Promise((resolve) => requestAnimationFrame(() => requestAnimationFrame(resolve))));
  const metrics = await page.evaluate(() => ({
    scrollWidth: document.documentElement.scrollWidth,
    clientWidth: document.documentElement.clientWidth,
  }));
  expect(
    metrics.scrollWidth,
    `${label}: horizontal overflow scrollWidth=${metrics.scrollWidth} > clientWidth=${metrics.clientWidth}`
  ).toBeLessThanOrEqual(metrics.clientWidth);
}

test('Focus Workspace: Smart Entry -> Candidate V1 & Preview -> ABA Review & Signoff -> Read-only VS Code', async ({ browser }) => {
  const commitSha = execFileSync('git', ['-C', REPO_DIR, 'rev-parse', 'HEAD'], { encoding: 'utf8' }).trim();
  const treeSha = execFileSync('git', ['-C', REPO_DIR, 'rev-parse', 'HEAD^{tree}'], { encoding: 'utf8' }).trim();

  // 1. Writer logs in via UI and uses Smart Entry
  const writerCtx = await browser.newContext({ viewport: { width: 1440, height: 900 } });
  const writerPage = await writerCtx.newPage();
  const writerMon = attachMonitors(writerPage);

  await loginViaUI(writerPage, 'writer');
  await writerPage.locator('#adeSmartPolicyToggle').click();
  await expect(writerPage.locator('#adeSmartPolicyDrawer')).toBeVisible();

  // Select reviewer & signer from options loaded from /api/bootstrap
  const roles = await writerPage.evaluate(() => {
    const pick = (selId, matchText) => {
      const sel = document.getElementById(selId);
      if (!sel) return '';
      const opt = [...sel.options].find((o) => o.textContent.includes(matchText));
      return opt ? opt.value : '';
    };
    return {
      reviewerVal: pick('adeSmartReviewer', '独立复核人'),
      signerVal: pick('adeSmartSigner', '业务签收人'),
    };
  });
  expect(roles.reviewerVal).toBeTruthy();
  expect(roles.signerVal).toBeTruthy();
  await writerPage.locator('#adeSmartReviewer').selectOption(roles.reviewerVal);
  await writerPage.locator('#adeSmartSigner').selectOption(roles.signerVal);

  const uniqueTitle = `UI端到端交付验证-${Date.now()}`;
  await writerPage.locator('#adeSmartPrompt').fill(uniqueTitle);
  await writerPage.locator('#adeSmartSubmitBtn').click();

  await expect(writerPage.locator('.ade-focus-title')).toContainText(uniqueTitle);
  const wiId = await writerPage.locator('.ade-focus-pane').getAttribute('data-ade-workitem-id');
  expect(wiId).toBeTruthy();

  // Add subtask & save intent doc (bumps ContextVersion)
  await writerPage.locator('#adeSubtaskTitle').fill('验证子任务-1');
  await writerPage.locator('#adeSubtaskForm button[type="submit"]').click();
  await expect(writerPage.locator('.ade-subtasks-list')).toContainText('验证子任务-1');

  await writerPage.locator('#adeIntentDoc').fill(`${uniqueTitle}\n补充边界条件说明`);
  await writerPage.locator('#adeSaveIntentBtn').click();
  await expect(writerPage.locator('.ade-focus-pane')).toContainText('Ctx v2');

  // Create Candidate V1 bound to real repo TreeSHA via browser authenticated fetch
  const candCreate = await writerPage.evaluate(async ({ wiId, commitSha, treeSha }) => {
    const res = await fetch(`/api/v1/work-items/${encodeURIComponent(wiId)}/candidates`, {
      method: 'POST',
      credentials: 'same-origin',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({
        commitSha,
        treeSha,
        writerKind: 'human',
        writerId: 'writer',
        writerFamily: 'anthropic',
        changedFiles: ['internal/auth/guard.go', 'server.js'],
      }),
    });
    return { status: res.status, data: await res.json() };
  }, { wiId, commitSha, treeSha });
  expect(candCreate.status).toBe(201);

  await writerPage.locator('#adeRefreshStreamBtn').click();
  await expect(writerPage.locator('.ade-candidate-pills')).toContainText('候选版本 V1');
  await expect(writerPage.locator('.ade-sha-pill')).toContainText(treeSha.slice(0, 10));

  // Trigger TMH Impact, Ack BlindSpots (if any), Autotest, AI Review, Isolated Preview
  await writerPage.locator('#adeRefreshTMHBtn').click();
  await writerPage.locator('#adeRunAutoTestBtn').click();
  await expect(writerPage.locator('.ade-focus-pane')).toContainText('passed');
  await writerPage.locator('#adeRunAIReviewBtn').click();
  await expect(writerPage.locator('.ade-focus-pane')).toContainText('AI 审查：pass');

  const ackBtn = writerPage.locator('#adeAckBlindSpotsBtn');
  if (await ackBtn.count()) {
    await ackBtn.click();
    await expect(ackBtn).toHaveCount(0);
  }

  await writerPage.locator('#adeLaunchPreviewBtn').click();
  await expect(writerPage.locator('a', { hasText: '打开受保护预览' })).toBeVisible();
  await writerPage.locator('#adeStopPreviewBtn').click();

  // Open Read-only VS Code popup & verify READ-ONLY banner
  const [vscodePage] = await Promise.all([
    writerPage.waitForEvent('popup'),
    writerPage.locator('#adeOpenVSCodeBtn').click(),
  ]);
  const vscodeMon = attachMonitors(vscodePage);
  await vscodePage.waitForLoadState('domcontentloaded');
  await expect(vscodePage.locator('[data-ade-readonly-banner="1"]')).toBeVisible();
  await expect(vscodePage.locator('[data-ade-readonly-banner="1"]')).toContainText('READ-ONLY SNAPSHOT');
  await vscodePage.close();
  vscodeMon.assertClean('vscode readonly popup');
  writerMon.assertClean('writer focus workspace');
  await writerCtx.close();

  // 2. Reviewer logs in and completes ABA-protected Formal Review
  const revCtx = await browser.newContext({ viewport: { width: 1440, height: 900 } });
  const revPage = await revCtx.newPage();
  const revMon = attachMonitors(revPage);
  await loginViaUI(revPage, 'reviewer');
  await revPage.locator(`[data-ade-wi-select="${wiId}"]`).click();
  await expect(revPage.locator('.ade-focus-pane')).toHaveAttribute('data-ade-workitem-id', wiId);

  await revPage.locator('[data-ade-aba-action="review_approve"]').click();
  await expect(revPage.locator('#adeConfirmModal')).toBeVisible();
  await expect(revPage.locator('.ade-aba-snapshot')).toContainText(treeSha.slice(0, 10));
  await revPage.locator('#adeAbaNote').fill('Playwright UI 独立复核通过');
  await revPage.locator('#adeAbaSubmitBtn').click();
  await expect(revPage.locator('#adeConfirmModal')).toHaveCount(0);
  await expect(revPage.locator('.ade-focus-pane')).toContainText('approved');
  revMon.assertClean('reviewer ABA formal review');
  await revCtx.close();

  // 3. Signer logs in and completes ABA-protected Business Signoff
  const signCtx = await browser.newContext({ viewport: { width: 1440, height: 900 } });
  const signPage = await signCtx.newPage();
  const signMon = attachMonitors(signPage);
  await loginViaUI(signPage, 'signer');
  await signPage.locator(`[data-ade-wi-select="${wiId}"]`).click();
  await expect(signPage.locator('.ade-focus-pane')).toHaveAttribute('data-ade-workitem-id', wiId);

  await signPage.locator('[data-ade-aba-action="signoff_accept"]').click();
  await expect(signPage.locator('#adeConfirmModal')).toBeVisible();
  await signPage.locator('#adeAbaNote').fill('Playwright UI 业务签收通过');
  await signPage.locator('#adeAbaSubmitBtn').click();
  await expect(signPage.locator('#adeConfirmModal')).toHaveCount(0);
  await expect(signPage.locator('.ade-focus-pane')).toContainText('已业务签收');
  signMon.assertClean('signer ABA signoff');
  await signCtx.close();
});

test('Taste Graph, Progressive Governance Disclosure, Light/Dark & Responsive Layout Audit', async ({ browser }) => {
  const ctx = await browser.newContext({ viewport: { width: 1440, height: 900 } });
  const page = await ctx.newPage();
  const mon = attachMonitors(page);

  await loginViaUI(page, 'writer');

  // 1. Toggle Progressive Disclosure into Engineering & Governance + Pro mode
  await page.locator('#adeModeSwitch [data-ade-mode="governance"]').click();
  await expect(page.locator('body')).toHaveClass(/ade-mode-governance/);
  const isSimple = await page.evaluate(() => document.body.classList.contains('wb-simple-mode'));
  if (isSimple) {
    await page.locator('#railModeToggle').click();
  }
  await expect(page.locator('.rail-btn[data-view="issues"]')).toBeVisible();
  await expect(page.locator('.rail-btn[data-view="sops"]')).toBeVisible();
  await expect(page.locator('.rail-btn[data-view="codereview"]')).toBeVisible();
  await expect(page.locator('.rail-btn[data-view="observability"]')).toBeVisible();
  await expect(page.locator('.rail-btn[data-view="platform"]')).toBeVisible();

  // 2. Open KnowledgeBase -> Taste Graph tab, add Taste Atom & publish to KB
  await page.locator('.rail-btn[data-view="knowledgebase"]').click();
  await expect(page.locator('#knowledgebaseView.active')).toBeVisible();
  await page.locator('[data-kb-tab="taste"]').click();
  await expect(page.locator('[data-ade-taste-graph="1"]')).toBeVisible();
  await expect(page.locator('.ade-taste-svg')).toBeVisible();

  await page.locator('#adeTasteTitleInput').fill('禁止在未扫描 TMH 影响面时合并高风险鉴权改动');
  await page.locator('#adeTasteRuleInput').fill('所有 internal/auth/** 路径改动必须先运行 TMH 影响面扫描并认领盲区');
  await page.locator('#adeTasteAtomForm button[type="submit"]').click();
  await expect(page.locator('.ade-taste-atoms')).toContainText('禁止在未扫描 TMH 影响面时合并高风险鉴权改动');

  await page.locator('[data-taste-publish]').first().click();
  await expect(page.locator('.ade-taste-atoms')).toContainText('已入库');

  // 3. Visit all Engineering & Governance views cleanly
  for (const selector of [
    '.rail-btn[data-view="issues"]',
    '.rail-btn[data-view="sops"]',
    '.rail-btn[data-view="codereview"]',
    '.rail-btn[data-jump="runs"]',
    '.rail-btn[data-view="observability"]',
    '.rail-btn[data-view="platform"]',
  ]) {
    await page.locator(selector).click();
    await page.waitForTimeout(250);
  }

  // Visit Autotest view via hash route on legacy Studio shell
  await page.goto(`${BASE_URL}/studio.html#/autotest`);
  await expect(page.locator('#autotestView.active')).toBeVisible();

  // Toggle back to Focus mode
  await page.locator('#adeModeSwitch [data-ade-mode="focus"]').click();
  await expect(page.locator('body')).toHaveClass(/ade-mode-focus/);

  // 4. Responsive & Light/Dark Theme Overflow Audit (1440x900 & 390x844)
  const viewports = [
    { name: 'desktop-1440', width: 1440, height: 900 },
    { name: 'mobile-390', width: 390, height: 844 },
  ];
  const themes = ['light', 'dark'];

  for (const theme of themes) {
    await page.evaluate((targetTheme) => {
      const cur = document.documentElement.dataset.theme;
      if (cur !== targetTheme) {
        document.getElementById('themeToggle')?.click();
      }
    }, theme);
    await expect(page.locator('html')).toHaveAttribute('data-theme', theme);

    for (const vp of viewports) {
      await page.setViewportSize({ width: vp.width, height: vp.height });

      await page.goto(`${BASE_URL}/?view=collab`);
      await expect(page.locator('#collabView.active #adeSmartEntryCard')).toBeVisible();
      await assertNoHorizontalOverflow(page, `${theme} ${vp.name} focus`);

      await page.goto(`${BASE_URL}/studio.html#/knowledgebase`);
      await expect(page.locator('#knowledgebaseView.active')).toBeVisible();
      await page.locator('[data-kb-tab="taste"]').click();
      await expect(page.locator('[data-ade-taste-graph="1"]')).toBeVisible();
      await assertNoHorizontalOverflow(page, `${theme} ${vp.name} taste`);

      await page.goto(`${BASE_URL}/studio.html#/issues`);
      await expect(page.locator('#issuesView.active')).toBeVisible();
      await assertNoHorizontalOverflow(page, `${theme} ${vp.name} issues`);
    }
  }

  mon.assertClean('governance, taste graph & responsive theme audit');
  await ctx.close();
});
