import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { dirname, resolve } from 'node:path';
import { fileURLToPath } from 'node:url';
import vm from 'node:vm';
import React from 'react';
import { renderToStaticMarkup } from 'react-dom/server';
import { createServer as createViteServer } from 'vite';
import { openExternalURL } from './api.ts';
import { buildFeishuConnectURL, resolveFeishuDisplayId } from './onboarding.ts';

const __dirname = dirname(fileURLToPath(import.meta.url));
const frontendRoot = resolve(__dirname, '../..');
const repoRoot = resolve(__dirname, '../../../..');

function makeOnboardingStatus(overrides = {}) {
  return {
    teamConnected: true,
    tokenConfigured: true,
    serverUrl: 'https://buddy.example.com',
    user: {
      id: 42,
      loginName: 'alice',
      chineseName: '爱丽丝',
      isGuest: false,
      feishuOpenId: 'ou_a1b2c3d4e5f6',
    },
    team: {
      id: 'team-1',
      name: '示例团队',
      role: 'member',
      memberCount: 5,
    },
    projects: [{ id: 'proj-1', key: 'DEMO', name: 'Demo', runnable: true }],
    deviceOnline: true,
    localExecutionEnabled: false,
    localToolsCount: 0,
    worktreeCount: 0,
    runnableProjectCount: 1,
    ...overrides,
  };
}

test('Desktop helpers: buildFeishuConnectURL & openExternalURL open exact Feishu auto_pair URL', () => {
  assert.equal(
    buildFeishuConnectURL('https://buddy.example.com'),
    'https://buddy.example.com/api/auth/feishu/login?next=%2Fstart%3Fauto_pair%3D1',
  );
  assert.equal(
    buildFeishuConnectURL('  https://buddy.example.com///  '),
    'https://buddy.example.com/api/auth/feishu/login?next=%2Fstart%3Fauto_pair%3D1',
  );
  assert.equal(
    buildFeishuConnectURL('http://127.0.0.1:8080/'),
    'http://127.0.0.1:8080/api/auth/feishu/login?next=%2Fstart%3Fauto_pair%3D1',
  );
  assert.equal(buildFeishuConnectURL(''), null);
  assert.equal(buildFeishuConnectURL('   '), null);
  assert.equal(buildFeishuConnectURL('ftp://buddy.example.com'), null);
  assert.equal(buildFeishuConnectURL('javascript:alert(1)'), null);

  assert.equal(
    resolveFeishuDisplayId({ id: 1, loginName: 'a', feishuOpenId: 'ou_1', feishuUnionId: 'on_2', feishuUserId: 'u_3' }),
    'ou_1',
  );
  assert.equal(
    resolveFeishuDisplayId({ id: 1, loginName: 'a', feishuUnionId: 'on_2', feishuUserId: 'u_3' }),
    'on_2',
  );
  assert.equal(resolveFeishuDisplayId({ id: 1, loginName: 'a', feishuUserId: 'u_3' }), 'u_3');
  assert.equal(resolveFeishuDisplayId({ id: 1, loginName: 'a' }), '');

  const prevWindow = globalThis.window;
  try {
    // 1. Uses Wails App.OpenExternalURL when available
    const wailsCalls = [];
    const windowOpenCalls = [];
    globalThis.window = {
      go: {
        main: {
          App: {
            OpenExternalURL: async (url) => {
              wailsCalls.push(url);
            },
          },
        },
      },
      open: (...args) => {
        windowOpenCalls.push(args);
        return null;
      },
    };
    const expectedUrl = buildFeishuConnectURL('https://buddy.example.com/');
    openExternalURL(expectedUrl);
    assert.deepEqual(wailsCalls, ['https://buddy.example.com/api/auth/feishu/login?next=%2Fstart%3Fauto_pair%3D1']);
    assert.equal(windowOpenCalls.length, 0);

    // 2. Falls back to window.open when Wails bridge is absent
    globalThis.window = {
      open: (...args) => {
        windowOpenCalls.push(args);
        return null;
      },
    };
    openExternalURL(expectedUrl);
    assert.deepEqual(windowOpenCalls, [
      ['https://buddy.example.com/api/auth/feishu/login?next=%2Fstart%3Fauto_pair%3D1', '_blank', 'noopener,noreferrer'],
    ]);
  } finally {
    if (prevWindow === undefined) delete globalThis.window;
    else globalThis.window = prevWindow;
  }
});

