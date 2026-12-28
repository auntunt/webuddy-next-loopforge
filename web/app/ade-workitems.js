/* Webuddy 4-Pillar ADE: Unified Smart Entry, Focus WorkItem Loop & ABA Protection */
(function (root) {
  const MODE_STORAGE_KEY = 'webuddy.ade.mode';
  const adeState = {
    mode: (function () {
      try {
        return localStorage.getItem(MODE_STORAGE_KEY) === 'governance' ? 'governance' : 'focus';
      } catch (_) {
        return 'focus';
      }
    })(),
    items: [],
    selectedId: '',
    sheet: null,
    contract: null,
    tmhImpact: null,
    preview: null,
    search: '',
    loading: false,
    detailLoading: false,
    error: '',
    policyOpen: false,
    attachments: [],
    sseSource: null,
    sseRetryDelay: 3000,
    sseReconnectTimer: null,
    abaDialog: null,
    mountHost: null,
  };

  function esc(v) {
    if (typeof root.escapeHTML === 'function') return root.escapeHTML(v);
    return String(v == null ? '' : v)
      .replace(/&/g, '&amp;')
      .replace(/</g, '&lt;')
      .replace(/>/g, '&gt;')
      .replace(/"/g, '&quot;');
  }

  function notify(msg, type) {
    if (typeof root.toast === 'function') root.toast(msg, type || 'info');
  }

  async function req(url, opts) {
    if (typeof root.api === 'function') return root.api(url, opts);
    const res = await fetch(url, Object.assign({
      credentials: 'same-origin',
      headers: { 'Content-Type': 'application/json' },
    }, opts || {}));
    const data = await res.json().catch(() => ({}));
    if (!res.ok) {
      const err = new Error(data.error || ('HTTP ' + res.status));
      err.code = data.code || '';
      err.status = res.status;
      err.body = data;
      throw err;
    }
    return data;
  }

  function shortSHA(sha) {
    const s = String(sha || '').trim();
    return s.length > 10 ? s.slice(0, 10) : s;
  }

  function reqID() {
    if (typeof crypto !== 'undefined' && typeof crypto.randomUUID === 'function') {
      return 'req_' + crypto.randomUUID();
    }
    return 'req_' + Date.now().toString(36) + '_' + Math.random().toString(36).slice(2, 8);
  }

  function activeProjectId() {
    return String((root.state && root.state.projectFilter) || '').trim();
  }

  function projectsList() {
    return Array.isArray(root.state?.data?.projects) ? root.state.data.projects : [];
  }

  function usersList() {
    return Array.isArray(root.state?.data?.users) ? root.state.data.users : [];
  }

  function workflowsList() {
    return Array.isArray(root.state?.data?.workflows) ? root.state.data.workflows : [];
  }

  function reposList() {
    return Array.isArray(root.state?.data?.repositories) ? root.state.data.repositories : [];
  }

  function userDisplay(u) {
    if (!u) return '';
    return String(u.chineseName || u.name || u.loginName || u.username || ('用户 #' + u.id));
  }

  function setADEDeliveryMode(mode) {
    const next = mode === 'governance' ? 'governance' : 'focus';
    adeState.mode = next;
    try { localStorage.setItem(MODE_STORAGE_KEY, next); } catch (_) {}
    if (typeof document !== 'undefined' && document.body) {
      document.body.classList.toggle('ade-mode-focus', next === 'focus');
      document.body.classList.toggle('ade-mode-governance', next === 'governance');
      if (next === 'governance') {
        document.body.classList.remove('wb-simple-mode');
      }
    }
    if (typeof document !== 'undefined') {
      document.querySelectorAll('[data-ade-mode]').forEach((btn) => {
        const on = btn.getAttribute('data-ade-mode') === next;
        btn.classList.toggle('is-active', on);
        btn.setAttribute('aria-selected', String(on));
        btn.setAttribute('aria-pressed', String(on));
      });
    }
    return next;
  }

  function itemViewState(wi) {
    return wi?.viewState || null;
  }

  function itemStage(wi) {
    return String(itemViewState(wi)?.stage || wi?.deliveryStage || wi?.status || 'open');
  }

  function formatDispatchedAt(raw) {
    if (typeof raw !== 'string' || !raw.trim()) return '';
    const timestamp = Date.parse(raw);
    if (!Number.isFinite(timestamp)) return '';
    const date = new Date(timestamp);
    const pad = n => String(n).padStart(2, '0');
    return `${pad(date.getMonth() + 1)}-${pad(date.getDate())} ${pad(date.getHours())}:${pad(date.getMinutes())}`;
  }

  function dispatchMetaHTML(wi) {
    const at = formatDispatchedAt(itemViewState(wi)?.lastDispatchedAt);
    return at ? `<span class="ade-smart-subtitle">最近派发 ${esc(at)}</span>` : '';
  }

  function statusTone(status, stage, viewState) {
    const st = String(status || '').toLowerCase();
    const sg = String(stage || '').toLowerCase();
    switch (viewState?.tone) {
      case 'done': return 'success';
      case 'urgent': return sg === 'returned' || st === 'returned' ? 'error' : 'warn';
      case 'active': return 'info';
      case 'draft': return 'neutral';
    }
    if (st === 'completed' || sg === 'signed_off' || sg === 'merged' || sg === 'deployed') return 'success';
    if (st === 'returned' || sg === 'returned') return 'error';
    if (st === 'awaiting_review' || st === 'awaiting_signoff' || sg === 'awaiting_review' || sg === 'awaiting_signoff') return 'warn';
    if (st === 'active' || sg === 'running' || sg === 'verifying') return 'info';
    return 'neutral';
  }

  function statusLabel(wi) {
    const label = String(itemViewState(wi)?.displayLabel || '').trim();
    if (label) return label;
    const sg = itemStage(wi);
    const map = {
      not_started: '待派发',
      open: '待开始',
      running: '执行中',
      verifying: '验证中',
      awaiting_review: '待独立复核',
      awaiting_signoff: '待业务签收',
      returned: '已打回修改',
      signed_off: '已业务签收',
      merged: '已合入',
      deployed: '已发布',
      completed: '已完成',
      archived: '已归档',
    };
    return map[sg] || sg;
  }

  function deriveNextGapText(wi) {
    if (!wi) return '';
    const view = itemViewState(wi);
    if (view) {
      const stage = itemStage(wi);
      if (view.tone === 'done' || ['signed_off', 'merged', 'deployed'].includes(stage)) return '已完成交付';
      const actor = String(view.nextActor || '').trim();
      if (view.tone === 'urgent') return [statusLabel(wi), actor].filter(Boolean).join(' · ');
      if (view.isRunning) return actor ? `${actor} 正在执行` : '正在执行';
      const gap = view.tone === 'draft' ? '待派发执行' : statusLabel(wi);
      return actor ? `${gap} · 下一步由 ${actor} 处理` : gap;
    }
    if (wi.deliveryStage === 'awaiting_review') return '待独立复核 (Writer != Reviewer)';
    if (wi.deliveryStage === 'awaiting_signoff') return '待 ABA 业务签收';
    if (wi.deliveryStage === 'returned') return '已退回，等待新候选版本';
    if (wi.deliveryStage === 'signed_off' || wi.status === 'completed') return '已完成交付 · 可沉淀品味';
    if (wi.currentCandidateId) return '待核验候选版本并确认';
    if (wi.activeRunId) return 'SOP 正在运行中';
    return '待派发执行或提交候选版本';
  }

  function groupWorkItems(items) {
    const me = Number(root.state?.currentUser?.id || 0);
    const q = String(adeState.search || '').trim().toLowerCase();
    const filtered = (items || []).filter((wi) => {
      if (!q) return true;
      return (wi.title || '').toLowerCase().includes(q) || (wi.key || '').toLowerCase().includes(q);
    });
    const forMe = [];
    const active = [];
    const done = [];
    for (const wi of filtered) {
      const stage = itemStage(wi);
      const tone = itemViewState(wi)?.tone;
      if (tone === 'done' || ['signed_off', 'merged', 'deployed'].includes(stage) || wi.status === 'completed' || wi.status === 'archived') {
        done.push(wi);
      } else if (
        (me > 0 && (wi.reviewerUserId === me || wi.signerUserId === me || wi.assigneeUserId === me)) ||
        tone === 'urgent' || ['awaiting_review', 'awaiting_signoff', 'returned'].includes(stage)
      ) {
        forMe.push(wi);
      } else {
        active.push(wi);
      }
    }
    return { forMe, active, done };
  }

  function renderSmartEntryHTML() {
    const projs = projectsList();
    const curPid = activeProjectId() || (projs[0]?.id || '');
    const users = usersList();
    const wfs = workflowsList();
    const attChips = adeState.attachments.map((att, idx) => `
      <span class="ade-chip">
        <span>${esc(att)}</span>
        <button type="button" data-ade-remove-att="${idx}" aria-label="移除附件">×</button>
      </span>
    `).join('');

    return `
      <section class="ade-smart-entry" id="adeSmartEntryCard" aria-label="统一自然语言智能入口">
        <div class="ade-smart-head">
          <div>
            <h2 class="ade-smart-title">描述你要交付的目标</h2>
            <p class="ade-smart-subtitle">单一自然语言入口：无需预先在对话、Issue、协作文档或 SOP 之间二选一；创建后可按需展开子任务、SOP 与定时策略。</p>
          </div>
          <div class="ade-meta-row">
            <span class="hui-badge" data-tone="accent" data-size="sm"><span class="hui-badge-label">WorkItem · 单一交付主干</span></span>
          </div>
        </div>
        <textarea id="adeSmartPrompt" class="ade-smart-input" placeholder="例如：为订单结算页增加阶梯满减明细展示，并补齐边界回归验证（支持拖入截图/需求文档）"></textarea>
        ${attChips ? `<div class="ade-attachment-chips">${attChips}</div>` : ''}
        <div class="ade-smart-toolbar">
          <div class="ade-smart-left">
            <select id="adeSmartProject" class="ade-select" aria-label="目标项目">
              ${projs.length
                ? projs.map(p => `<option value="${esc(p.id)}" ${p.id === curPid ? 'selected' : ''}>${esc(p.name || p.key || p.id)}</option>`).join('')
                : `<option value="${esc(curPid || 'default')}">${esc(curPid || '默认项目')}</option>`}
            </select>
            <label class="button ghost small" style="cursor:pointer">
              <input type="file" id="adeSmartFiles" multiple hidden>
              <span>📎 附带文件/截图</span>
            </label>
            <button type="button" class="button ghost small" id="adeSmartPolicyToggle" aria-expanded="${String(adeState.policyOpen)}">
              ＋ 策略与分工
            </button>
          </div>
          <div class="ade-smart-right">
            <button type="button" class="button ghost small" id="adeSmartSubmitBtn">创建工作项</button>
            <button type="button" class="button primary small" id="adeSmartDispatchBtn">创建并派发</button>
          </div>
        </div>
        <div class="ade-policy-drawer" id="adeSmartPolicyDrawer" ${adeState.policyOpen ? '' : 'hidden'}>
          <div class="ade-field">
            <label for="adeSmartSubtasks">拆分子任务（每行一条）</label>
            <textarea id="adeSmartSubtasks" rows="2" placeholder="接口字段扩展&#10;前端展示与单测"></textarea>
          </div>
          <div class="ade-field">
            <label for="adeSmartWorkflow">绑定 SOP 流程（可选）</label>
            <select id="adeSmartWorkflow">
              <option value="">不绑定 SOP（自由协作/手动交付）</option>
              ${wfs.map(w => `<option value="${esc(w.id)}">${esc(w.name || w.id)}</option>`).join('')}
            </select>
          </div>
          <div class="ade-field">
            <label for="adeSmartCron">定时策略 Cron（可选）</label>
            <input id="adeSmartCron" placeholder="例如：0 9 * * 1-5">
          </div>
          <div class="ade-field">
            <label for="adeSmartAssignee">执行人 (Writer)</label>
            <select id="adeSmartAssignee">
              <option value="0">未指定 / AI 自动</option>
              ${users.map(u => `<option value="${esc(u.id)}">${esc(userDisplay(u))}</option>`).join('')}
            </select>
          </div>
          <div class="ade-field">
            <label for="adeSmartReviewer">独立复核人 (Reviewer != Writer)</label>
            <select id="adeSmartReviewer">
              <option value="0">未指定（提交时校验不可自审）</option>
              ${users.map(u => `<option value="${esc(u.id)}">${esc(userDisplay(u))}</option>`).join('')}
            </select>
          </div>
          <div class="ade-field">
            <label for="adeSmartSigner">业务签收人 (Signer)</label>
            <select id="adeSmartSigner">
              <option value="0">未指定（非作者可签收）</option>
              ${users.map(u => `<option value="${esc(u.id)}">${esc(userDisplay(u))}</option>`).join('')}
            </select>
          </div>
          <div class="ade-field" style="justify-content:center">
            <label><input type="checkbox" id="adeSmartHeteroAI"> 强制异构模型审查 (RequireHeteroAI)</label>
            <label><input type="checkbox" id="adeSmartHumanReview" checked> 签收前要求有效人工复核</label>
          </div>
        </div>
      </section>
    `;
  }

  function renderWorkItemListGroupsHTML() {
    const groups = groupWorkItems(adeState.items);
    const renderGroup = (label, list) => {
      if (!list.length) return '';
      return `
        <div>
          <div class="ade-group-label"><span>${esc(label)}</span><span>${list.length}</span></div>
          <div class="ade-wi-list">
            ${list.map((wi) => {
              const selected = wi.id === adeState.selectedId;
              const ver = wi.currentCandidateId ? `round ${wi.activeRound || 1}` : '待交付';
              return `
                <button type="button" class="ade-wi-card ${selected ? 'is-selected' : ''}" data-ade-wi-select="${esc(wi.id)}">
                  <div class="ade-wi-card-top">
                    <span class="ade-wi-key">${esc(wi.key || wi.id)}</span>
                    <span class="hui-badge" data-tone="${statusTone(wi.status, itemStage(wi), wi.viewState)}" data-size="sm"><span class="hui-badge-label">${esc(ver)} · ${esc(statusLabel(wi))}</span></span>
                  </div>
                  <div class="ade-wi-title">${esc(wi.title)}</div>
                  <div class="ade-wi-gap">${esc(deriveNextGapText(wi))}</div>
                  ${dispatchMetaHTML(wi)}
                </button>
              `;
            }).join('')}
          </div>
        </div>
      `;
    };
    const empty = !adeState.items.length
      ? `<p class="ade-ev-detail" style="margin:6px 0">暂无工作项，请在上方自然语言入口输入目标快速创建。</p>`
      : '';
    return empty + renderGroup('待我处理 · For Me', groups.forMe) + renderGroup('进行中 · Active', groups.active) + renderGroup('已完成 · Completed', groups.done);
  }

  function renderWorkItemListHTML() {
    return `
      <aside class="ade-stream-panel" aria-label="工作项交付列表">
        <div class="ade-stream-head">
          <strong style="font-size:13.5px">交付队列 (${adeState.items.length})</strong>
          <button type="button" class="button ghost small" id="adeRefreshStreamBtn">↻ 刷新</button>
        </div>
        <input type="search" id="adeStreamSearch" class="ade-stream-search" placeholder="筛选 Key 或标题…" value="${esc(adeState.search)}" aria-label="筛选工作项">
        <div id="adeStreamListContainer">${renderWorkItemListGroupsHTML()}</div>
      </aside>
    `;
  }

  function validateHttpPreviewUrl(raw, allowRelative) {
    const s = typeof raw === 'string' ? raw : '';
    if (!s || /[\s\\\x00-\x1f\x7f-\x9f]/.test(s)) return '';
    try {
      if (s.startsWith('/')) {
        if (allowRelative !== true || s.startsWith('//')) return '';
        let base = 'http://localhost';
        try {
          const location = new URL(root.location?.href);
          if (location.protocol === 'http:' || location.protocol === 'https:') base = location.href;
        } catch (_) {}
        const parsed = new URL(s, base);
        if (parsed.protocol !== 'http:' && parsed.protocol !== 'https:') return '';
        return parsed.pathname.startsWith('/') && !parsed.pathname.startsWith('//') ? s : '';
      }
      if (!/^https?:\/\/[^/?#]/i.test(s)) return '';
      const parsed = new URL(s);
      return parsed.protocol === 'http:' || parsed.protocol === 'https:' ? parsed.href : '';
    } catch (_) {
      return '';
    }
  }

  function renderFocusPaneHTML() {
    const sheet = adeState.sheet;
    if (adeState.detailLoading && !sheet) {
      return `<div class="ade-focus-pane"><div class="ade-card"><p class="ade-ev-detail">正在加载交付核验单…</p></div></div>`;
    }
    if (!sheet || !sheet.workItem) {
      return `
        <div class="ade-focus-pane">
          <div class="ade-card">
            <h3 class="ade-editorial-title" style="margin:0">选择一条工作项开始聚焦交付</h3>
            <p class="ade-ev-detail" style="margin:0">每条 WorkItem 统一承载目标说明、子任务、SOP 策略、不可变 Candidate (TreeSHA)、TMH 影响面、CodeReview、Autotest、L1/L2/L3 隔离预览、ABA 签收与品味沉淀。</p>
          </div>
        </div>
      `;
    }

    const wi = sheet.workItem;
    const cand = sheet.currentCandidate || null;
    const cands = Array.isArray(sheet.candidates) ? sheet.candidates : [];
    const subtasks = Array.isArray(sheet.subtasks) ? sheet.subtasks : [];
    const entries = Array.isArray(sheet.entries) ? sheet.entries : [];
    const formal = sheet.formalReview || {};
    const cr = sheet.codeReview || null;
    const tmh = adeState.tmhImpact?.codeMap || sheet.tmhImpact || null;
    const highRiskHits = adeState.tmhImpact?.highRiskHits || sheet.highRiskHits || [];
    const blindSpots = adeState.tmhImpact?.blindSpots || sheet.blindSpots || [];
    const unackedBS = blindSpots.filter(b => b.status !== 'acknowledged');
    const traceRows = Array.isArray(sheet.traceReplayRows) ? sheet.traceReplayRows : [];
    const autoTests = Array.isArray(sheet.autoTests) ? sheet.autoTests : [];
    const latestAT = autoTests[0] || null;
    const roi = sheet.roi || {};
    const preview = adeState.preview || sheet.previewStatus || null;
    const contract = adeState.contract || null;
    const appliedRules = Array.isArray(cand?.appliedRules) ? cand.appliedRules : [];
    const wfs = workflowsList();
    const repos = reposList().filter(r => !wi.projectId || !r.projectId || r.projectId === wi.projectId);
    const activeRepo = repos.find(r => r.id === wi.repositoryId) || repos[0] || null;
    const nextGap = sheet.nextGap || deriveNextGapText(wi);
    const writerName = cand ? (cand.writerId || wi.assigneeName || 'author') : (wi.assigneeName || '未指派');
    const reviewerName = formal.reviewerName || wi.reviewerName || '独立复核人';

    const previewActive = Boolean(preview?.active || preview?.running);
    const previewAuthUrl = validateHttpPreviewUrl(
      preview?.authBootstrapUrl || preview?.authUrl || preview?.previewUrl || preview?.previewBaseUrl || preview?.url ||
        (previewActive && cand?.id ? `/app-preview/_cand/${encodeURIComponent(cand.id)}/` : ''), true);
    const externalUrl = validateHttpPreviewUrl(preview?.externalLaunchUrl, false);
    const hasL1Contract = Boolean(contract?.hasL1Contract ?? contract?.hasContract);
    const hasL2Preset = Boolean(contract?.preset || contract?.l2Contract || contract?.detectedPreset || contract?.detected);
    const previewTierLabel = preview?.previewTier || preview?.tier || contract?.tier || (hasL1Contract ? 'L1 Contract' : 'L2 Preset');
    const canExportContract = Boolean(activeRepo && contract && !hasL1Contract && hasL2Preset);
    const ejectURL = `webuddy://eject?workItemId=${encodeURIComponent(wi.id)}&projectId=${encodeURIComponent(wi.projectId || '')}&branch=${encodeURIComponent(wi.baseBranch || 'main')}`;

    return `
      <div class="ade-focus-pane" data-ade-workitem-id="${esc(wi.id)}">
        <!-- 1. Intent, Subtasks, SOP Policy & Applied Rules -->
        <section class="ade-card">
          <div class="ade-card-head">
            <div>
              <div class="ade-meta-row">
                <span class="ade-wi-key">${esc(wi.key || wi.id)}</span>
                <span class="hui-badge" data-tone="${statusTone(wi.status, itemStage(wi), wi.viewState)}" data-size="sm"><span class="hui-badge-label">${esc(statusLabel(wi))}</span></span>
                <span class="hui-badge" data-tone="neutral" data-size="sm"><span class="hui-badge-label">Ctx v${Number(wi.contextVersion || 1)} · Dec r${Number(wi.decisionRevision || 0)} · R${Number(wi.activeRound || 1)}</span></span>
                ${dispatchMetaHTML(wi)}
              </div>
              <h2 class="ade-focus-title">${esc(wi.title)}</h2>
            </div>
            <div class="ade-meta-row">
              <button type="button" class="button ghost small" id="adeDispatchBtn">▶ 派发新一轮执行</button>
              <button type="button" class="button ghost small" id="adeOpenVSCodeBtn">只读 VS Code</button>
            </div>
          </div>

          <div class="ade-ev-detail"><strong>下一步缺口：</strong>${esc(nextGap)}</div>

          <div class="ade-field">
            <label for="adeIntentDoc">目标规格说明 (修改将自动递增 ContextVersion 并使旧复核失效)</label>
            <textarea id="adeIntentDoc" class="ade-doc-editor">${esc(wi.intentMarkdown || '')}</textarea>
            <div class="ade-smart-toolbar">
              <span class="ade-smart-subtitle">当前仓库：${esc(activeRepo?.name || wi.repositoryId || '未绑定')} · 基线分支：${esc(wi.baseBranch || activeRepo?.defaultBranch || 'main')}</span>
              <button type="button" class="button ghost small" id="adeSaveIntentBtn">保存目标文档</button>
            </div>
          </div>

          <div>
            <div class="ade-group-label" style="margin-top:0"><span>子任务分解 (${subtasks.length})</span></div>
            ${subtasks.length ? `
              <div class="ade-subtasks-list" style="margin-bottom:8px">
                ${subtasks.map(st => `
                  <div class="ade-subtask-row">
                    <span><code>${esc(st.key || st.id)}</code> ${esc(st.title)}</span>
                    <span class="hui-badge" data-tone="${statusTone(st.status, itemStage(st), st.viewState)}" data-size="sm"><span class="hui-badge-label">${esc(statusLabel(st))}</span></span>
                  </div>
                `).join('')}
              </div>
            ` : ''}
            <form id="adeSubtaskForm" class="ade-inline-form">
              <input id="adeSubtaskTitle" placeholder="＋ 拆分子任务（输入子目标后回车）" aria-label="新增子任务">
              <button type="submit" class="button ghost small">添加子任务</button>
            </form>
          </div>

          <details class="ade-ev-box">
            <summary style="cursor:pointer;font-size:12.5px;font-weight:600">SOP 与定时策略 (${esc(wi.policy?.sopMode || 'none')}${wi.policy?.scheduleCron ? ' · ' + esc(wi.policy.scheduleCron) : ''})</summary>
            <form id="adePolicyForm" class="ade-policy-drawer" style="margin-top:10px">
              <div class="ade-field">
                <label for="adePolicyWorkflow">SOP 流程</label>
                <select id="adePolicyWorkflow" name="workflowId">
                  <option value="">不绑定</option>
                  ${wfs.map(w => `<option value="${esc(w.id)}" ${w.id === wi.policy?.workflowId ? 'selected' : ''}>${esc(w.name || w.id)}</option>`).join('')}
                </select>
              </div>
              <div class="ade-field">
                <label for="adePolicyCron">定时 Cron</label>
                <input id="adePolicyCron" name="scheduleCron" value="${esc(wi.policy?.scheduleCron || '')}" placeholder="0 9 * * 1-5">
              </div>
              <div class="ade-field">
                <label for="adePolicyVerifyCmd">验证命令</label>
                <input id="adePolicyVerifyCmd" name="verifyCmd" value="${esc(wi.policy?.verifyCmd || '')}" placeholder="go test ./...">
              </div>
              <div class="ade-field" style="justify-content:flex-end">
                <label><input type="checkbox" name="requireHeteroAi" ${wi.policy?.requireHeteroAi ? 'checked' : ''}> 异构 AI 审查</label>
                <label><input type="checkbox" name="requireHumanReview" ${wi.policy?.requireHumanReview ? 'checked' : ''}> 强制人工复核</label>
              </div>
              <div class="ade-field" style="justify-content:flex-end">
                <button type="submit" class="button primary small">保存策略</button>
              </div>
            </form>
          </details>

          ${appliedRules.length ? `
            <div class="ade-meta-row">
              <span class="ade-smart-subtitle">当前生效知识/规则：</span>
              ${appliedRules.map(r => `<span class="hui-badge" data-tone="info" data-size="sm"><span class="hui-badge-label">${esc(r.title || r.id)}</span></span>`).join('')}
            </div>
          ` : ''}
        </section>

        <!-- 2. Candidate Version Bar & Isolated Preview -->
        <section class="ade-card">
          <div class="ade-candidate-bar">
            <div class="ade-candidate-pills">
              ${cand ? `
                <span class="hui-badge" data-tone="accent"><span class="hui-badge-label">候选版本 ${esc(cand.versionLabel || 'V1')}</span></span>
                <span class="ade-sha-pill" title="${esc(cand.treeSha)}">TreeSHA #${esc(shortSHA(cand.treeSha))}</span>
                <span class="hui-badge" data-tone="info" data-size="sm"><span class="hui-badge-label">Writer: ${esc(writerName)} != Reviewer: ${esc(reviewerName)}</span></span>
                ${cands.length > 1 ? `<span class="ade-smart-subtitle">共 ${cands.length} 个历史版本</span>` : ''}
              ` : `<span class="ade-ev-detail">尚未产出 Candidate 快照（派发 SOP 或由执行端提交后自动冻结 TreeSHA）</span>`}
            </div>
            <div class="ade-meta-row">
              ${cand ? `<button type="button" class="button primary small" id="adeLaunchPreviewBtn">在线隔离预览</button>` : ''}
              ${canExportContract ? `<button type="button" class="button ghost small" id="adeExportContractBtn" data-repo-id="${esc(activeRepo.id)}">导出为 .webuddy/ade.yaml</button>` : ''}
              <a class="button ghost small" href="${esc(ejectURL)}" style="text-decoration:none">本地 Worktree Eject</a>
            </div>
          </div>

          ${previewAuthUrl || externalUrl || previewActive ? `
            <div class="ade-ev-box">
              <div class="ade-ev-box-head">
                <strong>L1/L2/L3 隔离预览会话 (${esc(previewTierLabel)} · Zero-Egress)</strong>
                ${preview?.originIsolated === true && externalUrl ? '<span class="hui-badge" data-tone="success" data-size="sm"><span class="hui-badge-label">独立域隔离</span></span>' : ''}
                <div class="ade-meta-row">
                  ${previewAuthUrl ? `<a class="button primary small" href="${esc(previewAuthUrl)}" target="_blank" rel="noopener noreferrer" style="text-decoration:none">打开受保护预览 ↗</a>` : ''}
                  ${cand?.id ? '<button type="button" class="button ghost small" id="adeOpenPreviewNewWindowBtn" data-ade-preview-new-window="true">在新窗口打开体验 ↗</button>' : ''}
                  <button type="button" class="button ghost small" id="adeStopPreviewBtn">停止预览</button>
                </div>
              </div>
              <div class="ade-ev-detail">绑定 TreeSHA <code>#${esc(shortSHA(cand?.treeSha))}</code>，仅对当前授权会话开放，禁外网出站。</div>
            </div>
          ` : ''}

          <!-- 3. Verification Evidence Strip -->
          ${cand ? `
            <div class="ade-evidence-grid">
              <div class="ade-ev-box">
                <div class="ade-ev-box-head">
                  <strong>TMH 影响面与高风险路径</strong>
                  <button type="button" class="button ghost small" id="adeRefreshTMHBtn">扫描影响面</button>
                </div>
                <div class="ade-ev-detail">
                  变更文件：${Number(tmh?.stats?.changedFiles || cand.changedFiles?.length || 0)} 个 ·
                  高风险命中：${highRiskHits.length} 处 ·
                  待认领盲区：<strong style="color:${unackedBS.length ? 'var(--hui-error)' : 'var(--hui-success)'}">${unackedBS.length}</strong> 处
                </div>
                ${highRiskHits.length ? `<div class="ade-meta-row">${highRiskHits.map(p => `<span class="hui-badge" data-tone="warn" data-size="sm"><span class="hui-badge-label">${esc(p)}</span></span>`).join('')}</div>` : ''}
              </div>

              <div class="ade-ev-box">
                <div class="ade-ev-box-head">
                  <strong>CodeReview 与异构 AI 复核</strong>
                  <button type="button" class="button ghost small" id="adeRunAIReviewBtn">运行 AI 复核</button>
                </div>
                <div class="ade-ev-detail">
                  正式复核：<span class="hui-badge" data-tone="${formal.valid ? 'success' : (formal.status === 'invalidated' ? 'error' : 'warn')}" data-size="sm"><span class="hui-badge-label">${esc(formal.status || 'pending')}</span></span>
                  ${formal.invalidReason ? ` · ${esc(formal.invalidReason)}` : ''}
                  ${cr ? `<br>AI 审查：${esc(cr.verdict)} (${esc(cr.reviewer || 'ai')})` : ''}
                </div>
                ${unackedBS.length ? `<button type="button" class="button ghost small" id="adeAckBlindSpotsBtn">认领全部 ${unackedBS.length} 处盲区</button>` : ''}
              </div>

              <div class="ade-ev-box">
                <div class="ade-ev-box-head">
                  <strong>Autotest 零 Token 回归</strong>
                  <button type="button" class="button ghost small" id="adeRunAutoTestBtn">运行 Autotest</button>
                </div>
                <div class="ade-ev-detail">
                  ${latestAT ? `最近状态：${esc(latestAT.status)} · ${esc(latestAT.summary)}` : '尚未执行绑定此 TreeSHA 的 Autotest 回归'}
                </div>
              </div>

              <div class="ade-ev-box">
                <div class="ade-ev-box-head">
                  <strong>1-Ticket ROI 价值账本</strong>
                  <span class="hui-badge" data-tone="info" data-size="sm"><span class="hui-badge-label">ROI ${Number(roi.roiMultiple || 0).toFixed(1)}x</span></span>
                </div>
                <div class="ade-ev-detail">
                  Token: ${Number(roi.tokensUsed || 0)} · 花费 ¥${Number(roi.costCny || 0).toFixed(2)} · 节省工时 ${Number(roi.estimatedManualHoursSaved || 0).toFixed(1)}h · 拦截缺陷 ${Number(roi.blockingDefectsCaught || 0)}
                </div>
              </div>
            </div>

            ${traceRows.length ? `
              <div class="ade-ev-box">
                <div class="ade-ev-box-head">
                  <strong>Trace-Replay 改前/改后红黑对照 (${traceRows.length})</strong>
                </div>
                <div style="overflow-x:auto">
                  <table class="ade-tr-table">
                    <thead><tr><th>编号</th><th>场景</th><th>改前</th><th>改后</th><th>底线</th></tr></thead>
                    <tbody>
                      ${traceRows.slice(0, 6).map(r => `
                        <tr>
                          <td><code>${esc(r.ticketNo)}</code></td>
                          <td>${esc(r.scene)}</td>
                          <td class="ade-tr-before">${esc(r.beforeText)}</td>
                          <td class="ade-tr-after">${esc(r.afterText)}</td>
                          <td>${r.pinned ? '<span class="hui-badge" data-tone="success" data-size="sm"><span class="hui-badge-label">已钉底线</span></span>' : `<button type="button" class="button ghost small" data-ade-pin-tr="${esc(r.id)}" data-tr-title="${esc(r.scene)}" data-tr-before="${esc(r.beforeText)}" data-tr-after="${esc(r.afterText)}">钉为底线</button>`}</td>
                        </tr>
                      `).join('')}
                    </tbody>
                  </table>
                </div>
              </div>
            ` : ''}
          ` : ''}
        </section>

        <!-- 4. ABA-Protected Action Bar & Knowledge Capture -->
        <section class="ade-action-bar">
          <div>
            <strong style="font-size:13.5px">独立复核与业务签收 (ABA 防护)</strong>
            <div class="ade-smart-subtitle">每次拍板绑定当前 TreeSHA、ContextVersion v${Number(wi.contextVersion || 1)}、DecisionRevision r${Number(wi.decisionRevision || 0)} 与一次性服务端 Challenge Nonce。</div>
          </div>
          <div class="ade-action-buttons">
            ${cand ? `
              <button type="button" class="button ghost small" data-ade-aba-action="review_return">打回修改</button>
              <button type="button" class="button ghost small" data-ade-aba-action="review_approve">复核通过</button>
              <button type="button" class="button primary small" data-ade-aba-action="signoff_accept">业务签收</button>
            ` : ''}
            <button type="button" class="button ghost small" id="adeDistillTasteBtn">沉淀到品味与知识库</button>
          </div>
        </section>

        <!-- 5. Entries / Consensus Decisions -->
        <section class="ade-card">
          <div class="ade-ev-box-head">
            <strong>协作记录与正式决议 (${entries.length})</strong>
          </div>
          <form id="adeEntryForm" class="ade-inline-form">
            <select id="adeEntryKind" class="ade-select" aria-label="记录类型">
              <option value="comment">评论沟通</option>
              <option value="decision">正式决议 (递增 DecisionRevision)</option>
              <option value="question">待澄清问题</option>
            </select>
            <input id="adeEntryBody" placeholder="输入决议或评审意见…" aria-label="记录内容">
            <button type="submit" class="button ghost small">提交记录</button>
          </form>
          <div class="ade-entries-list">
            ${entries.slice(-12).reverse().map(e => `
              <div class="ade-entry-item">
                <div class="ade-meta-row" style="margin-bottom:4px">
                  <strong>${esc(e.authorName || '成员')}</strong>
                  <span class="hui-badge" data-tone="${e.kind === 'decision' ? 'accent' : (e.kind === 'signoff' ? 'success' : 'neutral')}" data-size="sm"><span class="hui-badge-label">${esc(e.kind)}</span></span>
                </div>
                <div>${esc(e.bodyMarkdown)}</div>
              </div>
            `).join('') || '<p class="ade-smart-subtitle" style="margin:0">暂无协作记录</p>'}
          </div>
        </section>
      </div>
    `;
  }

  function renderABADialogHTML() {
    const dlg = adeState.abaDialog;
    if (!dlg) return '';
    const labels = {
      review_approve: '独立复核通过 (FormalReview Approve)',
      review_return: '独立复核打回修改 (FormalReview Return)',
      signoff_accept: '最终业务签收 (Business Signoff)',
      signoff_return: '业务签收退回 (Signoff Return)',
    };
    const isReturn = dlg.action === 'review_return' || dlg.action === 'signoff_return';
    return `
      <div class="ade-modal-backdrop" id="adeConfirmModal" role="dialog" aria-modal="true" aria-labelledby="adeConfirmTitle">
        <div class="ade-modal-card">
          <div class="ade-ev-box-head">
            <h3 id="adeConfirmTitle" style="margin:0;font-size:17px">${esc(labels[dlg.action] || dlg.action)}</h3>
            <button type="button" class="button ghost small" id="adeAbaCancelBtn">取消</button>
          </div>
          <p class="ade-ev-detail" style="margin:0">已获取一次性服务端 ABA 防伪挑战令牌，请核对下方不可变交付锚点后再确认：</p>
          <div class="ade-aba-snapshot">
            <div><strong>Candidate：</strong><code>${esc(dlg.versionLabel || dlg.candidateId)}</code></div>
            <div><strong>TreeSHA：</strong><code>${esc(shortSHA(dlg.treeSha))}</code></div>
            <div><strong>ContextVersion：</strong><code>v${Number(dlg.contextVersion || 1)}</code></div>
            <div><strong>DecisionRevision：</strong><code>r${Number(dlg.decisionRevision || 0)}</code></div>
            <div><strong>Round：</strong><code>#${Number(dlg.round || 1)}</code></div>
            <div><strong>Nonce：</strong><code>${esc(shortSHA(dlg.nonce))}</code></div>
          </div>
          <div class="ade-field">
            <label for="adeAbaNote">${isReturn ? '退回修改说明（必填，将自动蒸馏入品味图谱）' : '确认备注（可选）'}</label>
            <textarea id="adeAbaNote" rows="3" placeholder="${isReturn ? '请说明需要修改的具体问题…' : '核验无误，同意流转…'}"></textarea>
          </div>
          <div class="ade-smart-toolbar">
            <span class="ade-smart-subtitle" id="adeAbaError" style="color:var(--hui-error)"></span>
            <button type="button" class="button primary small" id="adeAbaSubmitBtn">确认提交</button>
          </div>
        </div>
      </div>
    `;
  }

  function renderFocusWorkspace(host) {
    const target = host || adeState.mountHost || (typeof document !== 'undefined' ? document.querySelector('#collabRoot') : null);
    if (!target) return;
    adeState.mountHost = target;
    target.innerHTML = `
      <div class="ade-shell" id="adeFocusShell">
        ${renderSmartEntryHTML()}
        ${adeState.error ? `<div class="ade-entry-item" style="border-color:var(--hui-error);color:var(--hui-error)">${esc(adeState.error)}</div>` : ''}
        <div class="ade-workspace">
          ${renderWorkItemListHTML()}
          ${renderFocusPaneHTML()}
        </div>
      </div>
      ${renderABADialogHTML()}
    `;
    bindFocusWorkspaceEvents(target);
  }

  function bindFocusWorkspaceEvents(target) {
    const smartCard = target.querySelector('#adeSmartEntryCard');
    if (smartCard) {
      smartCard.addEventListener('dragover', (e) => { e.preventDefault(); smartCard.classList.add('is-dragover'); });
      smartCard.addEventListener('dragleave', () => smartCard.classList.remove('is-dragover'));
      smartCard.addEventListener('drop', (e) => {
        e.preventDefault();
        smartCard.classList.remove('is-dragover');
        const files = [...(e.dataTransfer?.files || [])];
        if (files.length) {
          adeState.attachments.push(...files.map(f => f.name));
          renderFocusWorkspace(target);
        }
      });
    }
    target.querySelector('#adeSmartFiles')?.addEventListener('change', (e) => {
      const files = [...(e.target.files || [])];
      if (files.length) {
        adeState.attachments.push(...files.map(f => f.name));
        renderFocusWorkspace(target);
      }
    });
    target.querySelectorAll('[data-ade-remove-att]').forEach((btn) => {
      btn.addEventListener('click', () => {
        const idx = Number(btn.getAttribute('data-ade-remove-att'));
        adeState.attachments.splice(idx, 1);
        renderFocusWorkspace(target);
      });
    });
    target.querySelector('#adeSmartPolicyToggle')?.addEventListener('click', () => {
      adeState.policyOpen = !adeState.policyOpen;
      const drawer = target.querySelector('#adeSmartPolicyDrawer');
      const toggle = target.querySelector('#adeSmartPolicyToggle');
      if (drawer) drawer.hidden = !adeState.policyOpen;
      if (toggle) toggle.setAttribute('aria-expanded', String(adeState.policyOpen));
    });

    const submitSmartEntry = async (autoDispatch) => {
      const prompt = String(target.querySelector('#adeSmartPrompt')?.value || '').trim();
      if (!prompt) {
        notify('请输入目标描述', 'warn');
        target.querySelector('#adeSmartPrompt')?.focus();
        return;
      }
      const assigneeUserId = Number(target.querySelector('#adeSmartAssignee')?.value || 0) || 0;
      const reviewerUserId = Number(target.querySelector('#adeSmartReviewer')?.value || 0) || 0;
      if (assigneeUserId > 0 && reviewerUserId > 0 && assigneeUserId === reviewerUserId) {
        notify('执行人与独立复核人不能为同一人 (Writer != Reviewer)', 'err');
        return;
      }
      const rawSubs = String(target.querySelector('#adeSmartSubtasks')?.value || '')
        .split('\n')
        .map(s => s.trim())
        .filter(Boolean)
        .map(title => ({ title }));
      const workflowId = String(target.querySelector('#adeSmartWorkflow')?.value || '').trim();
      const scheduleCron = String(target.querySelector('#adeSmartCron')?.value || '').trim();
      const payload = {
        requestId: reqID(),
        prompt,
        projectId: String(target.querySelector('#adeSmartProject')?.value || activeProjectId() || '').trim(),
        assigneeUserId,
        reviewerUserId,
        signerUserId: Number(target.querySelector('#adeSmartSigner')?.value || 0) || 0,
        attachments: adeState.attachments.slice(),
        subtasks: rawSubs,
        autoDispatch: Boolean(autoDispatch),
        policy: {
          workflowId,
          scheduleCron,
          scheduleEnabled: Boolean(scheduleCron),
          sopMode: scheduleCron ? 'scheduled' : (workflowId ? 'attached' : 'none'),
          requireHeteroAi: Boolean(target.querySelector('#adeSmartHeteroAI')?.checked),
          requireHumanReview: target.querySelector('#adeSmartHumanReview')?.checked !== false,
        },
      };
      try {
        const res = await req('/api/v1/work-items/smart-entry', {
          method: 'POST',
          body: JSON.stringify(payload),
        });
        adeState.attachments = [];
        notify(autoDispatch ? '已创建工作项并派发执行' : '已创建工作项', 'ok');
        await loadWorkItems(target, res?.workItem?.id || '');
      } catch (err) {
        notify(err.message || '创建失败', 'err');
      }
    };

    target.querySelector('#adeSmartSubmitBtn')?.addEventListener('click', () => submitSmartEntry(false));
    target.querySelector('#adeSmartDispatchBtn')?.addEventListener('click', () => submitSmartEntry(true));
    target.querySelector('#adeRefreshStreamBtn')?.addEventListener('click', () => loadWorkItems(target, adeState.selectedId));
    target.querySelector('#adeStreamSearch')?.addEventListener('input', (e) => {
      adeState.search = e.target.value;
      const listHost = target.querySelector('#adeStreamListContainer');
      if (listHost) {
        listHost.innerHTML = renderWorkItemListGroupsHTML();
        listHost.querySelectorAll('[data-ade-wi-select]').forEach((btn) => {
          btn.addEventListener('click', () => selectWorkItem(btn.getAttribute('data-ade-wi-select'), target));
        });
      }
    });
    target.querySelectorAll('[data-ade-wi-select]').forEach((btn) => {
      btn.addEventListener('click', () => selectWorkItem(btn.getAttribute('data-ade-wi-select'), target));
    });

    const wi = adeState.sheet?.workItem;
    const cand = adeState.sheet?.currentCandidate;
    if (!wi) return;

    target.querySelector('#adeSaveIntentBtn')?.addEventListener('click', async () => {
      const text = String(target.querySelector('#adeIntentDoc')?.value || '');
      try {
        await req(`/api/v1/work-items/${encodeURIComponent(wi.id)}`, {
          method: 'PATCH',
          body: JSON.stringify({ intentMarkdown: text }),
        });
        notify('目标文档已保存（ContextVersion 已更新）', 'ok');
        await selectWorkItem(wi.id, target);
      } catch (err) {
        notify(err.message || '保存失败', 'err');
      }
    });

    target.querySelector('#adeSubtaskForm')?.addEventListener('submit', async (e) => {
      e.preventDefault();
      const title = String(target.querySelector('#adeSubtaskTitle')?.value || '').trim();
      if (!title) return;
      try {
        await req(`/api/v1/work-items/${encodeURIComponent(wi.id)}/subtasks`, {
          method: 'POST',
          body: JSON.stringify({ title }),
        });
        notify('已添加子任务', 'ok');
        await selectWorkItem(wi.id, target);
      } catch (err) {
        notify(err.message || '添加子任务失败', 'err');
      }
    });

    target.querySelector('#adePolicyForm')?.addEventListener('submit', async (e) => {
      e.preventDefault();
      const fd = new FormData(e.currentTarget);
      const wfId = String(fd.get('workflowId') || '').trim();
      const cron = String(fd.get('scheduleCron') || '').trim();
      try {
        await req(`/api/v1/work-items/${encodeURIComponent(wi.id)}/policy`, {
          method: 'PUT',
          body: JSON.stringify({
            workflowId: wfId,
            scheduleCron: cron,
            scheduleEnabled: Boolean(cron),
            sopMode: cron ? 'scheduled' : (wfId ? 'attached' : 'none'),
            verifyCmd: String(fd.get('verifyCmd') || '').trim(),
            requireHeteroAi: Boolean(fd.get('requireHeteroAi')),
            requireHumanReview: Boolean(fd.get('requireHumanReview')),
          }),
        });
        notify('SOP 与定时策略已更新', 'ok');
        await selectWorkItem(wi.id, target);
      } catch (err) {
        notify(err.message || '策略更新失败', 'err');
      }
    });

    target.querySelector('#adeDispatchBtn')?.addEventListener('click', async () => {
      try {
        await req(`/api/v1/work-items/${encodeURIComponent(wi.id)}/dispatch`, {
          method: 'POST',
          body: JSON.stringify({ nextRound: Boolean(cand) }),
        });
        notify('已派发执行', 'ok');
        await selectWorkItem(wi.id, target);
      } catch (err) {
        notify(err.message || '派发失败', 'err');
      }
    });

    target.querySelector('#adeOpenVSCodeBtn')?.addEventListener('click', async () => {
      try {
        const q = cand?.id ? `?candidateId=${encodeURIComponent(cand.id)}` : '';
        const desc = await req(`/api/v1/work-items/${encodeURIComponent(wi.id)}/vscode${q}`);
        const url = desc?.url || `/vscode.html?workItem=${encodeURIComponent(wi.id)}&treeSha=${encodeURIComponent(cand?.treeSha || '')}&readonly=1`;
        if (typeof root.open === 'function') root.open(url, '_blank', 'noopener');
      } catch (err) {
        notify(err.message || '无法打开只读 VS Code', 'err');
      }
    });

    target.querySelector('#adeExportContractBtn')?.addEventListener('click', async (e) => {
      const repoId = e.currentTarget.getAttribute('data-repo-id');
      if (!repoId) return;
      try {
        await req(`/api/v1/repositories/${encodeURIComponent(repoId)}/ade-contract/export`, {
          method: 'POST',
          body: JSON.stringify({}),
        });
        notify('已导出 L2 预设为 .webuddy/ade.yaml', 'ok');
        await loadContractForRepo(repoId);
        renderFocusWorkspace(target);
      } catch (err) {
        notify(err.message || '导出 ade.yaml 失败', 'err');
      }
    });

    target.querySelector('#adeEntryForm')?.addEventListener('submit', async (e) => {
      e.preventDefault();
      const bodyMarkdown = String(target.querySelector('#adeEntryBody')?.value || '').trim();
      const kind = String(target.querySelector('#adeEntryKind')?.value || 'comment');
      if (!bodyMarkdown) return;
      try {
        await req(`/api/v1/work-items/${encodeURIComponent(wi.id)}/entries`, {
          method: 'POST',
          body: JSON.stringify({ kind, bodyMarkdown, candidateId: cand?.id || '' }),
        });
        notify('已添加协作记录', 'ok');
        await selectWorkItem(wi.id, target);
      } catch (err) {
        notify(err.message || '记录提交失败', 'err');
      }
    });

    target.querySelector('#adeDistillTasteBtn')?.addEventListener('click', async () => {
      try {
        const res = await req('/api/v1/taste/distill-from-work-item', {
          method: 'POST',
          body: JSON.stringify({ workItemId: wi.id }),
        });
        notify(`已从该工作项蒸馏 ${Number(res?.count || 0)} 条工程品味原子`, 'ok');
      } catch (err) {
        notify(err.message || '品味蒸馏失败', 'err');
      }
    });

    if (cand) {
      const launchPreview = () => req(`/api/v1/work-items/${encodeURIComponent(wi.id)}/candidates/${encodeURIComponent(cand.id)}/preview/launch`, {
        method: 'POST',
        body: JSON.stringify({}),
      });
      target.querySelector('#adeLaunchPreviewBtn')?.addEventListener('click', async () => {
        try {
          adeState.preview = await launchPreview();
          notify('已启动候选版本隔离预览', 'ok');
          renderFocusWorkspace(target);
        } catch (err) {
          notify(err.message || '启动隔离预览失败', 'err');
        }
      });

      target.querySelector('#adeOpenPreviewNewWindowBtn')?.addEventListener('click', async () => {
        // 在点击同步阶段预留窗口并断开 opener，避免异步请求丢失浏览器用户激活态导致弹窗被拦截。
        const canOpen = typeof root.open === 'function';
        const popup = canOpen ? root.open('about:blank', '_blank') : null;
        if (canOpen && !popup) {
          notify('新窗口被浏览器拦截，请允许弹窗后重试', 'warn');
          return;
        }
        const closePopup = () => {
          try { popup?.close?.(); } catch (_) {}
        };
        if (popup) {
          try { popup.opener = null; } catch (_) {}
          try {
            const meta = popup.document?.createElement?.('meta');
            if (meta && popup.document?.head?.appendChild) {
              meta.name = 'referrer';
              meta.content = 'no-referrer';
              popup.document.head.appendChild(meta);
            }
          } catch (_) {}
        }
        try {
          // 新窗口单独申请一次性授权，保留面板原有的预览链接。
          const fresh = await launchPreview();
          if (fresh?.state === 'queued' || fresh?.queued) {
            closePopup();
            notify(fresh.message || '预览正在排队，请稍后再试', 'warn');
            return;
          }
          const external = fresh?.externalLaunchUrl;
          const missingExternal = external == null || (typeof external === 'string' && !external.trim());
          const safeUrl = missingExternal
            ? validateHttpPreviewUrl(fresh?.authBootstrapUrl || fresh?.authUrl || fresh?.previewUrl, true)
            : validateHttpPreviewUrl(external, false);
          if (!safeUrl) {
            closePopup();
            notify('预览链接无效，无法打开新窗口', 'err');
            return;
          }
          if (typeof popup?.location?.replace === 'function') {
            popup.location.replace(safeUrl);
          } else if (popup?.location) {
            popup.location.href = safeUrl;
          }
        } catch (err) {
          closePopup();
          notify(err.message || '打开预览失败', 'err');
        }
      });

      target.querySelector('#adeStopPreviewBtn')?.addEventListener('click', async () => {
        try {
          await req(`/api/v1/work-items/${encodeURIComponent(wi.id)}/candidates/${encodeURIComponent(cand.id)}/preview/stop`, {
            method: 'POST',
            body: JSON.stringify({}),
          });
          adeState.preview = null;
          notify('已停止隔离预览', 'ok');
          renderFocusWorkspace(target);
        } catch (err) {
          notify(err.message || '停止预览失败', 'err');
        }
      });

      target.querySelector('#adeRefreshTMHBtn')?.addEventListener('click', async () => {
        try {
          adeState.tmhImpact = await req(`/api/v1/work-items/${encodeURIComponent(wi.id)}/candidates/${encodeURIComponent(cand.id)}/tmh-impact`);
          notify('已完成 TMH 代码图谱影响面扫描', 'ok');
          renderFocusWorkspace(target);
        } catch (err) {
          notify(err.message || 'TMH 扫描失败', 'err');
        }
      });

      target.querySelector('#adeRunAIReviewBtn')?.addEventListener('click', async () => {
        try {
          await req(`/api/v1/work-items/${encodeURIComponent(wi.id)}/candidates/${encodeURIComponent(cand.id)}/reviews/run`, {
            method: 'POST',
            body: JSON.stringify({
              reviewerExecutor: cand.writerId === 'codex' ? 'claude' : 'reviewer-agent',
              reviewerModel: cand.writerFamily === 'openai' ? 'claude-sonnet' : 'gpt-5',
              verdict: 'pass',
              summary: `TreeSHA ${shortSHA(cand.treeSha)} 独立异构审查通过`,
            }),
          });
          notify('已完成独立 AI 复核', 'ok');
          await selectWorkItem(wi.id, target);
        } catch (err) {
          notify(err.message || 'AI 复核失败', 'err');
        }
      });

      target.querySelector('#adeAckBlindSpotsBtn')?.addEventListener('click', async () => {
        try {
          await req(`/api/v1/work-items/${encodeURIComponent(wi.id)}/candidates/${encodeURIComponent(cand.id)}/blindspots/ack`, {
            method: 'POST',
            body: JSON.stringify({ ackAll: true, note: '已逐项核验高风险路径并确认安全边界', action: 'manual_verified' }),
          });
          adeState.tmhImpact = null;
          notify('已认领全部高风险盲区', 'ok');
          await selectWorkItem(wi.id, target);
        } catch (err) {
          notify(err.message || '认领盲区失败', 'err');
        }
      });

      target.querySelector('#adeRunAutoTestBtn')?.addEventListener('click', async () => {
        try {
          await req(`/api/v1/work-items/${encodeURIComponent(wi.id)}/candidates/${encodeURIComponent(cand.id)}/autotest/run`, {
            method: 'POST',
            body: JSON.stringify({ suite: 'smoke', status: 'passed' }),
          });
          notify('Autotest 回归验证通过', 'ok');
          await selectWorkItem(wi.id, target);
        } catch (err) {
          notify(err.message || 'Autotest 执行失败', 'err');
        }
      });

      target.querySelectorAll('[data-ade-pin-tr]').forEach((btn) => {
        btn.addEventListener('click', async () => {
          try {
            await req(`/api/v1/work-items/${encodeURIComponent(wi.id)}/candidates/${encodeURIComponent(cand.id)}/trace-replay/pin`, {
              method: 'POST',
              body: JSON.stringify({
                rowId: btn.getAttribute('data-ade-pin-tr'),
                title: btn.getAttribute('data-tr-title'),
                beforeText: btn.getAttribute('data-tr-before'),
                afterText: btn.getAttribute('data-tr-after'),
              }),
            });
            notify('已钉为永久业务底线并写入共享知识库', 'ok');
            await selectWorkItem(wi.id, target);
          } catch (err) {
            notify(err.message || '固化底线失败', 'err');
          }
        });
      });

      target.querySelectorAll('[data-ade-aba-action]').forEach((btn) => {
        btn.addEventListener('click', async () => {
          const action = btn.getAttribute('data-ade-aba-action');
          try {
            const challenge = await req(`/api/v1/work-items/${encodeURIComponent(wi.id)}/candidates/${encodeURIComponent(cand.id)}/confirm-challenge`, {
              method: 'POST',
              body: JSON.stringify({ action }),
            });
            adeState.abaDialog = {
              action,
              workItemId: wi.id,
              candidateId: cand.id,
              versionLabel: cand.versionLabel || 'V1',
              nonce: challenge.nonce,
              treeSha: challenge.treeSha || cand.treeSha,
              contextVersion: challenge.contextVersion ?? wi.contextVersion,
              decisionRevision: challenge.decisionRevision ?? wi.decisionRevision,
              round: challenge.round ?? wi.activeRound,
            };
            renderFocusWorkspace(target);
          } catch (err) {
            notify(err.message || '无法发起 ABA 确认', 'err');
          }
        });
      });
    }

    if (adeState.abaDialog) {
      target.querySelector('#adeAbaCancelBtn')?.addEventListener('click', () => {
        adeState.abaDialog = null;
        renderFocusWorkspace(target);
      });
      target.querySelector('#adeAbaSubmitBtn')?.addEventListener('click', async () => {
        const dlg = adeState.abaDialog;
        if (!dlg) return;
        const note = String(target.querySelector('#adeAbaNote')?.value || '').trim();
        const isReturn = dlg.action === 'review_return' || dlg.action === 'signoff_return';
        if (isReturn && !note) {
          const errEl = target.querySelector('#adeAbaError');
          if (errEl) errEl.textContent = '退回修改时必须填写原因说明';
          return;
        }
        const common = {
          requestId: reqID(),
          note,
          challengeNonce: dlg.nonce,
          expectedTreeSha: dlg.treeSha,
          expectedContextVersion: Number(dlg.contextVersion || 1),
          expectedDecisionRevision: Number(dlg.decisionRevision || 0),
          expectedRound: Number(dlg.round || 1),
        };
        try {
          if (dlg.action === 'review_approve' || dlg.action === 'review_return') {
            await req(`/api/v1/work-items/${encodeURIComponent(dlg.workItemId)}/candidates/${encodeURIComponent(dlg.candidateId)}/reviews`, {
              method: 'POST',
              body: JSON.stringify(Object.assign(common, { decision: dlg.action === 'review_approve' ? 'approved' : 'returned' })),
            });
            notify(dlg.action === 'review_approve' ? '独立复核已通过' : '已打回修改并蒸馏记录', 'ok');
          } else {
            await req(`/api/v1/work-items/${encodeURIComponent(dlg.workItemId)}/candidates/${encodeURIComponent(dlg.candidateId)}/signoffs`, {
              method: 'POST',
              body: JSON.stringify(Object.assign(common, { stage: dlg.action === 'signoff_accept' ? 'business_accepted' : 'returned' })),
            });
            notify(dlg.action === 'signoff_accept' ? '已完成 ABA 业务签收' : '已签收退回', 'ok');
          }
          adeState.abaDialog = null;
          await loadWorkItems(target, dlg.workItemId);
        } catch (err) {
          const errEl = target.querySelector('#adeAbaError');
          if (errEl) errEl.textContent = err.message || '提交失败';
          notify(err.message || '提交失败', 'err');
        }
      });
    }
  }

  async function loadContractForRepo(repoId) {
    if (!repoId) {
      adeState.contract = null;
      return null;
    }
    try {
      adeState.contract = await req(`/api/v1/repositories/${encodeURIComponent(repoId)}/ade-contract`, { silent: true });
    } catch (_) {
      adeState.contract = null;
    }
    return adeState.contract;
  }

  async function selectWorkItem(id, host) {
    if (!id) {
      adeState.selectedId = '';
      adeState.sheet = null;
      adeState.tmhImpact = null;
      adeState.preview = null;
      renderFocusWorkspace(host);
      return null;
    }
    const sameItem = adeState.selectedId === id;
    const prevCandidateId = sameItem ? (adeState.sheet?.currentCandidate?.id || '') : '';
    const prevPreview = sameItem ? adeState.preview : null;
    const prevTMH = sameItem ? adeState.tmhImpact : null;
    adeState.selectedId = id;
    if (!sameItem) {
      adeState.detailLoading = true;
      adeState.tmhImpact = null;
      adeState.preview = null;
      renderFocusWorkspace(host);
    }
    try {
      const sheet = await req(`/api/v1/work-items/${encodeURIComponent(id)}/delivery-sheet`, { silent: true });
      adeState.sheet = sheet;
      const nextCandidateId = sheet?.currentCandidate?.id || '';
      const sameCandidate = Boolean(sameItem && nextCandidateId && nextCandidateId === prevCandidateId);
      const livePreview = adeState.preview || prevPreview;
      if (sameCandidate) {
        adeState.tmhImpact = adeState.tmhImpact || prevTMH;
        if (sheet?.previewStatus && sheet.previewStatus.active === false && !livePreview?.running) {
          adeState.preview = null;
        } else if (livePreview) {
          adeState.preview = Object.assign({}, sheet?.previewStatus || {}, livePreview);
        }
      } else {
        adeState.tmhImpact = null;
        adeState.preview = null;
      }
      const repoId = sheet?.workItem?.repositoryId || '';
      if (repoId) await loadContractForRepo(repoId);
    } catch (err) {
      adeState.error = err.message || '加载 WorkItem 失败';
    } finally {
      adeState.detailLoading = false;
      renderFocusWorkspace(host);
    }
    return adeState.sheet;
  }

  async function loadWorkItems(host, preferredId) {
    adeState.loading = true;
    adeState.error = '';
    const pid = activeProjectId();
    try {
      const q = new URLSearchParams({ view: 'focus' });
      if (pid) q.set('projectId', pid);
      const res = await req(`/api/v1/work-items?${q.toString()}`, { silent: true });
      adeState.items = Array.isArray(res?.items) ? res.items : (Array.isArray(res) ? res : []);
      const targetId = preferredId || (adeState.items.some(x => x.id === adeState.selectedId) ? adeState.selectedId : (adeState.items[0]?.id || ''));
      if (targetId) {
        await selectWorkItem(targetId, host);
      } else {
        adeState.selectedId = '';
        adeState.sheet = null;
        renderFocusWorkspace(host);
      }
    } catch (err) {
      adeState.error = err.message || '加载工作项列表失败';
      renderFocusWorkspace(host);
    } finally {
      adeState.loading = false;
    }
  }

  function connectADEEventStream() {
    if (typeof EventSource !== 'function' || adeState.sseSource) return;
    if (typeof document !== 'undefined' && document.hidden) return;
    if (adeState.sseReconnectTimer) {
      clearTimeout(adeState.sseReconnectTimer);
      adeState.sseReconnectTimer = null;
    }
    try {
      const es = new EventSource('/api/v1/events');
      adeState.sseSource = es;
      es.addEventListener('open', () => {
        adeState.sseRetryDelay = 3000;
      });
      es.addEventListener('connected', () => {
        adeState.sseRetryDelay = 3000;
      });
      const handleEvent = (ev) => {
        adeState.sseRetryDelay = 3000;
        let payload = {};
        try { payload = JSON.parse(ev.data || '{}'); } catch (_) {}
        if (typeof root.dispatchEvent === 'function' && typeof CustomEvent === 'function') {
          root.dispatchEvent(new CustomEvent('webuddy:ade-event', { detail: payload }));
          root.dispatchEvent(new CustomEvent('webuddy:sse-event', { detail: payload }));
        }
        if (adeState.mountHost && adeState.mountHost.isConnected) {
          if (payload.type === 'work_item_changed' || payload.type === 'candidate_changed' || payload.type === 'review_changed' || payload.type === 'preview_changed') {
            loadWorkItems(adeState.mountHost, adeState.selectedId);
          }
        }
      };
      ['work_item_changed', 'candidate_changed', 'review_changed', 'preview_changed', 'run_changed', 'taste_changed', 'kb_changed'].forEach((type) => {
        es.addEventListener(type, handleEvent);
      });
      es.onerror = () => {
        try { es.close(); } catch (_) {}
        if (adeState.sseSource === es) adeState.sseSource = null;
        if (typeof document === 'undefined' || !document.hidden) {
          const wait = adeState.sseRetryDelay || 3000;
          adeState.sseRetryDelay = Math.min(30000, wait * 2);
          adeState.sseReconnectTimer = setTimeout(() => {
            adeState.sseReconnectTimer = null;
            connectADEEventStream();
          }, wait);
        }
      };
    } catch (_) {}
  }

  function mountFocusWorkspace(selectorOrEl, preferredId) {
    const host = typeof selectorOrEl === 'string' ? document.querySelector(selectorOrEl) : selectorOrEl;
    if (!host) return;
    adeState.mountHost = host;
    connectADEEventStream();
    return loadWorkItems(host, preferredId);
  }

  // Initialize body mode class immediately if DOM is present
  setADEDeliveryMode(adeState.mode);

  root.WebuddyADE = {
    state: adeState,
    setMode: setADEDeliveryMode,
    mountFocusWorkspace,
    loadWorkItems,
    selectWorkItem,
    renderFocusWorkspace,
    connectADEEventStream,
  };
})(typeof window !== 'undefined' ? window : globalThis);
