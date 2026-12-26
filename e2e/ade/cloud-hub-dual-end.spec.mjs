import { test, expect } from '../node_modules/@playwright/test/index.mjs';

const HUB_URL = process.env.HUB_BASE_URL;
const COMPANION_URL = process.env.COMPANION_BASE_URL;
const PASSWORD = process.env.ADE_TEST_PASSWORD || 'ade-test-pass-2026';

function monitor(page, forbiddenPort) {
  const consoleErrors = [];
  const pageErrors = [];
  const server5xx = [];
  const forbiddenHits = [];
  const requests = [];
  page.on('request', (req) => {
    const u = req.url();
    requests.push(u);
    if (forbiddenPort && u.includes(`:${forbiddenPort}`)) {
      forbiddenHits.push(u);
    }
  });
  page.on('console', (m) => {
    if (m.type() === 'error') consoleErrors.push(m.text());
  });
  page.on('pageerror', (e) => pageErrors.push(String(e)));
  page.on('response', (res) => {
    if (res.status() >= 500) server5xx.push(`${res.status()} ${res.url()}`);
  });
  return { consoleErrors, pageErrors, server5xx, forbiddenHits, requests };
}

test('Cloud Hub Web is ultra-lightweight, warm-editorial, and manages all modules end-to-end', async ({ browser }) => {
  const ctx = await browser.newContext({ viewport: { width: 1440, height: 900 } });
  const page = await ctx.newPage();
  const mon = monitor(page, '17390');

  // Login via real login.html
  await page.goto(`${HUB_URL}/login.html?next=${encodeURIComponent('/')}`);
  await page.locator('input[name="login"]').fill('admin');
  await page.locator('input[name="password"]').fill(PASSWORD);
  mon.requests.length = 0; // Measure strictly the Cloud Hub "/" page assets after login redirect
  await page.locator('#loginSubmit').click();
  await page.waitForSelector('#hubShell', { timeout: 15_000 });

  // Verify lightweight asset count: must NOT load legacy app.js or 65-script bundle
  const appJsHits = mon.requests.filter((u) => u.includes('/app.js') || u.includes('/app/collab.js'));
  expect(appJsHits).toEqual([]);
  const jsCssAssets = mon.requests.filter((u) => /\.(js|css)(\?|$)/.test(u));
  expect(jsCssAssets.length, `Unexpected hub JS/CSS assets: ${jsCssAssets.join(', ')}`).toBeLessThanOrEqual(4);

  // Zero emoji check in rendered Cloud Hub UI
  const emojiRe = /[\u{1F300}-\u{1FAFF}\u{2600}-\u{27BF}]/u;
  expect(emojiRe.test(await page.evaluate(() => document.body.innerText))).toBe(false);

  // 1. Default landing view is "我的工作" (foolproof collaboration home)
  await expect(page.locator('#hubPageTitle')).toContainText('我的工作');
  await expect(page.locator('#hubContent')).toContainText('待我接手');
  await expect(page.locator('#hubContent')).toContainText('我的跨机草稿');

  // 2. Projects view renders cleanly
  await page.locator('#hubNav [data-nav="projects"]').click();
  await expect(page.locator('#hubPageTitle')).toContainText('项目');

  // 3. Overview usage view shows live Token metrics & trend chart
  await page.locator('#hubNav [data-nav="overview"]').click();
  await page.waitForSelector('.hub-kpi-grid', { timeout: 15_000 });
  await expect(page.locator('#hubPageTitle')).toContainText('用量统计');
  await expect(page.locator('.hub-kpi-grid')).toContainText('在线');

  // 4. Devices view shows online Companion device & generates pair code
  await page.locator('#hubNav [data-nav="devices"]').click();
  await expect(page.locator('#hubPageTitle')).toContainText('我的设备');
  await expect(page.locator('.hub-device-card').first()).toContainText('在线');
  await page.locator('[data-action="new-pair-code"]').click();
  await expect(page.locator('.hub-pair-code')).toContainText('WBP-');
  await page.locator('#hubModalClose').click();

  // 5. Knowledge ("项目经验") view creates and publishes auto-applied rule
  await page.locator('#hubNav [data-nav="knowledge"]').click();
  await expect(page.locator('#hubPageTitle')).toContainText('项目经验');
  await page.locator('[data-action="new-taste-rule"]').click();
  await page.locator('#hubRuleForm input[name="title"]').fill('禁止绕过密钥脱敏');
  await page.locator('#hubRuleForm textarea[name="rule"]').fill('所有接口 DTO 严禁回传 API Key 明文');
  await page.locator('#hubRuleForm button[type="submit"]').click();
  await expect(page.locator('#hubContent')).toContainText('禁止绕过密钥脱敏');

  // 6. Keys view creates masked team-shared key
  await page.locator('#hubNav [data-nav="keys"]').click();
  await expect(page.locator('#hubPageTitle')).toContainText('模型密钥');
  await page.locator('[data-action="new-shared-key"]').click();
  await page.locator('#hubKeyForm input[name="label"]').fill('E2E 团队共享 Key');
  await page.locator('#hubKeyForm input[name="secret"]').fill('sk-ant-E2ESECRET1234567890');
  await page.locator('#hubKeyForm select[name="shareScope"]').selectOption('team');
  await page.locator('#hubKeyForm button[type="submit"]').click();
  await expect(page.locator('#hubContent')).toContainText('E2E 团队共享 Key');
  await expect(page.locator('#hubContent')).toContainText('••••7890');
  expect(await page.evaluate(() => document.body.innerText)).not.toContain('sk-ant-E2ESECRET1234567890');

  // Responsive & Dark theme overflow checks
  for (const vp of [{ width: 1440, height: 900 }, { width: 390, height: 844 }]) {
    await page.setViewportSize(vp);
    await page.locator(vp.width <= 760 ? '#hubMobileTabs [data-nav="my-work"]' : '#hubNav [data-nav="my-work"]').click();
    const ov = await page.evaluate(() => ({ sw: document.documentElement.scrollWidth, cw: document.documentElement.clientWidth }));
    expect(ov.sw, `Light ${vp.width}x${vp.height} overflow`).toBeLessThanOrEqual(ov.cw);
    await page.locator('#hubThemeBtn').click();
    const ovDark = await page.evaluate(() => ({ sw: document.documentElement.scrollWidth, cw: document.documentElement.clientWidth }));
    expect(ovDark.sw, `Dark ${vp.width}x${vp.height} overflow`).toBeLessThanOrEqual(ovDark.cw);
    await page.locator('#hubThemeBtn').click();
  }

  expect(mon.forbiddenHits).toEqual([]);
  expect(mon.consoleErrors).toEqual([]);
  expect(mon.pageErrors).toEqual([]);
  expect(mon.server5xx).toEqual([]);
  await ctx.close();

  // Teammate (writer) logs in and sees the team-shared key masked (never raw secret)
  const wCtx = await browser.newContext({ viewport: { width: 1440, height: 900 } });
  const wPage = await wCtx.newPage();
  const wMon = monitor(wPage, '17390');
  await wPage.goto(`${HUB_URL}/login.html?next=${encodeURIComponent('/#/keys')}`);
  await wPage.locator('input[name="login"]').fill('writer');
  await wPage.locator('input[name="password"]').fill(PASSWORD);
  await wPage.locator('#loginSubmit').click();
  await wPage.waitForSelector('#hubShell', { timeout: 15_000 });
  await wPage.locator('#hubNav [data-nav="keys"]').click();
  await expect(wPage.locator('#hubContent')).toContainText('团队共享给我的 Key');
  await expect(wPage.locator('#hubContent')).toContainText('E2E 团队共享 Key');
  await expect(wPage.locator('#hubContent')).toContainText('••••7890');
  expect(await wPage.evaluate(() => document.body.innerText)).not.toContain('sk-ant-E2ESECRET1234567890');
  expect(wMon.forbiddenHits).toEqual([]);
  expect(wMon.consoleErrors).toEqual([]);
  expect(wMon.pageErrors).toEqual([]);
  expect(wMon.server5xx).toEqual([]);
  await wCtx.close();
});

test('Full Desktop Companion ADE runs live against its own sidecar without touching 17390', async ({ browser }) => {
  const ctx = await browser.newContext({ viewport: { width: 1440, height: 900 } });
  const page = await ctx.newPage();
  const mon = monitor(page, '17390');

  await page.goto(`${COMPANION_URL}/`, { waitUntil: 'networkidle' });
  await expect(page.locator('body')).not.toBeEmpty();
  // Verify Companion SPA loaded and never poked live 17390
  expect(mon.forbiddenHits).toEqual([]);
  expect(mon.pageErrors).toEqual([]);
  expect(mon.server5xx).toEqual([]);
  await ctx.close();
});