test('ConnectTeamModal (SettingsModal): renders Feishu one-click login button, disabled guard, and Feishu ID summary', async () => {
  const vite = await createViteServer({
    root: frontendRoot,
    // SSR only: avoid the build plugins, dependency cache and development sockets.
    configFile: false,
    optimizeDeps: { noDiscovery: true },
    logLevel: 'silent',
    server: { middlewareMode: true, hmr: false, ws: false, watch: null },
    appType: 'custom',
  });
  try {
    const { ConnectTeamModal, SettingsModal } = await vite.ssrLoadModule('/src/components/Modals.tsx');
    assert.equal(ConnectTeamModal, SettingsModal);

    const baseProps = {
      open: true,
      config: { serverUrl: 'https://buddy.example.com/', worktreeRoot: '/tmp/wt', listenAddr: '127.0.0.1:17390', repoPaths: {} },
      tokenConfigured: false,
      onboarding: null,
      onClose: () => {},
      onSave: () => {},
      onInstallProtocol: () => {},
    };

    // 1. Unconnected modal with serverUrl -> Feishu button enabled, no Feishu ID card
    const unconnectedHtml = renderToStaticMarkup(React.createElement(ConnectTeamModal, baseProps));
    const btnTagRe = /<button\b[^>]*data-testid="feishu-login-connect-btn"[^>]*>/;
    const unconnectedBtnTag = unconnectedHtml.match(btnTagRe)?.[0] || '';
    assert.ok(unconnectedBtnTag, 'feishu-login-connect-btn button should render');
    assert.match(unconnectedHtml, /飞书一键登录并连接/);
    assert.doesNotMatch(unconnectedBtnTag, /\sdisabled=""/);
    assert.doesNotMatch(unconnectedHtml, /data-testid="onboarding-feishu-id"/);

    // 2. Empty serverUrl -> Feishu button rendered as disabled
    const emptyServerHtml = renderToStaticMarkup(
      React.createElement(ConnectTeamModal, {
        ...baseProps,
        config: { serverUrl: '', worktreeRoot: '', listenAddr: '127.0.0.1:17390', repoPaths: {} },
      }),
    );
    const emptyBtnTag = emptyServerHtml.match(btnTagRe)?.[0] || '';
    assert.ok(emptyBtnTag, 'feishu-login-connect-btn button should render when serverUrl is empty');
    assert.match(emptyBtnTag, /\sdisabled=""/);

    // 3. Connected modal with feishuOpenId -> displays onboarding-feishu-id clearly
    const connectedHtml = renderToStaticMarkup(
      React.createElement(ConnectTeamModal, {
        ...baseProps,
        tokenConfigured: true,
        onboarding: makeOnboardingStatus(),
      }),
    );
    assert.match(connectedHtml, /data-testid="onboarding-verified-summary"/);
    assert.match(connectedHtml, /data-testid="onboarding-feishu-id"/);
    assert.match(connectedHtml, /飞书 ID：/);
    assert.match(connectedHtml, /ou_a1b2c3d4e5f6/);

    // 4. Connected modal falling back to feishuUnionId when feishuOpenId is absent
    const unionIdHtml = renderToStaticMarkup(
      React.createElement(ConnectTeamModal, {
        ...baseProps,
        tokenConfigured: true,
        onboarding: makeOnboardingStatus({
          user: { id: 43, loginName: 'bob', chineseName: '鲍勃', feishuUnionId: 'on_union_xyz99' },
        }),
      }),
    );
    assert.match(unionIdHtml, /data-testid="onboarding-feishu-id"/);
    assert.match(unionIdHtml, /on_union_xyz99/);

    // 5. Connected modal without any Feishu ID -> omits onboarding-feishu-id
    const noFeishuIdHtml = renderToStaticMarkup(
      React.createElement(ConnectTeamModal, {
        ...baseProps,
        tokenConfigured: true,
        onboarding: makeOnboardingStatus({
          user: { id: 44, loginName: 'carol', chineseName: '卡罗尔' },
        }),
      }),
    );
    assert.match(noFeishuIdHtml, /data-testid="onboarding-verified-summary"/);
    assert.doesNotMatch(noFeishuIdHtml, /data-testid="onboarding-feishu-id"/);

    // 6. Structural guard: button click invokes handleFeishuConnect -> buildFeishuConnectURL -> openExternalURL
    const modalsSrc = readFileSync(resolve(frontendRoot, 'src/components/Modals.tsx'), 'utf8');
    assert.match(modalsSrc, /const url = buildFeishuConnectURL\(serverUrl\);/);
    assert.match(modalsSrc, /openExternalURL\(url\);/);
    assert.match(modalsSrc, /data-testid="feishu-login-connect-btn"[\s\S]{0,200}onClick=\{handleFeishuConnect\}/);
  } finally {
    await vite.close();
  }
});

