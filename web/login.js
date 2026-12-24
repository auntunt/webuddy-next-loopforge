document.getElementById('loginTheme').onclick = () => {
  const next = document.documentElement.dataset.theme === 'light' ? 'dark' : 'light';
  document.documentElement.dataset.theme = next;
  localStorage.setItem('agentflow.theme.v3', next);
};

const $ = id => document.getElementById(id);
const t = window.lfT || ((zh) => zh);
const DEFAULT_FEISHU_LOGIN_URL = '/api/auth/feishu/login';
const FEISHU_LOGGED_OUT_KEY = 'webuddy_feishu_logged_out';
const POST_LOGIN_REDIRECT_KEY = 'agentflow.postLoginRedirect';

let mode = 'login';
let signup = false;
let feishuLoginEnabled = false;
let feishuLoginUrl = DEFAULT_FEISHU_LOGIN_URL;
let feishuAutoRedirecting = false;

function safeSessionGet(key) {
  try { return sessionStorage.getItem(key); } catch (_) { return null; }
}

function safeSessionRemove(key) {
  try { sessionStorage.removeItem(key); } catch (_) {}
}

function sanitizeNextPath(raw) {
  const value = String(raw || '').trim();
  if (!value || !value.startsWith('/') || value.startsWith('//') || value.startsWith('/\\') || value.startsWith('/login.html')) {
    return '/';
  }
  try {
    const parsed = new URL(value, 'http://local.invalid');
    if (parsed.origin !== 'http://local.invalid' || parsed.pathname === '/login.html') return '/';
    if (!parsed.searchParams.has('login_error')) return value;
    parsed.searchParams.delete('login_error');
    const qs = parsed.searchParams.toString();
    return parsed.pathname + (qs ? '?' + qs : '') + parsed.hash;
  } catch (_) {
    return '/';
  }
}

function resolveSafeNext(consumeStorage) {
  let raw = '';
  try {
    raw = new URLSearchParams(location.search).get('next') || safeSessionGet(POST_LOGIN_REDIRECT_KEY) || '';
    if (consumeStorage) safeSessionRemove(POST_LOGIN_REDIRECT_KEY);
  } catch (_) {}
  return sanitizeNextPath(raw);
}

function normalizeFeishuLoginUrl(raw) {
  const value = String(raw || '').trim();
  if (value && value.startsWith('/') && !value.startsWith('//') && !value.startsWith('/\\')) {
    return value;
  }
  return DEFAULT_FEISHU_LOGIN_URL;
}

function buildFeishuLoginHref() {
  const base = normalizeFeishuLoginUrl(feishuLoginUrl);
  const nextPath = resolveSafeNext(false);
  const sep = base.includes('?') ? '&' : '?';
  return base + sep + 'next=' + encodeURIComponent(nextPath);
}

function setFeishuButtonLabel(text) {
  const label = $('feishuLoginLabel');
  const btn = $('feishuLoginBtn');
  if (label) label.textContent = text;
  else if (btn) btn.textContent = text;
}

function readInitialLoginError() {
  try {
    return (new URLSearchParams(location.search).get('login_error') || '').trim();
  } catch (_) {
    return '';
  }
}

const initialLoginError = readInitialLoginError();
let pendingLoginError = initialLoginError;

if (pendingLoginError && $('loginError')) {
  $('loginError').textContent = pendingLoginError;
}

function updateFeishuSection() {
  const section = $('feishuLoginSection');
  const btn = $('feishuLoginBtn');
  const divider = $('feishuDividerText');
  if (!section || !btn) return;
  section.hidden = !feishuLoginEnabled;
  if (!feishuLoginEnabled) return;
  if (divider) divider.textContent = t('或', 'or');
  btn.href = buildFeishuLoginHref();
  if (feishuAutoRedirecting) {
    setFeishuButtonLabel(t('正在用飞书登录…', 'Signing in with Feishu…'));
    btn.classList.add('is-loading');
    btn.setAttribute('aria-busy', 'true');
  } else {
    setFeishuButtonLabel(t('使用飞书登录', 'Sign in with Feishu'));
    btn.classList.remove('is-loading');
    btn.removeAttribute('aria-busy');
  }
}

