/* Webuddy v2 Global Floating Live Task Pill & Code Review Dock
 * Stays active across ALL views (Workbench Chat, SOP, Issues, Knowledgebase, Code Review, Platform)
 * so long-running KB updates, AI generations, and SOP runs NEVER block the user's current work.
 */
(function () {
  const fState = {
    mode: 'minimized', // minimized | panel
    tasks: [],
    chatRunning: [],
    sopRuns: [],
    reviews: [],
    dismissedDone: {},
    lastRunningIds: new Set(),
  };

  function esc(v) {
    return String(v == null ? '' : v)
      .replace(/&/g, '&amp;')
      .replace(/</g, '&lt;')
      .replace(/>/g, '&gt;')
      .replace(/"/g, '&quot;');
  }

  function fmtSec(sec) {
    const s = Math.max(0, Number(sec || 0));
    if (s < 60) return s + 's';
    return Math.floor(s / 60) + 'm ' + (s % 60) + 's';
  }

  async function reqJSON(url) {
    const res = await fetch(url, { credentials: 'same-origin' });
    if (!res.ok) throw new Error('HTTP ' + res.status);
    return res.json();
  }

  function ensureHost() {
    let el = document.getElementById('wbFloatingDock');
    if (!el) {
      el = document.createElement('div');
      el.id = 'wbFloatingDock';
      document.body.appendChild(el);
    }
    return el;
  }

  function ensureStyle() {
    if (document.getElementById('wbLiveTaskPillStyle')) return;
    const st = document.createElement('style');
    st.id = 'wbLiveTaskPillStyle';
    st.textContent = `
      #wbFloatingDock.wb-live-dock {
        position: fixed;
        right: 22px;
        bottom: 18px;
        left: auto;
        z-index: 9999;
        font-family: -apple-system, BlinkMacSystemFont, "Segoe UI", Roboto, sans-serif;
      }
      .wb-page, #approvalsView, #autotestRoot { padding-bottom: 72px; }
      .wb-live-pill {
        display: inline-flex;
        align-items: center;
        gap: 8px;
        padding: 9px 14px;
        border-radius: 999px;
        border: 1px solid rgba(99, 102, 241, 0.35);
        background: rgba(15, 23, 42, 0.92);
        color: #f8fafc;
        font-size: 12.5px;
        font-weight: 600;
        cursor: pointer;
        box-shadow: 0 8px 24px rgba(15, 23, 42, 0.24);
        backdrop-filter: blur(8px);
        max-width: 380px;
        transition: transform 0.15s ease, box-shadow 0.15s ease;
      }
      .wb-live-pill:hover { transform: translateY(-1px); box-shadow: 0 10px 28px rgba(15, 23, 42, 0.3); }
      .wb-live-pill.is-done {
        background: rgba(20, 83, 45, 0.94);
        border-color: rgba(134, 239, 172, 0.45);
      }
      .wb-live-dot {
        width: 9px;
        height: 9px;
        border-radius: 50%;
        background: #38bdf8;
        flex-shrink: 0;
        box-shadow: 0 0 0 0 rgba(56, 189, 248, 0.7);
        animation: wbLivePulse 1.5s infinite;
      }
      .wb-live-pill.is-done .wb-live-dot {
        background: #4ade80;
        animation: none;
        box-shadow: 0 0 8px rgba(74, 222, 128, 0.75);
      }
      @keyframes wbLivePulse {
        0% { box-shadow: 0 0 0 0 rgba(56, 189, 248, 0.7); }
        70% { box-shadow: 0 0 0 8px rgba(56, 189, 248, 0); }
        100% { box-shadow: 0 0 0 0 rgba(56, 189, 248, 0); }
      }
      .wb-live-pill-text {
        overflow: hidden;
        text-overflow: ellipsis;
        white-space: nowrap;
      }
      .wb-live-badge {
        background: rgba(99, 102, 241, 0.35);
        color: #e0e7ff;
        padding: 1px 7px;
        border-radius: 999px;
        font-size: 11px;
        flex-shrink: 0;
      }
      .wb-live-panel {
        width: 360px;
        max-width: calc(100vw - 32px);
        max-height: 440px;
        border-radius: 14px;
        border: 1px solid var(--hui-border, var(--line, #cbd5e1));
        background: var(--hui-surface, var(--panel, #ffffff));
        color: var(--hui-text, var(--fg, #0f172a));
        box-shadow: 0 14px 36px rgba(15, 23, 42, 0.22);
        overflow: hidden;
        display: flex;
        flex-direction: column;
      }
      .wb-live-panel-head {
        display: flex;
        align-items: center;
        justify-content: space-between;
        padding: 11px 14px;
        background: #1e293b;
        color: #f8fafc;
        border-bottom: 1px solid rgba(148, 163, 184, 0.22);
        font-size: 13px;
        font-weight: 600;
      }
      .wb-live-panel-body {
        padding: 10px;
        overflow-y: auto;
        display: grid;
        gap: 8px;
        background: var(--hui-canvas, var(--bg, #f8fafc));
      }
      .wb-live-item {
        background: var(--hui-surface, var(--panel, #ffffff));
        border: 1px solid var(--hui-border, var(--line, #e2e8f0));
        color: var(--hui-text, var(--fg, #0f172a));
        border-radius: 10px;
        padding: 9px 11px;
        font-size: 12px;
      }
      .wb-live-item-title { font-size: 12.5px; color: var(--hui-text, var(--fg, #0f172a)); }
      .wb-live-item-progress { color: var(--hui-muted, var(--muted, #475569)); margin-bottom: 4px; }
      .wb-live-item-detail { color: var(--hui-muted, var(--muted, #64748b)); font-size: 11px; margin-bottom: 5px; }
      .wb-live-item-meta { font-size: 11px; color: var(--hui-muted, var(--muted, #94a3b8)); }
      .wb-live-jump-btn {
        border: 1px solid var(--hui-border, var(--line, #cbd5e1));
        background: var(--hui-surface, var(--panel, #fff));
        color: var(--hui-text, var(--fg, #334155));
        border-radius: 6px;
        padding: 2px 8px;
        font-size: 11px;
        cursor: pointer;
      }
      html[data-theme="dark"] .wb-live-panel,
      body.dark .wb-live-panel {
        background: var(--panel, #111827);
        border-color: var(--line, #334155);
        color: var(--fg, #f1f5f9);
      }
      html[data-theme="dark"] .wb-live-panel-body,
      body.dark .wb-live-panel-body {
        background: var(--bg, #0b1120);
      }
      html[data-theme="dark"] .wb-live-item,
      body.dark .wb-live-item {
        background: var(--panel, #1e293b);
        border-color: var(--line, #334155);
        color: var(--fg, #f1f5f9);
      }
      html[data-theme="dark"] .wb-live-item-title,
      body.dark .wb-live-item-title { color: var(--fg, #f8fafc); }
      html[data-theme="dark"] .wb-live-jump-btn,
      body.dark .wb-live-jump-btn {
        background: rgba(148, 163, 184, 0.14);
        border-color: rgba(148, 163, 184, 0.35);
        color: #e2e8f0;
      }
      .wb-live-item.running { border-left: 3px solid #4f46e5; }
      .wb-live-item.waiting { border-left: 3px solid #d97706; }
      .wb-live-item.done { border-left: 3px solid #16a34a; }
      .wb-live-item.error { border-left: 3px solid #dc2626; }
    `;
    document.head.appendChild(st);
  }

  function combinedTasks() {
    const list = [];
    const seen = new Set();
    const pushUnique = t => {
      if (!t || !t.id) return;
      const key = t.runId ? ('run:' + t.runId) : String(t.id).replace(/^(sop-run-|run-)/, 'run:');
      if (seen.has(key) || seen.has(t.id)) return;
      seen.add(key);
      seen.add(t.id);
      list.push(t);
    };
    (fState.tasks || []).forEach(pushUnique);
    (fState.sopRuns || []).forEach(pushUnique);
    (fState.chatRunning || []).forEach(pushUnique);
    return list;
  }

  async function refreshFloating() {
    try {
      const [taskRes, sessRes, runsRes] = await Promise.all([
        reqJSON('/api/webuddy/tasks/active').catch(() => null),
        reqJSON('/api/assistant/sessions').catch(() => null),
        reqJSON('/api/runs').catch(() => null),
      ]);

      if (taskRes && Array.isArray(taskRes.tasks)) {
        const nextRunning = new Set();
        taskRes.tasks.forEach(t => {
          if (t.status === 'running') nextRunning.add(t.id);
          if ((t.status === 'done' || t.status === 'error') && fState.lastRunningIds.has(t.id) && t.kind === 'kb_update') {
            window.dispatchEvent(new CustomEvent('webuddy:kb-updated', { detail: { projectId: t.projectId, status: t.status, error: t.error || '' } }));
            const frame = document.getElementById('chatNextFrame') || document.getElementById('collaborationFrame') || document.querySelector('iframe[src*="native-chat"]');
            try {
              frame?.contentWindow?.postMessage({ type: 'webuddy-kb-updated', projectId: t.projectId, status: t.status, error: t.error || '' }, location.origin);
            } catch (_) {}
          }
        });
        fState.lastRunningIds = nextRunning;
        fState.tasks = taskRes.tasks;
      }

      const activeSopRuns = [];
      const runsArr = Array.isArray(runsRes) ? runsRes : (Array.isArray(runsRes?.runs) ? runsRes.runs : (window.state?.data?.runs || []));
      const projectsList = window.state?.data?.projects || [];
      const currentUid = Number(window.state?.currentUser?.id || 0);
      const nowMs = Date.now();
      runsArr.forEach(r => {
        if (!r || !r.id) return;
        // Exclude chat workspaces and group collaboration sessions (matches approvals.js)
        if (r.kind === 'workspace' || r.workflowId === 'conversation-workspace' || r.workflowSnapshot?.collaborationMode === 'group') return;
        const st = String(r.status || '');
        const isRunning = (st === 'running' || st === 'queued') && !r.pauseRequested;
        const hasNodesObj = r.nodes && typeof r.nodes === 'object' && Object.keys(r.nodes).length > 0;
        const hasWaitingNode = !hasNodesObj || Object.values(r.nodes).some(n => n && n.status === 'waiting_approval');
        const respUid = Number(r.executionContext?.responsibleUserId || 0);
        const ownerOk = !currentUid || respUid === 0 || respUid === currentUid;
        const isWaiting = (st === 'waiting' || st === 'waiting_approval') && !r.pauseRequested && hasWaitingNode && ownerOk;
        const updatedMs = r.updatedAt ? Date.parse(r.updatedAt) : (r.createdAt ? Date.parse(r.createdAt) : 0);
        const isRecentFailed = st === 'failed' && (!updatedMs || (nowMs - updatedMs) < 30 * 60 * 1000);
        if (!isRunning && !isWaiting && !isRecentFailed) return;
        const elapsed = r.createdAt ? Math.max(0, Math.floor((nowMs - Date.parse(r.createdAt)) / 1000)) : 0;
        const pid = r.projectId || r.executionContext?.projectId || '';
        const projObj = projectsList.find(p => p.id === pid);
        const projLabel = projObj ? projObj.name : (pid || 'SOP');
        const totalTokens = Number(r.usage?.totalTokens || 0);
        const tokenLimit = Number(r.tokenBudget || r.executionContext?.tokenBudget || 0);
        const tokenLabel = totalTokens > 0
          ? ('Token ' + (totalTokens >= 1000 ? (totalTokens / 1000).toFixed(1) + 'k' : totalTokens) + (tokenLimit > 0 ? ' / ' + Math.round(tokenLimit / 1000) + 'k' : ''))
          : '';
        const circuitBroken = Boolean(r.circuitBroken || /circuit|预算熔断|token.*limit/i.test(String(r.error || '')));
        const sopDetail = [tokenLabel, circuitBroken ? '已触发 Token 熔断保护' : ''].filter(Boolean).join(' · ');
        activeSopRuns.push({
          id: 'sop-run-' + r.id,
          runId: r.id,
          kind: 'sop_run',
          projectId: pid,
          projectName: projLabel,
          title: 'SOP：' + (r.workflowName || r.workflowId || r.input || r.id.slice(-8)),
          status: isRunning ? 'running' : (isWaiting ? 'waiting' : 'error'),
          progress: isRunning ? 'SOP 流程执行中' : (isWaiting ? '等待人工审批 / 确认（点击直达）' : (r.error || 'SOP 执行失败，请前往处理')),
          detail: sopDetail,
          urlHash: isWaiting ? '#/approvals' : '#/runs/' + encodeURIComponent(r.id),
          elapsedSec: isRunning ? elapsed : 0,
        });
      });
      fState.sopRuns = activeSopRuns.slice(0, 12);

      const activeChats = [];
      const sessions = Array.isArray(sessRes?.sessions) ? sessRes.sessions : (Array.isArray(sessRes) ? sessRes : []);
      sessions.forEach(s => {
        const gen = s && (s.generating || s.status === 'running' || s.activeGeneration);
        if (gen) {
          const chatProjObj = projectsList.find(p => p.id === s.projectId);
          activeChats.push({
            id: 'chat-' + s.id,
            sessionId: s.id,
            kind: 'chat',
            projectId: s.projectId || '',
            projectName: chatProjObj ? chatProjObj.name : (s.projectId || ''),
            title: 'AI 对话处理中：' + (s.title || '当前会话'),
            status: 'running',
            progress: '后台持续推理中，点击回到该会话',
            urlHash: '#/collaboration?session=' + encodeURIComponent(s.id),
            elapsedSec: 0,
          });
        }
      });
      fState.chatRunning = activeChats;
    } catch (_) {
      // Ignore before login
    }
    renderDock();
  }

  function renderDock() {
    ensureStyle();
    const host = ensureHost();
    const all = combinedTasks();
    const running = all.filter(t => t.status === 'running');
    const waiting = all.filter(t => t.status === 'waiting');
    const active = [...running, ...waiting];
    const recentDone = all.filter(t => t.status !== 'running' && t.status !== 'waiting' && !fState.dismissedDone[t.id]);
    const visible = [...active, ...recentDone];

    if (visible.length === 0) {
      host.className = '';
      host.innerHTML = '';
      return;
    }

    host.className = 'wb-live-dock';

    if (fState.mode === 'minimized') {
      const top = running[0] || waiting[0] || recentDone[0];
      const isDone = active.length === 0;
      const pillIc = window.wbIcon
        ? (isDone ? wbIcon(top.status === 'error' ? 'alert-triangle' : 'check-circle-2', 13) : (top.status === 'waiting' ? wbIcon('pause', 13) : ''))
        : '';
      const label = isDone
        ? (top.status === 'error' ? '任务异常 · ' : '已完成 · ') + top.title
        : (top.status === 'waiting' ? '待确认 · ' : '') + top.title + (top.elapsedSec > 0 ? ' · ' + fmtSec(top.elapsedSec) : '');
      host.innerHTML =
        '<button type="button" class="wb-live-pill' + (isDone ? ' is-done' : '') + '" id="wbLivePillBtn" title="点击展开后台活跃任务（不阻塞当前工作）">' +
          '<span class="wb-live-dot"></span>' +
          pillIc +
          '<span class="wb-live-pill-text">' + esc(label) + '</span>' +
          (active.length > 0 ? '<span class="wb-live-badge">' + active.length + ' 活跃</span>' : '') +
        '</button>';
      host.querySelector('#wbLivePillBtn')?.addEventListener('click', () => {
        fState.mode = 'panel';
        renderDock();
      });
      return;
    }

    const itemsHTML = visible.map(t => {
      const stLabel = t.status === 'running'
        ? '<span style="color:#4f46e5;font-weight:600">' + (window.wbDot ? wbDot('info') : '') + ' 执行中' + (t.elapsedSec > 0 ? ' · ' + fmtSec(t.elapsedSec) : '') + '</span>'
        : t.status === 'waiting'
          ? '<span style="color:#d97706;font-weight:600">' + (window.wbIcon ? wbIcon('pause', 12) : '') + '待确认</span>'
          : t.status === 'done'
            ? '<span style="color:#15803d;font-weight:600">' + (window.wbIcon ? wbIcon('check', 12) : '') + '已完成</span>'
            : '<span style="color:#dc2626;font-weight:600">' + (window.wbIcon ? wbIcon('x', 12) : '') + '异常</span>';
      return (
        '<div class="wb-live-item ' + esc(t.status) + '">' +
          '<div style="display:flex;justify-content:space-between;align-items:center;gap:6px;margin-bottom:4px">' +
            '<strong class="wb-live-item-title">' + esc(t.title) + '</strong>' +
            stLabel +
          '</div>' +
          (t.progress ? '<div class="wb-live-item-progress">' + esc(t.progress) + '</div>' : '') +
          (t.detail ? '<div class="wb-live-item-detail">' + esc(t.detail) + '</div>' : '') +
          '<div style="display:flex;justify-content:space-between;align-items:center;gap:6px">' +
            '<span class="wb-live-item-meta">' + esc(t.projectName || t.projectId || '') + '</span>' +
            (t.urlHash ? '<button type="button" class="wb-live-jump-btn" data-wb-jump="' + esc(t.urlHash) + '" data-wb-project="' + esc(t.projectId || '') + '" data-wb-run="' + esc(t.runId || '') + '">前往查看 ↗</button>' : '') +
          '</div>' +
        '</div>'
      );
    }).join('');

    host.innerHTML =
      '<div class="wb-live-panel">' +
        '<div class="wb-live-panel-head">' +
          '<span>后台活跃任务（' + active.length + ' 活跃）</span>' +
          '<div style="display:flex;gap:6px">' +
            (recentDone.length > 0 ? '<button type="button" id="wbLiveClearDone" style="border:none;background:rgba(255,255,255,0.14);color:#e2e8f0;border-radius:6px;padding:2px 8px;font-size:11px;cursor:pointer">清除已完成</button>' : '') +
            '<button type="button" id="wbLiveMinBtn" style="border:none;background:rgba(255,255,255,0.14);color:#f8fafc;border-radius:6px;padding:2px 8px;font-size:11px;cursor:pointer">收起</button>' +
          '</div>' +
        '</div>' +
        '<div class="wb-live-panel-body">' + itemsHTML + '</div>' +
      '</div>';

    host.querySelector('#wbLiveMinBtn')?.addEventListener('click', () => {
      fState.mode = 'minimized';
      renderDock();
    });
    host.querySelector('#wbLiveClearDone')?.addEventListener('click', () => {
      recentDone.forEach(t => { fState.dismissedDone[t.id] = true; });
      if (active.length === 0) fState.mode = 'minimized';
      renderDock();
    });
    host.querySelectorAll('[data-wb-jump]').forEach(btn => {
      btn.addEventListener('click', () => {
        const hash = btn.getAttribute('data-wb-jump');
        const targetPid = btn.getAttribute('data-wb-project') || '';
        const targetRun = btn.getAttribute('data-wb-run') || '';
        if (targetPid && window.state && window.state.projectFilter !== targetPid) {
          if (typeof window.switchProject === 'function') {
            window.switchProject(targetPid, { skipConfirm: true });
          } else {
            const switcher = document.getElementById('projectSwitcher') || document.getElementById('projectFilter');
            if (switcher && [...switcher.options].some(o => o.value === targetPid)) {
              switcher.value = targetPid;
              switcher.dispatchEvent(new Event('change', { bubbles: true }));
            } else {
              window.state.projectFilter = targetPid;
              try { localStorage.setItem('agentflow.activeProject', targetPid); } catch (_) {}
            }
          }
        }
        if (hash && hash.startsWith('#/collaboration?session=')) {
          const sid = decodeURIComponent(hash.split('session=')[1] || '');
          if (sid) {
            try { sessionStorage.setItem('webuddy.pendingOpenSessionId', sid); } catch (_) {}
          }
          if (typeof window.switchView === 'function') window.switchView('collaboration');
          if (sid) {
            const msg = { type: 'agentflow-chat-open-session', sessionId: sid };
            const sendToChat = () => {
              const chatFrame = document.getElementById('chatNextFrame');
              chatFrame?.contentWindow?.postMessage(msg, location.origin);
            };
            sendToChat();
            setTimeout(sendToChat, 250);
          }
        } else if (hash) {
          location.hash = hash;
        }
        if (hash === '#/approvals') {
          if (typeof window.switchView === 'function') window.switchView('approvals');
          if (targetRun && typeof window.focusApprovalRunCard === 'function') {
            setTimeout(() => window.focusApprovalRunCard(targetRun), 260);
          }
        }
        fState.mode = 'minimized';
        renderDock();
      });
    });
  }

  let pollTimer = null;
  let sseSource = null;
  let sseConnected = false;
  let sseReconnectTimer = null;
  let sseRetryDelay = 5000;

  function connectSSE() {
    if (typeof EventSource !== 'function') return;
    if (typeof document !== 'undefined' && document.hidden) return;
    if (sseSource) return;
    if (sseReconnectTimer) { clearTimeout(sseReconnectTimer); sseReconnectTimer = null; }
    try {
      const es = new EventSource('/api/v1/events');
      sseSource = es;
      es.addEventListener('connected', () => {
        sseConnected = true;
        sseRetryDelay = 5000;
        scheduleFloatingPoll();
      });
      const onPush = (ev) => {
        let payload = {};
        try { payload = JSON.parse(ev.data || '{}'); } catch (_) {}
        if (ev && ev.type && !payload.type) payload.type = ev.type;
        refreshFloating().finally(scheduleFloatingPoll);
        try {
          window.dispatchEvent(new CustomEvent('webuddy:sse-event', { detail: payload }));
          const frame = document.getElementById('chatNextFrame');
          if (frame && frame.contentWindow) {
            frame.contentWindow.postMessage({ type: 'webuddy-sse-event', event: payload }, location.origin);
          }
        } catch (_) {}
      };
      [
        'work_item_changed',
        'candidate_changed',
        'review_changed',
        'preview_changed',
        'run_changed',
        'taste_changed',
        'kb_changed',
        'group_message',
        'approval_changed',
        'issue_changed',
        'workflow_changed',
      ].forEach(evtName => es.addEventListener(evtName, onPush));
      es.onerror = () => {
        sseConnected = false;
        try { es.close(); } catch (_) {}
        if (sseSource === es) sseSource = null;
        scheduleFloatingPoll();
        if (typeof document === 'undefined' || !document.hidden) {
          const wait = sseRetryDelay;
          sseRetryDelay = Math.min(30000, sseRetryDelay * 2);
          sseReconnectTimer = setTimeout(() => { sseReconnectTimer = null; connectSSE(); }, wait);
        }
      };
    } catch (_) {
      sseConnected = false;
    }
  }

  function disconnectSSE() {
    sseConnected = false;
    if (sseReconnectTimer) { clearTimeout(sseReconnectTimer); sseReconnectTimer = null; }
    if (sseSource) {
      try { sseSource.close(); } catch (_) {}
      sseSource = null;
    }
  }

  function scheduleFloatingPoll() {
    if (pollTimer) { clearTimeout(pollTimer); pollTimer = null; }
    if (typeof document === 'undefined' || typeof document.createElement !== 'function' || document.hidden) return;
    const allTasks = typeof combinedTasks === 'function' ? combinedTasks() : (fState.tasks || []);
    const hasActive = allTasks.some(t => t.status === 'running' || t.status === 'queued' || t.status === 'waiting');
    const delay = (hasActive || fState.mode === 'panel') ? 3000 : (sseConnected ? 60000 : 25000);
    pollTimer = setTimeout(async () => {
      await refreshFloating();
      scheduleFloatingPoll();
    }, delay);
  }
  if (typeof document !== 'undefined' && document.addEventListener) {
    document.addEventListener('visibilitychange', () => {
      if (document.hidden) {
        if (pollTimer) { clearTimeout(pollTimer); pollTimer = null; }
        disconnectSSE();
      } else {
        connectSSE();
        refreshFloating().finally(scheduleFloatingPoll);
      }
    });
  }

  window.addEventListener('webuddy:tasks-changed', () => {
    refreshFloating().finally(scheduleFloatingPoll);
  });
  window.addEventListener('message', ev => {
    if (ev.origin !== location.origin) return;
    if (ev.data && ev.data.type === 'webuddy-tasks-changed') refreshFloating().finally(scheduleFloatingPoll);
  });

  window.WebuddyFloating = {
    refresh: refreshFloating,
    open: () => { fState.mode = 'panel'; return refreshFloating().finally(scheduleFloatingPoll); },
  };

  if (typeof document !== 'undefined' && typeof document.createElement === 'function' && typeof fetch === 'function') {
    setTimeout(() => {
      connectSSE();
      refreshFloating().finally(scheduleFloatingPoll);
    }, 1200);
  }
})();