// --- Web Login Page (web/login.html + web/login.js) harness ---

function makeElement(id, extra = {}) {
  const classes = new Set();
  const attrs = new Map();
  return {
    id,
    hidden: Boolean(extra.hidden),
    disabled: false,
    textContent: extra.textContent ?? '',
    href: extra.href ?? '',
    onclick: null,
    onsubmit: null,
    elements: extra.elements ?? {},
    classList: {
      add: (c) => classes.add(c),
      remove: (c) => classes.delete(c),
      contains: (c) => classes.has(c),
    },
    setAttribute: (k, v) => attrs.set(k, String(v)),
    removeAttribute: (k) => attrs.delete(k),
    getAttribute: (k) => (attrs.has(k) ? attrs.get(k) : null),
  };
}

async function runWebLoginScenario({
  search = '',
  hash = '',
  userAgent = 'Mozilla/5.0 Chrome/125.0',
  lang = 'zh',
  sessionInit = {},
  setupResponse = { needsSetup: false, signupEnabled: false },
} = {}) {
  const loginJs = readFileSync(resolve(repoRoot, 'web/login.js'), 'utf8');

  const elements = {
    loginTheme: makeElement('loginTheme'),
    loginSubtitle: makeElement('loginSubtitle'),
    setupNotice: makeElement('setupNotice', { hidden: true }),
    confirmField: makeElement('confirmField', { hidden: true }),
    passwordRule: makeElement('passwordRule', { hidden: true }),
    loginError: makeElement('loginError'),
    loginSubmit: makeElement('loginSubmit'),
    loginSwitch: makeElement('loginSwitch', { hidden: true }),
    switchText: makeElement('switchText'),
    switchMode: makeElement('switchMode'),
    loginContact: makeElement('loginContact'),
    feishuLoginSection: makeElement('feishuLoginSection', { hidden: true }),
    feishuDividerText: makeElement('feishuDividerText', { textContent: '或' }),
    feishuLoginBtn: makeElement('feishuLoginBtn', { href: '/api/auth/feishu/login' }),
    feishuLoginLabel: makeElement('feishuLoginLabel', { textContent: '使用飞书登录' }),
    loginForm: makeElement('loginForm', {
      elements: {
        login: { value: '' },
        password: { value: '', autocomplete: 'current-password' },
        confirm: { value: '', required: false },
      },
    }),
  };

  const sessionMap = new Map(Object.entries(sessionInit));
  const localMap = new Map();
  const replacedUrls = [];

  const sandbox = {
    URL,
    URLSearchParams,
    encodeURIComponent,
    navigator: { userAgent },
    location: {
      search,
      hash,
      replace: (u) => replacedUrls.push(u),
    },
    sessionStorage: {
      getItem: (k) => (sessionMap.has(k) ? sessionMap.get(k) : null),
      setItem: (k, v) => sessionMap.set(k, String(v)),
      removeItem: (k) => sessionMap.delete(k),
    },
    localStorage: {
      getItem: (k) => (localMap.has(k) ? localMap.get(k) : null),
      setItem: (k, v) => localMap.set(k, String(v)),
      removeItem: (k) => localMap.delete(k),
    },
    document: {
      documentElement: { dataset: { theme: 'dark', lang } },
      getElementById: (id) => elements[id] || null,
    },
    fetch: async (url) => {
      if (url === '/api/auth/setup') {
        return { ok: true, json: async () => setupResponse };
      }
      return { ok: true, json: async () => ({ ok: true }) };
    },
    window: {
      lfT: (zh, en) => (lang === 'en' ? en : zh),
    },
  };

  vm.createContext(sandbox);
  vm.runInContext(loginJs, sandbox);
  // Flush microtasks for fetch('/api/auth/setup').then(...)
  await new Promise((r) => setImmediate(r));
  await new Promise((r) => setImmediate(r));

  return { elements, replacedUrls, sessionMap, localMap, sandbox };
}