function maybeAutoRedirectFeishu() {
  if (feishuAutoRedirecting || !feishuLoginEnabled || mode !== 'login' || initialLoginError) return;
  const ua = (typeof navigator !== 'undefined' && navigator.userAgent) ? navigator.userAgent : '';
  if (!/Lark|Feishu/i.test(ua)) return;
  if (safeSessionGet(FEISHU_LOGGED_OUT_KEY) === '1') return;
  feishuAutoRedirecting = true;
  const targetHref = buildFeishuLoginHref();
  updateFeishuSection();
  location.replace(targetHref);
}

function render(preserveError) {
  const creating = mode !== 'login';
  $('loginSubtitle').textContent = mode === 'setup' ? t('创建管理员账号', 'Create the administrator account') : creating ? t('创建你的账号', 'Create your account') : t('登录你的交付工作台', 'Sign in to your delivery workspace');
  $('setupNotice').hidden = mode !== 'setup';
  $('confirmField').hidden = !creating;
  $('passwordRule').hidden = !creating;
  $('loginForm').elements.confirm.required = creating;
  $('loginForm').elements.password.autocomplete = creating ? 'new-password' : 'current-password';
  $('loginSubmit').textContent = mode === 'setup' ? t('创建并进入', 'Create and continue') : creating ? t('注册并进入', 'Sign up') : t('登录', 'Sign in');
  $('loginSwitch').hidden = mode === 'setup' || !signup;
  $('switchText').textContent = creating ? t('已有账号？', 'Already have an account?') : t('还没有账号？', 'No account yet?');
  $('switchMode').textContent = creating ? t('登录', 'Sign in') : t('注册', 'Sign up');
  $('loginContact').hidden = mode === 'setup' || signup;
  $('loginError').textContent = preserveError ? pendingLoginError : '';
  updateFeishuSection();
}

$('switchMode').onclick = () => {
  pendingLoginError = '';
  mode = mode === 'login' ? 'register' : 'login';
  render(false);
};

if ($('feishuLoginBtn')) {
  $('feishuLoginBtn').onclick = () => {
    safeSessionRemove(FEISHU_LOGGED_OUT_KEY);
    $('feishuLoginBtn').href = buildFeishuLoginHref();
  };
}

fetch('/api/auth/setup').then(r => r.ok ? r.json() : {}).then(state => {
  signup = !!state.signupEnabled;
  feishuLoginEnabled = !!state.feishuLoginEnabled;
  feishuLoginUrl = normalizeFeishuLoginUrl(state.feishuLoginUrl);
  if (state.needsSetup) mode = 'setup';
  else if (location.hash === '#register' && signup) mode = 'register';
  render(true);
  maybeAutoRedirectFeishu();
}).catch(() => {});

$('loginForm').onsubmit = async event => {
  event.preventDefault();
  const form = event.currentTarget, button = $('loginSubmit'), error = $('loginError');
  const creating = mode !== 'login';
  pendingLoginError = '';
  if (creating && form.elements.password.value !== form.elements.confirm.value) {
    error.textContent = t('两次输入的密码不一致', 'Passwords do not match');
    return;
  }
  button.disabled = true;
  error.textContent = '';
  try {
    const response = await fetch(creating ? '/api/auth/register' : '/api/auth/password', {
      method: 'POST', headers: {'Content-Type': 'application/json'},
      body: JSON.stringify({login: form.elements.login.value.trim(), password: form.elements.password.value}),
    });
    const payload = await response.json();
    if (!response.ok) throw new Error(payload.error || t('操作失败', 'Request failed'));
    const target = resolveSafeNext(true);
    location.replace(target);
  } catch (err) { error.textContent = err.message; button.disabled = false; }
};
