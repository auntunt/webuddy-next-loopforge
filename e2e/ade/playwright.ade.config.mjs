import { defineConfig } from '../node_modules/@playwright/test/index.mjs';

const baseURL = process.env.ADE_BASE_URL || 'http://127.0.0.1:8080';
const outDir = process.env.ADE_PLAYWRIGHT_OUT || '/tmp/ade-playwright-results';

export default defineConfig({
  testDir: '.',
  testMatch: /ade-4pillar\.spec\.mjs$/,
  workers: 1,
  fullyParallel: false,
  timeout: 120_000,
  expect: { timeout: 15_000 },
  retries: 0,
  outputDir: `${outDir}/results`,
  reporter: [['list']],
  use: {
    baseURL,
    viewport: { width: 1440, height: 900 },
    locale: 'zh-CN',
    headless: true,
    screenshot: 'only-on-failure',
    launchOptions: {
      args: ['--no-sandbox'],
    },
  },
});