test('Web login.html & login.js: hidden by default, shows Feishu button when enabled, validates next, and preserves login_error', async () => {
  const loginHtml = readFileSync(resolve(repoRoot, 'web/login.html'), 'utf8');
  assert.match(loginHtml, /id="feishuLoginSection"[^>]*hidden/);
  assert.match(loginHtml, /id="feishuLoginBtn"/);

  // 1. Disabled by default when /api/auth/setup omits feishuLoginEnabled
  const disabled = await runWebLoginScenario({
    setupResponse: { needsSetup: false, signupEnabled: false },
  });
  assert.equal(disabled.elements.feishuLoginSection.hidden, true);
  assert.equal(disabled.replacedUrls.length, 0);

  // 2. Enabled -> visible with safe next from query string
  const enabledQuery = await runWebLoginScenario({
    search: '?next=%2Fstart%3Fauto_pair%3D1',
    setupResponse: {
      needsSetup: false,
      signupEnabled: false,
      feishuLoginEnabled: true,
      feishuLoginUrl: '/api/auth/feishu/login',
    },
  });
  assert.equal(enabledQuery.elements.feishuLoginSection.hidden, false);
  assert.equal(enabledQuery.elements.feishuLoginLabel.textContent, '使用飞书登录');
  assert.equal(
    enabledQuery.elements.feishuLoginBtn.href,
    '/api/auth/feishu/login?next=%2Fstart%3Fauto_pair%3D1',
  );
  assert.equal(enabledQuery.replacedUrls.length, 0);

  // 3. Enabled in English mode -> English label + sessionStorage next fallback
  const enabledEn = await runWebLoginScenario({
    lang: 'en',
    sessionInit: { 'agentflow.postLoginRedirect': '/projects/wexam' },
    setupResponse: { needsSetup: false, signupEnabled: false, feishuLoginEnabled: true },
  });
  assert.equal(enabledEn.elements.feishuLoginSection.hidden, false);
  assert.equal(enabledEn.elements.feishuLoginLabel.textContent, 'Sign in with Feishu');
  assert.equal(enabledEn.elements.feishuLoginBtn.href, '/api/auth/feishu/login?next=%2Fprojects%2Fwexam');

  // 4. Rejects unsafe open-redirect next values and strips leaked login_error from next
  const unsafeNext = await runWebLoginScenario({
    search: '?next=https://evil.example/phish',
    setupResponse: { needsSetup: false, signupEnabled: false, feishuLoginEnabled: true },
  });
  assert.equal(unsafeNext.elements.feishuLoginBtn.href, '/api/auth/feishu/login?next=%2F');

  const withLoginError = await runWebLoginScenario({
    search: '?login_error=%E9%A3%9E%E4%B9%A6%E6%8E%88%E6%9D%83%E5%A4%B1%E8%B4%A5&next=%2Fstart%3Fauto_pair%3D1%26login_error%3Dold',
    setupResponse: { needsSetup: false, signupEnabled: false, feishuLoginEnabled: true },
  });
  assert.equal(withLoginError.elements.loginError.textContent, '飞书授权失败');
  assert.equal(
    withLoginError.elements.feishuLoginBtn.href,
    '/api/auth/feishu/login?next=%2Fstart%3Fauto_pair%3D1',
  );
  assert.ok(!withLoginError.elements.feishuLoginBtn.href.includes('login_error'));
});

