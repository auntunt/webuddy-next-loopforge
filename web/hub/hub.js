/* Webuddy Cloud Hub — Lightweight Personal & Team Management Console */
(function () {
  'use strict';

  const VIEW_META = {
    'my-work': {
      title: '我的工作',
      sub: '待我接手的交接、待我验收的成果、我的项目与仅自己可见的跨机草稿',
    },
    projects: {
      title: '项目',
      sub: '查看项目动态、任务、项目经验与成员，一键邀请同事加入',
    },
    knowledge: {
      title: '项目经验',
      sub: '一次分享，项目成员下次启动任务自动应用；停用后立即撤销',
    },
    overview: {
      title: '用量统计',
      sub: '查看你的 Token 消耗趋势、设备与模型分布',
    },
    devices: {
      title: '我的设备',
      sub: '管理已配对的桌面端与工作站，随时生成配对码或解绑旧设备',
    },
    sessions: {
      title: '最近工作',
      sub: '仅自己可见的跨机草稿与已主动共享给项目的进度',
    },
    keys: {
      title: '模型密钥',
      sub: '托管个人与团队共享模型 Key，控制可见范围与每日额度',
    },
    account: {
      title: '账户与 GitHub',
      sub: '查看团队初期全权限状态、连接公司 GitHub 仓库并一键绑定项目',
    },
  };

  const state = {
    view: 'my-work',
    scope: 'mine',
    range: '14d',
    projectFilter: '',
    selectedProjectId: '',
    projectTab: 'tasks',
    projectDetail: null,
    deviceFilter: '',
    sessionQuery: '',
    kbQuery: '',
    kbTab: 'all',
    myWork: null,
    overview: null,
    devices: null,
    sessions: [],
    knowledge: null,
    keys: null,
    account: null,
    ghRepos: [],
    ghRepoQuery: '',
    ghReposError: '',
    ghPollTimer: null,
    sse: null,
  };

  function qs(sel, root) {
    return (root || document).querySelector(sel);
  }

  function esc(v) {
    return String(v == null ? '' : v)
      .replace(/&/g, '&amp;')
      .replace(/</g, '&lt;')
      .replace(/>/g, '&gt;')
      .replace(/"/g, '&quot;');
  }

  function fmtNum(n) {
    const v = Number(n || 0);
    if (!Number.isFinite(v)) return '0';
    if (v >= 1_000_000) return (v / 1_000_000).toFixed(2) + 'M';
    if (v >= 10_000) return (v / 1_000).toFixed(1) + 'K';
    return v.toLocaleString('en-US');
  }

  function fmtTime(iso) {
    if (!iso) return '—';
    const d = new Date(iso);
    if (Number.isNaN(d.getTime())) return '—';
    const diff = (Date.now() - d.getTime()) / 1000;
    if (diff >= 0 && diff < 60) return '刚刚';
    if (diff >= 60 && diff < 3600) return Math.floor(diff / 60) + ' 分钟前';
    if (diff >= 3600 && diff < 86400) return Math.floor(diff / 3600) + ' 小时前';
    const mm = String(d.getMonth() + 1).padStart(2, '0');
    const dd = String(d.getDate()).padStart(2, '0');
    const hh = String(d.getHours()).padStart(2, '0');
    const mi = String(d.getMinutes()).padStart(2, '0');
    return `${mm}-${dd} ${hh}:${mi}`;
  }

  function toast(msg, kind) {
    const stack = qs('#hubToastStack');
    if (!stack) return;
    const el = document.createElement('div');
    el.className = 'hub-toast' + (kind === 'error' ? ' hub-toast-error' : '');
    el.textContent = msg;
    stack.appendChild(el);
    window.setTimeout(() => el.remove(), 3400);
  }

  async function api(url, opts) {
    const res = await fetch(url, Object.assign({
      credentials: 'same-origin',
      headers: { 'Content-Type': 'application/json' },
    }, opts || {}));
    if (res.status === 401) {
      const next = encodeURIComponent(window.location.pathname + window.location.search + window.location.hash);
      window.location.href = '/login.html?next=' + next;
      throw new Error('请先登录');
    }
    const data = await res.json().catch(() => ({}));
    if (!res.ok) {
      const err = new Error(data.error || ('HTTP ' + res.status));
      err.status = res.status;
      err.code = data.code || '';
      throw err;
    }
    return data;
  }

  async function copyText(text, label) {
    try {
      await navigator.clipboard.writeText(text);
      toast(label || '已复制到剪贴板');
    } catch (_) {
      toast('复制失败，请手动选中复制', 'error');
    }
  }

  function parseRouteView() {
    const raw = (window.location.hash || '').replace(/^#\/?/, '').split('?')[0].trim().toLowerCase();
    return VIEW_META[raw] ? raw : 'my-work';
  }

  function setView(view, pushHash) {
    const next = VIEW_META[view] ? view : 'my-work';
    state.view = next;
    if (pushHash !== false && window.location.hash !== '#/' + next) {
      window.location.hash = '#/' + next;
    }
    document.querySelectorAll('[data-nav]').forEach((el) => {
      el.classList.toggle('is-active', el.getAttribute('data-nav') === next);
    });
    const meta = VIEW_META[next];
    qs('#hubPageTitle').textContent = meta.title;
    qs('#hubPageSub').textContent = meta.sub;
    void loadCurrentView();
  }

  function updateUserChrome(user) {
    if (!user) return;
    const name = user.displayName || user.chineseName || user.loginName || '用户';
    qs('#hubUserName').textContent = name;
    qs('#hubUserSub').textContent = (user.isAdmin ? '管理员 · ' : '') + (user.tenantId || 'default');
    qs('#hubUserAvatar').textContent = name.slice(0, 1).toUpperCase();
  }

  function openModal(title, html) {
    qs('#hubModalTitle').textContent = title;
    qs('#hubModalBody').innerHTML = html;
    qs('#hubModalBackdrop').hidden = false;
  }

  function closeModal() {
    qs('#hubModalBackdrop').hidden = true;
    qs('#hubModalBody').innerHTML = '';
  }

  function openDrawer(eyebrow, title, html) {
    qs('#hubDrawerEyebrow').textContent = eyebrow || '详情';
    qs('#hubDrawerTitle').textContent = title || '详情';
    qs('#hubDrawerBody').innerHTML = html;
    qs('#hubDrawerBackdrop').hidden = false;
    qs('#hubDrawer').hidden = false;
  }

  function closeDrawer() {
    qs('#hubDrawerBackdrop').hidden = true;
    qs('#hubDrawer').hidden = true;
    qs('#hubDrawerBody').innerHTML = '';
  }

  function renderBreakdown(buckets, emptyText) {
    if (!buckets || !buckets.length) {
      return `<div class="hub-empty">${esc(emptyText || '暂无数据')}</div>`;
    }
    const max = Math.max(1, ...buckets.map((b) => Number(b.totalTokens || 0)));
    return `<div class="hub-breakdown-list">${buckets.slice(0, 8).map((b) => {
      const pct = Math.max(2, Math.round((Number(b.totalTokens || 0) / max) * 100));
      return `<div class="hub-breakdown-row">
        <div class="hub-breakdown-meta">
          <strong>${esc(b.label || b.key)}</strong>
          <span>${fmtNum(b.totalTokens)} · ${b.eventCount || 0} 次</span>
        </div>
        <div class="hub-meter"><i style="width:${pct}%"></i></div>
      </div>`;
    }).join('')}</div>`;
  }

  function renderMyWork() {
    const d = state.myWork;
    if (!d) return `<div class="hub-loading">正在加载我的工作...</div>`;
    const handoffs = d.pendingHandoffs || [];
    const accepts = d.pendingAcceptances || [];
    const projects = d.projects || [];
    const drafts = d.privateDrafts || [];
    const recentCPs = d.projectCheckpoints || [];

    return `
      <div class="hub-toolbar">
        <div class="hub-toolbar-group">
          <span class="hub-section-sub">待接手 ${handoffs.length} · 待验收 ${accepts.length} · 我的项目 ${projects.length}</span>
        </div>
        <div class="hub-toolbar-group">
          <button type="button" class="hub-btn hub-btn-primary" data-action="new-handoff-cp">交给同事</button>
        </div>
      </div>

      <section class="hub-grid-even" style="margin-bottom:16px">
        <div class="hub-card">
          <div className="hub-section-head">
            <h2 class="hub-section-title">待我接手 (${handoffs.length})</h2>
          </div>
          ${handoffs.length ? `<div class="hub-key-list">${handoffs.map((cp) => `
            <div class="hub-card hub-cp-card">
              <div style="display:flex;justify-content:space-between;gap:8px;align-items:flex-start">
                <div>
                  <strong>${esc(cp.goal || '工作现场交接')}</strong>
                  <div class="hub-section-sub">${esc(cp.createdByName || '同事')} 交给你 · ${esc(cp.projectName || cp.projectId)} · ${fmtTime(cp.createdAt)}</div>
                </div>
                <span class="hub-badge ${cp.hasCodeSnapshot ? 'hub-badge-green' : 'hub-badge-amber'}">${cp.hasCodeSnapshot ? '含代码快照' : '纯讨论'}</span>
              </div>
              ${(cp.completed || []).length ? `<div class="hub-section-sub">已完成：${esc(cp.completed.join('；'))}</div>` : ''}
              ${(cp.remaining || []).length ? `<div class="hub-section-sub">下一步：${esc(cp.remaining.join('；'))}</div>` : ''}
              <div class="hub-toolbar-group">
                <a class="hub-btn hub-btn-primary hub-btn-sm" href="webuddy://continue?checkpointId=${encodeURIComponent(cp.id)}">接着做</a>
                <a class="hub-btn hub-btn-sm" href="webuddy://continue?checkpointId=${encodeURIComponent(cp.id)}&mode=co_work">一起做</a>
                <button type="button" class="hub-btn hub-btn-sm" data-action="view-cp" data-cp-id="${esc(cp.id)}">一起看</button>
              </div>
            </div>
          `).join('')}</div>` : `<div class="hub-empty">暂无待你接手的交接。</div>`}
        </div>

        <div class="hub-card">
          <div class="hub-section-head">
            <h2 class="hub-section-title">待我验收 (${accepts.length})</h2>
          </div>
          ${accepts.length ? `<div class="hub-key-list">${accepts.map((w) => `
            <div class="hub-key-row">
              <div style="min-width:0">
                <strong>${esc(w.title)}</strong>
                <div class="hub-section-sub">${esc(w.projectName || w.projectId)} · ${esc(w.assigneeName || '待指派')} · ${fmtTime(w.updatedAt)}</div>
              </div>
              <div class="hub-toolbar-group">
                <button type="button" class="hub-btn hub-btn-primary hub-btn-sm" data-action="launch-preview" data-wi-id="${esc(w.id)}" data-cand-id="${esc(w.currentCandidateId)}">预览验收</button>
              </div>
            </div>
          `).join('')}</div><div id="hubDrawerPreviewArea" style="margin-top:8px"></div>` : `<div class="hub-empty">暂无待你验收的成果。</div>`}
        </div>
      </section>

      <div class="hub-card" style="margin-bottom:16px">
        <div class="hub-section-head">
          <h2 class="hub-section-title">我的项目 (${projects.length})</h2>
          <button type="button" class="hub-btn hub-btn-sm" data-nav="projects">全部项目</button>
        </div>
        ${projects.length ? `<div class="hub-card-grid">${projects.map((p) => `
          <div class="hub-card hub-cp-card">
            <div style="display:flex;justify-content:space-between;gap:8px;align-items:center">
              <strong>${esc(p.name || p.key || p.id)}</strong>
              <span class="hub-badge ${p.codeSourceReady ? 'hub-badge-green' : 'hub-badge-amber'}">${p.codeSourceReady ? (p.hasCloneUrl ? '代码可拉取' : '基线快照就绪') : '待绑定代码'}</span>
            </div>
            <div class="hub-section-sub">成员 ${p.memberCount || 0} 人 · 进行中 ${p.activeTaskCount || 0} 项 · 自动应用规范 ${p.knowledgeCount || 0} 条</div>
            <div class="hub-toolbar-group">
              <button type="button" class="hub-btn hub-btn-sm hub-btn-primary" data-action="open-project" data-project-id="${esc(p.id)}">进入</button>
              <button type="button" class="hub-btn hub-btn-sm" data-action="invite-project" data-project-id="${esc(p.id)}" data-project-name="${esc(p.name || p.id)}">邀请成员</button>
            </div>
          </div>
        `).join('')}</div>` : `<div class="hub-empty">你还未加入任何项目。</div>`}
      </div>

      <section class="hub-grid-even">
        <div class="hub-card">
          <div class="hub-section-head">
            <h2 class="hub-section-title">项目最新共享进度 (${recentCPs.length})</h2>
          </div>
          ${recentCPs.length ? `<div class="hub-key-list">${recentCPs.slice(0, 6).map((cp) => `
            <div class="hub-key-row">
              <div style="min-width:0">
                <strong>${esc(cp.goal)}</strong>
                <div class="hub-section-sub">${esc(cp.createdByName || '')} · ${esc(cp.projectName || cp.projectId)} · ${fmtTime(cp.createdAt)}</div>
              </div>
              <div class="hub-toolbar-group">
                <a class="hub-btn hub-btn-sm" href="webuddy://continue?checkpointId=${encodeURIComponent(cp.id)}&mode=co_work">一起做</a>
                <button type="button" class="hub-btn hub-btn-sm" data-action="view-cp" data-cp-id="${esc(cp.id)}">一起看</button>
              </div>
            </div>
          `).join('')}</div>` : `<div class="hub-empty">暂无项目共享进度。</div>`}
        </div>

        <div class="hub-card">
          <div class="hub-section-head">
            <div>
              <h2 class="hub-section-title">我的跨机草稿</h2>
              <span class="hub-section-sub">仅自己可见，不会自动分享给同事</span>
            </div>
          </div>
          ${drafts.length ? `<div class="hub-key-list">${drafts.map((s) => `
            <div class="hub-key-row">
              <div style="min-width:0">
                <strong>${esc(s.title || s.repoName || '未命名草稿')}</strong>
                <div class="hub-section-sub">${esc(s.deviceName || '')} ${s.branch ? '· ' + esc(s.branch) : ''} · ${fmtTime(s.syncedAt)}</div>
              </div>
              <span class="hub-badge">仅自己</span>
            </div>
          `).join('')}</div>` : `<div class="hub-empty">暂无跨机草稿。</div>`}
        </div>
      </section>
    `;
  }

  function renderProjects() {
    const d = state.myWork;
    if (!d) return `<div class="hub-loading">正在加载项目...</div>`;
    const projects = d.projects || [];
    if (state.selectedProjectId) {
      const p = projects.find((x) => x.id === state.selectedProjectId) || { id: state.selectedProjectId, name: state.selectedProjectId };
      const det = state.projectDetail || {};
      const tab = state.projectTab || 'tasks';
      const cps = det.checkpoints || [];
      const rules = (det.knowledge && det.knowledge.items) || [];
      const members = det.members || [];
      return `
        <div class="hub-toolbar">
          <div class="hub-toolbar-group">
            <button type="button" class="hub-btn hub-btn-sm" data-action="back-projects">返回项目列表</button>
            <strong>${esc(p.name || p.id)}</strong>
            <span class="hub-badge ${p.codeSourceReady ? 'hub-badge-green' : 'hub-badge-amber'}">${p.codeSourceReady ? '代码源已就绪' : '待绑定代码源'}</span>
          </div>
          <div class="hub-toolbar-group">
            <a class="hub-btn hub-btn-sm" href="webuddy://continue?projectId=${encodeURIComponent(p.id)}">在桌面端准备</a>
            <button type="button" class="hub-btn hub-btn-sm hub-btn-primary" data-action="invite-project" data-project-id="${esc(p.id)}" data-project-name="${esc(p.name || p.id)}">邀请成员</button>
          </div>
        </div>
        <div class="hub-proj-tabs">
          ${[['activity', '动态'], ['tasks', '任务'], ['knowledge', '项目经验'], ['members', '成员']].map(([k, lbl]) =>
            `<button type="button" class="hub-btn hub-btn-sm ${tab === k ? 'hub-btn-primary' : 'hub-btn-ghost'}" data-projtab="${k}">${lbl}</button>`
          ).join('')}
        </div>
        <div class="hub-card">
          ${tab === 'knowledge'
            ? (rules.length ? `<div class="hub-key-list">${rules.map((r) => `<div class="hub-key-row"><div><strong>${esc(r.title)}</strong> <span class="hub-badge ${r.mandatory ? 'hub-badge-amber' : 'hub-badge-blue'}">${r.mandatory ? '必守规范' : '参考资料'}</span><div class="hub-section-sub">${esc(r.summary || r.content)}</div></div></div>`).join('')}</div>` : `<div class="hub-empty">暂无已生效项目经验</div>`)
            : tab === 'members'
              ? (members.length ? `<div class="hub-key-list">${members.map((m) => `<div class="hub-key-row"><div><strong>${esc(m.chineseName || m.displayName || m.loginName || m.userId)}</strong></div><span class="hub-badge">${esc(m.role || '成员')}</span></div>`).join('')}</div>` : `<div class="hub-empty">成员数 ${p.memberCount || 1} 人</div>`)
              : (cps.length ? `<div class="hub-key-list">${cps.map((cp) => `<div class="hub-key-row"><div><strong>${esc(cp.goal)}</strong><div class="hub-section-sub">${esc(cp.createdByName || '')} · ${fmtTime(cp.createdAt)}</div></div><div class="hub-toolbar-group"><a class="hub-btn hub-btn-sm hub-btn-primary" href="webuddy://continue?checkpointId=${encodeURIComponent(cp.id)}">接着做</a><a class="hub-btn hub-btn-sm" href="webuddy://continue?checkpointId=${encodeURIComponent(cp.id)}&mode=co_work">一起做</a><button type="button" class="hub-btn hub-btn-sm" data-action="view-cp" data-cp-id="${esc(cp.id)}">一起看</button></div></div>`).join('')}</div>` : `<div class="hub-empty">暂无项目交接动态。</div>`)}
        </div>
      `;
    }
    return `
      <div class="hub-toolbar">
        <div class="hub-toolbar-group">
          <span class="hub-section-sub">共 ${projects.length} 个团队项目</span>
        </div>
        <div class="hub-toolbar-group">
          <button type="button" class="hub-btn hub-btn-primary" data-nav="account">从 GitHub 绑定项目</button>
        </div>
      </div>
      ${projects.length ? `<div class="hub-card-grid">${projects.map((p) => `
      <div class="hub-card hub-cp-card">
        <div style="display:flex;justify-content:space-between;gap:8px;align-items:center">
          <h3 class="hub-device-name">${esc(p.name || p.key || p.id)}</h3>
          <span class="hub-badge ${p.codeSourceReady ? 'hub-badge-green' : 'hub-badge-amber'}">${p.codeSourceReady ? (p.hasCloneUrl ? '可自动拉取' : '基线快照就绪') : '待绑定代码'}</span>
        </div>
        <div class="hub-section-sub">成员 ${p.memberCount || 0} 人 · 进行中 ${p.activeTaskCount || 0} 项 · 生效规范 ${p.mandatoryRuleCount || 0} 条 / 参考 ${Math.max(0, (p.knowledgeCount || 0) - (p.mandatoryRuleCount || 0))} 条</div>
        <div class="hub-toolbar-group">
          <button type="button" class="hub-btn hub-btn-sm hub-btn-primary" data-action="open-project" data-project-id="${esc(p.id)}">进入项目</button>
          <button type="button" class="hub-btn hub-btn-sm" data-action="invite-project" data-project-id="${esc(p.id)}" data-project-name="${esc(p.name || p.id)}">邀请成员</button>
          <a class="hub-btn hub-btn-sm" href="webuddy://continue?projectId=${encodeURIComponent(p.id)}">桌面端打开</a>
        </div>
      </div>
    `).join('')}</div>` : `<div class="hub-card hub-empty">暂无可访问项目。点击右上角「从 GitHub 绑定项目」即可一键创建并共享给全员。</div>`}
    `;
  }

  function renderOverview() {
    const d = state.overview;
    if (!d) return `<div class="hub-loading">正在加载总览...</div>`;
    const st = d.stats || {};
    const u = d.usage || {};
    const series = u.dailySeries || [];
    const maxDay = Math.max(1, ...series.map((s) => Number(s.totalTokens || 0)));
    const recentUsage = d.recentUsage || [];
    const recentSessions = d.recentSessions || [];

    return `
      <section class="hub-kpi-grid">
        <div class="hub-card hub-kpi-card">
          <div class="hub-kpi-label"><span>Token 总消耗 (${esc(u.range || state.range)})</span><span class="hub-badge">${u.scope === 'team' ? '团队' : '个人'}</span></div>
          <div class="hub-kpi-value">${fmtNum(u.totalTokens)}</div>
          <div class="hub-kpi-meta">IN ${fmtNum(u.inputTokens)} · OUT ${fmtNum(u.outputTokens)} · CACHE ${fmtNum(u.cachedTokens)}</div>
        </div>
        <div class="hub-card hub-kpi-card">
          <div class="hub-kpi-label"><span>在线设备</span><span class="hub-badge ${st.onlineDevices > 0 ? 'hub-badge-green' : ''}">${st.onlineDevices || 0} 在线</span></div>
          <div class="hub-kpi-value">${st.activeDevices || 0}</div>
          <div class="hub-kpi-meta">共 ${st.totalDevices || 0} 台绑定记录</div>
        </div>
        <div class="hub-card hub-kpi-card">
          <div class="hub-kpi-label"><span>跨端同步会话</span><button type="button" class="hub-btn hub-btn-sm hub-btn-ghost" data-nav="sessions">查看</button></div>
          <div class="hub-kpi-value">${st.syncedSessions || 0}</div>
          <div class="hub-kpi-meta">Mac / Windows / Web 实时汇集</div>
        </div>
        <div class="hub-card hub-kpi-card">
          <div class="hub-kpi-label"><span>知识与可用 Key</span><button type="button" class="hub-btn hub-btn-sm hub-btn-ghost" data-nav="keys">管理</button></div>
          <div class="hub-kpi-value">${(st.myKeys || 0) + (st.sharedWithMe || 0)}</div>
          <div class="hub-kpi-meta">规则 ${(st.publishedRules || 0) + (st.candidateRules || 0)} · 文档 ${st.sharedDocs || 0} · 令牌 ${st.cliTokens || 0}</div>
        </div>
      </section>

      <section class="hub-grid-2">
        <div class="hub-card">
          <div class="hub-section-head">
            <div>
              <h2 class="hub-section-title">Token 每日趋势</h2>
              <span class="hub-section-sub">共 ${u.eventCount || 0} 次上报记录</span>
            </div>
            <div class="hub-segmented">
              ${['7d', '14d', '30d', 'all'].map((r) => `<button type="button" class="hub-seg-btn ${state.range === r ? 'is-active' : ''}" data-range="${r}">${r === 'all' ? '全部' : r.replace('d', '天')}</button>`).join('')}
            </div>
          </div>
          <div class="hub-chart-wrap" aria-label="Token 消耗趋势图">
            ${series.map((s) => {
              const pct = s.totalTokens > 0 ? Math.max(4, Math.round((Number(s.totalTokens) / maxDay) * 100)) : 2;
              return `<div class="hub-chart-col" title="${esc(s.key)}: ${fmtNum(s.totalTokens)} tokens">
                <div class="hub-chart-bar-track"><div class="hub-chart-bar-fill" style="height:${pct}%"></div></div>
                <span class="hub-chart-label">${esc(s.label)}</span>
              </div>`;
            }).join('')}
          </div>
        </div>

        <div class="hub-card">
          <div class="hub-section-head">
            <h2 class="hub-section-title">按模型 / 引擎分布</h2>
          </div>
          ${renderBreakdown(u.byModel, '尚无模型 Token 上报记录')}
        </div>
      </section>

      <section class="hub-grid-even">
        <div class="hub-card">
          <div class="hub-section-head">
            <h2 class="hub-section-title">按设备消耗</h2>
          </div>
          ${renderBreakdown(u.byDevice, '尚无设备用量')}
        </div>
        <div class="hub-card">
          <div class="hub-section-head">
            <h2 class="hub-section-title">按 Key 来源拆分</h2>
          </div>
          ${renderBreakdown(u.byKeySource, '尚无 Key 来源记录')}
        </div>
      </section>

      <section class="hub-grid-even">
        <div class="hub-card">
          <div class="hub-section-head">
            <h2 class="hub-section-title">最近同步会话</h2>
            <button type="button" class="hub-btn hub-btn-sm" data-nav="sessions">全部会话</button>
          </div>
          ${recentSessions.length ? `<div class="hub-table-wrap"><table class="hub-table">
            <thead><tr><th>会话</th><th>设备</th><th>时间</th></tr></thead>
            <tbody>${recentSessions.map((s) => `<tr>
              <td><strong>${esc(s.title || s.repoName || '未命名会话')}</strong><div class="hub-section-sub mono">${esc(s.branch || s.projectName || '')}</div></td>
              <td>${esc(s.deviceName || s.deviceId || '—')}</td>
              <td class="num">${fmtTime(s.syncedAt)}</td>
            </tr>`).join('')}</tbody>
          </table></div>` : `<div class="hub-empty">暂无跨端同步会话，连接桌面端 Companion 后将自动同步。</div>`}
        </div>

        <div class="hub-card">
          <div class="hub-section-head">
            <h2 class="hub-section-title">最近 Token 明细</h2>
          </div>
          ${recentUsage.length ? `<div class="hub-table-wrap"><table class="hub-table">
            <thead><tr><th>模型</th><th>来源</th><th class="num">Tokens</th></tr></thead>
            <tbody>${recentUsage.slice(0, 6).map((ev) => `<tr>
              <td><strong>${esc(ev.model || ev.toolId || 'unknown')}</strong><div class="hub-section-sub">${esc(ev.title || ev.deviceName || '')}</div></td>
              <td><span class="hub-badge ${ev.keySource === 'team_shared' ? 'hub-badge-blue' : ''}">${ev.keySource === 'team_shared' ? '团队共享' : '个人 Key'}</span></td>
              <td class="num">${fmtNum(ev.totalTokens)}</td>
            </tr>`).join('')}</tbody>
          </table></div>` : `<div class="hub-empty">暂无明细记录</div>`}
        </div>
      </section>
    `;
  }

  function renderDevices() {
    const data = state.devices;
    if (!data) return `<div class="hub-loading">正在加载设备列表...</div>`;
    const items = data.items || [];
    const pairCodes = data.pendingPairCodes || [];

    return `
      <div class="hub-toolbar">
        <div class="hub-toolbar-group">
          <span class="hub-section-sub">共 ${items.length} 台设备 · 90 秒内有心跳标记为在线</span>
        </div>
        <button type="button" class="hub-btn hub-btn-primary" data-action="new-pair-code">绑定新设备</button>
      </div>

      ${items.length ? `<div class="hub-card-grid">${items.map((d) => {
        const isRevoked = d.status === 'revoked';
        const badgeClass = isRevoked ? 'hub-badge-red' : (d.online ? 'hub-badge-green' : '');
        const badgeText = isRevoked ? '已吊销' : (d.online ? '在线' : '离线');
        const tools = (d.cliTools || []).length ? d.cliTools : ['待探测'];
        return `<article class="hub-card hub-device-card" data-device-id="${esc(d.deviceId)}">
          <div class="hub-device-head">
            <div>
              <h3 class="hub-device-name">${esc(d.deviceName || d.deviceId)}</h3>
              <div class="hub-device-id">${esc(d.deviceId)}</div>
            </div>
            <span class="hub-badge ${badgeClass}"><span class="hub-dot"></span>${badgeText}</span>
          </div>
          <div class="hub-tag-row">
            ${tools.map((t) => `<span class="hub-badge">${esc(t)}</span>`).join('')}
            ${d.synthesized ? `<span class="hub-badge hub-badge-amber">会话推断</span>` : ''}
          </div>
          <div class="hub-kv-grid">
            <div><span>系统 / 版本</span><strong>${esc(d.deviceOs || '—')} · ${esc(d.clientVersion || 'dev')}</strong></div>
            <div><span>最近心跳</span><strong>${fmtTime(d.lastHeartbeatAt)}</strong></div>
            <div><span>工作区 / 会话</span><strong>${d.activeWorktrees || 0} / ${d.activeSessions || 0}</strong></div>
            <div><span>本地监听</span><strong>${esc(d.listenAddr || '—')}</strong></div>
          </div>
          <div class="hub-card-actions">
            <button type="button" class="hub-btn hub-btn-sm" data-action="rename-device" data-device-id="${esc(d.deviceId)}" data-device-name="${esc(d.deviceName || '')}">重命名</button>
            ${isRevoked
              ? `<button type="button" class="hub-btn hub-btn-sm" data-action="restore-device" data-device-id="${esc(d.deviceId)}">恢复启用</button>`
              : `<button type="button" class="hub-btn hub-btn-sm hub-btn-danger" data-action="revoke-device" data-device-id="${esc(d.deviceId)}">解绑吊销</button>`}
          </div>
        </article>`;
      }).join('')}</div>` : `<div class="hub-card hub-empty">尚未绑定桌面端设备。点击右上角「绑定新设备」生成一次性配对码即可接入。</div>`}

      ${pairCodes.length ? `<div class="hub-card">
        <div class="hub-section-head">
          <h2 class="hub-section-title">待使用配对码</h2>
        </div>
        <div class="hub-table-wrap"><table class="hub-table">
          <thead><tr><th>前缀</th><th>状态</th><th>过期时间</th><th class="num">操作</th></tr></thead>
          <tbody>${pairCodes.map((p) => `<tr>
            <td class="mono">${esc(p.codePrefix)}••••</td>
            <td><span class="hub-badge hub-badge-amber">待兑换</span></td>
            <td class="mono">${fmtTime(p.expiresAt)}</td>
            <td class="num"><button type="button" class="hub-btn hub-btn-sm hub-btn-danger" data-action="revoke-invite" data-invite-id="${esc(p.id)}">撤销</button></td>
          </tr>`).join('')}</tbody>
        </table></div>
      </div>` : ''}
    `;
  }

  function renderSessions() {
    const projects = (state.overview && state.overview.projects) || [];
    const devices = (state.devices && state.devices.items) || [];
    const items = state.sessions || [];
    return `
      <form class="hub-card hub-dispatch-card" id="hubQuickDispatchForm">
        <div class="hub-section-head" style="margin-bottom:10px">
          <h2 class="hub-section-title">从网页轻量化投递任务到设备</h2>
          <span class="hub-section-sub">投递后在线桌面端实时接收并创建工作项</span>
        </div>
        <div class="hub-dispatch-row">
          <select class="hub-select" name="projectId" aria-label="目标项目">
            ${projects.length ? projects.map((p) => `<option value="${esc(p.id)}">${esc(p.name || p.key || p.id)}</option>`).join('') : '<option value="">默认项目</option>'}
          </select>
          <input class="hub-input" name="prompt" placeholder="一句话描述你要交给桌面端处理的事项或验证任务..." required>
          <button type="submit" class="hub-btn hub-btn-primary">投递任务</button>
        </div>
      </form>

      <div class="hub-toolbar">
        <div class="hub-toolbar-group">
          <input class="hub-input" id="hubSessionSearch" placeholder="搜索标题、仓库、分支或设备..." value="${esc(state.sessionQuery)}">
          <select class="hub-select" id="hubSessionDeviceFilter" aria-label="按设备筛选">
            <option value="">全部设备</option>
            ${devices.map((d) => `<option value="${esc(d.deviceId)}" ${state.deviceFilter === d.deviceId ? 'selected' : ''}>${esc(d.deviceName || d.deviceId)}</option>`).join('')}
          </select>
        </div>
        <span class="hub-section-sub">共 ${items.length} 条会话 / 交付记录</span>
      </div>

      ${items.length ? `<div class="hub-session-list">${items.map((s) => {
        const badge = s.candidateVersion
          ? `<span class="hub-badge hub-badge-blue">${esc(s.candidateVersion)} · ${esc(s.deliveryStage || '候选')}</span>`
          : (s.dirty ? `<span class="hub-badge hub-badge-amber">未提交变更</span>` : `<span class="hub-badge">${esc(s.status || 'active')}</span>`);
        return `<button type="button" class="hub-session-row" data-action="open-session" data-session-id="${esc(s.id)}">
          <div class="hub-session-main">
            <div class="hub-session-title">${esc(s.title || s.repoName || '未命名会话')}</div>
            <div class="hub-session-sub">
              <span>${esc(s.deviceName || s.deviceId || '云端')}</span>
              ${s.toolId ? `<span>${esc(s.toolId)}</span>` : ''}
              ${s.projectName ? `<span>${esc(s.projectName)}</span>` : ''}
              ${s.branch ? `<span class="mono">${esc(s.branch)}</span>` : ''}
              ${s.dirtySummary ? `<span>${esc(s.dirtySummary)}</span>` : ''}
            </div>
          </div>
          <div class="hub-session-side">
            ${badge}
            <span class="hub-section-sub mono">${fmtTime(s.syncedAt)}</span>
          </div>
        </button>`;
      }).join('')}</div>` : `<div class="hub-card hub-empty">暂无匹配的同步会话。</div>`}
    `;
  }

  function renderKnowledge() {
    const data = state.knowledge;
    if (!data) return `<div class="hub-loading">正在加载项目经验...</div>`;
    const atoms = data.tasteAtoms || [];
    const docs = data.kbDocs || [];

    return `
      <div class="hub-toolbar">
        <div class="hub-toolbar-group">
          <input class="hub-input" id="hubKBSearch" placeholder="搜索项目经验或参考资料..." value="${esc(state.kbQuery)}">
          <div class="hub-segmented">
            <button type="button" class="hub-seg-btn ${state.kbTab === 'all' ? 'is-active' : ''}" data-kbtab="all">全部</button>
            <button type="button" class="hub-seg-btn ${state.kbTab === 'taste' ? 'is-active' : ''}" data-kbtab="taste">必守规范 (${atoms.length})</button>
            <button type="button" class="hub-seg-btn ${state.kbTab === 'docs' ? 'is-active' : ''}" data-kbtab="docs">参考资料 (${docs.length})</button>
          </div>
        </div>
        <button type="button" class="hub-btn hub-btn-primary" data-action="new-taste-rule">分享新经验</button>
      </div>

      ${(state.kbTab === 'all' || state.kbTab === 'taste') ? `
        <div class="hub-card" style="margin-bottom:16px">
          <div class="hub-section-head">
            <h2 class="hub-section-title">必守规范（自动应用）</h2>
            <span class="hub-section-sub">发布后成员下次启动任务自动生效，停用后立即撤销</span>
          </div>
          ${atoms.length ? `<div class="hub-key-list">${atoms.map((a) => `
            <div class="hub-key-row">
              <div style="min-width:0">
                <div style="display:flex;align-items:center;gap:8px;flex-wrap:wrap;margin-bottom:4px">
                  <strong>${esc(a.title)}</strong>
                  <span class="hub-badge ${a.status === 'published' ? 'hub-badge-green' : (a.status === 'archived' ? '' : 'hub-badge-amber')}">${a.status === 'published' ? '已自动生效' : (a.status === 'archived' ? '已停用' : '草稿')}</span>
                </div>
                <div style="font-size:13px;color:var(--hub-ink-soft)">${esc(a.rule)}</div>
                ${a.rationale ? `<div class="hub-section-sub" style="margin-top:4px">${esc(a.rationale)}</div>` : ''}
              </div>
              <div class="hub-toolbar-group">
                ${a.status !== 'published' ? `<button type="button" class="hub-btn hub-btn-sm hub-btn-primary" data-action="publish-rule" data-rule-id="${esc(a.id)}">发布并自动生效</button>` : ''}
                ${a.status !== 'archived' ? `<button type="button" class="hub-btn hub-btn-sm" data-action="archive-rule" data-rule-id="${esc(a.id)}">停用撤销</button>` : ''}
              </div>
            </div>
          `).join('')}</div>` : `<div class="hub-empty">暂无必守规范</div>`}
        </div>
      ` : ''}

      ${(state.kbTab === 'all' || state.kbTab === 'docs') ? `
        <div class="hub-card">
          <div class="hub-section-head">
            <h2 class="hub-section-title">参考资料</h2>
          </div>
          ${docs.length ? `<div class="hub-key-list">${docs.map((doc) => `
            <div class="hub-key-row">
              <div style="min-width:0">
                <div style="display:flex;align-items:center;gap:8px;flex-wrap:wrap;margin-bottom:4px">
                  <strong>${esc(doc.title)}</strong>
                  ${doc.mandatory ? `<span class="hub-badge hub-badge-amber">必守规范</span>` : `<span class="hub-badge hub-badge-blue">参考资料</span>`}
                </div>
                <div class="hub-section-sub">${esc(doc.summary || '')}</div>
              </div>
              <button type="button" class="hub-btn hub-btn-sm" data-action="view-kb-doc" data-doc-id="${esc(doc.id)}">查看</button>
            </div>
          `).join('')}</div>` : `<div class="hub-empty">暂无团队共享文档</div>`}
        </div>
      ` : ''}
    `;
  }

  function scopeLabel(s) {
    if (s === 'team') return '团队全员共享';
    if (s === 'selected_members') return '指定成员共享';
    return '仅本人设备';
  }

  function renderKeys() {
    const data = state.keys;
    if (!data) return `<div class="hub-loading">正在加载密钥托管列表...</div>`;
    const myKeys = data.myKeys || [];
    const shared = data.sharedWithMe || [];
    const tokens = data.accessTokens || [];

    return `
      <div class="hub-card" style="margin-bottom:16px">
        <div class="hub-section-head">
          <div>
            <h2 class="hub-section-title">我托管与共享的模型 Key</h2>
            <span class="hub-section-sub">密钥加密落库，界面仅展示脱敏掩码；其他成员无法读取明文</span>
          </div>
          <button type="button" class="hub-btn hub-btn-primary" data-action="new-shared-key">添加并配置共享 Key</button>
        </div>
        ${myKeys.length ? `<div class="hub-key-list">${myKeys.map((k) => {
          const limit = k.dailyTokenLimit > 0 ? `${fmtNum(k.usedTokensToday)} / ${fmtNum(k.dailyTokenLimit)} 今日` : `已用 ${fmtNum(k.usedTokensTotal)}`;
          return `<div class="hub-key-row">
            <div style="min-width:0">
              <div style="display:flex;align-items:center;gap:8px;flex-wrap:wrap;margin-bottom:6px">
                <strong>${esc(k.label)}</strong>
                <span class="hub-badge">${esc(k.provider)}</span>
                <span class="hub-badge ${k.shareScope === 'team' ? 'hub-badge-blue' : (k.shareScope === 'selected_members' ? 'hub-badge-amber' : '')}">${scopeLabel(k.shareScope)}</span>
                <span class="hub-badge ${k.status === 'active' ? 'hub-badge-green' : 'hub-badge-amber'}">${k.status === 'active' ? '生效中' : '已暂停'}</span>
              </div>
              <div style="display:flex;align-items:center;gap:10px;flex-wrap:wrap">
                <span class="hub-key-secret">${esc(k.maskedPreview)}</span>
                <span class="hub-section-sub mono">${esc(k.envVarName || '')}</span>
                <span class="hub-section-sub mono">${limit}</span>
                ${k.allowDeviceSync ? `<span class="hub-section-sub">允许设备同步</span>` : ''}
              </div>
            </div>
            <div class="hub-toolbar-group">
              <button type="button" class="hub-btn hub-btn-sm" data-action="edit-shared-key" data-key-id="${esc(k.id)}">共享设置</button>
              <button type="button" class="hub-btn hub-btn-sm" data-action="toggle-shared-key" data-key-id="${esc(k.id)}" data-next-status="${k.status === 'active' ? 'paused' : 'active'}">${k.status === 'active' ? '暂停' : '恢复'}</button>
              <button type="button" class="hub-btn hub-btn-sm hub-btn-danger" data-action="delete-shared-key" data-key-id="${esc(k.id)}">吊销</button>
            </div>
          </div>`;
        }).join('')}</div>` : `<div class="hub-empty">暂未托管任何模型 API Key。点击右上角「添加并配置共享 Key」。</div>`}
      </div>

      <div class="hub-card" style="margin-bottom:16px">
        <div class="hub-section-head">
          <div>
            <h2 class="hub-section-title">团队共享给我的 Key</h2>
            <span class="hub-section-sub">受控托管模式：可直接使用配额，明文密钥不会下发给非归属人</span>
          </div>
        </div>
        ${shared.length ? `<div class="hub-key-list">${shared.map((k) => {
          const pct = k.dailyTokenLimit > 0 ? Math.min(100, Math.round((k.usedTokensToday / k.dailyTokenLimit) * 100)) : 0;
          return `<div class="hub-key-row">
            <div style="min-width:0;width:100%">
              <div style="display:flex;align-items:center;gap:8px;flex-wrap:wrap;margin-bottom:6px">
                <strong>${esc(k.label)}</strong>
                <span class="hub-badge">${esc(k.provider)}</span>
                <span class="hub-badge hub-badge-blue">归属: ${esc(k.ownerName || '团队成员')}</span>
                <span class="hub-badge hub-badge-green">可用</span>
              </div>
              <div style="display:flex;align-items:center;gap:10px;flex-wrap:wrap;margin-bottom:${k.dailyTokenLimit > 0 ? '6px' : '0'}">
                <span class="hub-key-secret">${esc(k.maskedPreview)}</span>
                ${(k.allowedModels || []).length ? `<span class="hub-section-sub">模型: ${esc(k.allowedModels.join(', '))}</span>` : `<span class="hub-section-sub">全部允许模型</span>`}
                <span class="hub-section-sub mono">${k.dailyTokenLimit > 0 ? `${fmtNum(k.usedTokensToday)} / ${fmtNum(k.dailyTokenLimit)} 今日` : '无日限额'}</span>
              </div>
              ${k.dailyTokenLimit > 0 ? `<div class="hub-meter" style="max-width:340px"><i style="width:${pct}%"></i></div>` : ''}
            </div>
          </div>`;
        }).join('')}</div>` : `<div class="hub-empty">当前没有队友向你共享可用的模型 Key。</div>`}
      </div>

      <div class="hub-card">
        <div class="hub-section-head">
          <div>
            <h2 class="hub-section-title">个人设备 / CLI 访问令牌</h2>
            <span class="hub-section-sub">供桌面端 Companion 或脚本调用 /api/v1/hub/* 与 /api/v1/*</span>
          </div>
          <button type="button" class="hub-btn" data-action="new-access-token">创建访问令牌</button>
        </div>
        ${tokens.length ? `<div class="hub-table-wrap"><table class="hub-table">
          <thead><tr><th>名称</th><th>前缀</th><th>创建时间</th><th class="num">操作</th></tr></thead>
          <tbody>${tokens.map((t) => `<tr>
            <td><strong>${esc(t.name)}</strong></td>
            <td class="mono">${esc(t.prefix || 'afp_')}••••</td>
            <td class="mono">${fmtTime(t.createdAt)}</td>
            <td class="num"><button type="button" class="hub-btn hub-btn-sm hub-btn-danger" data-action="revoke-access-token" data-token-id="${esc(t.id)}">吊销</button></td>
          </tr>`).join('')}</tbody>
        </table></div>` : `<div class="hub-empty">暂无访问令牌</div>`}
      </div>
    `;
  }

  function renderAccount() {
    const a = state.account;
    if (!a) return `<div class="hub-loading">正在加载账户与 GitHub 状态...</div>`;
    const u = a.user || {};
    const gh = a.github || {};
    const fullAccess = Boolean(a.teamFullAccess);
    const q = String(state.ghRepoQuery || '').trim().toLowerCase();
    const existingProjects = ((state.myWork && state.myWork.projects) || []);
    const boundBySlug = new Set(existingProjects.map((p) => String(p.id || '').toLowerCase()));
    const sortedRepos = (state.ghRepos || []).slice().sort((x, y) => {
      const xa = String(x.full_name || '').toLowerCase().startsWith('cloudwaveai/') ? 0 : 1;
      const ya = String(y.full_name || '').toLowerCase().startsWith('cloudwaveai/') ? 0 : 1;
      if (xa !== ya) return xa - ya;
      return String(x.full_name || '').localeCompare(String(y.full_name || ''));
    });
    const repos = q
      ? sortedRepos.filter((r) => String(r.full_name || '').toLowerCase().includes(q))
      : sortedRepos;
    const permLabels = {
      'project:create': '创建项目',
      'project:write': '读写项目',
      'work_item:create': '发起需求',
      'work_item:claim': '认领开发',
      'candidate:preview': '打开预览',
      'candidate:review': '复核退回',
      'candidate:signoff': '验收签收',
      'github:repo_access': '共享 GitHub 仓库',
      'knowledge:publish': '发布项目经验',
    };
    const perms = (a.permissions || []).map((k) => `<span class="hub-badge hub-badge-green">${esc(permLabels[k] || k)}</span>`).join('');
    const sourceText = gh.source === 'personal'
      ? `个人已连接 · ${esc(gh.accountLabel || 'GitHub')}`
      : (gh.source === 'team_shared'
        ? `继承团队共享 · ${esc(gh.accountLabel || 'GitHub')}${gh.ownerName ? '（由 ' + esc(gh.ownerName) + ' 提供）' : ''}`
        : '尚未连接 GitHub');

    return `
      <div class="hub-card" style="margin-bottom:16px">
        <div class="hub-section-head">
          <div>
            <h2 class="hub-section-title">账户与团队协作权限</h2>
            <span class="hub-section-sub">${esc(u.displayName || u.loginName || '')} · 所在空间：${esc(u.teamName || u.tenantId || 'default')}</span>
          </div>
          <span class="hub-badge ${fullAccess ? 'hub-badge-green' : 'hub-badge-blue'}">${fullAccess ? '团队初期全权限已开启' : (u.isAdmin ? '管理员权限' : '标准成员权限')}</span>
        </div>
        <div class="hub-notice" style="margin-bottom:12px">
          ${fullAccess
            ? '当前已开启团队初期全权限协作：所有已登录同事自动拥有项目读写、需求创建、候选预览、复核退回与验收签收权限，仍保留「执行人与复核人分离（Writer ≠ Reviewer）」底线。'
            : '当前采用按项目成员授权模式。'}
        </div>
        <div class="hub-tag-row">${perms}</div>
      </div>

      <div class="hub-card" style="margin-bottom:16px">
        <div class="hub-section-head">
          <div>
            <h2 class="hub-section-title">公司 GitHub 连接</h2>
            <span class="hub-section-sub">${sourceText}${gh.sharedWithTeam ? ' · 团队共享已就绪（不会向浏览器或他人暴露明文令牌）' : ''}</span>
          </div>
          <span class="hub-badge ${gh.connected ? 'hub-badge-green' : 'hub-badge-amber'}">${gh.connected ? '已连接' : '未连接'}</span>
        </div>
        <div class="hub-toolbar-group" style="margin-bottom:12px;flex-wrap:wrap">
          <button type="button" class="hub-btn hub-btn-primary" data-action="gh-device-start">网页一键授权 GitHub</button>
          <button type="button" class="hub-btn" data-action="gh-token-modal">${gh.source === 'personal' ? '更新个人 Token' : '填入个人 Token (PAT)'}</button>
          ${gh.connected ? `<button type="button" class="hub-btn" data-action="gh-refresh-repos">刷新仓库列表</button>` : ''}
          ${gh.source === 'personal' ? `<button type="button" class="hub-btn hub-btn-danger" data-action="gh-disconnect">断开我的连接</button>` : ''}
        </div>
        <div class="hub-section-sub">提示：若本机桌面端已登录 <code>gh</code> CLI，也可打开「Webuddy 桌面端 → 设置 → 同步本机 gh 到团队」一键同步。</div>
      </div>

      <div class="hub-card">
        <div class="hub-section-head">
          <div>
            <h2 class="hub-section-title">从公司 GitHub 仓库一键绑定项目</h2>
            <span class="hub-section-sub">绑定后全员无需手动配置本地路径映射，即可在 Web 与桌面端协同开发与验收</span>
          </div>
          <input class="hub-input" id="hubGHRepoSearch" placeholder="搜索仓库（如 WeExam）" value="${esc(state.ghRepoQuery || '')}" style="width:220px">
        </div>
        ${!gh.connected
          ? `<div class="hub-empty">请先在上方连接 GitHub（或由管理员在桌面端一键同步 <code>gh</code>），连接后此处将自动列出 <code>cloudwaveai/*</code> 等可访问仓库。</div>`
          : (state.ghReposError
            ? `<div class="hub-empty">拉取仓库列表失败：${esc(state.ghReposError)}</div>`
            : (repos.length
              ? `<div class="hub-key-list">${repos.slice(0, 60).map((r) => {
                const full = String(r.full_name || '');
                const slug = (full.split('/').pop() || '').toLowerCase().replace(/[^a-z0-9-]+/g, '-').replace(/^-|-$/g, '');
                const alreadyBound = boundBySlug.has(slug);
                const isOrg = full.toLowerCase().startsWith('cloudwaveai/');
                return `<div class="hub-key-row">
                  <div style="min-width:0">
                    <div style="display:flex;align-items:center;gap:8px;flex-wrap:wrap">
                      <strong>${esc(full)}</strong>
                      ${isOrg ? `<span class="hub-badge hub-badge-blue">公司仓库</span>` : ''}
                      <span class="hub-badge">${r.private ? '私有' : '公开'}</span>
                      <span class="hub-badge mono">${esc(r.default_branch || 'main')}</span>
                      ${alreadyBound ? `<span class="hub-badge hub-badge-green">已绑定项目</span>` : ''}
                    </div>
                  </div>
                  <div class="hub-toolbar-group">
                    <button type="button" class="hub-btn hub-btn-sm ${alreadyBound ? '' : 'hub-btn-primary'}"
                      data-action="gh-bind-project"
                      data-full-name="${esc(full)}"
                      data-html-url="${esc(r.html_url || '')}"
                      data-branch="${esc(r.default_branch || 'main')}">${alreadyBound ? '更新绑定' : '绑定为团队项目'}</button>
                  </div>
                </div>`;
              }).join('')}</div>`
              : `<div class="hub-empty">未找到匹配的 GitHub 仓库。</div>`))}
      </div>
    `;
  }

  function renderView() {
    const host = qs('#hubContent');
    if (!host) return;
    if (state.view === 'my-work') host.innerHTML = renderMyWork();
    else if (state.view === 'projects') host.innerHTML = renderProjects();
    else if (state.view === 'overview') host.innerHTML = renderOverview();
    else if (state.view === 'devices') host.innerHTML = renderDevices();
    else if (state.view === 'sessions') host.innerHTML = renderSessions();
    else if (state.view === 'knowledge') host.innerHTML = renderKnowledge();
    else if (state.view === 'keys') host.innerHTML = renderKeys();
    else if (state.view === 'account') host.innerHTML = renderAccount();
  }

  async function loadProjectDetail(pid) {
    const [cps, kb, mem] = await Promise.all([
      api(`/api/v1/checkpoints?scope=project&projectId=${encodeURIComponent(pid)}`).catch(() => ({ items: [] })),
      api(`/api/v1/projects/${encodeURIComponent(pid)}/effective-knowledge`).catch(() => ({ items: [] })),
      api(`/api/v1/projects/${encodeURIComponent(pid)}/members`).catch(() => ({ members: [] })),
    ]);
    state.projectDetail = {
      checkpoints: cps.items || [],
      knowledge: kb,
      members: mem.members || mem.items || [],
    };
  }

  async function loadCurrentView() {
    const content = qs('#hubContent');
    try {
      if (state.view === 'my-work' || state.view === 'projects') {
        const mw = await api('/api/v1/hub/my-work');
        state.myWork = mw;
        updateUserChrome(mw.user);
        if (state.view === 'projects' && state.selectedProjectId) {
          await loadProjectDetail(state.selectedProjectId);
        }
      } else if (state.view === 'overview') {
        const data = await api(`/api/v1/hub/overview?scope=${encodeURIComponent(state.scope)}&range=${encodeURIComponent(state.range)}`);
        state.overview = data;
        updateUserChrome(data.user);
      } else if (state.view === 'devices') {
        state.devices = await api(`/api/v1/hub/devices?scope=${encodeURIComponent(state.scope)}`);
      } else if (state.view === 'sessions') {
        const [ov, dev, ses] = await Promise.all([
          state.overview ? Promise.resolve(state.overview) : api(`/api/v1/hub/overview?scope=${encodeURIComponent(state.scope)}`),
          api(`/api/v1/hub/devices?scope=${encodeURIComponent(state.scope)}`),
          api(`/api/v1/hub/sessions?scope=${encodeURIComponent(state.scope)}&deviceId=${encodeURIComponent(state.deviceFilter)}&q=${encodeURIComponent(state.sessionQuery)}`),
        ]);
        state.overview = ov;
        updateUserChrome(ov.user);
        state.devices = dev;
        state.sessions = ses.items || [];
      } else if (state.view === 'knowledge') {
        state.knowledge = await api(`/api/v1/hub/knowledge?q=${encodeURIComponent(state.kbQuery)}`);
      } else if (state.view === 'keys') {
        state.keys = await api('/api/v1/hub/keys');
      } else if (state.view === 'account') {
        const [acct, mw] = await Promise.all([
          api('/api/v1/hub/account'),
          api('/api/v1/hub/my-work').catch(() => state.myWork || { projects: [] }),
        ]);
        state.account = acct;
        state.myWork = mw;
        updateUserChrome(acct.user);
        state.ghReposError = '';
        if (acct.github && acct.github.connected) {
          try {
            const rr = await api('/api/auth/github/repositories?page=1');
            state.ghRepos = rr.repositories || [];
          } catch (err) {
            state.ghRepos = [];
            state.ghReposError = err.message || '无法读取仓库列表';
          }
        } else {
          state.ghRepos = [];
        }
      }
      renderView();
    } catch (err) {
      if (content) {
        content.innerHTML = `<div class="hub-card hub-empty">加载失败：${esc(err.message || err)}</div>`;
      }
    }
  }

  async function openSessionDrawer(sessionId) {
    const s = (state.sessions || []).find((x) => x.id === sessionId);
    if (!s) return;
    const files = s.modifiedFiles || [];
    const turns = s.recentTurns || [];
    const deepResume = s.checkpointId
      ? `webuddy://continue?checkpointId=${encodeURIComponent(s.checkpointId)}`
      : (s.projectId ? `webuddy://continue?projectId=${encodeURIComponent(s.projectId)}` : 'webuddy://open');
    const cliResume = s.checkpointId
      ? `webuddy-companion deeplink "${deepResume}"`
      : (s.workItemId ? `webuddy-companion wake --topic "${String(s.workItemId)}"` : '');

    let candidateSection = '';
    if (s.workItemId && s.candidateId) {
      candidateSection = `
        <hr class="hub-divider">
        <div class="hub-section-head">
          <h3 class="hub-section-title">关联候选版本 · ${esc(s.candidateVersion || 'V1')}</h3>
          <span class="hub-badge hub-badge-blue">${esc(s.deliveryStage || '待验收')}</span>
        </div>
        <div class="hub-code-box">WorkItem: ${esc(s.workItemKey || s.workItemId)}\nTree SHA: ${esc(s.candidateTreeSHA || '—')}</div>
        <div class="hub-toolbar-group" style="margin-top:10px">
          <button type="button" class="hub-btn hub-btn-primary hub-btn-sm" data-action="launch-preview" data-wi-id="${esc(s.workItemId)}" data-cand-id="${esc(s.candidateId)}">启动并打开隔离预览</button>
          <a class="hub-btn hub-btn-sm" href="/?view=collab#wi:${encodeURIComponent(s.workItemId)}">打开完整评审视图</a>
        </div>
        <div id="hubDrawerPreviewArea" style="margin-top:10px"></div>
      `;
    }

    openDrawer(
      s.kind === 'work_item' ? '云端工作项' : '跨端同步会话',
      s.title || s.repoName || '会话详情',
      `
        <div class="hub-tag-row" style="margin-bottom:12px">
          <span class="hub-badge">${esc(s.deviceName || s.deviceId || '云端')}</span>
          ${s.toolId ? `<span class="hub-badge">${esc(s.toolId)}</span>` : ''}
          ${s.branch ? `<span class="hub-badge mono">${esc(s.branch)}</span>` : ''}
          <span class="hub-badge">${fmtTime(s.syncedAt)}</span>
        </div>
        ${s.summary ? `<p style="margin:0 0 12px;color:var(--hub-ink-soft)">${esc(s.summary)}</p>` : ''}
        <div class="hub-toolbar-group" style="margin-bottom:12px">
          <a class="hub-btn hub-btn-primary hub-btn-sm" href="${esc(deepResume)}">接着做</a>
          ${s.checkpointId ? `<a class="hub-btn hub-btn-sm" href="webuddy://continue?checkpointId=${encodeURIComponent(s.checkpointId)}&mode=co_work">一起做</a>` : ''}
          ${cliResume ? `<button type="button" class="hub-btn hub-btn-sm" data-action="copy-text" data-copy="${esc(cliResume)}">复制接力链接</button>` : ''}
        </div>
        ${files.length ? `<div class="hub-form-group"><div class="hub-form-label">变更文件 (${files.length})</div><div class="hub-code-box">${esc(files.join('\n'))}</div></div>` : ''}
        ${turns.length ? `<div class="hub-form-group"><div class="hub-form-label">最近同步对话</div>${turns.map((t) => `<div class="hub-turn"><div class="hub-turn-role">${esc(t.role)}</div><div>${esc(t.text)}</div></div>`).join('')}</div>` : ''}
        ${s.handoffMarkdown ? `<div class="hub-form-group"><div class="hub-form-label">交接摘要</div><div class="hub-code-box">${esc(s.handoffMarkdown)}</div></div>` : ''}
        ${candidateSection}
      `
    );
  }

  function openKeyModal(existing) {
    const members = (state.keys && state.keys.teamMembers) || [];
    const k = existing || {
      label: '',
      provider: 'anthropic',
      baseUrl: '',
      envVarName: '',
      allowedModels: [],
      shareScope: 'private',
      sharedUserIds: [],
      allowDeviceSync: true,
      dailyTokenLimit: 0,
    };
    const selectedSet = new Set(k.sharedUserIds || []);
    openModal(
      existing ? '编辑共享 Key 设置' : '添加并配置共享 Key',
      `
        <form id="hubKeyForm" data-key-id="${existing ? esc(existing.id) : ''}">
          <div class="hub-form-group">
            <label class="hub-form-label">名称</label>
            <input class="hub-input" style="width:100%" name="label" value="${esc(k.label)}" placeholder="例如：团队主力 Claude Key" required>
          </div>
          <div class="hub-form-grid">
            <div class="hub-form-group">
              <label class="hub-form-label">服务商</label>
              <select class="hub-select" style="width:100%" name="provider">
                ${['anthropic', 'openai', 'google', 'codebuddy', 'ark', 'custom'].map((p) => `<option value="${p}" ${k.provider === p ? 'selected' : ''}>${p}</option>`).join('')}
              </select>
            </div>
            <div class="hub-form-group">
              <label class="hub-form-label">每日 Token 限额 (0 为不限)</label>
              <input class="hub-input" style="width:100%" type="number" min="0" name="dailyTokenLimit" value="${k.dailyTokenLimit || 0}">
            </div>
          </div>
          <div class="hub-form-group">
            <label class="hub-form-label">${existing ? '轮换密钥（留空表示保持原密钥）' : 'API Key 密钥'}</label>
            <input class="hub-input mono" style="width:100%" type="password" name="secret" placeholder="${existing ? '不修改请留空' : 'sk-...'}" ${existing ? '' : 'required'}>
            <div class="hub-form-help">保存后仅服务端 AES-GCM 密文存储，页面仅展示脱敏掩码。</div>
          </div>
          <div class="hub-form-group">
            <label class="hub-form-label">允许模型（逗号分隔，留空不限）</label>
            <input class="hub-input mono" style="width:100%" name="allowedModels" value="${esc((k.allowedModels || []).join(', '))}" placeholder="claude-sonnet-4, gpt-5">
          </div>
          <div class="hub-form-group">
            <label class="hub-form-label">共享范围</label>
            <select class="hub-select" style="width:100%" name="shareScope" id="hubKeyScopeSelect">
              <option value="private" ${k.shareScope === 'private' ? 'selected' : ''}>仅个人绑定设备私有</option>
              <option value="team" ${k.shareScope === 'team' ? 'selected' : ''}>团队全员共享（受控托管，不暴露明文）</option>
              <option value="selected_members" ${k.shareScope === 'selected_members' ? 'selected' : ''}>指定团队成员共享</option>
            </select>
          </div>
          <div class="hub-form-group" id="hubKeyMembersWrap" ${k.shareScope === 'selected_members' ? '' : 'hidden'}>
            <label class="hub-form-label">选择可使用的成员</label>
            <div class="hub-member-checks">
              ${members.length ? members.map((m) => `<label class="hub-check-pill"><input type="checkbox" name="sharedUserIds" value="${esc(m.id)}" ${selectedSet.has(m.id) ? 'checked' : ''}><span>${esc(m.name || m.loginName)}</span></label>`).join('') : '<span class="hub-section-sub">暂无其他团队成员</span>'}
            </div>
          </div>
          <div class="hub-form-group">
            <label class="hub-check-pill"><input type="checkbox" name="allowDeviceSync" ${k.allowDeviceSync !== false ? 'checked' : ''}><span>允许已绑定且未吊销的桌面端同步元数据/运行时环境</span></label>
          </div>
          <div style="display:flex;justify-content:flex-end;gap:8px;margin-top:16px">
            <button type="button" class="hub-btn" data-action="close-modal">取消</button>
            <button type="submit" class="hub-btn hub-btn-primary">${existing ? '保存更新' : '加密保存'}</button>
          </div>
        </form>
      `
    );
    const scopeSel = qs('#hubKeyScopeSelect');
    if (scopeSel) {
      scopeSel.addEventListener('change', () => {
        const wrap = qs('#hubKeyMembersWrap');
        if (wrap) wrap.hidden = scopeSel.value !== 'selected_members';
      });
    }
  }

  function connectSSE() {
    if (typeof EventSource === 'undefined') return;
    if (state.sse) {
      try { state.sse.close(); } catch (_) {}
    }
    const dot = qs('#hubLiveDot');
    const lbl = qs('#hubLiveLabel');
    const es = new EventSource('/api/v1/events');
    state.sse = es;
    es.onopen = () => {
      if (dot) dot.classList.add('is-online');
      if (lbl) lbl.textContent = '实时同步已连接';
    };
    es.onerror = () => {
      if (dot) dot.classList.remove('is-online');
      if (lbl) lbl.textContent = '重连事件流中';
    };
    const refresh = () => {
      if (document.hidden) return;
      void loadCurrentView();
    };
    ['device_changed', 'usage_updated', 'keys_changed', 'taste_changed', 'work_item_changed', 'session_dispatched'].forEach((evt) => {
      es.addEventListener(evt, refresh);
    });
  }

  // Event delegation (Zero inline handlers — Strict CSP compliant)
  document.addEventListener('click', async (e) => {
    const navBtn = e.target.closest('[data-nav]');
    if (navBtn) {
      e.preventDefault();
      setView(navBtn.getAttribute('data-nav'));
      return;
    }

    const scopeBtn = e.target.closest('[data-scope]');
    if (scopeBtn) {
      state.scope = scopeBtn.getAttribute('data-scope') === 'team' ? 'team' : 'mine';
      document.querySelectorAll('[data-scope]').forEach((b) => {
        b.classList.toggle('is-active', b.getAttribute('data-scope') === state.scope);
      });
      await loadCurrentView();
      return;
    }

    const rangeBtn = e.target.closest('[data-range]');
    if (rangeBtn) {
      state.range = rangeBtn.getAttribute('data-range') || '14d';
      await loadCurrentView();
      return;
    }

    const kbTabBtn = e.target.closest('[data-kbtab]');
    if (kbTabBtn) {
      state.kbTab = kbTabBtn.getAttribute('data-kbtab') || 'all';
      renderView();
      return;
    }

    const projTabBtn = e.target.closest('[data-projtab]');
    if (projTabBtn) {
      state.projectTab = projTabBtn.getAttribute('data-projtab') || 'tasks';
      renderView();
      return;
    }

    const actBtn = e.target.closest('[data-action]');
    if (!actBtn) return;
    const action = actBtn.getAttribute('data-action');

    try {
      if (action === 'close-modal') {
        closeModal();
      } else if (action === 'open-project') {
        state.selectedProjectId = actBtn.getAttribute('data-project-id') || '';
        state.projectTab = 'tasks';
        setView('projects');
      } else if (action === 'back-projects') {
        state.selectedProjectId = '';
        renderView();
      } else if (action === 'invite-project') {
        const pid = actBtn.getAttribute('data-project-id') || '';
        const pname = actBtn.getAttribute('data-project-name') || pid;
        const res = await api('/api/v1/hub/devices/pair-code', {
          method: 'POST',
          body: JSON.stringify({ label: '邀请加入项目 ' + pname, projectIds: [pid] }),
        });
        openModal('邀请同事加入「' + pname + '」', `
          <div class="hub-section-sub">把下面一次性邀请码或链接发给同事，点开即可自动入组并准备项目：</div>
          <div class="hub-pair-code">${esc(res.code)}</div>
          <div class="hub-toolbar-group" style="justify-content:flex-end;margin-top:12px">
            <button type="button" class="hub-btn" data-action="copy-text" data-copy="${esc(res.code)}">复制邀请码</button>
            <a class="hub-btn hub-btn-primary" href="${esc(res.deepLink)}">打开桌面端</a>
          </div>
        `);
      } else if (action === 'new-handoff-cp') {
        const projs = (state.myWork && state.myWork.projects) || [];
        openModal('共享讨论与交接摘要', `
          <form id="hubHandoffForm">
            <div class="hub-form-group">
              <label class="hub-form-label">所属项目</label>
              <select class="hub-select" style="width:100%" name="projectId">
                ${projs.map((p) => `<option value="${esc(p.id)}">${esc(p.name || p.id)}</option>`).join('')}
              </select>
            </div>
            <div class="hub-form-group">
              <label class="hub-form-label">讨论 / 交接标题</label>
              <input class="hub-input" style="width:100%" name="goal" placeholder="例如：订单金额精度修复（含代码请从桌面端交接）" required>
            </div>
            <div class="hub-form-group">
              <label class="hub-form-label">已完成（每行一条）</label>
              <textarea class="hub-textarea" name="completed" placeholder="已完成核心逻辑修改"></textarea>
            </div>
            <div class="hub-form-group">
              <label class="hub-form-label">关键决定（每行一条）</label>
              <textarea class="hub-textarea" name="decisions" placeholder="保持旧接口兼容"></textarea>
            </div>
            <div class="hub-form-group">
              <label class="hub-form-label">下一步待办（每行一条）</label>
              <textarea class="hub-textarea" name="remaining" placeholder="补充边界场景测试"></textarea>
            </div>
            <div style="display:flex;justify-content:flex-end;gap:8px">
              <button type="button" class="hub-btn" data-action="close-modal">取消</button>
              <button type="submit" class="hub-btn hub-btn-primary">生成交接链接</button>
            </div>
          </form>
        `);
      } else if (action === 'view-cp') {
        const cpId = actBtn.getAttribute('data-cp-id');
        const res = await api('/api/v1/checkpoints/' + encodeURIComponent(cpId));
        const cp = res.checkpoint || {};
        openDrawer('工作现场', cp.goal || '交接详情', `
          <div class="hub-tag-row" style="margin-bottom:10px">
            <span class="hub-badge">${esc(cp.createdByName || '同事')}</span>
            <span class="hub-badge ${cp.hasCodeSnapshot ? 'hub-badge-green' : 'hub-badge-amber'}">${cp.hasCodeSnapshot ? '含代码快照' : '纯讨论'}</span>
          </div>
          <div class="hub-toolbar-group" style="margin-bottom:12px">
            <a class="hub-btn hub-btn-primary hub-btn-sm" href="webuddy://continue?checkpointId=${encodeURIComponent(cp.id)}">接着做</a>
            <a class="hub-btn hub-btn-sm" href="webuddy://continue?checkpointId=${encodeURIComponent(cp.id)}&mode=co_work">一起做</a>
            <button type="button" class="hub-btn hub-btn-sm" data-action="copy-text" data-copy="webuddy://continue?checkpointId=${esc(cp.id)}">复制接力链接</button>
          </div>
          ${(cp.completed || []).length ? `<div class="hub-form-group"><div class="hub-form-label">已完成</div><ul class="hub-cp-list">${cp.completed.map((x) => `<li>${esc(x)}</li>`).join('')}</ul></div>` : ''}
          ${(cp.decisions || []).length ? `<div class="hub-form-group"><div class="hub-form-label">关键决定</div><ul class="hub-cp-list">${cp.decisions.map((x) => `<li>${esc(x)}</li>`).join('')}</ul></div>` : ''}
          ${(cp.remaining || []).length ? `<div class="hub-form-group"><div class="hub-form-label">下一步</div><ul class="hub-cp-list">${cp.remaining.map((x) => `<li>${esc(x)}</li>`).join('')}</ul></div>` : ''}
          ${(cp.changedFiles || []).length ? `<div class="hub-form-group"><div class="hub-form-label">涉及文件</div><div class="hub-code-box">${esc(cp.changedFiles.join('\n'))}</div></div>` : ''}
        `);
      } else if (action === 'copy-text') {
        await copyText(actBtn.getAttribute('data-copy') || '');
      } else if (action === 'new-pair-code') {
        const res = await api('/api/v1/hub/devices/pair-code', { method: 'POST', body: '{}' });
        openModal('绑定新设备', `
          <div class="hub-section-sub">请在 10 分钟内于桌面端 Companion 或终端输入以下一次性配对码：</div>
          <div class="hub-pair-code">${esc(res.code)}</div>
          <div class="hub-form-label">CLI 一键配对命令</div>
          <div class="hub-code-box">${esc(res.cliCommand)}</div>
          <div class="hub-toolbar-group" style="justify-content:flex-end;margin-top:12px">
            <button type="button" class="hub-btn" data-action="copy-text" data-copy="${esc(res.code)}">复制配对码</button>
            <button type="button" class="hub-btn" data-action="copy-text" data-copy="${esc(res.cliCommand)}">复制命令</button>
            <a class="hub-btn hub-btn-primary" href="${esc(res.deepLink)}">唤醒桌面端配对</a>
          </div>
        `);
        await loadCurrentView();
      } else if (action === 'revoke-invite') {
        await api('/api/onboarding/invites/' + encodeURIComponent(actBtn.getAttribute('data-invite-id')), { method: 'DELETE' });
        toast('配对码已撤销');
        await loadCurrentView();
      } else if (action === 'rename-device') {
        const id = actBtn.getAttribute('data-device-id');
        const oldName = actBtn.getAttribute('data-device-name') || '';
        openModal('重命名设备', `
          <form id="hubRenameDeviceForm" data-device-id="${esc(id)}">
            <div class="hub-form-group">
              <label class="hub-form-label">设备显示名称</label>
              <input class="hub-input" style="width:100%" name="deviceName" value="${esc(oldName)}" required>
            </div>
            <div style="display:flex;justify-content:flex-end;gap:8px">
              <button type="button" class="hub-btn" data-action="close-modal">取消</button>
              <button type="submit" class="hub-btn hub-btn-primary">保存</button>
            </div>
          </form>
        `);
      } else if (action === 'revoke-device') {
        const id = actBtn.getAttribute('data-device-id');
        await api('/api/v1/hub/devices/' + encodeURIComponent(id), { method: 'DELETE' });
        toast('设备已解绑吊销');
        await loadCurrentView();
      } else if (action === 'restore-device') {
        const id = actBtn.getAttribute('data-device-id');
        await api('/api/v1/hub/devices/' + encodeURIComponent(id), {
          method: 'PATCH',
          body: JSON.stringify({ status: 'active' }),
        });
        toast('设备已恢复启用');
        await loadCurrentView();
      } else if (action === 'open-session') {
        await openSessionDrawer(actBtn.getAttribute('data-session-id'));
      } else if (action === 'launch-preview') {
        const wiId = actBtn.getAttribute('data-wi-id');
        const candId = actBtn.getAttribute('data-cand-id');
        const area = qs('#hubDrawerPreviewArea');
        if (area) area.innerHTML = `<div class="hub-section-sub">正在启动隔离预览沙箱...</div>`;
        const res = await api(`/api/v1/work-items/${encodeURIComponent(wiId)}/candidates/${encodeURIComponent(candId)}/preview/launch`, {
          method: 'POST',
          body: '{}',
        });
        const url = res.authBootstrapUrl || res.previewUrl || (res.preview && (res.preview.authBootstrapUrl || res.preview.previewUrl)) || '';
        if (area) {
          area.innerHTML = url
            ? `<div class="hub-notice">隔离预览已就绪：<a href="${esc(url)}" target="_blank" rel="noopener" style="text-decoration:underline">打开隔离预览</a></div>`
            : `<div class="hub-section-sub">已触发预览启动。</div>`;
        }
      } else if (action === 'new-taste-rule') {
        openModal('分享项目经验', `
          <form id="hubRuleForm">
            <div class="hub-form-grid">
              <div class="hub-form-group">
                <label class="hub-form-label">标题</label>
                <input class="hub-input" style="width:100%" name="title" placeholder="例如：禁止硬编码端口" required>
              </div>
              <div class="hub-form-group">
                <label class="hub-form-label">维度</label>
                <select class="hub-select" style="width:100%" name="dimension">
                  <option value="architecture">架构设计</option>
                  <option value="safety">安全边界</option>
                  <option value="testing">测试验证</option>
                  <option value="ui_ux">界面审美</option>
                  <option value="workflow">协作流程</option>
                  <option value="code_style">代码风格</option>
                </select>
              </div>
            </div>
            <div class="hub-form-group">
              <label class="hub-form-label">规则内容</label>
              <textarea class="hub-textarea" name="rule" placeholder="明确可执行的规则约束..." required></textarea>
            </div>
            <div class="hub-form-group">
              <label class="hub-form-label">背景原因（可选）</label>
              <input class="hub-input" style="width:100%" name="rationale" placeholder="源自哪次排障或评审经验">
            </div>
            <div style="display:flex;justify-content:flex-end;gap:8px">
              <button type="button" class="hub-btn" data-action="close-modal">取消</button>
              <button type="submit" class="hub-btn hub-btn-primary">保存规则</button>
            </div>
          </form>
        `);
      } else if (action === 'publish-rule' || action === 'archive-rule') {
        const ruleId = actBtn.getAttribute('data-rule-id');
        await api('/api/v1/hub/knowledge/rules', {
          method: 'POST',
          body: JSON.stringify({ action: action === 'publish-rule' ? 'publish' : 'archive', id: ruleId }),
        });
        toast(action === 'publish-rule' ? '已发布到团队共享知识库' : '已归档');
        await loadCurrentView();
      } else if (action === 'view-kb-doc') {
        const docId = actBtn.getAttribute('data-doc-id');
        const doc = ((state.knowledge && state.knowledge.kbDocs) || []).find((x) => x.id === docId);
        if (doc) {
          openDrawer('团队共享知识文档', doc.title, `<div class="hub-code-box">${esc(doc.content || doc.body || doc.summary || '')}</div>`);
        }
      } else if (action === 'new-shared-key') {
        openKeyModal(null);
      } else if (action === 'edit-shared-key') {
        const kid = actBtn.getAttribute('data-key-id');
        const k = ((state.keys && state.keys.myKeys) || []).find((x) => x.id === kid);
        if (k) openKeyModal(k);
      } else if (action === 'toggle-shared-key') {
        const kid = actBtn.getAttribute('data-key-id');
        const nextStatus = actBtn.getAttribute('data-next-status');
        await api('/api/v1/hub/keys/' + encodeURIComponent(kid), {
          method: 'PATCH',
          body: JSON.stringify({ status: nextStatus }),
        });
        toast(nextStatus === 'active' ? 'Key 已恢复生效' : 'Key 已暂停共享');
        await loadCurrentView();
      } else if (action === 'delete-shared-key') {
        const kid = actBtn.getAttribute('data-key-id');
        await api('/api/v1/hub/keys/' + encodeURIComponent(kid), { method: 'DELETE' });
        toast('Key 已吊销');
        await loadCurrentView();
      } else if (action === 'new-access-token') {
        openModal('创建个人设备 / CLI 访问令牌', `
          <form id="hubTokenForm">
            <div class="hub-form-group">
              <label class="hub-form-label">令牌名称</label>
              <input class="hub-input" style="width:100%" name="name" placeholder="例如：MacBook Pro Companion" required>
            </div>
            <div style="display:flex;justify-content:flex-end;gap:8px">
              <button type="button" class="hub-btn" data-action="close-modal">取消</button>
              <button type="submit" class="hub-btn hub-btn-primary">生成令牌</button>
            </div>
          </form>
        `);
      } else if (action === 'revoke-access-token') {
        await api('/api/auth/tokens/' + encodeURIComponent(actBtn.getAttribute('data-token-id')), { method: 'DELETE' });
        toast('访问令牌已吊销');
        await loadCurrentView();
      } else if (action === 'gh-device-start') {
        if (state.ghPollTimer) {
          clearInterval(state.ghPollTimer);
          state.ghPollTimer = null;
        }
        const dev = await api('/api/auth/github/device', { method: 'POST', body: '{}' });
        openModal('连接公司 GitHub 账号', `
          <div class="hub-section-sub" style="margin-bottom:8px">1. 复制下方一次性授权码；2. 打开 GitHub 验证页粘贴并授权（包含组织仓库访问）。</div>
          <div class="hub-pair-code">${esc(dev.userCode)}</div>
          <div class="hub-toolbar-group" style="justify-content:flex-end;margin-top:12px">
            <button type="button" class="hub-btn" data-action="copy-text" data-copy="${esc(dev.userCode)}">复制授权码</button>
            <a class="hub-btn hub-btn-primary" href="${esc(dev.verificationUri)}" target="_blank" rel="noopener">打开 GitHub 授权页</a>
          </div>
          <div class="hub-section-sub" id="hubGHPollStatus" style="margin-top:10px">正在等待你在 GitHub 完成授权...</div>
        `);
        const stepMs = Math.max(5, Number(dev.interval || 5)) * 1000;
        state.ghPollTimer = window.setInterval(async () => {
          try {
            const p = await api('/api/auth/github/poll', {
              method: 'POST',
              body: JSON.stringify({ flowId: dev.flowId }),
            });
            if (p.status === 'connected') {
              clearInterval(state.ghPollTimer);
              state.ghPollTimer = null;
              closeModal();
              toast('GitHub 已连接：@' + (p.login || ''));
              await loadCurrentView();
            }
          } catch (err) {
            clearInterval(state.ghPollTimer);
            state.ghPollTimer = null;
            const st = qs('#hubGHPollStatus');
            if (st) st.textContent = err.message || '授权已过期，请重试';
          }
        }, stepMs);
      } else if (action === 'gh-token-modal') {
        openModal('使用个人访问令牌 (PAT) 连接 GitHub', `
          <form id="hubGHTokenForm">
            <div class="hub-form-group">
              <label class="hub-form-label">GitHub Personal Access Token（需具备 repo 权限）</label>
              <input class="hub-input mono" style="width:100%" type="password" name="token" placeholder="ghp_... / gho_... / github_pat_..." required>
              <div class="hub-form-help">令牌将仅提交至服务器核验并保存，页面与日志绝不回显明文。初期全权限模式下可供团队成员拉取仓库。</div>
            </div>
            <div style="display:flex;justify-content:flex-end;gap:8px">
              <button type="button" class="hub-btn" data-action="close-modal">取消</button>
              <button type="submit" class="hub-btn hub-btn-primary">验证并连接</button>
            </div>
          </form>
        `);
      } else if (action === 'gh-disconnect') {
        await api('/api/v1/hub/github/token', { method: 'DELETE' });
        toast('已断开个人 GitHub 连接');
        await loadCurrentView();
      } else if (action === 'gh-refresh-repos') {
        await loadCurrentView();
        toast('已刷新 GitHub 仓库列表');
      } else if (action === 'gh-bind-project') {
        const fullName = actBtn.getAttribute('data-full-name') || '';
        const htmlUrl = actBtn.getAttribute('data-html-url') || '';
        const branch = actBtn.getAttribute('data-branch') || 'main';
        const res = await api('/api/v1/hub/github/bind-project', {
          method: 'POST',
          body: JSON.stringify({ fullName, htmlUrl, defaultBranch: branch }),
        });
        toast(`已绑定项目：${(res.project && res.project.name) || fullName}`);
        await loadCurrentView();
      }
    } catch (err) {
      toast(err.message || '操作失败', 'error');
    }
  });

  document.addEventListener('submit', async (e) => {
    const form = e.target;
    if (!(form instanceof HTMLFormElement)) return;
    if (!form.id) return;
    e.preventDefault();
    const fd = new FormData(form);

    try {
      if (form.id === 'hubQuickDispatchForm') {
        const prompt = String(fd.get('prompt') || '').trim();
        if (!prompt) return;
        await api('/api/v1/hub/sessions/quick-dispatch', {
          method: 'POST',
          body: JSON.stringify({
            projectId: String(fd.get('projectId') || ''),
            prompt,
          }),
        });
        toast('任务已投递至云端，在线桌面端可立即接单');
        form.reset();
        await loadCurrentView();
      } else if (form.id === 'hubRenameDeviceForm') {
        const id = form.getAttribute('data-device-id');
        await api('/api/v1/hub/devices/' + encodeURIComponent(id), {
          method: 'PATCH',
          body: JSON.stringify({ deviceName: String(fd.get('deviceName') || '').trim() }),
        });
        closeModal();
        toast('已更新设备名称');
        await loadCurrentView();
      } else if (form.id === 'hubHandoffForm') {
        const lines = (k) => String(fd.get(k) || '').split('\n').map((s) => s.trim()).filter(Boolean);
        const res = await api('/api/v1/checkpoints', {
          method: 'POST',
          body: JSON.stringify({
            projectId: String(fd.get('projectId') || ''),
            collabMode: 'watch',
            goal: String(fd.get('goal') || '').trim(),
            completed: lines('completed'),
            decisions: lines('decisions'),
            remaining: lines('remaining'),
          }),
        });
        openModal('已生成交接链接', `
          <div class="hub-section-sub">把链接发给同事，点开即可一键查看或接着做：</div>
          <div class="hub-code-box">${esc(res.deepLink)}</div>
          <div class="hub-toolbar-group" style="justify-content:flex-end;margin-top:12px">
            <button type="button" class="hub-btn hub-btn-primary" data-action="copy-text" data-copy="${esc(res.deepLink)}">复制接力链接</button>
            <button type="button" class="hub-btn" data-action="close-modal">完成</button>
          </div>
        `);
        await loadCurrentView();
      } else if (form.id === 'hubRuleForm') {
        await api('/api/v1/hub/knowledge/rules', {
          method: 'POST',
          body: JSON.stringify({
            action: 'create',
            title: String(fd.get('title') || '').trim(),
            dimension: String(fd.get('dimension') || 'workflow'),
            rule: String(fd.get('rule') || '').trim(),
            rationale: String(fd.get('rationale') || '').trim(),
          }),
        });
        closeModal();
        toast('规则已保存');
        await loadCurrentView();
      } else if (form.id === 'hubKeyForm') {
        const id = form.getAttribute('data-key-id');
        const modelsRaw = String(fd.get('allowedModels') || '');
        const allowedModels = modelsRaw.split(',').map((s) => s.trim()).filter(Boolean);
        const sharedUserIds = fd.getAll('sharedUserIds').map((v) => Number(v)).filter((n) => n > 0);
        const payload = {
          label: String(fd.get('label') || '').trim(),
          provider: String(fd.get('provider') || 'anthropic'),
          dailyTokenLimit: Number(fd.get('dailyTokenLimit') || 0),
          shareScope: String(fd.get('shareScope') || 'private'),
          sharedUserIds,
          allowedModels,
          allowDeviceSync: form.querySelector('input[name="allowDeviceSync"]').checked,
        };
        const secretVal = String(fd.get('secret') || '').trim();
        if (secretVal) payload.secret = secretVal;
        if (id) {
          await api('/api/v1/hub/keys/' + encodeURIComponent(id), { method: 'PATCH', body: JSON.stringify(payload) });
          toast('共享设置已更新');
        } else {
          await api('/api/v1/hub/keys', { method: 'POST', body: JSON.stringify(payload) });
          toast('Key 已加密保存');
        }
        closeModal();
        await loadCurrentView();
      } else if (form.id === 'hubTokenForm') {
        const res = await api('/api/auth/tokens', {
          method: 'POST',
          body: JSON.stringify({ name: String(fd.get('name') || '').trim() }),
        });
        const rawTok = res.token || (res.data && res.data.token) || '';
        openModal('访问令牌已生成（仅展示一次）', `
          <div class="hub-notice">请立即复制保存此令牌，关闭弹窗后系统不再显示明文。</div>
          <div class="hub-code-box">${esc(rawTok)}</div>
          <div class="hub-toolbar-group" style="justify-content:flex-end;margin-top:12px">
            <button type="button" class="hub-btn hub-btn-primary" data-action="copy-text" data-copy="${esc(rawTok)}">复制令牌</button>
            <button type="button" class="hub-btn" data-action="close-modal">完成</button>
          </div>
        `);
        await loadCurrentView();
      } else if (form.id === 'hubGHTokenForm') {
        const res = await api('/api/v1/hub/github/token', {
          method: 'POST',
          body: JSON.stringify({ token: String(fd.get('token') || '').trim() }),
        });
        closeModal();
        toast('GitHub 已验证连接：@' + (res.login || ''));
        await loadCurrentView();
      }
    } catch (err) {
      toast(err.message || '提交失败', 'error');
    }
  });

  document.addEventListener('change', (e) => {
    if (e.target && e.target.id === 'hubSessionDeviceFilter') {
      state.deviceFilter = e.target.value || '';
      void loadCurrentView();
    }
  });

  let searchTimer = null;
  document.addEventListener('input', (e) => {
    if (e.target && e.target.id === 'hubSessionSearch') {
      state.sessionQuery = e.target.value || '';
      clearTimeout(searchTimer);
      searchTimer = setTimeout(() => void loadCurrentView(), 220);
    } else if (e.target && e.target.id === 'hubKBSearch') {
      state.kbQuery = e.target.value || '';
      clearTimeout(searchTimer);
      searchTimer = setTimeout(() => void loadCurrentView(), 220);
    } else if (e.target && e.target.id === 'hubGHRepoSearch') {
      state.ghRepoQuery = e.target.value || '';
      const pos = e.target.selectionStart;
      renderView();
      const refocused = qs('#hubGHRepoSearch');
      if (refocused) {
        refocused.focus();
        try { refocused.setSelectionRange(pos, pos); } catch (_) {}
      }
    }
  });

  document.addEventListener('keydown', (e) => {
    const tag = (e.target && e.target.tagName) || '';
    if (tag === 'INPUT' || tag === 'TEXTAREA' || tag === 'SELECT' || e.metaKey || e.ctrlKey || e.altKey) return;
    const keys = { '1': 'my-work', '2': 'projects', '3': 'knowledge', '4': 'overview', '5': 'devices', '6': 'keys', '7': 'account' };
    if (keys[e.key]) {
      setView(keys[e.key]);
    } else if (e.key === 'Escape') {
      closeModal();
      closeDrawer();
    }
  });

  window.addEventListener('hashchange', () => {
    const v = parseRouteView();
    if (v !== state.view) setView(v, false);
  });

  function init() {
    qs('#hubRefreshBtn').addEventListener('click', () => void loadCurrentView());
    qs('#hubThemeBtn').addEventListener('click', () => {
      const root = document.documentElement;
      const isDark = root.getAttribute('data-theme') === 'dark' || root.classList.contains('dark');
      const next = isDark ? 'light' : 'dark';
      root.setAttribute('data-theme', next);
      root.classList.toggle('dark', next === 'dark');
      try {
        localStorage.setItem('theme', next);
        localStorage.setItem('agentflow.theme', next);
      } catch (_) {}
    });
    const userCard = qs('#hubUserCard');
    if (userCard) {
      userCard.addEventListener('click', (ev) => {
        if (ev.target && ev.target.closest('#hubLogoutBtn')) return;
        setView('account');
      });
    }
    qs('#hubLogoutBtn').addEventListener('click', async () => {
      try {
        await fetch('/api/auth/logout', { method: 'POST', credentials: 'same-origin' });
      } catch (_) {}
      window.location.href = '/login.html';
    });
    qs('#hubDrawerClose').addEventListener('click', closeDrawer);
    qs('#hubDrawerBackdrop').addEventListener('click', closeDrawer);
    qs('#hubModalClose').addEventListener('click', closeModal);
    qs('#hubModalBackdrop').addEventListener('click', (ev) => {
      if (ev.target === ev.currentTarget) closeModal();
    });

    connectSSE();
    setView(parseRouteView(), false);
  }

  if (document.readyState === 'loading') {
    document.addEventListener('DOMContentLoaded', init);
  } else {
    init();
  }
})();