test('Web login.js: auto-redirects inside Feishu/Lark client only under safe conditions', async () => {
  // 1. Inside Feishu client + enabled + mode=login + no error + not logged out -> updates label & location.replace
  const auto = await runWebLoginScenario({
    search: '?next=%2Fstart%3Fauto_pair%3D1',
    userAgent: 'Mozilla/5.0 (iPhone) AppleWebKit/605.1.15 Lark/7.24.0 Feishu/7.24.0',
    setupResponse: { needsSetup: false, signupEnabled: false, feishuLoginEnabled: true },
  });
  assert.equal(auto.elements.feishuLoginLabel.textContent, '正在用飞书登录…');
  assert.deepEqual(auto.replacedUrls, ['/api/auth/feishu/login?next=%2Fstart%3Fauto_pair%3D1']);

  // 2. Suppressed when login_error is present (prevents infinite redirect loop)
  const blockedByError = await runWebLoginScenario({
    search: '?login_error=oauth_failed',
    userAgent: 'Mozilla/5.0 Feishu/7.24.0',
    setupResponse: { needsSetup: false, signupEnabled: false, feishuLoginEnabled: true },
  });
  assert.equal(blockedByError.elements.loginError.textContent, 'oauth_failed');
  assert.equal(blockedByError.elements.feishuLoginLabel.textContent, '使用飞书登录');
  assert.equal(blockedByError.replacedUrls.length, 0);

  // 3. Suppressed when user explicitly logged out (webuddy_feishu_logged_out === '1')
  const blockedByLogout = await runWebLoginScenario({
    userAgent: 'Mozilla/5.0 Lark/7.24.0',
    sessionInit: { webuddy_feishu_logged_out: '1' },
    setupResponse: { needsSetup: false, signupEnabled: false, feishuLoginEnabled: true },
  });
  assert.equal(blockedByLogout.elements.feishuLoginLabel.textContent, '使用飞书登录');
  assert.equal(blockedByLogout.replacedUrls.length, 0);

  // Clicking Feishu login clears the logged-out guard
  blockedByLogout.elements.feishuLoginBtn.onclick();
  assert.equal(blockedByLogout.sessionMap.has('webuddy_feishu_logged_out'), false);

  // 4. Suppressed in setup or register mode
  const blockedBySetup = await runWebLoginScenario({
    userAgent: 'Mozilla/5.0 Feishu/7.24.0',
    setupResponse: { needsSetup: true, signupEnabled: true, feishuLoginEnabled: true },
  });
  assert.equal(blockedBySetup.replacedUrls.length, 0);

  const blockedByRegister = await runWebLoginScenario({
    hash: '#register',
    userAgent: 'Mozilla/5.0 Feishu/7.24.0',
    setupResponse: { needsSetup: false, signupEnabled: true, feishuLoginEnabled: true },
  });
  assert.equal(blockedByRegister.replacedUrls.length, 0);
});
