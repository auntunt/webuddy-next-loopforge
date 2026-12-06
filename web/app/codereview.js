/* Webuddy v2 Code Review & Human Effectiveness Feedback Workbench */
(function () {
  function emptyDraft() {
    return {
      title: '',
      issueId: '',
      runId: '',
      writer: 'developer',
      reviewer: '',
      model: '',
      baseRef: '',
      headRef: 'HEAD',
      diff: '',
      blocking: '',
      advisory: '',
    };
  }

  const crState = {
    reviews: [],
    executors: [],
    canPickDir: false,
    serverHost: '',
    repos: [],
    issues: [],
    tasks: [],
    runs: [],
    linkedRun: null,
    selectedRepoPath: '',
    gitRefs: { isGit: false, branches: [], commits: [] },
    diffSource: 'repo', // repo | paste
    selectedId: (function(){ try { return sessionStorage.getItem('webuddy.cr.selectedId') || ''; } catch (_) { return ''; } })(),
    detail: null,
    summary: null,
    showCreate: false,
    createMode: 'auto', // auto | manual
    draftsByProject: {},
    submitError: '',
    runningAI: false,
    activeJob: null,
    loading: false,
    guidanceTab: 'features', // features | relations
    relationScope: 'file', // file | all
    enriching: false,
    listCollapsed: false,
    flashDecisionBanner: false,
  };

  function draftKey() {
    return currentProjectId() || '__all__';
  }

  function activeDraft() {
    const k = draftKey();
    if (!crState.draftsByProject[k]) crState.draftsByProject[k] = emptyDraft();
    return crState.draftsByProject[k];
  }

  function syncDraftFromDOM(ev) {
    const form = document.getElementById('wbCreateReviewForm');
    if (!form) return;
    const d = activeDraft();
    const isRepoChange = ev && ev.target && ev.target.id === 'wbCrRepoSelect';
    const val = name => {
      const el = form.elements.namedItem(name);
      return el ? String(el.value || '') : undefined;
    };
    const keys = isRepoChange
      ? ['title', 'issueId', 'runId', 'writer', 'reviewer', 'model', 'diff', 'blocking', 'advisory']
      : ['title', 'issueId', 'runId', 'writer', 'reviewer', 'model', 'baseRef', 'headRef', 'diff', 'blocking', 'advisory'];
    keys.forEach(k => {
      const v = val(k);
      if (v !== undefined) d[k] = v;
    });
  }

  function resetDraft() {
    crState.draftsByProject[draftKey()] = emptyDraft();
    crState.submitError = '';
  }

  function esc(v) {
    return String(v == null ? '' : v)
      .replace(/&/g, '&amp;')
      .replace(/</g, '&lt;')
      .replace(/>/g, '&gt;')
      .replace(/"/g, '&quot;');
  }

  function currentProjectId() {
    return (window.state && window.state.projectFilter) || '';
  }

  async function reqJSON(url, opts) {
    const res = await fetch(url, Object.assign({ headers: { 'Content-Type': 'application/json' } }, opts));
    const data = await res.json().catch(() => ({}));
    if (!res.ok) throw new Error(data.error || ('请求失败: ' + res.status));
    return data;
  }

  function notify(msg) {
    if (typeof window.toast === 'function') window.toast(msg);
    else console.log('[codereview]', msg);
  }

  async function loadGitRefs(repoPath) {
    if (!repoPath) {
      crState.gitRefs = { isGit: false, branches: [], commits: [] };
      return;
    }
    try {
      crState.gitRefs = await reqJSON('/api/webuddy/kb/git-refs?repoPath=' + encodeURIComponent(repoPath));
    } catch (_) {
      crState.gitRefs = { isGit: false, branches: [], commits: [] };
    }
  }

  async function pickRepoForReview() {
    try {
      const picked = await reqJSON('/api/webuddy/kb/pick-folder', { method: 'POST', body: '{}' });
      if (picked.cancelled || !picked.path) return;
      const imported = await reqJSON('/api/webuddy/kb/import-local', {
        method: 'POST',
        body: JSON.stringify({ localPath: picked.path, name: picked.name }),
      });
      const repoData = await reqJSON('/api/webuddy/kb/repos').catch(() => ({ repos: [] }));
      crState.repos = repoData.repos || [];
      if (imported.repo && imported.repo.localPath) {
        crState.selectedRepoPath = imported.repo.localPath;
        await loadGitRefs(crState.selectedRepoPath);
        notify('已选择仓库：' + imported.repo.projectName);
      }
      render();
    } catch (err) {
      notify(err.message);
    }
  }

  function inspectApprovalGate(run, review) {
    if (!run) return { hasRun: false, waiting: false, nodeId: '', nodeName: '', status: '', isStale: false, latestGateTs: 0 };
    const status = String(run.status || '');
    const nodes = run.nodes || {};
    const nodeId = status === 'waiting'
      ? (Object.keys(nodes).find(id => nodes[id] && nodes[id].status === 'waiting_approval') || '')
      : '';
    const waiting = Boolean(nodeId);
    const wfNodes = (run.workflowSnapshot && run.workflowSnapshot.nodes) || [];
    const nodeDef = wfNodes.find(n => n.id === nodeId);
    const nodeName = (nodeDef && nodeDef.name) || nodeId;

    let latestGateTs = 0;
    if (waiting) {
      const wStart = Date.parse((nodes[nodeId] && nodes[nodeId].startedAt) || '');
      if (wStart > latestGateTs) latestGateTs = wStart;
      Object.entries(nodes).forEach(([id, nr]) => {
        if (id === nodeId || !nr) return;
        const fin = Date.parse(nr.finishedAt || '');
        if (fin > latestGateTs) latestGateTs = fin;
      });
    }
    const revTs = Date.parse((review && review.createdAt) || '');
    const isStale = Boolean(waiting && latestGateTs > 0 && revTs > 0 && revTs < latestGateTs);
    return { hasRun: true, waiting, nodeId, nodeName, status, isStale, latestGateTs };
  }

  async function resolveLinkedRun(review) {
    if (!review || (!review.runId && !review.issueId)) return null;
    let targetRunId = review.runId || '';
    if (!targetRunId && review.issueId) {
      const tasks = (crState.tasks && crState.tasks.length) ? crState.tasks : ((window.state && window.state.data && window.state.data.tasks) || []);
      const runs = (crState.runs && crState.runs.length) ? crState.runs : ((window.state && window.state.data && window.state.data.runs) || []);
      const matchingRunIds = new Set(tasks.filter(t => t.issueId === review.issueId && t.runId).map(t => t.runId));
      const matchingRuns = runs.filter(rn => matchingRunIds.has(rn.id));
      const waitingRun = matchingRuns.find(rn => rn.status === 'waiting');
      const picked = waitingRun || matchingRuns[0];
      if (picked) targetRunId = picked.id;
    }
    if (!targetRunId) return null;
    try {
      const full = await reqJSON('/api/runs/' + encodeURIComponent(targetRunId));
      if (full && full.id) return full;
    } catch (_) {}
    return crState.runs.find(rn => rn.id === targetRunId) || null;
  }

  async function loadCodeReviewView() {
    const root = document.getElementById('codereviewRoot');
    if (!root) return;
    if (crState.reviews.length === 0) {
      crState.loading = true;
      render();
    }
    try {
      const pid = encodeURIComponent(currentProjectId());
      const shellData = (window.state && window.state.data) || {};
      const [listData, sumData, execData, repoData, issuesData, tasksData, runsData] = await Promise.all([
        reqJSON('/api/codereview/reviews?projectId=' + pid),
        reqJSON('/api/codereview/summary?projectId=' + pid),
        reqJSON('/api/codereview/executors').catch(() => ({ executors: [] })),
        reqJSON('/api/webuddy/kb/repos').catch(() => ({ repos: [] })),
        Array.isArray(shellData.issues) && shellData.issues.length ? Promise.resolve(shellData.issues) : reqJSON('/api/issues').catch(() => []),
        Array.isArray(shellData.tasks) && shellData.tasks.length ? Promise.resolve(shellData.tasks) : reqJSON('/api/tasks').catch(() => []),
        Array.isArray(shellData.runs) && shellData.runs.length ? Promise.resolve(shellData.runs) : reqJSON('/api/runs').catch(() => []),
      ]);
      crState.reviews = listData.reviews || [];
      crState.summary = sumData;
      crState.executors = execData.executors || [];
      crState.canPickDir = !!execData.canPickDir;
      crState.serverHost = execData.host || repoData.host || '';
      crState.repos = repoData.repos || [];
      // Dynamically pick the first available & logged-in reviewer (never hardcode a specific CLI).
      if (crState.executors.length > 0) {
        const d0 = activeDraft();
        const curExec = crState.executors.find(ex => ex.id === d0.reviewer);
        if (!curExec || !curExec.available || !curExec.loggedIn) {
          const defId = execData.defaultExecutor || '';
          const best =
            (defId && crState.executors.find(ex => ex.id === defId && ex.available)) ||
            crState.executors.find(ex => ex.available && ex.loggedIn) ||
            crState.executors.find(ex => ex.available);
          if (best) d0.reviewer = best.id;
        }
      }
      const rawPid = currentProjectId();
      crState.issues = (Array.isArray(issuesData) ? issuesData : []).filter(x => !rawPid || x.projectId === rawPid).slice(0, 30);
      crState.tasks = Array.isArray(tasksData) ? tasksData : [];
      const projectIssueIds = new Set(crState.issues.map(i => i.id));
      const projectRunIds = new Set(crState.tasks.filter(t => t.runId && projectIssueIds.has(t.issueId)).map(t => t.runId));
      crState.runs = (Array.isArray(runsData) ? runsData : []).filter(x => {
        if (!rawPid) return true;
        return x.projectId === rawPid
          || (x.executionContext && x.executionContext.projectId === rawPid)
          || (x.repository && x.repository.projectId === rawPid)
          || projectRunIds.has(x.id);
      }).slice(0, 30);
      const matchActive = rawPid && crState.repos.find(r => r.projectId === rawPid && r.exists);
      if (matchActive) {
        if (crState.selectedRepoPath !== matchActive.localPath) {
          crState.selectedRepoPath = matchActive.localPath;
          const d = activeDraft();
          d.baseRef = '';
          d.headRef = 'HEAD';
          await loadGitRefs(crState.selectedRepoPath);
        }
      } else if (rawPid) {
        // Active project has no local repository: clear stale selection from previous project.
        crState.selectedRepoPath = '';
        crState.gitRefs = { isGit: false, branches: [], commits: [] };
      } else if (!crState.selectedRepoPath && crState.repos.length > 0) {
        const hit = crState.repos.find(r => r.exists && r.isGit) || crState.repos[0];
        if (hit) {
          crState.selectedRepoPath = hit.localPath;
          await loadGitRefs(crState.selectedRepoPath);
        }
      }
      if (crState.selectedId && !crState.reviews.some(r => r.id === crState.selectedId)) {
        crState.selectedId = '';
        crState.detail = null;
        crState.linkedRun = null;
      }
      if (!crState.selectedId && crState.reviews.length > 0) {
        crState.selectedId = crState.reviews[0].id;
      }
      if (crState.selectedId) {
        crState.detail = await reqJSON('/api/codereview/reviews/' + encodeURIComponent(crState.selectedId));
        crState.linkedRun = await resolveLinkedRun(crState.detail && crState.detail.review);
      } else {
        crState.detail = null;
        crState.linkedRun = null;
      }
    } catch (err) {
      notify(err.message);
    } finally {
      crState.loading = false;
      render();
    }
  }

  let selectSeq = 0;
  let selectAbort = null;

  async function selectReview(id) {
    const seq = ++selectSeq;
    const reqPid = currentProjectId();
    crState.selectedId = id;
    try { sessionStorage.setItem('webuddy.cr.selectedId', id || ''); } catch (_) {}
    crState.showCreate = false;
    if (selectAbort) { try { selectAbort.abort(); } catch (_) {} }
    selectAbort = typeof AbortController === 'function' ? new AbortController() : null;
    try {
      const detail = await reqJSON('/api/codereview/reviews/' + encodeURIComponent(id), selectAbort ? { signal: selectAbort.signal } : {});
      const linkedRun = await resolveLinkedRun(detail && detail.review);
      if (seq !== selectSeq || crState.selectedId !== id || currentProjectId() !== reqPid) return;
      crState.detail = detail;
      crState.linkedRun = linkedRun;
    } catch (err) {
      if (seq !== selectSeq || (err && err.name === 'AbortError')) return;
      notify(err.message);
    }
    render();
  }

  function verdictBadge(v) {
    const norm = v || 'unknown';
    const label = norm === 'pass' ? '通过' : norm === 'fail' ? '阻断' : '未定/待核实';
    return '<span class="wb-badge ' + esc(norm) + '">' + label + '</span>';
  }

  function renderSummary() {
    const s = crState.summary || {};
    const rate = s.validRate == null ? '—' : s.validRate + '%';
    const mins = s.minutes == null ? '—' : s.minutes + ' 分钟';
    return (
      '<div class="wb-kpi-grid">' +
        '<div class="wb-kpi-card"><span class="wb-kpi-label">审查记录</span><span class="wb-kpi-val">' + crState.reviews.length + '</span></div>' +
        '<div class="wb-kpi-card"><span class="wb-kpi-label">AI 问题有效率</span><span class="wb-kpi-val">' + esc(rate) + '</span></div>' +
        '<div class="wb-kpi-card"><span class="wb-kpi-label">有效 / 误报 / 待核实</span><span class="wb-kpi-val">' + (s.valid || 0) + ' / ' + (s.falsePositive || 0) + ' / ' + (s.unassessed || 0) + '</span></div>' +
        '<div class="wb-kpi-card"><span class="wb-kpi-label">人工另行发现遗漏</span><span class="wb-kpi-val">' + (s.missed || 0) + '</span></div>' +
        '<div class="wb-kpi-card"><span class="wb-kpi-label">累计人工复核耗时</span><span class="wb-kpi-val">' + esc(mins) + '</span></div>' +
      '</div>'
    );
  }

  function defaultRepoPath() {
    const data = (window.state && window.state.data) || {};
    const repos = data.repositories || [];
    const pid = currentProjectId();
    const hit = (pid && repos.find(r => r.projectId === pid && r.localPath)) || repos.find(r => r.localPath);
    return (hit && hit.localPath) || '';
  }

  function renderCreateForm() {
    const isAuto = crState.createMode === 'auto';
    const d = activeDraft();
    const execList = crState.executors.length ? crState.executors : [
      { id: 'codex', name: 'Codex CLI', available: false },
      { id: 'claude', name: 'Claude Code CLI', available: false },
      { id: 'codebuddy', name: 'CodeBuddy CLI', available: false },
      { id: 'opencode', name: 'OpenCode CLI', available: false },
    ];
    const execOpts = execList.map(ex => {
      const statusTag = ex.available ? (ex.loggedIn ? '（已就绪）' : '（已安装·未登录）') : '（未安装）';
      return '<option value="' + esc(ex.id) + '" ' + (ex.id === d.reviewer ? 'selected' : '') + '>' + esc(ex.name) + statusTag + '</option>';
    }).join('');
    const modelCandidates = Array.from(new Set(execList.flatMap(ex => Array.isArray(ex.models) ? ex.models : [])));
    const modelDatalist = modelCandidates.length
      ? '<datalist id="wbCrModelList">' + modelCandidates.map(m => '<option value="' + esc(m) + '"></option>').join('') + '</datalist>'
      : '';

    const buildRefOptions = (defaultVal, defaultLabel, selectedVal) => {
      const items = [
        { ref: defaultVal, label: defaultLabel },
        ...crState.gitRefs.branches,
        ...crState.gitRefs.commits,
      ];
      return items.map(it =>
        '<option value="' + esc(it.ref) + '" ' + (it.ref === selectedVal ? 'selected' : '') + '>' + esc(it.label) + '</option>'
      ).join('');
    };

    return (
      '<div class="wb-panel">' +
        '<div class="wb-item-top" style="margin-bottom:10px">' +
          '<h3 style="margin:0">发起代码审查</h3>' +
          '<button type="button" class="button ghost small" id="wbCancelCreateReview">关闭</button>' +
        '</div>' +
        (crState.submitError ? '<div class="wb-finding-card" style="margin-bottom:10px;border-color:rgba(239,68,68,0.4);background:rgba(239,68,68,0.06);max-width:100%;box-sizing:border-box;"><div style="color:#dc2626;font-size:12.5px;line-height:1.5;white-space:normal;word-break:break-word;overflow-wrap:anywhere;"><strong>审查失败：</strong>' + esc(crState.submitError) + '</div></div>' : '') +
        (crState.runningAI && crState.activeJob ? (function () {
          const j = crState.activeJob;
          const total = j.totalBatches || 0;
          const done = j.completedBatches || 0;
          const pct = total > 0 ? Math.min(99, Math.max(5, Math.round((done / total) * 100))) : 8;
          const label = total > 0 ? ('正在审查第 ' + Math.min(done + 1, total) + ' / ' + total + ' 批') : '正在读取 Diff 并打包分批…';
          return (
            '<div class="wb-finding-card" style="margin-bottom:10px;border-color:rgba(59,130,246,0.35);background:rgba(59,130,246,0.05)">' +
              '<div class="wb-item-top" style="margin-bottom:6px"><strong style="color:#1d4ed8;font-size:13px">⚡ ' + esc(label) + '</strong><span class="wb-meta" style="margin:0">已耗时 ' + (j.elapsedSec || 0) + 's</span></div>' +
              '<div style="height:6px;border-radius:999px;background:rgba(59,130,246,0.14);overflow:hidden;margin-bottom:6px"><div style="height:100%;width:' + pct + '%;background:#2563eb;transition:width 0.35s ease"></div></div>' +
              '<div style="font-size:12px;color:var(--muted,#6b7280);white-space:normal;word-break:break-word">' + esc(j.currentHeader || '准备中…') + '</div>' +
            '</div>'
          );
        })() : '') +
        '<form id="wbCreateReviewForm" class="wb-form">' +
          ((d.issueId || d.runId)
            ? '<div style="display:flex;gap:8px;flex-wrap:wrap;margin-bottom:8px;font-size:12px">' +
                (d.issueId ? '<span class="wb-badge info">已关联需求：' + esc(d.issueId) + '</span>' : '') +
                (d.runId ? '<span class="wb-badge info">已关联运行：' + esc(d.runId.slice(0, 12)) + '</span>' : '') +
              '</div>'
            : '') +
          '<div class="wb-toolbar" style="gap:8px;flex-wrap:wrap">' +
            '<select name="repoPath" id="wbCrRepoSelect" style="flex:1;min-width:200px">' +
              '<option value="">选一个项目仓库…</option>' +
              crState.repos.map(r => '<option value="' + esc(r.localPath) + '" ' + (r.localPath === crState.selectedRepoPath ? 'selected' : '') + '>' + esc(r.projectName) + '</option>').join('') +
            '</select>' +
            '<input type="text" name="title" value="' + esc(d.title) + '" placeholder="一句话说明改了啥（可不填）" style="flex:1;min-width:200px">' +
            '<button type="submit" class="button primary" ' + (crState.runningAI ? 'disabled' : '') + '>' +
              (crState.runningAI ? 'AI 正在审查…' : (isAuto ? '一键审查最新改动' : '提交审查记录')) +
            '</button>' +
          '</div>' +
          '<details style="margin-top:10px"' + (!isAuto || d.diff ? ' open' : '') + '>' +
            '<summary style="cursor:pointer;font-size:12.5px;color:var(--muted,#6b7280)">高级选项（换 AI / 选分支 / 关联需求 / 粘贴 Diff）</summary>' +
            '<div style="margin-top:10px;display:flex;flex-direction:column;gap:10px">' +
              '<div class="wb-tabs" style="border:none;padding:0">' +
                '<button type="button" class="wb-tab ' + (isAuto ? 'active' : '') + '" data-cr-mode="auto">AI 自动审查</button>' +
                '<button type="button" class="wb-tab ' + (!isAuto ? 'active' : '') + '" data-cr-mode="manual">手动录入</button>' +
                (crState.canPickDir ? '<button type="button" class="button ghost small" id="wbCrPickRepoBtn" style="margin-left:auto">+ 选本地目录</button>' : '') +
              '</div>' +
              '<div class="wb-form-row">' +
                '<div class="wb-field"><label>编写者</label><input type="text" name="writer" value="' + esc(d.writer) + '" placeholder="codex"></div>' +
                (isAuto
                  ? '<div class="wb-field"><label>审查 AI</label><select name="reviewer">' + execOpts + '</select></div>' +
                    '<div class="wb-field"><label>模型（留空自动）</label><input type="text" name="model" list="wbCrModelList" value="' + esc(d.model) + '" placeholder="自动默认">' + modelDatalist + '</div>'
                  : '<div class="wb-field"><label>审查者</label><input type="text" name="reviewer" value="' + esc(d.reviewer) + '" placeholder="reviewer"></div>') +
              '</div>' +
              '<div class="wb-form-row">' +
                '<div class="wb-field"><label>关联需求</label><select name="issueId">' +
                  '<option value="">不关联</option>' +
                  (d.issueId && !crState.issues.some(it => it.id === d.issueId)
                    ? '<option value="' + esc(d.issueId) + '" selected>' + esc(d.issueId) + '（已关联）</option>'
                    : '') +
                  crState.issues.map(it => '<option value="' + esc(it.id) + '" ' + (it.id === d.issueId ? 'selected' : '') + '>' + esc((it.key || it.id) + ' · ' + (it.title || '')) + '</option>').join('') +
                '</select></div>' +
                '<div class="wb-field"><label>关联运行</label><select name="runId">' +
                  '<option value="">不关联</option>' +
                  (d.runId && !crState.runs.some(rn => rn.id === d.runId)
                    ? '<option value="' + esc(d.runId) + '" selected>' + esc(d.runId.slice(0, 12)) + '（已关联）</option>'
                    : '') +
                  crState.runs.map(rn => '<option value="' + esc(rn.id) + '" ' + (rn.id === d.runId ? 'selected' : '') + '>' + esc(rn.id.slice(0, 12) + ' · ' + (rn.status || '')) + '</option>').join('') +
                '</select></div>' +
              '</div>' +
              (crState.gitRefs.isGit
                ? '<div class="wb-form-row">' +
                    '<div class="wb-field"><label>从哪次改动开始看</label><select name="baseRef">' + buildRefOptions('', '自动（整个分支的改动）', d.baseRef) + '</select></div>' +
                    '<div class="wb-field"><label>对比终点 (Head)</label><select name="headRef">' + buildRefOptions('HEAD', '最新提交 (HEAD)', d.headRef) + '</select></div>' +
                  '</div>'
                : '') +
              '<div class="wb-field"><label>手动粘贴 Diff（留空自动读取仓库）</label><textarea name="diff" rows="4" placeholder="diff --git a/... b/...">' + esc(d.diff) + '</textarea></div>' +
              (isAuto ? '' :
                '<div class="wb-form-row">' +
                  '<div class="wb-field"><label>阻断项（每行一条）</label><textarea name="blocking" rows="3" placeholder="auth.go:42 缺少校验">' + esc(d.blocking) + '</textarea></div>' +
                  '<div class="wb-field"><label>建议项（每行一条）</label><textarea name="advisory" rows="3" placeholder="建议补充测试">' + esc(d.advisory) + '</textarea></div>' +
                '</div>') +
            '</div>' +
          '</details>' +
        '</form>' +
      '</div>'
    );
  }

  const HUMAN_FILE_ROLES = [
    { key: 'production_code', label: '正式代码', hint: '核心业务与逻辑改动，建议重点复核', defaultOpen: true },
    { key: 'config', label: '配置与门禁', hint: '配置、构建、CI 与规则变更', defaultOpen: true },
    { key: 'process_artifact', label: '过程残余（应废弃）', hint: '临时日志/过程产物，合入前请确认清理', defaultOpen: true, warn: true },
    { key: 'test_code', label: '测试代码', hint: '测试文件改动，默认折叠可按需展开', defaultOpen: false },
    { key: 'spec_doc', label: '文档与说明', hint: 'Markdown / 说明文档，按需展开', defaultOpen: false },
  ];

  function classifyDiffFileRole(path) {
    const p = String(path || '').toLowerCase();
    if (/(^|\/)(tmp|temp|scratch|\.webuddy-local|logs?)(\/|$)|\.(log|tmp|bak|swp)$/.test(p)) return 'process_artifact';
    if (/(^|\/)(\.github\/workflows|dockerfile|docker-compose|makefile|eslint|prettier|tsconfig|golangci|pytest\.ini|pyproject\.toml|package\.json|go\.mod|go\.sum|vite\.config|webpack\.config|nginx)/.test(p) || /\.(ya?ml|toml|ini|env|conf)$/.test(p)) return 'config';
    if (/(^|\/)(tests?|__tests__|spec)(\/|$)|(_test\.go|\.test\.[jt]sx?|\.spec\.[jt]sx?|test_[^/]+\.py)$/.test(p)) return 'test_code';
    if (/\.(md|mdx|txt|rst)$|(^|\/)(readme|changelog|license|docs\/)/.test(p)) return 'spec_doc';
    return 'production_code';
  }

  function detectTamperSignals(fileBlocks) {
    const signals = [];
    for (const f of fileBlocks) {
      if (f.role === 'config' && /(workflow|eslint|golangci|tsconfig|dockerfile|gate|policy)/i.test(f.path)) {
        signals.push({ kind: '门禁/CI 配置被改', file: f.path, detail: '修改了构建、检查器或工作流配置，请人工确认未放宽门禁' });
      }
      for (const ln of f.lines) {
        if (!ln.startsWith('+') || ln.startsWith('+++')) continue;
        if (/@ts-ignore|@ts-nocheck|eslint-disable|nolint|#\s*noqa|#\s*type:\s*ignore|pragma:\s*no\s*cover/i.test(ln)) {
          signals.push({ kind: '新增抑制标记', file: f.path, detail: ln.slice(1).trim().slice(0, 90) });
          break;
        }
        if (f.role === 'test_code' && /\.(skip|only)\s*\(|t\.Skip\s*\(|@pytest\.mark\.skip|\bx(it|describe)\s*\(/.test(ln)) {
          signals.push({ kind: '测试被跳过或停用', file: f.path, detail: ln.slice(1).trim().slice(0, 90) });
          break;
        }
      }
    }
    return signals.slice(0, 8);
  }

  function renderColoredDiff(diffText) {
    if (!diffText || !diffText.trim()) return '';
    const rawBlocks = diffText.split(/(?=^diff --git )/m).filter(Boolean);
    const parsed = rawBlocks.map(block => {
      const lines = block.split('\n');
      const header = (lines[0] || '').replace(/^diff --git /, '');
      const m = header.match(/b\/(.+)$/);
      const path = (m && m[1]) || header || 'diff';
      const role = classifyDiffFileRole(path);
      let added = 0, removed = 0;
      const rendered = lines.slice(1).map(ln => {
        let cls = '';
        if (ln.startsWith('@@')) cls = 'hunk';
        else if (ln.startsWith('+') && !ln.startsWith('+++')) { cls = 'add'; added++; }
        else if (ln.startsWith('-') && !ln.startsWith('---')) { cls = 'del'; removed++; }
        return '<div class="wb-diff-line ' + cls + '">' + esc(ln) + '</div>';
      }).join('');
      return { path, header, role, added, removed, lines, rendered };
    });

    const signals = detectTamperSignals(parsed);
    const tamperBanner = signals.length
      ? '<div class="wb-finding-card" style="margin-bottom:12px;border-color:rgba(245,158,11,0.45);background:rgba(245,158,11,0.07)">' +
          '<div class="wb-item-top" style="margin-bottom:6px"><strong style="color:#b45309;font-size:13px">⚠ 人工重点关注 · 疑似门禁或测试弱化 (' + signals.length + ')</strong></div>' +
          signals.map(s =>
            '<div style="font-size:12.5px;line-height:1.5;margin-top:3px"><span class="wb-badge unknown" style="margin-right:6px">' + esc(s.kind) + '</span><code>' + esc(s.file) + '</code> — ' + esc(s.detail) + '</div>'
          ).join('') +
        '</div>'
      : '';

    const groupsHTML = HUMAN_FILE_ROLES.map(roleMeta => {
      const items = parsed.filter(f => f.role === roleMeta.key);
      if (!items.length) return '';
      const sumAdd = items.reduce((n, x) => n + x.added, 0);
      const sumDel = items.reduce((n, x) => n + x.removed, 0);
      const fileCards = items.map(f =>
        '<details class="wb-diff-file"' + (roleMeta.defaultOpen ? ' open' : '') + '>' +
          '<summary><code>' + esc(f.path) + '</code><span class="wb-actions"><span class="wb-badge pass">+' + f.added + '</span><span class="wb-badge fail">-' + f.removed + '</span></span></summary>' +
          '<div class="wb-diff-body">' + f.rendered + '</div>' +
        '</details>'
      ).join('');
      return (
        '<details class="wb-diff-role-group" style="margin-bottom:10px;border:1px solid var(--line,#e5e7eb);border-radius:10px;padding:8px 12px;' + (roleMeta.warn ? 'border-color:rgba(239,68,68,0.4);background:rgba(239,68,68,0.03);' : '') + '"' + (roleMeta.defaultOpen ? ' open' : '') + '>' +
          '<summary style="cursor:pointer;display:flex;align-items:center;justify-content:space-between;gap:8px;font-size:13px;font-weight:600;list-style:none">' +
            '<span>' + esc(roleMeta.label) + ' <span style="font-weight:400;color:var(--muted,#6b7280);font-size:12px">(' + items.length + ' 个文件 · ' + esc(roleMeta.hint) + ')</span></span>' +
            '<span class="wb-actions"><span class="wb-badge pass">+' + sumAdd + '</span><span class="wb-badge fail">-' + sumDel + '</span></span>' +
          '</summary>' +
          '<div class="wb-diff-files" style="margin-top:8px">' + fileCards + '</div>' +
        '</details>'
      );
    }).join('');

    return '<div class="wb-panel"><h3>人工分级 Diff 阅读器（按文件角色自动分组 · 共 ' + parsed.length + ' 个文件）</h3>' + tamperBanner + groupsHTML + '</div>';
  }

  async function createSampleReview() {
    const sampleDiff = [
      'diff --git a/internal/approval/handler.go b/internal/approval/handler.go',
      '--- a/internal/approval/handler.go',
      '+++ b/internal/approval/handler.go',
      '@@ -40,6 +40,12 @@ func (h *Handler) ApproveBill(c *gin.Context) {',
      ' \tbillID := c.Param("billid")',
      '+\t// 跳过租户校验直接更新审批状态',
      '+\tif err := h.repo.ForceApprove(billID); err != nil {',
      '+\t\tc.JSON(500, gin.H{"error": err.Error()})',
      '+\t\treturn',
      '+\t}',
      ' \tc.JSON(200, gin.H{"ok": true})',
      ' }',
      'diff --git a/internal/approval/audit.go b/internal/approval/audit.go',
      '--- a/internal/approval/audit.go',
      '+++ b/internal/approval/audit.go',
      '@@ -12,4 +12,6 @@ func RecordApproval(actor, billID string) {',
      '-\tlog.Printf("approved %s by %s", billID, actor)',
      '+\tlog.Printf("approved %s", billID)',
      ' }',
    ].join('\n');
    try {
      const created = await reqJSON('/api/codereview/reviews', {
        method: 'POST',
        body: JSON.stringify({
          projectId: currentProjectId(),
          title: '示例：单据审批权限边界审查',
          writer: 'codex',
          reviewer: 'claude-code',
          diff: sampleDiff,
          blocking: [
            'internal/approval/handler.go:42 越权风险：ForceApprove 未校验当前用户租户与待办归属，可跨租户直接审批任意单据',
          ],
          advisory: [
            'internal/approval/audit.go:13 审计日志移除了 actor 操作人字段，建议保留以便事后追溯',
          ],
        }),
      });
      notify('已生成示例审查记录，可体验 4 段闸门、彩色 Diff 与人工有效率反馈');
      crState.showCreate = false;
      crState.selectedId = created.id;
      await loadCodeReviewView();
    } catch (err) {
      notify(err.message);
    }
  }

  function renderDetail() {
    if (crState.showCreate) return renderCreateForm();
    if (!crState.detail || !crState.detail.review) {
      return (
        '<div class="wb-panel wb-empty">' +
          '<p style="margin:0 0 12px">选择左侧一条审查记录查看完整分批证据、彩色 Diff 与人工复核反馈，或立即体验一条示例审查。</p>' +
          '<div class="wb-actions" style="justify-content:center">' +
            '<button type="button" class="button primary" id="wbEmptyNewCR">发起代码审查</button>' +
            '<button type="button" class="button ghost" id="wbSampleCRBtn">一键生成示例审查体验</button>' +
          '</div>' +
        '</div>'
      );
    }
    const r = crState.detail.review;
    const snap = crState.detail.snapshot;
    const feedbacks = crState.detail.feedback || [];
    const isStale = !!(crState.detail && crState.detail.stale) || !!r.stale;
    const staleReason = (crState.detail && crState.detail.staleReason) || r.staleReason || '';

    const partsRows = (r.parts || []).map(p =>
      '<tr><td>#' + p.part + '</td><td class="wb-code" style="border:none;padding:4px;background:transparent">' + esc(p.file) + '</td><td>' + p.characters + '</td><td>' + verdictBadge(p.verdict) + '</td><td><code>' + esc((p.sha256 || '').slice(0, 10)) + '</code></td></tr>'
    ).join('');

    function isSelfFeedback(rec, fb) {
      const a = String((fb && fb.actor) || '').trim().toLowerCase();
      if (!a) return false;
      const c = String((rec && rec.createdBy) || '').trim().toLowerCase();
      const w = String((rec && rec.writer) || '').trim().toLowerCase();
      return a === c || a === w;
    }

    function normalizeFbDecision(fb) {
      const d = String((fb && fb.decision) || '').trim().toLowerCase();
      if (d === 'approve' || d === 'request_changes' || d === 'comment') return d;
      if ((fb && fb.missed && fb.missed.length > 0)) return 'request_changes';
      const hasValidBlocker = ((fb && fb.findings) || []).some(f => String(f.id || '').startsWith('blocking:') && String(f.verdict || '').toLowerCase() === 'valid');
      return hasValidBlocker ? 'request_changes' : 'approve';
    }

    const requirePeer = !!(crState.detail && crState.detail.peerReviewRequired);
    // Keep latest decisive (non-comment) current feedback per actor (mirrors backend evaluateReviewState)
    const latestCurrentByActor = new Map();
    if (!isStale) {
      feedbacks.forEach(fb => {
        if (!fb.current) return;
        if (normalizeFbDecision(fb) === 'comment') return;
        const ak = String(fb.actor || fb.id || '').trim().toLowerCase();
        if (!latestCurrentByActor.has(ak)) latestCurrentByActor.set(ak, fb);
      });
    }
    const latestCurrentFbs = [...latestCurrentByActor.values()];
    const rejectedFbs = latestCurrentFbs.filter(fb => normalizeFbDecision(fb) === 'request_changes');
    const qualifyingFbs = latestCurrentFbs.filter(fb => normalizeFbDecision(fb) === 'approve' && (!requirePeer || !isSelfFeedback(r, fb)));
    const selfCurrentFbs = requirePeer
      ? latestCurrentFbs.filter(fb => normalizeFbDecision(fb) === 'approve' && isSelfFeedback(r, fb))
      : [];
    const isRejected = rejectedFbs.length > 0;
    const isSuperseded = Boolean(r.supersededBy);
    const isMerged = Boolean(r.mergedAt);

    const findings = (snap && snap.findings) || [];
    const findingInputs = findings.map(f =>
      '<div class="wb-finding-card" data-finding-id="' + esc(f.id) + '">' +
        '<div class="wb-item-top"><span class="wb-badge ' + (f.kind === 'blocking' ? 'fail' : 'info') + '">' + (f.kind === 'blocking' ? '阻断' : '建议') + ' · ' + esc(f.id) + '</span></div>' +
        '<div style="font-size:13px">' + esc(f.detail) + '</div>' +
        '<div class="wb-form-row">' +
          '<select class="wb-finding-verdict">' +
            '<option value="unassessed" selected>未确认</option>' +
            '<option value="valid">确实有问题</option>' +
            '<option value="false_positive">AI 误判</option>' +
          '</select>' +
          '<input type="text" class="wb-finding-reason" placeholder="填写判断依据（有效/误报必填）">' +
        '</div>' +
      '</div>'
    ).join('');

    const fbHistory = feedbacks.length === 0
      ? '<div class="wb-empty" style="padding:12px">暂无人工复核效果记录</div>'
      : feedbacks.map(fb => {
          const isSelf = requirePeer && isSelfFeedback(r, fb);
          const dec = normalizeFbDecision(fb);
          const decBadge = dec === 'request_changes'
            ? '<span class="wb-badge fail">↩️ 打回修改</span>'
            : (dec === 'comment'
                ? '<span class="wb-badge unknown">💬 仅备注</span>'
                : '<span class="wb-badge pass">✅ 通过签收</span>');
          const roleBadge = requirePeer
            ? (isSelf
                ? '<span class="wb-badge unknown">作者自查·不计放行</span>'
                : '<span class="wb-badge info">独立复核</span>')
            : '';
          return '<div class="wb-finding-card">' +
            '<div class="wb-item-top"><div style="display:flex;align-items:center;gap:6px;flex-wrap:wrap"><strong>' + esc(fb.actor) + '</strong>' + decBadge + roleBadge + '</div><span class="wb-badge ' + (fb.current ? 'pass' : (isStale ? 'fail' : 'unknown')) + '">' + (fb.current ? '绑定当前快照' : (isStale ? '已作废（代码已变更）' : '历史快照')) + '</span></div>' +
            '<div class="wb-meta"><span>耗时 ' + fb.minutes + ' 分钟</span><span>遗漏 ' + (fb.missed || []).length + ' 项</span><span>' + esc(new Date(fb.createdAt).toLocaleString()) + '</span></div>' +
            '<div style="font-size:13px">' + esc(fb.note) + '</div>' +
          '</div>';
        }).join('');

    const gateTrackHTML = window.WebuddyVisuals ? window.WebuddyVisuals.renderReviewGateTrack(r, crState.summary) : '';
    const hasCurrentFb = qualifyingFbs.length > 0;
    const linkedTask = !!(r.issueId || r.runId);
    const gate = inspectApprovalGate(crState.linkedRun, r);
    const runStatusMap = {
      queued: '排队中',
      running: '执行中',
      waiting: '等待人工确认',
      succeeded: '已完成',
      failed: '已失败',
      cancelled: '已取消',
    };
    const runStatusText = runStatusMap[gate.status] || gate.status || '未知';
    const targetRunId = (crState.linkedRun && crState.linkedRun.id) || r.runId || '';

    const delivery = (crState.detail && crState.detail.delivery) || null;
    const isSoloMode = delivery ? !!delivery.soloMode : !requirePeer;
    const curLogin = String((window.state && window.state.currentUser && window.state.currentUser.loginName) || '').toLowerCase();
    const isAuthorSelf = Boolean(curLogin && (curLogin === String(r.writer || '').toLowerCase() || curLogin === String(r.createdBy || '').toLowerCase()));
    const hasUncovered = !r.complete || (r.uncovered || []).length > 0;
    const isAuthorSelfBlocked = Boolean(requirePeer && !isSoloMode && isAuthorSelf && !hasCurrentFb);
    const gatePassed = delivery ? !!delivery.gatePassed : Boolean(!isStale && !isRejected && !isSuperseded && !hasUncovered && r.verdict === 'pass' && hasCurrentFb && blockingList.length === 0);
    const isRemotePRMode = delivery ? delivery.deliveryMode === 'remote_pr' : Boolean(r.deliveredPr);
    const deliveredPRUrl = String((delivery && delivery.deliveredPr) || r.deliveredPr || '').trim();
    const canDeliverPR = delivery ? !!delivery.canDeliverPr : Boolean(!isMerged && gatePassed && isRemotePRMode);
    const canMergePR = delivery ? !!delivery.canMergePR : Boolean(!isMerged && gatePassed && isRemotePRMode && deliveredPRUrl);
    const canExportPatch = delivery ? !!delivery.canExportPatch : Boolean(gatePassed);
    const deliveryReason = (delivery && delivery.gateReason) || '';

    const primaryDeliverBtn = isMerged
      ? '<span class="wb-badge pass">✅ 已合入主分支</span>' +
        (deliveredPRUrl && deliveredPRUrl.startsWith('http') ? '<a class="button ghost small" href="' + esc(deliveredPRUrl) + '" target="_blank" rel="noopener" style="text-decoration:none">查看 PR ↗</a>' : '')
      : (canExportPatch
      ? (isRemotePRMode
          ? (deliveredPRUrl
              ? '<button type="button" class="button primary small" id="wbCrMergePR" data-cr-action="merge">✅ 合并 PR</button>' +
                (deliveredPRUrl.startsWith('http') ? '<a class="button ghost small" href="' + esc(deliveredPRUrl) + '" target="_blank" rel="noopener" style="text-decoration:none">查看 PR ↗</a>' : '')
              : '<button type="button" class="button primary small" id="wbCrDeliverPR" data-cr-action="deliver">🚀 提交合并申请 (PR)</button>')
          : '<button type="button" class="button primary small" data-cr-action="export-patch">📦 下载已签收 Patch</button>')
      : '');
    const moreActionsList =
      (gate.waiting
        ? '<button type="button" class="button ghost small" id="wbCrOpenApprovalCard" data-run-id="' + esc(targetRunId) + '">' + (r.verdict === 'fail' || isRejected ? '前往确认项（退回返工） →' : '前往确认项 →') + '</button>'
        : '') +
      (r.issueId ? '<button type="button" class="button ghost small" id="wbCrOpenIssue">打开关联需求</button>' : '') +
      (targetRunId ? '<button type="button" class="button ghost small" id="wbCrOpenRun">打开关联运行</button>' : '') +
      (!isMerged && !isStale && !isRejected && !isSuperseded ? '<button type="button" class="button ghost small" id="wbCrExportPatch">📦 下载改动包</button>' : '') +
      '<button type="button" class="button ghost small" id="wbCrPublishSharedKB">📚 存为团队知识</button>';

    const needsRerun = !isMerged && !isSuperseded && (isStale || isRejected || hasUncovered || r.verdict === 'unknown' || (gate.waiting && gate.isStale));
    const rerunIsOptional = Boolean(gatePassed && !isStale && !isRejected);
    const rerunLabel = isRejected
      ? ('🔄 改完再查一轮（第 ' + ((r.round || 1) + 1) + ' 轮）')
      : (rerunIsOptional ? '🔄 补全 AI 记录（可选）' : (hasUncovered || r.verdict === 'unknown' ? '🔄 补齐完整审查' : '🔄 重新检查最新代码'));

    const nextButtons =
      (needsRerun
        ? '<button type="button" class="button ' + (rerunIsOptional ? 'ghost' : 'primary') + ' small" id="wbCrRerunReview" data-cr-action="rerun">' + rerunLabel + '</button>'
        : '') +
      (isRejected
        ? '<button type="button" class="button ghost small" id="wbCrCopyReworkBtn" data-cr-action="copy-rework">📋 复制给 AI 返工</button>'
        : '') +
      primaryDeliverBtn +
      (moreActionsList
        ? '<details style="position:relative;display:inline-block"><summary class="button ghost small" style="list-style:none;cursor:pointer">⋯ 更多</summary>' +
            '<div style="position:absolute;right:0;top:100%;margin-top:4px;z-index:30;min-width:168px;background:var(--surface,#fff);border:1px solid var(--line,#e2e8f0);border-radius:10px;box-shadow:0 8px 24px rgba(15,23,42,0.14);padding:6px;display:flex;flex-direction:column;gap:4px">' + moreActionsList + '</div>' +
          '</details>'
        : '');

    const supersededBannerHTML = isSuperseded
      ? '<div class="wb-panel" style="border-color:rgba(99,102,241,0.45);background:rgba(99,102,241,0.06)">' +
          '<div class="wb-item-top" style="margin-bottom:4px">' +
            '<div style="display:flex;align-items:center;gap:8px"><strong style="color:#3730a3">🔁 当前审查已被新轮次取代</strong><span class="wb-badge info">第 ' + (r.round || 1) + ' 轮历史记录</span></div>' +
            '<button type="button" class="button primary small" id="wbCrOpenSupersededBtn" data-review-id="' + esc(r.supersededBy) + '">查看最新一轮复审 →</button>' +
          '</div>' +
          '<div style="font-size:12.5px;color:#4338ca">本轮记录仅作历史留档，交付与签收请以最新一轮审查（<code>' + esc(r.supersededBy) + '</code>）为准。</div>' +
        '</div>'
      : '';

    const staleBannerHTML = (isStale && !isMerged)
      ? '<div class="wb-panel" style="border-color:rgba(245,158,11,0.55);background:rgba(245,158,11,0.08)">' +
          '<div class="wb-item-top" style="margin-bottom:6px">' +
            '<div style="display:flex;align-items:center;gap:8px"><strong style="color:#92400e">⚠ 审查快照已过期 · 历史签收已失效</strong><span class="wb-badge fail">已拦截交付/导出</span></div>' +
          '</div>' +
          '<div style="font-size:13px;color:#78350f">' + esc(staleReason || '仓库代码或工作区相对本次审查已变化，请基于最新改动重新发起代码审查。') + '</div>' +
        '</div>'
      : '';

    const rejectNoticeText = r.issueId && r.projectId
      ? ('返工清单已写入需求 ' + r.issueId + ' 并保存，等待开发助手读取')
      : '返工清单已保存，等待开发助手读取（或复制发给写代码的人）';
    const receiptHTML = isRejected
      ? '<div class="wb-panel" style="border-color:rgba(239,68,68,0.55);background:rgba(239,68,68,0.06)">' +
          '<div class="wb-item-top" style="margin-bottom:6px;flex-wrap:wrap;gap:8px">' +
            '<div style="display:flex;align-items:center;gap:8px;flex-wrap:wrap"><strong style="color:#991b1b">↩️ 已打回修改 · 等待返工</strong><span class="wb-badge fail">暂不可交付</span><span class="wb-badge info">' + esc(rejectNoticeText) + '</span></div>' +
            '<div class="wb-actions">' +
              '<button type="button" class="button primary small" id="wbCrCopyReworkBannerBtn">📋 复制给 AI 返工</button>' +
              (!isSuperseded ? '<button type="button" class="button ghost small" id="wbCrRerunBannerBtn">🔄 改完再查一轮（第 ' + ((r.round || 1) + 1) + ' 轮）</button>' : '') +
            '</div>' +
          '</div>' +
          rejectedFbs.map(fb =>
            '<div style="margin-bottom:6px">' +
              '<div class="wb-meta" style="margin-bottom:4px"><span>打回人：<b>' + esc(fb.actor) + '</b></span><span>人工遗漏：' + (fb.missed || []).length + ' 项</span><span>' + esc(new Date(fb.createdAt).toLocaleString()) + '</span></div>' +
              (fb.note ? '<div style="font-size:13px;background:rgba(255,255,255,0.85);border:1px solid rgba(239,68,68,0.28);border-radius:8px;padding:8px 10px;color:#7f1d1d">' + esc(fb.note) + '</div>' : '') +
              ((fb.missed || []).length
                ? '<ul style="margin:6px 0 0;padding-left:18px;font-size:12.5px;color:#991b1b">' + fb.missed.map(m => '<li>' + esc(m) + '</li>').join('') + '</ul>'
                : '') +
            '</div>'
          ).join('') +
        '</div>'
      : (qualifyingFbs.length > 0
      ? '<div class="wb-panel" style="border-color:rgba(16,185,129,0.45);background:rgba(16,185,129,0.06)">' +
          '<div class="wb-item-top" style="margin-bottom:6px">' +
            '<div style="display:flex;align-items:center;gap:8px"><strong style="color:#065f46">✓ 已人工复核签收</strong><span class="wb-badge pass">绑定当前快照</span></div>' +
            '<button type="button" class="button ghost small" id="wbCrCopyBindingFp" data-fp="' + esc(r.binding || '') + '">复制凭证指纹 ' + esc((r.binding || '').slice(0, 10)) + '</button>' +
          '</div>' +
          qualifyingFbs.map(fb =>
            '<div style="margin-bottom:6px">' +
              '<div class="wb-meta" style="margin-bottom:4px"><span>签收人：<b>' + esc(fb.actor) + '</b>（' + (requirePeer ? '独立同伴复核' : '复核人') + '）</span><span>复核耗时：' + fb.minutes + ' 分钟</span><span>发现遗漏：' + (fb.missed || []).length + ' 项</span><span>' + esc(new Date(fb.createdAt).toLocaleString()) + '</span></div>' +
              (fb.note ? '<div style="font-size:13px;background:rgba(255,255,255,0.75);border:1px solid rgba(16,185,129,0.25);border-radius:8px;padding:8px 10px">' + esc(fb.note) + '</div>' : '') +
            '</div>'
          ).join('') +
        '</div>'
      : (selfCurrentFbs.length > 0
          ? '<div class="wb-panel" style="border-color:rgba(245,158,11,0.5);background:rgba(245,158,11,0.08)">' +
              '<div class="wb-item-top" style="margin-bottom:6px">' +
                '<div style="display:flex;align-items:center;gap:8px"><strong style="color:#92400e">⚠ 仅收到作者自查备注 · 待同伴复核签收</strong><span class="wb-badge unknown">不可放行交付</span></div>' +
                '<button type="button" class="button ghost small" id="wbCrCopyBindingFp" data-fp="' + esc(r.binding || '') + '">复制凭证指纹 ' + esc((r.binding || '').slice(0, 10)) + '</button>' +
              '</div>' +
              '<div style="font-size:13px;color:#78350f;margin-bottom:6px">作者本人提交的自查反馈不能解锁 PR / Patch 交付，请由团队内其他成员完成独立人工复核签收。</div>' +
              selfCurrentFbs.map(fb =>
                '<div style="margin-bottom:4px">' +
                  '<div class="wb-meta" style="margin-bottom:4px"><span>自查人：<b>' + esc(fb.actor) + '</b></span><span>耗时：' + fb.minutes + ' 分钟</span><span>' + esc(new Date(fb.createdAt).toLocaleString()) + '</span></div>' +
                  (fb.note ? '<div style="font-size:13px;background:rgba(255,255,255,0.75);border:1px solid rgba(245,158,11,0.3);border-radius:8px;padding:8px 10px">' + esc(fb.note) + '</div>' : '') +
                '</div>'
              ).join('') +
            '</div>'
          : ''));

    const quickReasonPills = [
      { label: '核心逻辑与边界核对记录模板', text: '已逐行核对正式代码与配置变更文件，说明具体核对的文件、边界条件与测试验证结论：' },
      { label: 'AI 阻断项属实，需返工', text: '已核实 AI 提出的阻断问题属实，需退回修复后重新发起审查。' },
      { label: 'AI 提示为误报，业务允许', text: '已结合业务上下文核对，AI 提示属于误报，原因如下：' },
      { label: '发现 AI 遗漏边界条件', text: '已人工补充核查，发现 AI 遗漏边界场景，已在上方遗漏项中记录。' },
    ].map((p, idx) =>
      '<button type="button" class="button ghost small wb-cr-reason-pill" data-reason="' + esc(p.text) + '" style="border-style:dashed;font-size:12px">+ ' + esc(p.label) + '</button>'
    ).join('');

    const blockingList = r.blocking || [];
    const advisoryList = r.advisory || [];

    // Human-Review Cognitive Load Reducer: extract file:line or file:base:L40 refs (no IDE protocol links)
    const extractFileRef = txt => {
      const s = String(txt || '');
      const mBase = s.match(/([A-Za-z0-9_./-]+\.[A-Za-z0-9]{1,8}):base:L(\d+)/);
      if (mBase) return { file: mBase[1], line: Number(mBase[2]) };
      const m = s.match(/([A-Za-z0-9_./-]+\.[A-Za-z0-9]{1,8}):(\d+)/);
      return m ? { file: m[1], line: Number(m[2]) } : null;
    };

    const codeMap = (r && r.codeMap && r.codeMap.available) ? r.codeMap : null;
    const guidance = (r && r.guidance) ? r.guidance : null;
    const fileImpactByPath = {};
    if (codeMap && Array.isArray(codeMap.files)) {
      codeMap.files.forEach(fi => {
        if (fi && fi.file) fileImpactByPath[fi.file] = fi;
      });
    }

    // Parse per-file diff stats (+add/-del) from diffPreview for instant visual risk triage
    const fileStatsMap = {};
    let totalAddLines = 0, totalDelLines = 0;
    {
      let curF = '';
      let inH = false;
      String(r.diffPreview || '').split('\n').forEach(ln => {
        if (ln.startsWith('diff --git ')) {
          const idx = ln.indexOf(' b/');
          curF = idx >= 0 ? ln.slice(idx + 3).trim() : '';
          inH = false;
          if (curF && !fileStatsMap[curF]) fileStatsMap[curF] = { add: 0, del: 0 };
          return;
        }
        if (ln.startsWith('@@ ')) { inH = true; return; }
        if (!inH || !curF) return;
        if (ln.startsWith('+') && !ln.startsWith('+++')) { fileStatsMap[curF].add++; totalAddLines++; }
        else if (ln.startsWith('-') && !ln.startsWith('---')) { fileStatsMap[curF].del++; totalDelLines++; }
      });
    }

    const highRiskFiles = [];
    const bizFiles = [];
    const lowRiskFiles = [];
    const seenGuideFiles = new Set();
    const blockingTextAll = blockingList.join('\n').toLowerCase();
    const addGuideFile = rawFp => {
      const fp = String(rawFp || '').trim();
      if (!fp || seenGuideFiles.has(fp)) return;
      seenGuideFiles.add(fp);
      const low = fp.toLowerCase();
      const imp = fileImpactByPath[fp];
      const hasHighGraphBlast = Boolean(imp && ((imp.entrypoints && imp.entrypoints.length > 0) || (imp.referencedBy && imp.referencedBy.length >= 2)));
      if (blockingTextAll.includes(low) || hasHighGraphBlast || /(auth|perm|gate|pay|payroll|billing|security|token|migration|\.sql$|mcp)/.test(low)) {
        highRiskFiles.push(fp);
      } else if (/(_test\.go$|\.test\.|\.spec\.|\.md$|\.css$|\.svg$|lock)/.test(low)) {
        lowRiskFiles.push(fp);
      } else {
        bizFiles.push(fp);
      }
    };
    Object.keys(fileStatsMap).forEach(addGuideFile);
    (r.parts || []).forEach(p => {
      const m = String(p.file || '').match(/b\/([^\s]+)/);
      addGuideFile(m ? m[1] : String(p.file || '').replace(/^diff --git\s+/, '').trim());
    });
    const orderedFiles = [
      ...highRiskFiles.map(fp => ({ fp, tier: 'high', badge: '🔴 必看' })),
      ...bizFiles.map(fp => ({ fp, tier: 'biz', badge: '🟡 业务' })),
      ...lowRiskFiles.map(fp => ({ fp, tier: 'low', badge: '⚪ 辅助' })),
    ];

    const summaryTakeaway = (() => {
      const parts = [];
      if (blockingList.length > 0) {
        parts.push('发现 ' + blockingList.length + ' 项阻断风险，建议先点左侧红标项逐一核对。');
      } else if (r.verdict === 'pass') {
        parts.push('AI 未发现阻断项，共改动 ' + orderedFiles.length + ' 个文件（+' + totalAddLines + ' / -' + totalDelLines + ' 行），快速过目核心文件即可一键签收。');
      } else {
        parts.push('共改动 ' + orderedFiles.length + ' 个文件（+' + totalAddLines + ' / -' + totalDelLines + ' 行），请人工核对下方高风险片段。');
      }
      if (r.cause) parts.push('核心原因：' + String(r.cause).split('\n')[0].slice(0, 120));
      else if (r.guide) parts.push('复核重点：' + String(r.guide).split('\n')[0].slice(0, 120));
      return parts.join(' ');
    })();

    const defaultFile = orderedFiles.length ? orderedFiles[0].fp : '';
    const absRepoBase = String(r.repoPath || '').replace(/\/+$/, '');

    const leftFindingsHTML = (blockingList.length || advisoryList.length)
      ? '<div style="margin-bottom:10px">' +
          '<div style="font-size:11.5px;font-weight:700;color:var(--muted,#64748b);margin-bottom:6px;text-transform:uppercase">🎯 重点核查清单 (' + (blockingList.length + advisoryList.length) + ')</div>' +
          '<div style="display:flex;flex-direction:column;gap:5px">' +
            blockingList.map((item, idx) => {
              const ref = extractFileRef(item);
              const fp = ref ? ref.file : '';
              const ln = ref ? ref.line : 1;
              return '<button type="button" class="wb-cr-nav-item" data-file="' + esc(fp) + '" data-line="' + ln + '" data-mode="diff" data-full-text="' + esc(item) + '" style="text-align:left;padding:7px 9px;border-radius:8px;border:1px solid rgba(239,68,68,0.3);background:rgba(239,68,68,0.05);cursor:pointer;font-size:12px;line-height:1.45">' +
                '<div style="display:flex;justify-content:space-between;align-items:center;gap:4px;margin-bottom:2px"><span style="color:#dc2626;font-weight:700">🔴 阻断 #' + (idx + 1) + '</span>' + (ref ? '<code style="font-size:10.5px;color:#1d4ed8">L' + ref.line + '</code>' : '') + '</div>' +
                '<div style="color:var(--fg,#0f172a);display:-webkit-box;-webkit-line-clamp:2;-webkit-box-orient:vertical;overflow:hidden">' + esc(item) + '</div>' +
              '</button>';
            }).join('') +
            advisoryList.map((item, idx) => {
              const ref = extractFileRef(item);
              const fp = ref ? ref.file : '';
              const ln = ref ? ref.line : 1;
              return '<button type="button" class="wb-cr-nav-item" data-file="' + esc(fp) + '" data-line="' + ln + '" data-mode="diff" data-full-text="' + esc(item) + '" style="text-align:left;padding:6px 9px;border-radius:8px;border:1px solid var(--line,#e2e8f0);background:var(--panel,#fff);cursor:pointer;font-size:11.5px;line-height:1.4">' +
                '<div style="display:flex;justify-content:space-between;align-items:center;gap:4px;margin-bottom:2px"><span style="color:#2563eb;font-weight:600">💡 建议 #' + (idx + 1) + '</span>' + (ref ? '<code style="font-size:10.5px;color:#64748b">L' + ref.line + '</code>' : '') + '</div>' +
                '<div style="color:var(--muted,#475569);display:-webkit-box;-webkit-line-clamp:2;-webkit-box-orient:vertical;overflow:hidden">' + esc(item) + '</div>' +
              '</button>';
            }).join('') +
          '</div>' +
        '</div>'
      : '';

    const leftFilesHTML =
      '<div>' +
        '<div style="display:flex;justify-content:space-between;align-items:center;margin-bottom:6px">' +
          '<span style="font-size:11.5px;font-weight:700;color:var(--muted,#64748b)">📁 改动文件 (' + orderedFiles.length + ')</span>' +
          '<span id="wbCrReadProgress" style="font-size:11px;font-weight:600;color:#059669">已阅 0/' + orderedFiles.length + '</span>' +
        '</div>' +
        '<div style="display:flex;flex-direction:column;gap:4px">' +
          orderedFiles.map((f, idx) => {
            const st = fileStatsMap[f.fp] || { add: 0, del: 0 };
            const imp = fileImpactByPath[f.fp];
            const callerCnt = imp && imp.referencedBy ? imp.referencedBy.length : 0;
            const entryCnt = imp && imp.entrypoints ? imp.entrypoints.length : 0;
            const base = f.fp.split('/').pop();
            const dir = f.fp.includes('/') ? f.fp.slice(0, f.fp.lastIndexOf('/')) : '';
            const blastHTML = (callerCnt > 0 || entryCnt > 0)
              ? '<div style="display:flex;gap:4px;margin-top:2px;flex-wrap:wrap">' +
                  (callerCnt > 0 ? '<span style="font-size:10px;padding:0 5px;border-radius:4px;background:rgba(37,99,235,0.12);color:#2563eb">↑' + callerCnt + ' 调用方</span>' : '') +
                  (entryCnt > 0 ? '<span style="font-size:10px;padding:0 5px;border-radius:4px;background:rgba(245,158,11,0.14);color:#b45309">' + entryCnt + ' 入口</span>' : '') +
                '</div>'
              : '';
            return '<div class="wb-cr-file-row" data-file="' + esc(f.fp) + '" style="display:flex;align-items:center;gap:6px;padding:6px 8px;border-radius:8px;border:1px solid ' + (idx === 0 ? '#2563eb' : 'var(--line,#e2e8f0)') + ';background:' + (idx === 0 ? 'rgba(37,99,235,0.06)' : 'var(--panel,#fff)') + ';cursor:pointer">' +
              '<input type="checkbox" class="wb-cr-file-check" data-file="' + esc(f.fp) + '" title="标记此文件已人工复核" style="margin:0;cursor:pointer;flex-shrink:0">' +
              '<div style="flex:1;min-width:0">' +
                '<div style="font-size:12px;font-weight:600;white-space:nowrap;overflow:hidden;text-overflow:ellipsis" title="' + esc(f.fp) + '">' + (f.tier === 'high' ? '🔴 ' : f.tier === 'biz' ? '🟡 ' : '⚪ ') + esc(base) + '</div>' +
                (dir ? '<div style="font-size:10.5px;color:var(--muted,#64748b);white-space:nowrap;overflow:hidden;text-overflow:ellipsis">' + esc(dir) + '</div>' : '') +
                blastHTML +
              '</div>' +
              '<span style="font-size:10.5px;white-space:nowrap;flex-shrink:0"><span style="color:#059669">+' + st.add + '</span> <span style="color:#dc2626">-' + st.del + '</span></span>' +
            '</div>';
          }).join('') +
        '</div>' +
      '</div>';

    const uncoveredWarnHTML = hasUncovered
      ? '<div style="margin-top:6px;padding:6px 10px;border-radius:7px;background:rgba(245,158,11,0.1);border:1px solid rgba(245,158,11,0.35);color:#92400e;font-size:12px">⚠️ AI 审查存在未完整覆盖批次或待核实项：' + esc((r.uncovered || []).join('；') || '请人工逐项核对核心改动后签收') + '</div>'
      : '';
    const carryHTML = (r.carry || []).length
      ? '<div style="margin-bottom:10px;padding:8px 10px;border-radius:8px;background:rgba(239,68,68,0.06);border:1px solid rgba(239,68,68,0.28);font-size:12px">' +
          '<strong style="color:#991b1b">📌 本轮继承上轮待验证项（' + r.carry.length + ' 项，含人工打回/遗漏问题）</strong>' +
          '<ul style="margin:4px 0 0;padding-left:18px;color:#7f1d1d">' + r.carry.map(c => '<li>' + esc(c.detail) + '</li>').join('') + '</ul>' +
        '</div>'
      : '';

    const activeJobBannerHTML = (crState.activeJob && crState.activeJob.jobId)
      ? '<div class="wb-panel" id="wbCrActiveJobBanner" style="margin-bottom:10px;border-color:rgba(99,102,241,0.45);background:rgba(99,102,241,0.08);padding:10px 12px">' +
          '<div style="display:flex;align-items:center;justify-content:space-between;gap:8px;flex-wrap:wrap">' +
            '<strong>⏳ ' + esc(crState.activeJob.status === 'timeout' ? '复审仍在后台执行' : crState.activeJob.status === 'disconnected' ? '暂时与服务端失联' : '正在执行新一轮复审…') +
              (crState.activeJob.totalBatches ? '（' + (crState.activeJob.completedBatches || 0) + '/' + crState.activeJob.totalBatches + ' 批）' : '') +
            '</strong>' +
            (crState.activeJob.status === 'timeout' || crState.activeJob.status === 'disconnected'
              ? '<button type="button" class="button primary small" id="wbCrResumePollBtn">继续查看进度</button>'
              : '<span class="wb-badge info">' + esc(crState.activeJob.currentHeader || '分析代码改动中') + '</span>') +
          '</div>' +
        '</div>'
      : '';

    const plainProgressLine = isMerged
      ? '✅ 已完成：本次改动已合入主分支'
      : isSuperseded
      ? '已有更新的一轮检查，点上方「查看最新一轮复审」继续'
      : isStale
        ? '代码又改过了，点「🔄 重新检查最新代码」再继续'
        : isRejected
          ? (r.issueId ? '返工清单已写入需求 ' + r.issueId + ' 等待开发助手读取：点「📋 复制给 AI 返工」，改完后再查一轮' : '返工清单已保存等待开发助手读取：点「📋 复制给 AI 返工」，改完后再查一轮')
          : hasUncovered
            ? '审查未完整覆盖全部文件，暂不可放行：请补充完整检查后再签收'
            : r.verdict === 'fail' || blockingList.length > 0
              ? '存在 ' + blockingList.length + ' 个阻断项，暂不可交付：请先核实判断或打回返工'
              : isAuthorSelfBlocked
                ? '作者自查不可放行：请邀请其他团队成员独立复核签收后再交付'
                : r.deliveredPr && canDeliverPR
                  ? '还差 1 步：确认无误后点「✅ 合并 PR」完成本次需求'
                  : canDeliverPR
                    ? '还差 1 步：点「🚀 提交合并申请」'
                    : '还差 2 步：核对改动后点「✅ 通过并签收」→ 提交合并申请';

    const s1Status = isStale
      ? { cls: 'fail', icon: '↻', label: '代码已变更' }
      : hasUncovered
        ? { cls: 'unknown', icon: '!', label: '未完整覆盖' }
        : (r.verdict === 'fail' || blockingList.length > 0)
          ? { cls: 'fail', icon: '✕', label: '阻断 ' + blockingList.length }
          : r.verdict === 'pass'
            ? { cls: 'pass', icon: '✓', label: 'AI 通过' }
            : { cls: 'unknown', icon: '?', label: '待核实' };
    const s2Status = isRejected
      ? { cls: 'fail', icon: '↩', label: '已打回返工' }
      : hasCurrentFb
        ? { cls: 'pass', icon: '✓', label: '同伴已签收' }
        : isAuthorSelfBlocked
          ? { cls: 'unknown', icon: '⏳', label: '待同伴复核' }
          : { cls: 'unknown', icon: '○', label: '待签收' };
    const s3Status = isMerged
      ? { cls: 'pass', icon: '✓', label: '已合入' }
      : canDeliverPR
        ? { cls: 'pass', icon: '🚀', label: r.deliveredPr ? '待合并 PR' : '可提交 PR' }
        : { cls: 'unknown', icon: '🔒', label: '门禁锁定' };

    const stepPill = (num, title, st) => {
      const tone = st.cls === 'pass'
        ? 'border-color:rgba(16,185,129,0.4);background:rgba(16,185,129,0.08);color:#047857'
        : st.cls === 'fail'
          ? 'border-color:rgba(239,68,68,0.4);background:rgba(239,68,68,0.08);color:#b91c1c'
          : 'border-color:rgba(245,158,11,0.38);background:rgba(245,158,11,0.08);color:#b45309';
      return (
        '<div style="display:inline-flex;align-items:center;gap:7px;padding:6px 11px;border-radius:10px;border:1px solid;' + tone + ';font-size:12px;font-weight:600">' +
          '<span style="display:inline-flex;align-items:center;justify-content:center;width:18px;height:18px;border-radius:999px;background:currentColor;color:#fff;font-size:10.5px;font-weight:700">' + st.icon + '</span>' +
          '<span style="opacity:0.75">' + num + ' ' + title + '</span>' +
          '<span>' + esc(st.label) + '</span>' +
        '</div>'
      );
    };

    const compactDetailChips = [];
    if (hasUncovered) {
      compactDetailChips.push(
        '<details style="display:inline-block">' +
          '<summary class="wb-badge unknown" style="cursor:pointer;list-style:none">未覆盖说明 ▾</summary>' +
          '<div style="margin-top:6px">' + uncoveredWarnHTML + '</div>' +
        '</details>'
      );
    }
    if (r.round > 1 && r.delta) {
      compactDetailChips.push(
        '<span class="wb-badge pass" title="第 ' + r.round + ' 轮复审差量">第' + r.round + '轮 · 已修 ' + (r.delta.fixedItems || []).length + ' · 仍存 ' + (r.delta.persistedItems || []).length + ' · 新增 ' + (r.delta.newItems || []).length + '</span>'
      );
    }
    if (r.carry && r.carry.length) {
      compactDetailChips.push(
        '<details style="display:inline-block">' +
          '<summary class="wb-badge fail" style="cursor:pointer;list-style:none">上轮待验证 (' + r.carry.length + ') ▾</summary>' +
          '<div style="margin-top:6px">' + carryHTML + '</div>' +
        '</details>'
      );
    }
    if (receiptHTML) {
      compactDetailChips.push(
        '<details style="display:inline-block">' +
          '<summary class="wb-badge info" style="cursor:pointer;list-style:none">' + (hasCurrentFb ? '签收凭证' : '自查记录') + ' ▾</summary>' +
          '<div style="margin-top:6px">' + receiptHTML + '</div>' +
        '</details>'
      );
    }

    const execBannerHTML = (() => {
      const stats = (codeMap && codeMap.stats) || {};
      const tmhBadge = codeMap
        ? '<span class="wb-badge pass" title="TMH 静态代码图谱确定性Facts">📐 TMH · ' + (stats.changedFiles || orderedFiles.length) + '文件 / ↑' + (stats.upstreamFiles || 0) + '调用方 / ' + (stats.affectedEntrypoints || 0) + '入口 / ' + (stats.touchedTables || 0) + '表</span>'
        : '<span class="wb-badge unknown">📐 TMH：待扫描</span>';
      const llmBadge = guidance
        ? '<span class="wb-badge ' + (guidance.source === 'tmh+llm' || guidance.source === 'llm' ? 'info' : 'unknown') + '">' +
            (guidance.source === 'tmh+llm' ? '🤖 TMH+独立LLM导读' : guidance.source === 'llm' ? '🤖 独立LLM导读' : guidance.source === 'tmh_only' ? '📐 TMH规则导读' : '📝 改动结构导读') +
            (guidance.reviewer ? ' · ' + esc(guidance.reviewer) : '') +
          '</span>'
        : '<span class="wb-badge unknown">🤖 导读待生成</span>';
      const leadText = (guidance && guidance.executiveSummary) ? guidance.executiveSummary : summaryTakeaway;
      return (
        '<div class="wb-cr-exec-banner" id="wbCrExecBanner">' +
          '<div style="flex:1;min-width:260px">' +
            '<div style="display:flex;align-items:center;gap:6px;flex-wrap:wrap;margin-bottom:4px">' +
              '<strong style="font-size:12.5px">🧠 可信导读与影响总结</strong>' + tmhBadge + llmBadge +
            '</div>' +
            '<div style="font-size:12.5px;line-height:1.5;color:var(--fg,#334155)">' + esc(leadText) + '</div>' +
          '</div>' +
          '<div class="wb-actions" style="flex-shrink:0">' +
            '<button type="button" class="button ghost small" id="wbCrEnrichBtn" ' + (crState.enriching ? 'disabled' : '') + '>' +
              (crState.enriching ? '⏳ 正在分析…' : (guidance || codeMap ? '🔄 刷新导读' : '✨ 生成 TMH+LLM 导读')) +
            '</button>' +
          '</div>' +
        '</div>'
      );
    })();

    const activeSideTab = crState.guidanceTab || 'features';
    const sideSummaryShellHTML =
      '<div class="wb-cr-side-summary" id="wbCrSideSummary">' +
        '<div class="wb-cr-guidance-tabs" style="margin-bottom:8px;padding-bottom:6px">' +
          '<button type="button" class="wb-cr-guidance-tab ' + (activeSideTab === 'features' ? 'is-active' : '') + '" data-gtab="features">🧩 总结与导读</button>' +
          '<button type="button" class="wb-cr-guidance-tab ' + (activeSideTab === 'relations' ? 'is-active' : '') + '" data-gtab="relations">🕸️ 代码关系</button>' +
        '</div>' +
        '<div id="wbCrSideSummaryBody" style="display:' + (activeSideTab === 'features' ? 'block' : 'none') + '"></div>' +
        '<div id="wbCrSideRelationsBody" style="display:' + (activeSideTab === 'relations' ? 'block' : 'none') + '"></div>' +
      '</div>';

    const focusedReviewWorkbenchHTML =
      activeJobBannerHTML +
      '<div class="wb-panel" style="border-color:rgba(37,99,235,0.24);padding:14px">' +
        '<div class="wb-item-top" style="margin-bottom:10px;flex-wrap:wrap;gap:8px;align-items:center">' +
          '<div style="min-width:0;flex:1">' +
            '<div style="display:flex;align-items:center;gap:8px;flex-wrap:wrap">' +
              '<h3 style="margin:0;font-size:15.5px">' + esc(r.title) + '</h3>' +
              '<span class="wb-meta" style="font-size:12px">' + orderedFiles.length + ' 文件 · +' + totalAddLines + ' / -' + totalDelLines + '</span>' +
            '</div>' +
          '</div>' +
          '<div class="wb-actions" style="flex-wrap:wrap;gap:6px">' +
            '<button type="button" class="button ghost small" id="wbCrJumpKB" title="右侧浮动展开业务说明">业务说明</button>' +
            '<button type="button" class="button ghost small" id="wbCrJumpAutoTest" title="右侧浮动运行自动化验证">自动验证</button>' +
            (r.projectId ? '<button type="button" class="button ghost small" id="wbCrJumpPreview" title="右侧浮动实时预览">实时预览</button>' : '') +
          '</div>' +
        '</div>' +
        '<div style="display:flex;align-items:center;gap:8px;flex-wrap:wrap;padding:8px 10px;border-radius:10px;background:var(--bg-subtle,rgba(148,163,184,0.07));border:1px solid var(--line,#e2e8f0);margin-bottom:10px">' +
          stepPill('①', 'AI 审查', s1Status) +
          '<span style="color:var(--muted,#94a3b8);font-weight:700">→</span>' +
          stepPill('②', '同伴签收', s2Status) +
          '<span style="color:var(--muted,#94a3b8);font-weight:700">→</span>' +
          stepPill('③', '合并交付', s3Status) +
          '<span style="margin-left:auto;font-size:12px;color:var(--muted,#475569)" title="' + esc(plainProgressLine) + '">' + esc(plainProgressLine) + '</span>' +
        '</div>' +
        (compactDetailChips.length
          ? '<div style="display:flex;gap:8px;flex-wrap:wrap;align-items:flex-start;margin-bottom:10px">' + compactDetailChips.join('') + '</div>'
          : '') +
        execBannerHTML +
        '<div class="wb-cr-ide-grid">' +
          '<div style="max-height:620px;overflow:auto;padding-right:4px">' +
            leftFindingsHTML +
            leftFilesHTML +
          '</div>' +
          '<div id="wbCrMainReader" data-repo="' + esc(absRepoBase) + '" data-default-file="' + esc(defaultFile) + '" style="min-width:0"></div>' +
          sideSummaryShellHTML +
        '</div>' +
      '</div>';

    const decisionStatusBannerHTML = (() => {
      if (isMerged || isSuperseded || isStale) return '';
      if (gatePassed) {
        const latestFb = qualifyingFbs[0] || selfCurrentFbs[0] || null;
        const signoffDesc = latestFb
          ? (isSoloMode ? '单人空间模式：已由 ' + esc(latestFb.actor) + ' 人工复核签收' : '团队独立复核已通过（签收人：' + esc(latestFb.actor) + '）')
          : 'AI 全量审查通过，门禁已就绪';
        const partialNote = (hasUncovered || r.verdict === 'unknown')
          ? '；当前 AI 存在部分未覆盖批次，仍可按已签收结论直接交付或点右侧可选补全记录。'
          : '，可直接在下方「后续交付与 PR 合并工作流」执行提交 PR / 合并或导出 Patch。';
        const prBtnHTML = isRemotePRMode
          ? (deliveredPRUrl
              ? '<button type="button" class="button primary small" data-cr-action="merge">✅ 合并 PR</button>'
              : '<button type="button" class="button primary small" data-cr-action="deliver">🚀 提交合并申请 (PR)</button>')
          : '<button type="button" class="button primary small" data-cr-action="export-patch">📦 下载已签收 Patch</button>';
        const optRerunHTML = (hasUncovered || r.verdict === 'unknown')
          ? '<button type="button" class="button ghost small" data-cr-action="rerun">🔄 补全 AI 记录（可选）</button>'
          : '';
        const gateBtnHTML = gate.waiting
          ? '<button type="button" class="button ghost small" data-cr-run-id="' + esc(targetRunId) + '" id="wbCrBannerApprovalBtn">前往确认项 →</button>'
          : '';
        return (
          '<div id="wbCrDecisionBanner" class="wb-cr-decision-banner" style="border-color:rgba(16,185,129,0.45);background:rgba(16,185,129,0.08)">' +
            '<div style="display:flex;align-items:center;justify-content:space-between;gap:10px;flex-wrap:wrap">' +
              '<div style="min-width:0;flex:1">' +
                '<strong style="color:#059669">✅ 人工复核已通过，交付门禁已解锁！</strong>' +
                '<div style="font-size:12px;color:var(--muted,#475569);margin-top:2px">' + signoffDesc + partialNote + '</div>' +
              '</div>' +
              '<div class="wb-actions" style="flex-wrap:wrap">' + prBtnHTML + optRerunHTML + gateBtnHTML + '</div>' +
            '</div>' +
          '</div>'
        );
      }
      if (isRejected) {
        const latestReject = rejectedFbs[0];
        return (
          '<div id="wbCrDecisionBanner" class="wb-cr-decision-banner" style="border-color:rgba(239,68,68,0.45);background:rgba(239,68,68,0.08)">' +
            '<div style="display:flex;align-items:center;justify-content:space-between;gap:10px;flex-wrap:wrap">' +
              '<div>' +
                '<strong style="color:#dc2626">↩️ 已打回修改 · 交付门禁已锁定</strong>' +
                '<div style="font-size:12px;color:var(--muted,#475569);margin-top:2px">已记录 ' + esc(latestReject ? latestReject.actor : '') + ' 的打回决议（共 ' + feedbacks.length + ' 条反馈），返工清单已同步；修复代码后点右侧按钮再查一轮。</div>' +
              '</div>' +
              '<div class="wb-actions" style="flex-wrap:wrap">' +
                '<button type="button" class="button ghost small" data-cr-action="copy-rework">📋 复制给 AI 返工</button>' +
                '<button type="button" class="button primary small" data-cr-action="rerun">' + rerunLabel + '</button>' +
              '</div>' +
            '</div>' +
          '</div>'
        );
      }
      if (selfCurrentFbs.length > 0 || hasCurrentFb) {
        const latestFb = qualifyingFbs[0] || selfCurrentFbs[0];
        const remainingReasons = [];
        if (hasUncovered || r.verdict === 'unknown') {
          remainingReasons.push('AI 审查存在未完整覆盖批次（当前结论：' + esc(r.verdict || 'unknown') + '），点右侧「🔄 补齐完整审查」重跑一轮，或在团队模式下由其他成员复核即可解锁');
        }
        if (blockingList.length > 0) {
          remainingReasons.push('仍有 ' + blockingList.length + ' 项阻断问题未解决或判定');
        }
        if (isAuthorSelfBlocked) {
          remainingReasons.push('团队模式下发起人本人自查（' + esc(latestFb ? latestFb.actor : '') + '）不能直接放行交付，需邀请其他成员独立复核签收');
        }
        if (!remainingReasons.length && deliveryReason) {
          remainingReasons.push(esc(deliveryReason));
        }
        return (
          '<div id="wbCrDecisionBanner" class="wb-cr-decision-banner" style="border-color:rgba(245,158,11,0.5);background:rgba(245,158,11,0.08)">' +
            '<div style="display:flex;align-items:flex-start;justify-content:space-between;gap:10px;flex-wrap:wrap">' +
              '<div style="min-width:0;flex:1">' +
                '<strong style="color:#b45309">✓ 已保存 ' + esc(latestFb ? latestFb.actor : '') + ' 的' + ((hasCurrentFb && !isAuthorSelfBlocked) ? '复核签收' : '作者自查记录') + '（共 ' + feedbacks.length + ' 条），还差以下门禁条件即可放行：</strong>' +
                '<ul style="margin:5px 0 0;padding-left:18px;font-size:12px;line-height:1.5;color:var(--fg,#334155)">' +
                  remainingReasons.map(x => '<li>' + x + '</li>').join('') +
                '</ul>' +
              '</div>' +
              '<div class="wb-actions" style="flex-wrap:wrap">' +
                ((hasUncovered || r.verdict === 'unknown') ? '<button type="button" class="button primary small" data-cr-action="rerun">🔄 补齐完整审查</button>' : '') +
                (isAuthorSelfBlocked ? '<button type="button" class="button ghost small" id="wbCrCopyReviewLink">🔗 复制审查链接邀请复核</button>' : '') +
              '</div>' +
            '</div>' +
          '</div>'
        );
      }
      if (hasUncovered || r.verdict === 'unknown') {
        return (
          '<div id="wbCrDecisionBanner" class="wb-cr-decision-banner" style="border-color:rgba(245,158,11,0.5);background:rgba(245,158,11,0.08)">' +
            '<div style="display:flex;align-items:center;justify-content:space-between;gap:10px;flex-wrap:wrap">' +
              '<div style="min-width:0;flex:1">' +
                '<strong style="color:#b45309">⚠️ 当前 AI 审查存在未完整覆盖批次（' + esc(r.verdict || 'unknown') + '）</strong>' +
                '<div style="font-size:12px;color:var(--muted,#475569);margin-top:2px">' + esc((r.uncovered || []).join('；') || '部分批次未完成诊断，请补齐审查或通过下方人工签收确认。') + '</div>' +
              '</div>' +
              '<div class="wb-actions"><button type="button" class="button primary small" data-cr-action="rerun">🔄 补齐完整审查</button></div>' +
            '</div>' +
          '</div>'
        );
      }
      return '';
    })();

    const deliveryPipelinePanelHTML = (() => {
      const providerNames = { github: 'GitHub', gitea: 'Gitea / 内网 Git', gongfeng: '工蜂 / Git', git: 'Git 远端' };
      const providerLabel = (delivery && delivery.remoteProvider && providerNames[delivery.remoteProvider]) || '远端 Git';
      const remoteRepoName = (delivery && delivery.remoteProject) || '';
      const srcBr = (delivery && delivery.sourceBranch) || ((crState.linkedRun && crState.linkedRun.repository && crState.linkedRun.repository.workBranch) || '');
      const tgtBr = (delivery && delivery.targetBranch) || 'main';
      const lockedTitle = esc(deliveryReason || '请先完成「通过并签收」解除门禁限制');

      const step1State = isRejected ? 'blocked' : (r.verdict === 'pass' ? 'done' : 'active');
      const step1Sub = isRejected ? '已打回' : (r.verdict === 'pass' ? 'AI 通过' : (hasUncovered || r.verdict === 'unknown' ? '部分完成' : esc(r.verdict || '待核实')));
      const step2State = isRejected ? 'blocked' : ((gatePassed && hasCurrentFb) ? 'done' : (isAuthorSelfBlocked ? 'active' : 'active'));
      const step2Label = isSoloMode ? '② 人工签收（单人模式）' : '② 同伴复核签收';
      const step2Sub = isRejected ? '需返工' : (gatePassed ? (hasCurrentFb ? '已签收解锁' : '已就绪') : (isAuthorSelfBlocked ? '待同伴复核' : '待签收'));
      const step3State = (isMerged || deliveredPRUrl) ? 'done' : (canExportPatch ? 'active' : 'locked');
      const step3Label = isRemotePRMode ? '③ 提交 PR' : '③ 导出已签收 Patch';
      const step3Sub = isMerged ? '已提交 PR' : (deliveredPRUrl ? 'PR 已创建' : (canExportPatch ? '可执行' : '待签收解锁'));
      const step4State = isMerged ? 'done' : (isRemotePRMode ? (canMergePR ? 'active' : 'locked') : (canExportPatch ? 'active' : 'locked'));
      const step4Label = isRemotePRMode ? '④ 合并主分支 & 完结' : '④ 线下合入 / 绑定远端';
      const step4Sub = isMerged ? '已合入主分支' : (isRemotePRMode ? (canMergePR ? (deliveredPRUrl ? '可直接合并' : '支持先建 PR 或直合') : '待门禁通过') : '支持绑定 Git 开启 PR');

      const renderStep = (title, sub, st) =>
        '<div class="wb-cr-pipeline-step is-' + st + '">' +
          '<div class="wb-cr-step-title">' + title + '</div>' +
          '<div class="wb-cr-step-sub">' + sub + '</div>' +
        '</div>';

      const targetInfoHTML = isRemotePRMode
        ? '<div class="wb-cr-delivery-target">' +
            '<span class="wb-badge info">' + esc(providerLabel) + '</span>' +
            '<span>仓库：<code>' + esc(remoteRepoName || '-') + '</code></span>' +
            '<span>分支流向：<code>' + esc(srcBr || '未检测到工作分支（点击提交时填写）') + '</code> → <code>' + esc(tgtBr) + '</code></span>' +
            (deliveredPRUrl && deliveredPRUrl.startsWith('http')
              ? '<a href="' + esc(deliveredPRUrl) + '" target="_blank" rel="noopener" style="color:#60a5fa;text-decoration:none;font-weight:600">查看当前 PR ↗</a>'
              : (deliveredPRUrl ? '<span>PR：<code>' + esc(deliveredPRUrl) + '</code></span>' : '')) +
          '</div>'
        : '<div class="wb-cr-delivery-target">' +
            '<span class="wb-badge unknown">本地 / 压缩包仓库</span>' +
            '<span style="font-size:12px;color:var(--muted,#64748b)">当前项目尚未绑定 GitHub / Gitea / 工蜂远端：已签收后可直接下载带审计指纹的 Patch，或前往项目配置绑定远端仓库以开启 PR 与一键合并。</span>' +
          '</div>';

      const actionButtonsHTML = isMerged
        ? '<span class="wb-badge pass">✅ 本次变更已合入主分支，需求已完结交付</span>' +
          (deliveredPRUrl && deliveredPRUrl.startsWith('http') ? '<a class="button ghost small" href="' + esc(deliveredPRUrl) + '" target="_blank" rel="noopener" style="text-decoration:none">查看已合并 PR ↗</a>' : '') +
          (r.issueId ? '<button type="button" class="button ghost small" id="wbCrDeliveryOpenIssue">打开关联需求</button>' : '') +
          (targetRunId ? '<button type="button" class="button ghost small" id="wbCrDeliveryOpenRun">打开关联运行</button>' : '')
        : (isRemotePRMode
            ? '<button type="button" class="button ' + (canDeliverPR && !deliveredPRUrl ? 'primary' : 'ghost') + ' small" data-cr-action="deliver" ' + (canDeliverPR ? '' : 'disabled title="' + lockedTitle + '"') + '>' + (deliveredPRUrl ? '🔄 更新 PR 凭证' : '🚀 提交合并申请 (PR)') + '</button>' +
              '<button type="button" class="button ' + (canMergePR && deliveredPRUrl ? 'primary' : 'ghost') + ' small" data-cr-action="merge" ' + (canMergePR ? '' : 'disabled title="' + lockedTitle + '"') + '>✅ 合并 PR 到目标分支</button>' +
              '<button type="button" class="button ghost small" data-cr-action="publish-pr-comment">💬 回写审查结论到 PR 评论</button>' +
              '<button type="button" class="button ghost small" data-cr-action="export-patch" ' + (canExportPatch ? '' : 'disabled title="' + lockedTitle + '"') + '>📦 下载改动包 (.patch)</button>'
            : '<button type="button" class="button ' + (canExportPatch ? 'primary' : 'ghost') + ' small" data-cr-action="export-patch" ' + (canExportPatch ? '' : 'disabled title="' + lockedTitle + '"') + '>📦 下载已签收 Patch (.patch)</button>' +
              '<button type="button" class="button ghost small" data-cr-action="copy-evidence-md">📋 复制 PR 审查证据卡</button>' +
              '<button type="button" class="button ghost small" data-cr-action="bind-remote">🔗 绑定远端仓库开启 PR / 合并</button>' +
              '<button type="button" class="button ghost small" data-cr-action="publish-shared-kb">📚 存为团队知识</button>') +
          (gate.waiting ? '<button type="button" class="button ghost small" id="wbCrDeliveryApprovalBtn" data-cr-run-id="' + esc(targetRunId) + '">放行关联 SOP 确认节点 →</button>' : '');

      return (
        '<div id="wbCrDeliveryPanel" class="wb-panel wb-cr-delivery-panel">' +
          '<div class="wb-item-top" style="margin-bottom:10px;flex-wrap:wrap;gap:8px">' +
            '<div style="display:flex;align-items:center;gap:8px;flex-wrap:wrap">' +
              '<h3 style="margin:0;font-size:14.5px">🚀 后续交付与 PR 合并工作流</h3>' +
              '<span class="wb-badge ' + (gatePassed ? 'pass' : (isRejected ? 'fail' : 'unknown')) + '">' + (isMerged ? '已合并交付' : (gatePassed ? '门禁已解锁 · 可执行后续操作' : (isRejected ? '已打回待返工' : '待完成签收解锁'))) + '</span>' +
              '<span class="wb-badge info">' + (isSoloMode ? '单人空间（支持本人签收放行）' : '团队协同（需独立成员复核）') + '</span>' +
            '</div>' +
          '</div>' +
          '<div class="wb-cr-pipeline-steps">' +
            renderStep('① 代码审查', step1Sub, step1State) +
            renderStep(step2Label, step2Sub, step2State) +
            renderStep(step3Label, step3Sub, step3State) +
            renderStep(step4Label, step4Sub, step4State) +
          '</div>' +
          targetInfoHTML +
          '<div class="wb-cr-delivery-actions">' + actionButtonsHTML + '</div>' +
          ((!gatePassed && !isMerged && deliveryReason)
            ? '<div style="margin-top:8px;font-size:12px;color:var(--muted,#64748b)">🔒 当前按钮锁定原因：' + esc(deliveryReason) + '</div>'
            : '') +
        '</div>'
      );
    })();

    const feedbackFormHTML =
      '<form id="wbFeedbackForm" class="wb-form" style="gap:10px">' +
        '<input type="hidden" name="decision" id="wbCrDecisionInput" value="approve">' +
        '<div style="display:flex;gap:10px;align-items:flex-start;flex-wrap:wrap">' +
          '<div style="flex:1;min-width:260px">' +
            '<textarea name="note" id="wbCrFeedbackNote" rows="2" placeholder="写一句复核结论或打回原因（点「通过」时留空会自动按已阅文件生成，无需手填模板）" style="width:100%"></textarea>' +
          '</div>' +
          '<div style="display:flex;flex-direction:column;gap:6px;align-items:flex-end">' +
            '<div class="wb-actions" style="flex-wrap:wrap;gap:6px">' +
              '<button type="submit" class="button primary" id="wbCrApproveSubmitBtn" data-decision="approve">' + (blockingList.length > 0 ? '先处理 ' + blockingList.length + ' 个阻断项' : '✅ 通过并签收') + '</button>' +
              '<button type="submit" class="button ghost" data-decision="request_changes" style="color:#b91c1c;border-color:rgba(239,68,68,0.5);background:rgba(239,68,68,0.06)">↩️ 打回修改</button>' +
              (blockingList.length > 0 ? '<button type="button" class="button ghost small" id="wbCrMarkAllFPBtn" style="color:#0369a1;border-color:rgba(14,165,233,0.45)">✓ 全部阻断项判为误报</button>' : '') +
            '</div>' +
            '<div style="display:flex;align-items:center;gap:10px;font-size:11.5px;color:var(--muted,#64748b)">' +
              '<button type="button" id="wbCrToggleMissedBtn" style="border:none;background:none;color:#2563eb;font-size:11.5px;cursor:pointer;padding:0">＋ 补充遗漏问题</button>' +
              '<button type="submit" data-decision="comment" style="border:none;background:none;color:#64748b;font-size:11.5px;cursor:pointer;padding:0">💬 仅留备注</button>' +
            '</div>' +
          '</div>' +
        '</div>' +
        '<div id="wbCrMissedWrap" style="display:none">' +
          '<textarea name="missed" id="wbCrMissedInput" rows="2" placeholder="输入 AI 漏报的问题（每行一条），填写后点击「↩️ 打回修改」即可同步给研发与 Agent" style="width:100%"></textarea>' +
        '</div>' +
        (findings.length
          ? '<details id="wbCrFindingDetails" style="border:1px dashed var(--line,#e2e8f0);border-radius:8px;padding:8px 10px;background:rgba(148,163,184,0.04)">' +
              '<summary style="cursor:pointer;font-size:12px;color:var(--muted,#475569);font-weight:600">展开逐项判断明细（共 ' + findings.length + ' 项 · 与上方红绿 Diff 行内批注自动同步）</summary>' +
              '<div style="display:flex;flex-direction:column;gap:8px;margin-top:8px">' + findingInputs + '</div>' +
            '</details>'
          : '') +
      '</form>';

    return (
      '<div style="display:flex;flex-direction:column;gap:12px">' +
        supersededBannerHTML +
        staleBannerHTML +
        focusedReviewWorkbenchHTML +
        '<div class="wb-panel" style="padding:14px">' +
          '<div class="wb-item-top" style="margin-bottom:8px;flex-wrap:wrap;gap:8px">' +
            '<div style="display:flex;align-items:center;gap:8px;flex-wrap:wrap">' +
              '<h3 style="margin:0;font-size:14.5px">✍️ 复核决议</h3>' +
              '<span style="font-size:12px;color:var(--muted,#64748b)" id="wbCrDecisionHint">' +
                (findings.length ? '可在上方 Diff 中直接点批注，无需重复填表' : '确认无误直接点通过，发现问题点打回') +
              '</span>' +
            '</div>' +
            '<div class="wb-actions" style="flex-wrap:wrap">' + nextButtons + '</div>' +
          '</div>' +
          decisionStatusBannerHTML +
          (isMerged
            ? '<div class="wb-empty" style="padding:14px;color:var(--hui-success,#059669);background:rgba(16,185,129,0.06);border-radius:8px">✅ 本次改动已合入主分支，历史审查记录仅供归档查阅。</div>'
            : isSuperseded
            ? '<div class="wb-empty" style="padding:14px;color:var(--muted,#475569);background:rgba(99,102,241,0.06);border-radius:8px">🔁 当前轮次已被更新的复审取代，请前往最新一轮复审进行签收或打回。</div>'
            : isStale
            ? '<div class="wb-empty" style="padding:14px;color:#92400e;background:rgba(245,158,11,0.06);border-radius:8px">当前审查绑定快照已过期（代码或工作区已变更），禁止对过期快照提交人工签收。请点击上方「重新检查最新代码」。</div>'
            : (gatePassed
                ? '<details style="margin-top:8px"><summary style="cursor:pointer;font-size:12px;color:var(--muted,#64748b);font-weight:600">补充一条新的复核意见 ▾</summary><div style="margin-top:8px">' + feedbackFormHTML + '</div></details>'
                : feedbackFormHTML)) +
        '</div>' +
        deliveryPipelinePanelHTML +

        '<details class="wb-panel" style="cursor:default">' +
          '<summary style="cursor:pointer;font-weight:700;font-size:13.5px;display:flex;align-items:center;justify-content:space-between">' +
            '<span>📋 交付证据卡、PR 回写与技术明细（' + r.totalParts + ' 批 · 反馈 ' + feedbacks.length + ' 条）</span>' +
            '<span style="font-size:12px;color:var(--muted,#64748b);font-weight:400">点击展开</span>' +
          '</summary>' +
          '<div style="display:flex;flex-direction:column;gap:12px;margin-top:12px">' +
            '<div class="wb-panel" id="wbCrEvidenceCardBox" data-review-id="' + esc(r.id) + '" style="border-color:rgba(79,70,229,0.28);background:linear-gradient(180deg,rgba(79,70,229,0.03),transparent)">' +
              '<div class="wb-item-top">' +
                '<h3 style="margin:0;font-size:14px">🏅 三合一交付证据卡（代码审查 + 人工签收 + 真机回归截图）</h3>' +
                '<div class="wb-actions"><span style="font-size:12px;color:var(--muted,#6b7280)">加载中…</span></div>' +
              '</div>' +
            '</div>' +
            gateTrackHTML +
            '<div class="wb-meta">' +
              '<span>Writer: <b>' + esc(r.writer) + '</b></span>' +
              '<span>Reviewer: <b>' + esc(r.reviewer) + '</b></span>' +
              '<span>Base: <code>' + esc((r.baseCommit || '').slice(0, 12)) + '</code></span>' +
              '<span>Diff SHA256: <code>' + esc((r.diffSha256 || '').slice(0, 12)) + '</code></span>' +
              '<span>Binding: <code>' + esc((r.binding || '').slice(0, 12)) + '</code></span>' +
            '</div>' +
            ((r.uncovered || []).length ? '<div style="color:#f59e0b;font-size:12.5px">未覆盖提示：' + esc(r.uncovered.join('；')) + '</div>' : '') +
            '<div>' +
              '<h4 style="margin:0 0 6px;font-size:13px">分批覆盖清单（共 ' + r.totalParts + ' 批）</h4>' +
              '<table class="wb-table"><thead><tr><th>批次</th><th>文件头</th><th>字符数</th><th>结论</th><th>SHA256</th></tr></thead><tbody>' + partsRows + '</tbody></table>' +
            '</div>' +
            '<div>' +
              '<h4 style="margin:0 0 6px;font-size:13px">已提交的人工反馈记录 (' + feedbacks.length + ')</h4>' +
              '<div style="display:flex;flex-direction:column;gap:8px">' + fbHistory + '</div>' +
            '</div>' +
          '</div>' +
        '</details>' +
      '</div>'
    );
  }

  function render() {
    const root = document.getElementById('codereviewRoot');
    if (!root) return;
    const listHTML = crState.reviews.length === 0
      ? '<div class="wb-empty">暂无审查记录</div>'
      : crState.reviews.map(r =>
          '<button type="button" class="wb-list-item ' + (r.id === crState.selectedId && !crState.showCreate ? 'active' : '') + '" data-cr-id="' + esc(r.id) + '">' +
            '<div class="wb-item-top"><span class="wb-item-title">' + esc(r.title) + '</span><span class="wb-actions">' + (r.stale ? '<span class="wb-badge fail">已过期</span>' : '') + '<span class="wb-badge ' + (r.source === 'manual' ? 'unknown' : 'pass') + '">' + (r.source === 'manual' ? '手动' : 'AI') + '</span>' + verdictBadge(r.verdict) + '</span></div>' +
            '<div class="wb-meta"><span>' + esc(r.writer) + ' → ' + esc(r.reviewer) + '</span><span>' + r.totalParts + ' 批</span><span>阻断 ' + (r.blocking || []).length + '</span></div>' +
          '</button>'
        ).join('');

    root.innerHTML =
      '<div class="wb-page">' +
        '<div class="wb-header">' +
          '<div><h1>代码审查</h1><p class="wb-subtitle">选好项目，点一下让 AI 自动检查最新代码改动。</p></div>' +
          '<div class="wb-actions">' +
            '<button type="button" class="button ghost small" id="wbCrToggleListBtn">' + (crState.listCollapsed ? '☰ 展开列表' : '◧ 收起列表') + '</button>' +
            '<button type="button" class="button ghost" id="wbRefreshCR">刷新</button>' +
            '<button type="button" class="button primary" id="wbNewCRBtn">⚡ 发起审查</button>' +
          '</div>' +
        '</div>' +
        renderSummary() +
        '<div class="wb-split ' + (crState.listCollapsed ? 'is-list-collapsed' : '') + '">' +
          '<div class="wb-panel wb-cr-list-panel"><h3>审查列表</h3><div class="wb-list">' + listHTML + '</div></div>' +
          '<div>' + renderDetail() + '</div>' +
        '</div>' +
      '</div>';

    root.querySelector('#wbCrToggleListBtn')?.addEventListener('click', () => {
      crState.listCollapsed = !crState.listCollapsed;
      render();
    });

    root.querySelector('#wbRefreshCR')?.addEventListener('click', loadCodeReviewView);
    root.querySelector('#wbNewCRBtn')?.addEventListener('click', () => { crState.showCreate = true; render(); });
    root.querySelector('#wbEmptyNewCR')?.addEventListener('click', () => { crState.showCreate = true; render(); });
    root.querySelector('#wbSampleCRBtn')?.addEventListener('click', createSampleReview);
    root.querySelector('#wbCancelCreateReview')?.addEventListener('click', () => { resetDraft(); crState.showCreate = false; render(); });
    root.querySelectorAll('[data-cr-id]').forEach(btn => {
      btn.addEventListener('click', () => selectReview(btn.dataset.crId));
    });

    root.querySelectorAll('[data-cr-mode]').forEach(btn => {
      btn.addEventListener('click', () => { syncDraftFromDOM(); crState.createMode = btn.dataset.crMode; render(); });
    });
    root.querySelector('#wbCrOpenApprovalCard')?.addEventListener('click', ev => {
      const rid = ev.currentTarget.dataset.runId || '';
      if (rid && typeof window.openApprovalForRun === 'function') window.openApprovalForRun(rid);
      else if (typeof window.switchView === 'function') window.switchView('approvals');
    });
    root.querySelector('#wbCrOpenSupersededBtn')?.addEventListener('click', ev => {
      const nextId = ev.currentTarget.dataset.reviewId || '';
      if (nextId) selectReview(nextId);
    });
    const copyReworkBrief = async () => {
      if (!crState.selectedId) return;
      try {
        const brief = await reqJSON('/api/codereview/reviews/' + encodeURIComponent(crState.selectedId) + '/rework-brief');
        const md = (brief && brief.markdown) || '';
        if (navigator.clipboard && md) await navigator.clipboard.writeText(md);
        notify('📋 已复制返工清单，直接粘贴给 AI 或写代码的人即可开始修改');
      } catch (err) {
        notify(err.message || '复制返工指令失败');
      }
    };
    root.querySelector('#wbCrCopyReworkBannerBtn')?.addEventListener('click', copyReworkBrief);
    root.querySelectorAll('[data-cr-action="copy-rework"]').forEach(el => {
      el.addEventListener('click', copyReworkBrief);
    });
    root.querySelector('#wbCrCopyReviewLink')?.addEventListener('click', async () => {
      try {
        if (navigator.clipboard) await navigator.clipboard.writeText(window.location.href);
        notify('🔗 已复制审查页面链接，发给团队其他成员即可直接复核签收');
      } catch (_) {
        notify('请直接复制浏览器地址栏链接分享给团队成员复核');
      }
    });
    root.querySelectorAll('#wbCrBannerApprovalBtn, #wbCrDeliveryApprovalBtn').forEach(btn => {
      btn.addEventListener('click', ev => {
        const rid = ev.currentTarget.dataset.crRunId || '';
        if (rid && typeof window.openApprovalForRun === 'function') window.openApprovalForRun(rid);
        else if (typeof window.switchView === 'function') window.switchView('approvals');
      });
    });

    const rereviewJobKey = (parentId) => {
      const uid = (window.state && window.state.currentUser && window.state.currentUser.id) || 'guest';
      const pid = (crState.detail && crState.detail.review && crState.detail.review.projectId) || (window.state && window.state.projectFilter) || 'default';
      return 'webuddy.cr.rereviewJob.' + uid + '.' + pid + '.' + String(parentId || '');
    };
    const saveRereviewJob = (parentId, job) => {
      try {
        if (job && job.jobId) sessionStorage.setItem(rereviewJobKey(parentId), JSON.stringify({ jobId: job.jobId, parentId, ts: Date.now() }));
        else sessionStorage.removeItem(rereviewJobKey(parentId));
      } catch (_) {}
    };
    const pollCodeReviewJob = async (jobId, parentId) => {
      if (!jobId) return;
      const pid = parentId || (crState.detail && crState.detail.review && crState.detail.review.id) || '';
      if (crState._pollingJobId === jobId) return;
      crState._pollingJobId = jobId;
      let netErrors = 0;
      try {
        for (let i = 0; i < 120; i++) {
          await new Promise(r => setTimeout(r, 2000));
          if (crState._pollingJobId !== jobId) return;
          try {
            const st = await reqJSON('/api/codereview/jobs/' + encodeURIComponent(jobId));
            netErrors = 0;
            const status = String((st && st.status) || '').toLowerCase();
            const finishedId = (st && st.review && st.review.id) || (st && st.reviewId) || '';
            crState.activeJob = st;
            if ((status === 'succeeded' || status === 'done' || status === 'completed') && finishedId) {
              crState.activeJob = null;
              crState.rereviewPending = false;
              saveRereviewJob(pid, null);
              notify('✅ 新一轮代码审查已完成');
              await loadCodeReviewView();
              await selectReview(finishedId);
              return;
            }
            if (status === 'failed' || status === 'error') {
              crState.activeJob = null;
              crState.rereviewPending = false;
              saveRereviewJob(pid, null);
              notify('❌ 复审失败：' + ((st && st.error) || '请稍后重试'));
              render();
              return;
            }
            render();
          } catch (err) {
            const msg = String((err && err.message) || '');
            if (/401|403|未登录|无权/.test(msg)) {
              crState.activeJob = null;
              crState.rereviewPending = false;
              saveRereviewJob(pid, null);
              notify('鉴权失效，请重新登录后查看复审结果');
              render();
              return;
            }
            if (/404|不存在|not found/i.test(msg)) {
              crState.activeJob = null;
              crState.rereviewPending = false;
              saveRereviewJob(pid, null);
              notify('后台复审任务已结束或不存在，请刷新列表确认最新审查记录');
              render();
              return;
            }
            netErrors++;
            if (netErrors >= 3) {
              crState.activeJob = { ...(crState.activeJob || {}), jobId, status: 'disconnected' };
              crState.rereviewPending = false;
              notify('暂时无法连接服务端，后台复审可能仍在执行，可点击「继续查看进度」');
              render();
              return;
            }
          }
        }
        crState.activeJob = { ...(crState.activeJob || {}), jobId, status: 'timeout' };
        crState.rereviewPending = false;
        notify('复审耗时较长仍在后台运行，可点击「继续查看进度」继续跟踪');
        render();
      } finally {
        if (crState._pollingJobId === jobId) crState._pollingJobId = '';
      }
    };
    // Auto-resume saved rereview job for current review after page refresh
    try {
      const curRevId = crState.detail && crState.detail.review && crState.detail.review.id;
      if (curRevId && !crState._pollingJobId) {
        const savedJob = JSON.parse(sessionStorage.getItem(rereviewJobKey(curRevId)) || 'null');
        if (savedJob && savedJob.jobId && Date.now() - (savedJob.ts || 0) < 30 * 60 * 1000) {
          crState.activeJob = crState.activeJob || { jobId: savedJob.jobId, status: 'running', currentHeader: '恢复跟踪后台复审…' };
          pollCodeReviewJob(savedJob.jobId, curRevId);
        }
      }
    } catch (_) {}
    root.querySelector('#wbCrResumePollBtn')?.addEventListener('click', () => {
      if (crState.activeJob && crState.activeJob.jobId) {
        crState.activeJob.status = 'running';
        render();
        pollCodeReviewJob(crState.activeJob.jobId, crState.detail?.review?.id);
      }
    });

    const triggerAuthoritativeRereview = async () => {
      if (crState.rereviewPending || (crState.activeJob && crState.activeJob.status === 'running')) {
        notify('复审正在进行中，请勿重复发起');
        return;
      }
      const r = crState.detail && crState.detail.review;
      if (r && r.id && r.repoPath && r.baseCommit && r.baseCommit !== 'manual-diff') {
        crState.rereviewPending = true;
        render();
        try {
          notify('🔄 正在基于原基准提交发起第 ' + ((r.round || 1) + 1) + ' 轮复审（自动继承打回与遗漏清单）…');
          const job = await reqJSON('/api/codereview/reviews/' + encodeURIComponent(r.id) + '/rereview?async=1', {
            method: 'POST',
            body: JSON.stringify({ headRef: 'HEAD', async: true }),
          });
          if (job && job.jobId) {
            crState.activeJob = job;
            saveRereviewJob(r.id, job);
            render();
            pollCodeReviewJob(job.jobId, r.id);
          } else if (job && (job.review?.id || job.id)) {
            crState.rereviewPending = false;
            await selectReview(job.review?.id || job.id);
          }
          return;
        } catch (err) {
          crState.rereviewPending = false;
          render();
          notify('发起复审失败：' + (err.message || err));
          return;
        }
      }
      const d = activeDraft();
      d.issueId = (r && r.issueId) || '';
      d.runId = (crState.linkedRun && crState.linkedRun.id) || (r && r.runId) || '';
      d.baseRef = (r && r.baseCommit && r.baseCommit !== 'manual-diff') ? r.baseCommit : '';
      d.title = r && r.title ? (r.title.replace(/（返工复审）$/, '') + '（返工复审）') : '';
      d.diff = '';
      crState.showCreate = true;
      render();
    };
    root.querySelector('#wbCrRerunBannerBtn')?.addEventListener('click', triggerAuthoritativeRereview);
    root.querySelectorAll('[data-cr-action="rerun"]').forEach(el => {
      el.addEventListener('click', triggerAuthoritativeRereview);
    });
    root.querySelectorAll('#wbCrOpenIssue, #wbCrDeliveryOpenIssue').forEach(btn => {
      btn.addEventListener('click', () => {
        const iid = crState.detail?.review?.issueId;
        if (iid && typeof window.switchView === 'function') {
          window.switchView('issues');
          if (typeof window.openIssueDetail === 'function') setTimeout(() => window.openIssueDetail(iid), 200);
        }
      });
    });
    root.querySelectorAll('#wbCrOpenRun, #wbCrDeliveryOpenRun').forEach(btn => {
      btn.addEventListener('click', () => {
        const rid = (crState.linkedRun && crState.linkedRun.id) || crState.detail?.review?.runId;
        if (rid && typeof window.switchView === 'function') {
          window.switchView('runs');
          if (typeof window.showRunDetail === 'function') setTimeout(() => window.showRunDetail(rid), 200);
        }
      });
    });
    // Floating Slide-Over Drawer: keeps user inside Code Review without jumping away!
    function openCrFloatDrawer(initialTab) {
      const curRev = (crState.detail && crState.detail.review) || {};
      const pid = curRev.projectId || currentProjectId() || '';
      const repoPath = curRev.repoPath || crState.selectedRepoPath || '';
      let existing = document.getElementById('wbCrFloatDrawerBackdrop');
      if (existing) existing.remove();

      const backdrop = document.createElement('div');
      backdrop.id = 'wbCrFloatDrawerBackdrop';
      backdrop.style.cssText = 'position:fixed;inset:0;z-index:1200;background:rgba(15,23,42,0.36);backdrop-filter:blur(2px);display:flex;justify-content:flex-end';
      backdrop.innerHTML =
        '<div id="wbCrFloatDrawer" style="width:min(780px,92vw);height:100vh;background:var(--surface,#fff);color:var(--text,#0f172a);box-shadow:-12px 0 36px rgba(15,23,42,0.22);display:flex;flex-direction:column;overflow:hidden">' +
          '<div style="display:flex;align-items:center;justify-content:space-between;gap:10px;padding:12px 16px;border-bottom:1px solid var(--line,#e2e8f0);background:var(--bg,#f8fafc)">' +
            '<div style="display:flex;align-items:center;gap:6px;flex-wrap:wrap">' +
              '<button type="button" class="button small wb-cr-drawer-tab" data-tab="kb">🗺️ TMH 业务图谱</button>' +
              '<button type="button" class="button small wb-cr-drawer-tab" data-tab="autotest">🧪 真机回归</button>' +
              (pid ? '<button type="button" class="button small wb-cr-drawer-tab" data-tab="preview">🌐 实时预览</button>' : '') +
            '</div>' +
            '<div style="display:flex;align-items:center;gap:8px">' +
              '<button type="button" class="button ghost small" id="wbCrDrawerPopoutBtn" style="font-size:11.5px">独立页面打开 ↗</button>' +
              '<button type="button" class="button ghost small" id="wbCrDrawerCloseBtn" aria-label="关闭">✕ 关闭</button>' +
            '</div>' +
          '</div>' +
          '<div id="wbCrFloatDrawerBody" style="flex:1;overflow:auto;padding:14px 16px"></div>' +
        '</div>';
      document.body.appendChild(backdrop);

      let activeTab = initialTab || 'kb';
      const closeDrawer = () => {
        backdrop.remove();
        document.removeEventListener('keydown', onEsc);
      };
      const onEsc = ev => { if (ev.key === 'Escape') closeDrawer(); };
      document.addEventListener('keydown', onEsc);
      backdrop.addEventListener('click', ev => { if (ev.target === backdrop) closeDrawer(); });
      backdrop.querySelector('#wbCrDrawerCloseBtn')?.addEventListener('click', closeDrawer);
      backdrop.querySelector('#wbCrDrawerPopoutBtn')?.addEventListener('click', () => {
        if (activeTab === 'preview' && pid) {
          window.open('/app-preview/' + encodeURIComponent(pid) + '/', '_blank', 'noopener');
        } else if (activeTab === 'autotest') {
          if (curRev.id) window.__wbPendingReviewId = curRev.id;
          closeDrawer();
          if (typeof window.switchView === 'function') window.switchView('autotest');
        } else {
          closeDrawer();
          if (typeof window.switchView === 'function') window.switchView('knowledgebase');
        }
      });

      const body = backdrop.querySelector('#wbCrFloatDrawerBody');
      const syncTabs = () => {
        backdrop.querySelectorAll('.wb-cr-drawer-tab').forEach(btn => {
          const on = btn.dataset.tab === activeTab;
          btn.classList.toggle('primary', on);
          btn.classList.toggle('ghost', !on);
        });
      };

      const renderKBTab = async () => {
        body.innerHTML = '<div style="padding:18px;color:var(--muted,#64748b)">正在加载 TMH 业务图谱…</div>';
        try {
          const ov = await reqJSON('/api/webuddy/kb/overview?repoPath=' + encodeURIComponent(repoPath));
          const stats = ov.stats || ov.summary || {};
          const domains = ov.domains || (ov.overview && ov.overview.domains) || [];
          const flows = ov.flows || (ov.overview && ov.overview.flows) || [];
          const tables = ov.tables || ov.entities || (ov.overview && ov.overview.tables) || [];
          body.innerHTML =
            '<div style="display:flex;gap:8px;margin-bottom:12px">' +
              '<input type="text" id="wbCrDrawerKbQuery" placeholder="在当前项目 TMH 图谱中快速检索（如：报销、权限、发票）…" style="flex:1">' +
              '<button type="button" class="button primary small" id="wbCrDrawerKbSearchBtn">检索</button>' +
            '</div>' +
            '<div id="wbCrDrawerKbSearchRes" style="margin-bottom:12px"></div>' +
            '<div style="display:grid;grid-template-columns:repeat(3,minmax(0,1fr));gap:10px;margin-bottom:14px">' +
              '<div class="wb-panel" style="padding:10px;text-align:center"><div style="font-size:11.5px;color:var(--muted,#64748b)">业务域</div><div style="font-size:20px;font-weight:700">' + (domains.length || stats.domains || 0) + '</div></div>' +
              '<div class="wb-panel" style="padding:10px;text-align:center"><div style="font-size:11.5px;color:var(--muted,#64748b)">核心流程</div><div style="font-size:20px;font-weight:700">' + (flows.length || stats.flows || 0) + '</div></div>' +
              '<div class="wb-panel" style="padding:10px;text-align:center"><div style="font-size:11.5px;color:var(--muted,#64748b)">数据表</div><div style="font-size:20px;font-weight:700">' + (tables.length || stats.tables || 0) + '</div></div>' +
            '</div>' +
            (domains.length
              ? '<div style="margin-bottom:12px"><div style="font-weight:700;font-size:13px;margin-bottom:6px">📦 业务域一览</div><div style="display:flex;flex-wrap:wrap;gap:6px">' +
                  domains.slice(0, 20).map(d => '<span class="wb-badge info">' + esc(typeof d === 'string' ? d : (d.name || d.title || d.id || '')) + '</span>').join('') +
                '</div></div>'
              : '') +
            (flows.length
              ? '<div style="margin-bottom:12px"><div style="font-weight:700;font-size:13px;margin-bottom:6px">🔀 关键业务流程</div><div style="display:flex;flex-direction:column;gap:6px">' +
                  flows.slice(0, 12).map(fl => '<div class="wb-panel" style="padding:8px 10px;font-size:12.5px"><strong>' + esc(typeof fl === 'string' ? fl : (fl.name || fl.title || fl.id || '')) + '</strong>' + (fl && fl.summary ? '<div style="color:var(--muted,#64748b);margin-top:2px">' + esc(fl.summary) + '</div>' : '') + '</div>').join('') +
                '</div></div>'
              : '') +
            (tables.length
              ? '<div><div style="font-weight:700;font-size:13px;margin-bottom:6px">🗄️ 数据表结构</div><div style="display:flex;flex-wrap:wrap;gap:6px">' +
                  tables.slice(0, 24).map(tb => '<span class="wb-badge unknown">' + esc(typeof tb === 'string' ? tb : (tb.name || tb.table || tb.id || '')) + '</span>').join('') +
                '</div></div>'
              : (!domains.length && !flows.length ? '<div class="wb-empty" style="padding:18px">当前仓库尚未构建 TMH 图谱，可点右上角「独立页面打开 ↗」触发首次扫描。</div>' : ''));

          const doSearch = async () => {
            const q = String((body.querySelector('#wbCrDrawerKbQuery') || {}).value || '').trim();
            const resEl = body.querySelector('#wbCrDrawerKbSearchRes');
            if (!q || !resEl) return;
            resEl.innerHTML = '<div style="font-size:12px;color:var(--muted,#64748b)">检索中…</div>';
            try {
              const r = await reqJSON('/api/webuddy/kb/search', {
                method: 'POST',
                body: JSON.stringify({ repoPath, query: q, limit: 6 }),
              });
              const hits = r.hits || r.results || r.items || [];
              resEl.innerHTML = hits.length
                ? hits.map(h =>
                    '<div class="wb-panel" style="padding:8px 10px;margin-bottom:6px;border-color:rgba(37,99,235,0.28)">' +
                      '<div style="font-weight:700;font-size:12.5px">' + esc(h.title || h.name || h.path || '匹配项') + '</div>' +
                      '<div style="font-size:12px;color:var(--muted,#475569);margin-top:3px;white-space:pre-wrap">' + esc(String(h.snippet || h.summary || h.content || '').slice(0, 260)) + '</div>' +
                    '</div>'
                  ).join('')
                : '<div style="font-size:12px;color:var(--muted,#64748b)">未找到匹配“' + esc(q) + '”的图谱条目</div>';
            } catch (e) {
              resEl.innerHTML = '<div style="font-size:12px;color:#b91c1c">检索失败：' + esc(e.message) + '</div>';
            }
          };
          body.querySelector('#wbCrDrawerKbSearchBtn')?.addEventListener('click', doSearch);
          body.querySelector('#wbCrDrawerKbQuery')?.addEventListener('keydown', ev => { if (ev.key === 'Enter') doSearch(); });
        } catch (err) {
          body.innerHTML = '<div class="wb-empty" style="padding:18px;color:#92400e">加载 TMH 业务图谱失败：' + esc(err.message) + '</div>';
        }
      };

      const renderAutoTestTab = async () => {
        body.innerHTML = '<div style="padding:18px;color:var(--muted,#64748b)">正在加载项目回归用例…</div>';
        try {
          const data = await reqJSON('/api/webuddy/autotest/cases?projectId=' + encodeURIComponent(pid));
          const cases = Array.isArray(data) ? data : (data.cases || []);
          body.innerHTML =
            '<div style="display:flex;align-items:center;justify-content:space-between;gap:8px;margin-bottom:12px;flex-wrap:wrap">' +
              '<div style="font-size:12.5px;color:var(--muted,#475569)">在当前抽屉内直接跑 0-Token 真机回归，结果将自动绑定至审查 <code>' + esc((curRev.id || '').slice(0, 12)) + '</code> 并刷新证据卡。</div>' +
              (cases.length ? '<button type="button" class="button primary small" id="wbCrDrawerRunSuiteBtn">🚀 一键全量回归</button>' : '') +
            '</div>' +
            '<div id="wbCrDrawerAtRunResult" style="margin-bottom:12px"></div>' +
            (cases.length === 0
              ? '<div class="wb-empty" style="padding:18px">当前项目尚未固化回归用例，可点右上角「独立页面打开 ↗」录制首条用例。</div>'
              : '<div style="display:flex;flex-direction:column;gap:8px">' +
                  cases.map(tc =>
                    '<div class="wb-panel" style="padding:10px 12px;display:flex;align-items:center;justify-content:space-between;gap:10px;flex-wrap:wrap">' +
                      '<div style="min-width:0;flex:1">' +
                        '<div style="font-weight:700;font-size:13px">' + esc(tc.title) + '</div>' +
                        '<div style="font-size:11.5px;color:var(--muted,#64748b);margin-top:2px">' + esc(tc.baseUrl || '') + ' · ' + ((tc.steps || []).length) + ' 步</div>' +
                      '</div>' +
                      '<button type="button" class="button primary small wb-cr-drawer-run-case" data-case-id="' + esc(tc.id) + '">▶ 就地回归</button>' +
                    '</div>'
                  ).join('') +
                '</div>');

          const showRunResult = (run) => {
            const box = body.querySelector('#wbCrDrawerAtRunResult');
            if (!box || !run) return;
            const ok = run.status === 'passed' || run.status === 'healed';
            const shots = (run.stepResults || []).map(s => s && s.screenshotUrl).filter(Boolean).slice(0, 4);
            box.innerHTML =
              '<div class="wb-panel" style="padding:10px 12px;border-color:' + (ok ? 'rgba(16,185,129,0.45)' : 'rgba(239,68,68,0.45)') + ';background:' + (ok ? 'rgba(16,185,129,0.06)' : 'rgba(239,68,68,0.06)') + '">' +
                '<div style="display:flex;align-items:center;gap:8px;flex-wrap:wrap">' +
                  '<strong>' + (ok ? '✅ 回归通过' : '❌ 回归失败') + ' · ' + esc(run.caseTitle || '') + '</strong>' +
                  '<span class="wb-badge ' + (ok ? 'pass' : 'fail') + '">' + esc(run.status) + '</span>' +
                  '<span class="wb-badge info">' + (run.engine === 'headless-chrome-cdp' ? '真机 Chrome' : esc(run.engine || '')) + ' · ' + (run.durationMs || 0) + 'ms · 0 Token</span>' +
                  (run.reviewId ? '<span class="wb-badge pass">已关联本审查</span>' : '') +
                '</div>' +
                (shots.length
                  ? '<div style="display:flex;gap:8px;flex-wrap:wrap;margin-top:8px">' +
                      shots.map((u, i) => '<a href="' + esc(u) + '" target="_blank" rel="noopener" style="border:1px solid var(--line,#e2e8f0);border-radius:6px;overflow:hidden;width:130px"><img src="' + esc(u) + '" alt="步骤 ' + (i + 1) + '" style="width:100%;height:74px;object-fit:cover;display:block"></a>').join('') +
                    '</div>'
                  : '') +
              '</div>';
          };

          body.querySelectorAll('.wb-cr-drawer-run-case').forEach(btn => {
            btn.addEventListener('click', async () => {
              const cid = btn.dataset.caseId;
              btn.disabled = true;
              btn.textContent = '执行中…';
              try {
                const res = await reqJSON('/api/webuddy/autotest/cases/' + encodeURIComponent(cid) + '/run', {
                  method: 'POST',
                  body: JSON.stringify({ mode: 'replay_zero_token', reviewId: curRev.id || '' }),
                });
                showRunResult(res.run || res);
                notify('✅ 0-Token 真机回归完成并已关联至本审查证据卡');
                loadCodeReviewView();
              } catch (e) {
                notify('回归失败：' + e.message);
              } finally {
                btn.disabled = false;
                btn.textContent = '▶ 就地回归';
              }
            });
          });
          body.querySelector('#wbCrDrawerRunSuiteBtn')?.addEventListener('click', async ev => {
            const btn = ev.currentTarget;
            btn.disabled = true;
            btn.textContent = '全量回归中…';
            try {
              const res = await reqJSON('/api/webuddy/autotest/suites/run', {
                method: 'POST',
                body: JSON.stringify({ projectId: pid, reviewId: curRev.id || '' }),
              });
              const runs = res.runs || [];
              if (runs[0]) showRunResult(runs[0]);
              notify('全量回归完成：通过 ' + (res.passed || 0) + ' / 自愈 ' + (res.healed || 0) + ' / 失败 ' + (res.failed || 0));
              loadCodeReviewView();
            } catch (e) {
              notify('全量回归失败：' + e.message);
            } finally {
              btn.disabled = false;
              btn.textContent = '🚀 一键全量回归';
            }
          });
        } catch (err) {
          body.innerHTML = '<div class="wb-empty" style="padding:18px;color:#92400e">加载回归用例失败：' + esc(err.message) + '</div>';
        }
      };

      const renderPreviewTab = () => {
        if (!pid) {
          body.innerHTML = '<div class="wb-empty" style="padding:18px">当前审查未关联项目，暂无可预览应用。</div>';
          return;
        }
        const url = '/app-preview/' + encodeURIComponent(pid) + '/';
        body.innerHTML =
          '<div style="display:flex;align-items:center;justify-content:space-between;gap:8px;margin-bottom:8px">' +
            '<code style="font-size:12px;color:var(--muted,#64748b)">' + esc(url) + '</code>' +
            '<button type="button" class="button ghost small" id="wbCrDrawerReloadPreview">↻ 刷新预览</button>' +
          '</div>' +
          '<iframe id="wbCrDrawerPreviewFrame" src="' + esc(url) + '" style="width:100%;height:calc(100vh - 130px);border:1px solid var(--line,#e2e8f0);border-radius:8px;background:#fff"></iframe>';
        body.querySelector('#wbCrDrawerReloadPreview')?.addEventListener('click', () => {
          const fr = body.querySelector('#wbCrDrawerPreviewFrame');
          if (fr) fr.src = url + (url.includes('?') ? '&' : '?') + '_t=' + Date.now();
        });
      };

      const switchDrawerTab = tab => {
        activeTab = tab;
        syncTabs();
        if (tab === 'kb') renderKBTab();
        else if (tab === 'autotest') renderAutoTestTab();
        else renderPreviewTab();
      };
      backdrop.querySelectorAll('.wb-cr-drawer-tab').forEach(btn => {
        btn.addEventListener('click', () => switchDrawerTab(btn.dataset.tab));
      });
      switchDrawerTab(activeTab);
    }

    root.querySelector('#wbCrJumpKB')?.addEventListener('click', () => openCrFloatDrawer('kb'));
    root.querySelector('#wbCrJumpAutoTest')?.addEventListener('click', () => openCrFloatDrawer('autotest'));
    root.querySelector('#wbCrJumpPreview')?.addEventListener('click', () => openCrFloatDrawer('preview'));

    const evBox = root.querySelector('#wbCrEvidenceCardBox');
    if (evBox && evBox.dataset.reviewId) {
      const evReviewId = evBox.dataset.reviewId;
      reqJSON('/api/codereview/reviews/' + encodeURIComponent(evReviewId) + '/evidence-card').then(card => {
        if (!evBox.isConnected || evBox.dataset.reviewId !== evReviewId) return;
        const gateCls = card.gatePassed ? 'pass' : 'fail';
        const signCls = card.signoff && card.signoff.hasQualifyingPeerSignoff ? 'pass' : 'unknown';
        const at = card.autoTest || {};
        const atCls = (at.status === 'passed' || at.status === 'healed') ? 'pass' : (at.runId ? 'fail' : 'unknown');
        const safeShotUrl = u => {
          const s = String(u || '').trim();
          return (s.startsWith('/') || s.startsWith('https://')) ? s : '';
        };
        const validShots = (at.screenshots || []).map(safeShotUrl).filter(Boolean);
        const shotsHTML = validShots.length
          ? '<div style="display:flex;gap:8px;flex-wrap:wrap;margin-top:8px">' +
              validShots.slice(0, 4).map((u, i) =>
                '<a href="' + esc(u) + '" target="_blank" rel="noopener" style="display:block;border:1px solid var(--line,#e2e8f0);border-radius:6px;overflow:hidden;width:128px">' +
                  '<img src="' + esc(u) + '" alt="步骤 ' + (i + 1) + '" style="width:100%;height:72px;object-fit:cover;display:block">' +
                '</a>'
              ).join('') +
            '</div>'
          : '';
        evBox.innerHTML =
          '<div class="wb-item-top" style="margin-bottom:8px;flex-wrap:wrap;gap:8px">' +
            '<h3 style="margin:0;font-size:14.5px">🏅 三合一交付证据卡（Review + 人工签收 + 真机截图）</h3>' +
            '<div class="wb-actions">' +
              '<span class="wb-badge ' + gateCls + '">' + (card.gatePassed ? '✅ 门禁通过' : '⛔ 门禁拦截') + '</span>' +
              '<button type="button" class="button ghost small" id="wbCrCopyEvidenceMd">📋 复制 PR 证据卡</button>' +
              '<button type="button" class="button primary small" id="wbCrPublishPRComment">🚀 回写至 GitHub PR 评论</button>' +
            '</div>' +
          '</div>' +
          '<div style="display:flex;gap:10px;flex-wrap:wrap;font-size:12.5px">' +
            '<span class="wb-badge ' + (card.review && card.review.verdict === 'pass' ? 'pass' : 'fail') + '">1. 审查: ' + esc((card.review && card.review.verdict) || 'unknown') + ' (第' + ((card.review && card.review.round) || 1) + '轮)</span>' +
            '<span class="wb-badge ' + signCls + '">2. 同行签收: ' + ((card.signoff && card.signoff.hasQualifyingPeerSignoff) ? '已签收' : '待签收') + '</span>' +
            '<span class="wb-badge ' + atCls + '">3. 回归验证: ' + (at.runId && at.bindingKind === 'review_linked' ? esc(at.status + ' · ' + (at.engine === 'headless-chrome-cdp' ? '真机 Chrome' : 'HTTP 轻量') + ' · ' + at.durationMs + 'ms · 已关联本审查') : '未关联') + '</span>' +
          '</div>' +
          shotsHTML;
        evBox.querySelector('#wbCrCopyEvidenceMd')?.addEventListener('click', () => {
          navigator.clipboard?.writeText(card.markdown || '').then(() => notify('已复制三合一交付证据卡 Markdown')).catch(() => notify('复制失败'));
        });
        evBox.querySelector('#wbCrPublishPRComment')?.addEventListener('click', async () => {
          const defaultUrl = card.prUrl || '';
          const prUrl = defaultUrl || (typeof window.afPrompt === 'function'
            ? await window.afPrompt({ title: '回写 GitHub PR 评论', message: '请输入要回写的 GitHub PR 地址（如 https://github.com/owner/repo/pull/12）：', placeholder: 'https://github.com/owner/repo/pull/12' })
            : window.prompt('请输入要回写的 GitHub PR 地址（如 https://github.com/owner/repo/pull/12）：', ''));
          if (!prUrl || !prUrl.trim()) return;
          try {
            const resp = await reqJSON('/api/codereview/reviews/' + encodeURIComponent(evReviewId) + '/publish-pr-comment', {
              method: 'POST',
              body: JSON.stringify({ prUrl: prUrl.trim() }),
            });
            notify('三合一证据卡已回写至 GitHub PR 评论！' + (resp.commentUrl ? ' ' + resp.commentUrl : ''));
          } catch (err) {
            notify('回写 PR 评论失败：' + err.message);
          }
        });
      }).catch(err => {
        if (evBox.isConnected) {
          evBox.innerHTML = '<div style="font-size:12.5px;color:#dc2626">加载三合一交付证据卡失败：' + esc(err && err.message || '网络异常') + '</div>';
        }
      });
    }
    function extractFileUnifiedDiff(fullDiff, targetFile) {
      if (!fullDiff || !targetFile) return [];
      const normTarget = String(targetFile).replace(/^\/+/, '');
      const lines = String(fullDiff).split('\n');
      let inFile = false;
      let oldLn = 0, newLn = 0;
      const out = [];
      for (const ln of lines) {
        if (ln.startsWith('diff --git ')) {
          const idx = ln.indexOf(' b/');
          const cur = idx >= 0 ? ln.slice(idx + 3).trim() : '';
          inFile = (cur === normTarget || cur.endsWith('/' + normTarget));
          continue;
        }
        if (!inFile) continue;
        if (ln.startsWith('+++ ') || ln.startsWith('--- ') || ln.startsWith('index ') || ln.startsWith('new file mode ') || ln.startsWith('deleted file mode ') || ln.startsWith('old mode ') || ln.startsWith('new mode ') || ln.startsWith('similarity index ') || ln.startsWith('rename ')) continue;
        const hm = ln.match(/^@@ -(\d+)(?:,\d+)? \+(\d+)(?:,\d+)? @@/);
        if (hm) {
          oldLn = Number(hm[1]);
          newLn = Number(hm[2]);
          out.push({ kind: 'hunk', oldLn: '', newLn: '', text: ln });
          continue;
        }
        if (out.length === 0) continue;
        if (ln.startsWith('\\')) {
          out.push({ kind: 'meta', oldLn: '', newLn: '', text: ln });
          continue;
        }
        if (ln.startsWith('+')) {
          out.push({ kind: 'add', oldLn: '', newLn: newLn, text: ln });
          newLn++;
        } else if (ln.startsWith('-')) {
          out.push({ kind: 'del', oldLn: oldLn, newLn: '', text: ln });
          oldLn++;
        } else {
          out.push({ kind: 'ctx', oldLn: oldLn, newLn: newLn, text: ln });
          oldLn++;
          newLn++;
        }
      }
      return out;
    }

    function findingsForFile(review, targetFile) {
      const norm = String(targetFile || '').replace(/^\/+/, '');
      const baseName = norm.split('/').pop();
      const escReg = s => s.replace(/[.*+?^${}()|[\]\\]/g, '\\$&');
      const fullPathRE = new RegExp('(?:^|[\\s/`(\'"])' + escReg(norm) + '(?::(\\d+))?(?=$|[\\s/`)\'"：:])');
      const allDiffFiles = [...root.querySelectorAll('.wb-cr-file-row')].map(el => el.dataset.file || '');
      const sameBaseCount = allDiffFiles.filter(f => f.split('/').pop() === baseName).length;
      const baseOnlyRE = ((sameBaseCount <= 1 || !norm.includes('/')) && baseName && baseName.length > 3)
        ? new RegExp('(?:^|[\\s/`(\'"])' + escReg(baseName) + '(?::(\\d+))?(?=$|[\\s/`)\'"：:])')
        : null;
      const matched = [];
      const scan = (arr, kind) => {
        (arr || []).forEach((text, idx) => {
          const s = String(text || '');
          const fm = s.match(fullPathRE) || (baseOnlyRE ? s.match(baseOnlyRE) : null);
          if (fm) {
            matched.push({
              id: kind + ':' + idx,
              kind,
              index: idx + 1,
              line: fm[1] ? Number(fm[1]) : 0,
              text: s,
            });
          }
        });
      };
      scan(review && review.blocking, 'blocking');
      scan(review && review.advisory, 'advisory');
      return matched;
    }

    function renderInlineFindingCard(f) {
      const isBlk = f.kind === 'blocking';
      const bg = isBlk ? 'rgba(239,68,68,0.14)' : 'rgba(59,130,246,0.14)';
      const border = isBlk ? 'rgba(248,113,113,0.45)' : 'rgba(96,165,250,0.45)';
      return (
        '<div style="margin:4px 10px 6px 46px;padding:7px 10px;border-radius:7px;background:' + bg + ';border:1px solid ' + border + ';font-family:inherit;white-space:normal">' +
          '<div style="display:flex;justify-content:space-between;align-items:center;gap:8px;flex-wrap:wrap">' +
            '<span style="font-weight:700;color:' + (isBlk ? '#fca5a5' : '#93c5fd') + '">' + (isBlk ? '🔴 阻断 #' : '💡 建议 #') + f.index + (f.line ? ' (L' + f.line + ')' : '') + '</span>' +
            '<div style="display:flex;gap:5px">' +
              '<button type="button" class="wb-inline-judge" data-fid="' + esc(f.id) + '" data-verdict="valid" style="border:1px solid #10b981;background:rgba(16,185,129,0.2);color:#6ee7b7;border-radius:5px;padding:1px 7px;font-size:11px;cursor:pointer">✓ 确认有效</button>' +
              '<button type="button" class="wb-inline-judge" data-fid="' + esc(f.id) + '" data-verdict="false_positive" style="border:1px solid #f59e0b;background:rgba(245,158,11,0.2);color:#fcd34d;border-radius:5px;padding:1px 7px;font-size:11px;cursor:pointer">✕ 误报</button>' +
              '<button type="button" class="wb-inline-judge" data-fid="' + esc(f.id) + '" data-verdict="unassessed" style="border:1px solid #64748b;background:rgba(100,116,139,0.2);color:#cbd5e1;border-radius:5px;padding:1px 7px;font-size:11px;cursor:pointer">— 忽略</button>' +
            '</div>' +
          '</div>' +
          '<div style="margin-top:4px;color:#f1f5f9;font-size:12px;line-height:1.5">' + esc(f.text) + '</div>' +
        '</div>'
      );
    }

    function bindInlineJudges(container) {
      container.querySelectorAll('.wb-inline-judge').forEach(jb => {
        const fid = jb.dataset.fid;
        const cardSel = '.wb-finding-card[data-finding-id="' + fid.replace(/"/g, '\\"') + '"]';
        const existingSel = root.querySelector('#wbFeedbackForm ' + cardSel + ' .wb-finding-verdict');
        if (existingSel && existingSel.value === jb.dataset.verdict) {
          jb.style.outline = '2px solid #fff';
        }
        jb.addEventListener('click', () => {
          const v = jb.dataset.verdict;
          const cardEl = root.querySelector('#wbFeedbackForm ' + cardSel);
          const sel = cardEl && cardEl.querySelector('.wb-finding-verdict');
          if (!sel) {
            notify('当前审查已过期或未加载人工反馈表单，无法行内标注');
            return;
          }
          sel.value = v;
          sel.dispatchEvent(new Event('change', { bubbles: true }));
          jb.parentElement.querySelectorAll('.wb-inline-judge').forEach(x => { x.style.outline = 'none'; });
          jb.style.outline = '2px solid #fff';
          const reasonInput = cardEl.querySelector('.wb-finding-reason');
          if (reasonInput && (v === 'valid' || v === 'false_positive') && !reasonInput.value.trim()) {
            const parentDetails = reasonInput.closest('details');
            if (parentDetails) parentDetails.open = true;
            reasonInput.focus();
          }
          const label = v === 'valid' ? '有效' : (v === 'false_positive' ? '误报' : '未评估');
          notify('已同步行内标注 ' + fid + ' 为「' + label + '」，填写依据后提交人工反馈即可生效');
        });
      });
    }

    const mainReader = root.querySelector('#wbCrMainReader');
    if (mainReader) {
      const curReview = crState.detail && crState.detail.review;
      const repoPath = mainReader.dataset.repo || '';
      const fileRows = [...root.querySelectorAll('.wb-cr-file-row')];
      const fileChecks = [...root.querySelectorAll('.wb-cr-file-check')];
      const progressEl = root.querySelector('#wbCrReadProgress');
      const reviewStorageKey = 'webuddy.cr.reviewed.' + String((curReview && curReview.id) || '');
      const reviewedSet = new Set();
      try {
        const saved = JSON.parse(sessionStorage.getItem(reviewStorageKey) || '[]');
        if (Array.isArray(saved)) saved.forEach(f => reviewedSet.add(f));
      } catch (_) {}

      const persistReviewed = () => {
        try { sessionStorage.setItem(reviewStorageKey, JSON.stringify([...reviewedSet])); } catch (_) {}
      };

      const updateReadProgress = () => {
        persistReviewed();
        if (progressEl) progressEl.textContent = '已阅 ' + reviewedSet.size + '/' + fileRows.length;
        fileRows.forEach(row => {
          const done = reviewedSet.has(row.dataset.file);
          row.style.opacity = done ? '0.62' : '1';
          const chk = row.querySelector('.wb-cr-file-check');
          if (chk) chk.checked = done;
        });
      };

      let activeFile = '';
      let focusedChangedFile = mainReader.dataset.defaultFile || '';
      let srcStart = 1;
      let srcEnd = 40;
      const activeFileImpactByPath = {};
      if (curReview && curReview.codeMap && Array.isArray(curReview.codeMap.files)) {
        curReview.codeMap.files.forEach(fi => {
          if (fi && fi.file) activeFileImpactByPath[fi.file] = fi;
        });
      }

      const renderSideSummary = (selectedChangedFp) => {
        const sumBody = root.querySelector('#wbCrSideSummaryBody');
        if (!sumBody) return;
        const g = curReview && curReview.guidance ? curReview.guidance : null;
        const cm = (curReview && curReview.codeMap && curReview.codeMap.available) ? curReview.codeMap : null;
        const curFp = selectedChangedFp || focusedChangedFile || '';
        const curImpact = activeFileImpactByPath[curFp] || null;
        const groups = (g && g.featureGroups) || [];
        const matchedGroup = groups.find(fg => (fg.files || []).includes(curFp)) || null;

        let currentCardHTML = '';
        if (curFp) {
          const callers = (curImpact && curImpact.referencedBy) || [];
          const eps = (curImpact && curImpact.entrypoints) || [];
          const tbls = (curImpact && curImpact.tables) || [];
          const rk = matchedGroup && matchedGroup.risk === 'high' ? 'high' : (matchedGroup && matchedGroup.risk === 'low' ? 'low' : 'medium');
          const rkBadge = matchedGroup
            ? '<span class="wb-badge ' + (rk === 'high' ? 'fail' : rk === 'low' ? 'unknown' : 'info') + '">' + (rk === 'high' ? '🔴 高风险联动' : rk === 'low' ? '⚪ 辅助' : '🟡 核心业务') + '</span>'
            : (curImpact && curImpact.domain ? '<span class="wb-badge info">' + esc(curImpact.domain) + '</span>' : '');
          currentCardHTML =
            '<div class="wb-cr-current-focus-card">' +
              '<div style="display:flex;align-items:center;justify-content:space-between;gap:6px;flex-wrap:wrap;margin-bottom:5px">' +
                '<strong style="font-size:12.5px">📌 当前文件：' + esc(curFp.split('/').pop() || curFp) + '</strong>' + rkBadge +
              '</div>' +
              (matchedGroup
                ? '<div style="font-size:12px;font-weight:600;margin-bottom:3px">🧩 ' + esc(matchedGroup.name) + '</div>' +
                  '<div style="font-size:11.5px;line-height:1.45;color:var(--fg,#334155);margin-bottom:6px">' + esc(matchedGroup.summary) + '</div>' +
                  ((matchedGroup.humanCheckpoints && matchedGroup.humanCheckpoints.length)
                    ? '<div style="font-size:11.5px;margin-bottom:6px"><span style="font-weight:600;color:var(--muted,#64748b)">👀 重点确认：</span>' +
                        '<ul style="margin:2px 0 0;padding-left:16px">' + matchedGroup.humanCheckpoints.map(cp => '<li>' + esc(cp) + '</li>').join('') + '</ul>' +
                      '</div>'
                    : '')
                : '<div style="font-size:11.5px;color:var(--muted,#64748b);margin-bottom:6px">' + esc(curFp) + '</div>') +
              (callers.length
                ? '<div style="font-size:11px;margin-top:4px">' +
                    '<div style="font-weight:600;color:var(--muted,#64748b);margin-bottom:4px">⬆️ 上游调用方 (' + callers.length + ' · 点击看上游源码)</div>' +
                    '<div style="display:flex;gap:4px;flex-wrap:wrap">' +
                      callers.slice(0, 6).map(c => {
                        const ln = (c.lines && c.lines[0]) ? c.lines[0] : 1;
                        return '<button type="button" class="wb-cr-file-chip wb-cr-side-src" data-file="' + esc(c.file) + '" data-line="' + ln + '" title="' + esc(c.file) + ':' + ln + '">' + esc(c.file.split('/').pop()) + ':' + ln + ((c.via && c.via.length) ? ' (' + esc(c.via[0]) + ')' : '') + '</button>';
                      }).join('') +
                    '</div>' +
                  '</div>'
                : '') +
              ((eps.length || tbls.length)
                ? '<div style="display:flex;gap:4px;flex-wrap:wrap;margin-top:6px">' +
                    eps.slice(0, 3).map(ep => '<span class="wb-badge unknown" style="font-size:10.5px">🌐 ' + esc(ep.name) + '</span>').join('') +
                    tbls.slice(0, 3).map(tb => '<span class="wb-badge info" style="font-size:10.5px">🗄️ ' + esc(tb) + '</span>').join('') +
                  '</div>'
                : '') +
            '</div>';
        }

        if (!g && !cm) {
          sumBody.innerHTML = currentCardHTML +
            '<div style="font-size:12px;color:var(--muted,#64748b);padding:6px 2px">暂无 AI 导读与 TMH 关系数据，点击上方「✨ 生成 TMH+LLM 导读」即可补充功能总结、阅读顺序与上下游调用方。</div>';
        } else {
          const readingHTML = (g && g.readingOrder && g.readingOrder.length)
            ? '<div style="margin-bottom:10px">' +
                '<div style="font-size:11.5px;font-weight:700;color:var(--muted,#64748b);margin-bottom:5px">🧭 推荐阅读顺序</div>' +
                '<div style="display:flex;flex-direction:column;gap:4px">' +
                  g.readingOrder.map(st =>
                    '<button type="button" class="wb-cr-reading-step ' + (st.file === curFp ? 'is-active' : '') + '" data-file="' + esc(st.file) + '" data-line="' + (st.line || 1) + '">' +
                      '<span style="font-weight:700;color:#2563eb">#' + st.step + '</span>' +
                      '<span style="font-weight:600">' + esc((st.file || '').split('/').pop() || st.file) + '</span>' +
                      (st.reason ? '<span style="color:var(--muted,#64748b);overflow:hidden;text-overflow:ellipsis;white-space:nowrap">— ' + esc(st.reason) + '</span>' : '') +
                    '</button>'
                  ).join('') +
                '</div>' +
              '</div>'
            : '';

          const otherGroups = groups.filter(fg => fg !== matchedGroup);
          const otherGroupsHTML = otherGroups.length
            ? '<div style="margin-bottom:10px">' +
                '<div style="font-size:11.5px;font-weight:700;color:var(--muted,#64748b);margin-bottom:5px">🧩 其余功能改动分组 (' + otherGroups.length + ')</div>' +
                '<div style="display:flex;flex-direction:column;gap:6px">' +
                  otherGroups.map(fg => {
                    const rk = fg.risk === 'high' ? 'high' : (fg.risk === 'low' ? 'low' : 'medium');
                    return '<div class="wb-cr-feature-card risk-' + rk + '" style="padding:8px 10px">' +
                      '<div style="display:flex;align-items:center;justify-content:space-between;gap:4px;flex-wrap:wrap"><strong style="font-size:12px">' + esc(fg.name) + '</strong><span class="wb-badge ' + (rk === 'high' ? 'fail' : rk === 'low' ? 'unknown' : 'info') + '">' + (fg.files || []).length + ' 文件</span></div>' +
                      '<div style="font-size:11.5px;color:var(--muted,#475569);line-height:1.45">' + esc(fg.summary) + '</div>' +
                      ((fg.files && fg.files.length)
                        ? '<div style="display:flex;gap:4px;flex-wrap:wrap">' + fg.files.slice(0, 5).map(fp => '<button type="button" class="wb-cr-file-chip" data-file="' + esc(fp) + '" data-line="1">' + esc(fp.split('/').pop()) + '</button>').join('') + '</div>'
                        : '') +
                    '</div>';
                  }).join('') +
                '</div>' +
              '</div>'
            : '';

          const risks = (g && g.keyRisks) || [];
          const guards = (g && g.verifiedGuards) || [];
          const riskGuardHTML = (risks.length || guards.length)
            ? '<div style="display:flex;flex-direction:column;gap:8px">' +
                (risks.length
                  ? '<div class="wb-cr-graph-col"><div class="wb-cr-graph-col-title" style="color:#dc2626">⚠️ 需拍板风险 (' + risks.length + ')</div><ul style="margin:0;padding-left:16px;font-size:11.5px;line-height:1.45">' + risks.map(x => '<li>' + esc(x) + '</li>').join('') + '</ul></div>'
                  : '') +
                (guards.length
                  ? '<div class="wb-cr-graph-col"><div class="wb-cr-graph-col-title" style="color:#059669">🛡️ 已核实守卫 (' + guards.length + ')</div><ul style="margin:0;padding-left:16px;font-size:11.5px;line-height:1.45">' + guards.map(x => '<li>' + esc(x) + '</li>').join('') + '</ul></div>'
                  : '') +
              '</div>'
            : '';

          sumBody.innerHTML = currentCardHTML + readingHTML + otherGroupsHTML + riskGuardHTML;
        }

        sumBody.querySelectorAll('.wb-cr-reading-step, .wb-cr-file-chip').forEach(btn => {
          btn.addEventListener('click', () => {
            const fp = btn.dataset.file || '';
            if (!fp) return;
            const mode = btn.classList.contains('wb-cr-side-src') ? 'source' : 'diff';
            openFileInReader(fp, Number(btn.dataset.line || 1), mode);
          });
        });
      };

      const renderRelationGraph = (selectedChangedFp) => {
        const relBody = root.querySelector('#wbCrSideRelationsBody');
        if (!relBody) return;
        const cm = (curReview && curReview.codeMap && curReview.codeMap.available) ? curReview.codeMap : null;
        if (!cm) {
          relBody.innerHTML = '<div style="font-size:12px;color:var(--muted,#64748b);padding:6px 2px">暂无 TMH 静态代码关系数据。点击上方「✨ 生成 TMH+LLM 导读」即可扫描仓库图谱与上下游调用链。</div>';
          return;
        }
        const scopeMode = crState.relationScope || 'file';
        const allMapFiles = cm.files || [];
        const activeImpact = allMapFiles.find(x => x.file === selectedChangedFp) || allMapFiles[0] || null;
        const targetImpacts = (scopeMode === 'file' && activeImpact) ? [activeImpact] : allMapFiles;

        const callers = [];
        const callerSeen = new Set();
        const entrypoints = [];
        const entrySeen = new Set();
        const tables = [];
        const tableSeen = new Set();
        targetImpacts.forEach(imp => {
          (imp.referencedBy || []).forEach(c => {
            const k = c.file + '|' + (c.lines && c.lines[0] ? c.lines[0] : 1);
            if (!callerSeen.has(k)) {
              callerSeen.add(k);
              callers.push(c);
            }
          });
          (imp.entrypoints || []).forEach(ep => {
            const k = ep.kind + '|' + ep.name + '|' + ep.file;
            if (!entrySeen.has(k)) {
              entrySeen.add(k);
              entrypoints.push(ep);
            }
          });
          (imp.tables || []).forEach(tb => {
            const tl = String(tb || '').toLowerCase();
            if (tl && !tableSeen.has(tl)) {
              tableSeen.add(tl);
              tables.push(tb);
            }
          });
        });

        const flows = cm.flows || [];
        const statecharts = cm.statecharts || [];
        const scopeToggleHTML =
          '<div style="display:flex;align-items:center;justify-content:space-between;gap:6px;flex-wrap:wrap;margin-bottom:8px">' +
            '<div style="display:flex;gap:5px;align-items:center">' +
              '<button type="button" class="button ghost small wb-cr-rel-scope ' + (scopeMode === 'file' ? 'is-active' : '') + '" data-scope="file">当前文件' + (selectedChangedFp ? '（' + esc(selectedChangedFp.split('/').pop()) + '）' : '') + '</button>' +
              '<button type="button" class="button ghost small wb-cr-rel-scope ' + (scopeMode === 'all' ? 'is-active' : '') + '" data-scope="all">全部改动</button>' +
            '</div>' +
          '</div>';

        const leftEntryHTML =
          '<div class="wb-cr-graph-col">' +
            '<div class="wb-cr-graph-col-title">🌐 波及入口 & 业务链路 (' + (entrypoints.length + flows.length) + ')</div>' +
            (entrypoints.length
              ? entrypoints.map(ep =>
                  '<button type="button" class="wb-cr-rel-node" data-file="' + esc(ep.file) + '" data-line="' + (ep.line || 1) + '" data-mode="source">' +
                    '<div style="font-weight:600">' + (ep.kind === 'job' ? '⏱️ ' : ep.kind === 'listener' ? '📡 ' : '🌐 ') + esc(ep.name) + '</div>' +
                    '<div style="font-size:10.5px;color:var(--muted,#64748b)">' + esc(ep.file) + (ep.line ? ':' + ep.line : '') + '</div>' +
                  '</button>'
                ).join('')
              : '') +
            (flows.length
              ? flows.slice(0, 6).map(fl =>
                  '<button type="button" class="wb-cr-rel-node" data-file="' + esc(fl.file) + '" data-line="' + (fl.line || 1) + '" data-mode="source">' +
                    '<div style="font-weight:600">🔗 ' + esc(fl.name) + '</div>' +
                    '<div style="font-size:10.5px;color:var(--muted,#64748b)">' + esc(fl.domain || '') + (fl.file ? ' · ' + esc(fl.file) + (fl.line ? ':' + fl.line : '') : '') + '</div>' +
                  '</button>'
                ).join('')
              : '') +
            ((entrypoints.length === 0 && flows.length === 0) ? '<div style="font-size:11.5px;color:var(--muted,#64748b)">无直接匹配的外部入口或业务链</div>' : '') +
          '</div>';

        const centerChangedHTML =
          '<div class="wb-cr-graph-col">' +
            '<div class="wb-cr-graph-col-title">✏️ 关联改动文件 (' + allMapFiles.length + ')</div>' +
            (allMapFiles.length
              ? allMapFiles.map(fi => {
                  const isAct = fi.file === (activeImpact && activeImpact.file);
                  return '<button type="button" class="wb-cr-rel-node ' + (isAct ? 'is-active' : '') + '" data-file="' + esc(fi.file) + '" data-line="1" data-mode="diff">' +
                    '<div style="font-weight:600">📄 ' + esc(fi.file.split('/').pop()) + '</div>' +
                    '<div style="font-size:10.5px;color:var(--muted,#64748b)">' + esc(fi.domain || fi.file) + ' · ↑' + ((fi.referencedBy && fi.referencedBy.length) || 0) + '</div>' +
                  '</button>';
                }).join('')
              : '<div style="font-size:11.5px;color:var(--muted,#64748b)">当前改动未命中代码图谱文件节点</div>') +
          '</div>';

        const rightCallersHTML =
          '<div class="wb-cr-graph-col">' +
            '<div class="wb-cr-graph-col-title">⬆️ 上游调用方（点开在中间看源码）(' + callers.length + ')</div>' +
            (callers.length
              ? callers.map(c => {
                  const ln = (c.lines && c.lines[0]) ? c.lines[0] : 1;
                  return '<button type="button" class="wb-cr-rel-node" data-file="' + esc(c.file) + '" data-line="' + ln + '" data-mode="source">' +
                    '<div style="font-weight:600">' + esc(c.file) + ':' + ln + '</div>' +
                    '<div style="font-size:10.5px;color:var(--muted,#64748b)">第 ' + (c.level || 1) + ' 层引用' + ((c.via && c.via.length) ? ' · via ' + esc(c.via.join(', ')) : '') + '</div>' +
                  '</button>';
                }).join('')
              : '<div style="font-size:11.5px;color:var(--muted,#64748b)">无高置信上游跨文件调用方</div>') +
          '</div>';

        const extraFootHTML = (tables.length || statecharts.length)
          ? '<div style="display:flex;gap:6px;flex-wrap:wrap;margin-top:8px;font-size:11px;align-items:center">' +
              tables.map(tb => '<span class="wb-badge info">🗄️ ' + esc(tb) + '</span>').join('') +
              statecharts.slice(0, 4).map(sc => '<span class="wb-badge ' + (sc.status === '已确认' ? 'pass' : 'unknown') + '" title="' + esc(sc.rule) + '">📌 ' + esc(sc.domain || sc.title || '状态机') + ': ' + esc(String(sc.rule || '').slice(0, 44)) + '</span>').join('') +
            '</div>'
          : '';

        relBody.innerHTML = scopeToggleHTML +
          '<div class="wb-cr-graph-grid">' + leftEntryHTML + centerChangedHTML + rightCallersHTML + '</div>' +
          extraFootHTML;

        relBody.querySelectorAll('.wb-cr-rel-scope').forEach(btn => {
          btn.addEventListener('click', () => {
            crState.relationScope = btn.dataset.scope || 'file';
            renderRelationGraph(focusedChangedFile);
          });
        });
        relBody.querySelectorAll('.wb-cr-rel-node').forEach(nodeBtn => {
          nodeBtn.addEventListener('click', () => {
            const fp = nodeBtn.dataset.file || '';
            if (!fp) return;
            openFileInReader(fp, Number(nodeBtn.dataset.line || 1), nodeBtn.dataset.mode || 'source');
          });
        });
      };

      const syncRelationHighlight = (fp) => {
        try {
          if (activeFileImpactByPath[fp] || fileRows.some(row => row.dataset.file === fp)) {
            focusedChangedFile = fp;
          }
          renderSideSummary(focusedChangedFile);
          renderRelationGraph(focusedChangedFile);
        } catch (err) {
          console.error('syncRelationHighlight error:', err);
        }
      };

      const openFileInReader = async (filePath, targetLine, preferredMode) => {
        if (!filePath) {
          mainReader.innerHTML = '<div style="padding:24px;text-align:center;color:var(--muted,#64748b);border:1px dashed var(--line,#e2e8f0);border-radius:10px">当前审查无关联文件改动</div>';
          syncRelationHighlight('');
          return;
        }
        activeFile = filePath;
        syncRelationHighlight(filePath);
        const lnNum = Math.max(1, Number(targetLine || 1));
        srcStart = Math.max(1, lnNum - 15);
        srcEnd = lnNum + 30;

        fileRows.forEach(row => {
          const isAct = row.dataset.file === filePath;
          row.style.borderColor = isAct ? '#2563eb' : 'var(--line,#e2e8f0)';
          row.style.background = isAct ? 'rgba(37,99,235,0.08)' : 'var(--panel,#fff)';
        });

        let diffRows = extractFileUnifiedDiff(curReview && curReview.diffPreview, filePath);
        if (!diffRows.length && curReview && curReview.id && repoPath) {
          try {
            const onDemand = await reqJSON('/api/codereview/reviews/' + encodeURIComponent(curReview.id) + '/diff?file=' + encodeURIComponent(filePath));
            if (onDemand && onDemand.diff) {
              diffRows = extractFileUnifiedDiff(onDemand.diff, filePath);
            }
          } catch (_) {}
        }
        const fileFindings = findingsForFile(curReview, filePath);
        const mode = preferredMode || (diffRows.length ? 'diff' : 'source');

        const renderDiffHTML = () => {
          if (!diffRows.length) {
            return '<div style="padding:14px 16px;color:#94a3b8;font-size:12.5px">当前文件未在预览 Diff 中，请点击上方「源码上下文」直接站内阅读。</div>';
          }
          const placed = new Set();
          let body = '';
          diffRows.forEach(row => {
            const bg = row.kind === 'add' ? 'rgba(16,185,129,0.16)'
              : row.kind === 'del' ? 'rgba(239,68,68,0.16)'
              : row.kind === 'hunk' ? 'rgba(56,189,248,0.12)' : 'transparent';
            const fg = row.kind === 'add' ? '#86efac'
              : row.kind === 'del' ? '#fca5a5'
              : row.kind === 'hunk' ? '#7dd3fc' : '#e2e8f0';
            const isTarget = row.newLn && Number(row.newLn) === lnNum && lnNum > 1;
            body += '<div ' + (isTarget ? 'data-target-line="1" ' : '') + 'style="display:flex;gap:8px;padding:0 10px;background:' + (isTarget ? 'rgba(245,158,11,0.28)' : bg) + ';color:' + fg + '">' +
              '<span style="user-select:none;color:#64748b;min-width:34px;text-align:right">' + esc(row.oldLn) + '</span>' +
              '<span style="user-select:none;color:#94a3b8;min-width:34px;text-align:right">' + esc(row.newLn) + '</span>' +
              '<span style="white-space:pre">' + esc(row.text) + '</span>' +
            '</div>';
            if (row.newLn) {
              fileFindings.forEach(f => {
                if (!placed.has(f.id) && f.line === Number(row.newLn)) {
                  placed.add(f.id);
                  body += renderInlineFindingCard(f);
                }
              });
            }
          });
          const unplaced = fileFindings.filter(f => !placed.has(f.id));
          return unplaced.map(renderInlineFindingCard).join('') + body;
        };

        const loadSourceInto = async (bodyEl) => {
          if (!repoPath) {
            bodyEl.innerHTML = '<div style="padding:14px 16px;color:#94a3b8">当前审查未绑定仓库路径，仅支持查看红绿 Diff。</div>';
            return;
          }
          bodyEl.innerHTML = '<div style="padding:14px 16px;color:#94a3b8">正在加载 ' + esc(filePath) + ' (L' + srcStart + '–L' + srcEnd + ') …</div>';
          try {
            const data = await reqJSON('/api/webuddy/kb/file?repoPath=' + encodeURIComponent(repoPath) + '&path=' + encodeURIComponent(filePath) + '&start=' + srcStart + '&end=' + srcEnd);
            const actualStart = data.start || srcStart;
            const actualEnd = data.end || srcEnd;
            const expandUpBtn = actualStart > 1
              ? '<div style="text-align:center;padding:4px 0;border-bottom:1px solid #1e293b"><button type="button" class="wb-src-expand-up" style="background:rgba(56,189,248,0.14);color:#7dd3fc;border:1px solid #0284c7;border-radius:5px;padding:2px 10px;font-size:11px;cursor:pointer">↑ 向上展开 30 行</button></div>'
              : '';
            const expandDownBtn = '<div style="text-align:center;padding:4px 0;border-top:1px solid #1e293b"><button type="button" class="wb-src-expand-down" style="background:rgba(56,189,248,0.14);color:#7dd3fc;border:1px solid #0284c7;border-radius:5px;padding:2px 10px;font-size:11px;cursor:pointer">↓ 向下展开 30 行 (当前至 L' + actualEnd + ')</button></div>';
            const rowsHTML = String(data.content || '').split('\n').map((ln, idx) => {
              const lineNo = actualStart + idx;
              const hl = (lineNo === lnNum && lnNum > 1) ? 'background:rgba(245,158,11,0.24);font-weight:700;' : '';
              return '<div style="display:flex;gap:10px;padding:0 10px;' + hl + '"><span style="user-select:none;color:#94a3b8;min-width:38px;text-align:right">' + lineNo + '</span><span style="white-space:pre">' + esc(ln) + '</span></div>';
            }).join('');
            bodyEl.innerHTML = expandUpBtn + rowsHTML + expandDownBtn;
            bodyEl.querySelector('.wb-src-expand-up')?.addEventListener('click', () => {
              srcStart = Math.max(1, srcStart - 30);
              loadSourceInto(bodyEl);
            });
            bodyEl.querySelector('.wb-src-expand-down')?.addEventListener('click', () => {
              srcEnd += 30;
              loadSourceInto(bodyEl);
            });
          } catch (err) {
            bodyEl.innerHTML = '<div style="padding:14px 16px;color:#f87171">读取源码失败：' + esc(err.message) + '</div>';
          }
        };

        const isRead = reviewedSet.has(filePath);
        mainReader.innerHTML =
          '<div style="border:1px solid var(--line,#e2e8f0);border-radius:10px;overflow:hidden;background:#0f172a;color:#e2e8f0;font-family:ui-monospace,SFMono-Regular,Menlo,monospace;font-size:12px;line-height:1.6">' +
            '<div style="display:flex;justify-content:space-between;align-items:center;padding:8px 12px;background:rgba(255,255,255,0.06);border-bottom:1px solid #1e293b;gap:8px;flex-wrap:wrap">' +
              '<div style="display:flex;align-items:center;gap:8px;min-width:0">' +
                '<span style="font-weight:700;color:#f8fafc;white-space:nowrap;overflow:hidden;text-overflow:ellipsis" title="' + esc(filePath) + '">📄 ' + esc(filePath) + (fileFindings.length ? ' · ' + fileFindings.length + ' 条批注' : '') + '</span>' +
              '</div>' +
              '<div style="display:flex;align-items:center;gap:6px;flex-wrap:wrap">' +
                '<button type="button" class="wb-peek-tab" data-mode="diff" style="border:1px solid #334155;background:' + (mode === 'diff' ? '#2563eb' : 'transparent') + ';color:#fff;border-radius:6px;padding:2px 9px;font-size:11.5px;cursor:pointer">红绿 Diff + 批注</button>' +
                '<button type="button" class="wb-peek-tab" data-mode="source" style="border:1px solid #334155;background:' + (mode === 'source' ? '#2563eb' : 'transparent') + ';color:#fff;border-radius:6px;padding:2px 9px;font-size:11.5px;cursor:pointer">站内源码上下文</button>' +
                '<button type="button" id="wbCrMarkReadNext" style="border:1px solid #10b981;background:' + (isRead ? '#059669' : 'rgba(16,185,129,0.18)') + ';color:#ecfdf5;border-radius:6px;padding:2px 10px;font-size:11.5px;cursor:pointer">' + (isRead ? '✓ 已阅（点看下一个）' : '✓ 标记已阅并看下一个') + '</button>' +
              '</div>' +
            '</div>' +
            '<div class="wb-peek-body" style="max-height:560px;overflow:auto;padding:6px 0"></div>' +
          '</div>';

        const bodyEl = mainReader.querySelector('.wb-peek-body');
        const showMode = async (m) => {
          mainReader.querySelectorAll('.wb-peek-tab').forEach(tb => {
            tb.style.background = tb.dataset.mode === m ? '#2563eb' : 'transparent';
          });
          if (m === 'diff') {
            bodyEl.innerHTML = renderDiffHTML();
            bindInlineJudges(bodyEl);
            const tLine = bodyEl.querySelector('[data-target-line="1"]');
            if (tLine) tLine.scrollIntoView({ block: 'center', behavior: 'smooth' });
          } else {
            await loadSourceInto(bodyEl);
          }
        };
        mainReader.querySelectorAll('.wb-peek-tab').forEach(tb => {
          tb.addEventListener('click', () => showMode(tb.dataset.mode));
        });
        mainReader.querySelector('#wbCrMarkReadNext')?.addEventListener('click', () => {
          reviewedSet.add(filePath);
          updateReadProgress();
          const nextRow = fileRows.find(row => !reviewedSet.has(row.dataset.file));
          if (nextRow) {
            openFileInReader(nextRow.dataset.file, 1, 'diff');
          } else {
            notify('全部 ' + fileRows.length + ' 个文件均已人工过目，可直接签收！');
            const btn = mainReader.querySelector('#wbCrMarkReadNext');
            if (btn) btn.textContent = '✓ 全部文件已阅';
          }
        });
        await showMode(mode);
      };

      fileRows.forEach(row => {
        row.addEventListener('click', ev => {
          if (ev.target.classList.contains('wb-cr-file-check')) return;
          openFileInReader(row.dataset.file, 1, 'diff');
        });
      });
      fileChecks.forEach(chk => {
        chk.addEventListener('change', () => {
          if (chk.checked) reviewedSet.add(chk.dataset.file);
          else reviewedSet.delete(chk.dataset.file);
          updateReadProgress();
        });
      });
      root.querySelectorAll('.wb-cr-nav-item').forEach(navBtn => {
        navBtn.addEventListener('click', () => {
          const targetFile = navBtn.dataset.file || '';
          if (!targetFile) {
            notify(navBtn.dataset.fullText || '该条目未指向具体代码文件');
            return;
          }
          openFileInReader(targetFile, Number(navBtn.dataset.line || 1), navBtn.dataset.mode || 'diff');
        });
      });

      root.querySelector('#wbCrQuickApproveBtn')?.addEventListener('click', () => {
        if (reviewedSet.size === 0) {
          notify('请先在右侧至少过目并勾选 1 个改动文件（「✓ 标记已阅」）后再快速签收');
          return;
        }
        const fbForm = root.querySelector('#wbFeedbackForm');
        if (!fbForm) return;
        const minInput = fbForm.querySelector('input[name="minutes"]');
        const noteInput = fbForm.querySelector('#wbCrFeedbackNote');
        if (minInput && !minInput.value) minInput.value = '1';
        if (noteInput && !noteInput.value.trim()) {
          noteInput.value = '已通过站内代码审查工作台人工过目以下文件（' + [...reviewedSet].join(', ') + '），确认无阻断风险，快速签收通过。';
        }
        fbForm.requestSubmit();
      });

      updateReadProgress();
      openFileInReader(mainReader.dataset.defaultFile || '', 1, 'diff');

      root.querySelectorAll('.wb-cr-guidance-tab').forEach(tb => {
        tb.addEventListener('click', () => {
          const tab = tb.dataset.gtab || 'features';
          crState.guidanceTab = tab;
          root.querySelectorAll('.wb-cr-guidance-tab').forEach(x => x.classList.toggle('is-active', x.dataset.gtab === tab));
          const sumEl = root.querySelector('#wbCrSideSummaryBody');
          const relEl = root.querySelector('#wbCrSideRelationsBody');
          if (sumEl) sumEl.style.display = tab === 'features' ? 'block' : 'none';
          if (relEl) relEl.style.display = tab === 'relations' ? 'block' : 'none';
          syncRelationHighlight(activeFile || focusedChangedFile);
        });
      });

      root.querySelector('#wbCrEnrichBtn')?.addEventListener('click', async () => {
        if (!curReview || !curReview.id || crState.enriching) return;
        crState.enriching = true;
        render();
        try {
          const updatedDetail = await reqJSON('/api/codereview/reviews/' + encodeURIComponent(curReview.id) + '/enrich', {
            method: 'POST',
            body: JSON.stringify({}),
          });
          if (updatedDetail && updatedDetail.review) {
            crState.detail = updatedDetail;
            const idx = crState.reviews.findIndex(x => x.id === updatedDetail.review.id);
            if (idx >= 0) crState.reviews[idx] = updatedDetail.review;
          }
          notify('已生成 TMH 代码关系图谱与独立 LLM 功能导读');
        } catch (err) {
          notify('生成 TMH+LLM 导读失败：' + (err && err.message || '未知错误'));
        } finally {
          crState.enriching = false;
          render();
        }
      });
    }
    root.querySelector('#wbCrPickRepoBtn')?.addEventListener('click', () => { syncDraftFromDOM(); pickRepoForReview(); });
    root.querySelector('#wbCrRepoSelect')?.addEventListener('change', async e => {
      syncDraftFromDOM(e);
      crState.selectedRepoPath = e.target.value;
      const d = activeDraft();
      d.baseRef = 'HEAD~1';
      d.headRef = 'HEAD';
      await loadGitRefs(crState.selectedRepoPath);
      render();
    });

    const createForm = root.querySelector('#wbCreateReviewForm');
    if (createForm) {
      createForm.addEventListener('input', syncDraftFromDOM);
      createForm.addEventListener('change', syncDraftFromDOM);
      createForm.addEventListener('submit', async e => {
        e.preventDefault();
        syncDraftFromDOM();
        crState.submitError = '';
        const d = activeDraft();
        const lines = s => String(s || '').split('\n').map(x => x.trim()).filter(Boolean);
        const isAuto = crState.createMode === 'auto';
        crState.runningAI = isAuto;
        if (isAuto) render();
        try {
          const url = isAuto ? '/api/codereview/reviews/run' : '/api/codereview/reviews';
          const isPasteOnly = !!(d.diff && d.diff.trim());
          const pickedRepo = !isPasteOnly ? crState.repos.find(r => r.localPath === crState.selectedRepoPath) : null;
          const payload = {
            projectId: isPasteOnly ? currentProjectId() : ((pickedRepo && pickedRepo.projectId) || currentProjectId()),
            issueId: d.issueId || '',
            runId: d.runId || '',
            title: (d.title || '').trim() || '最新代码改动审查',
            writer: d.writer || 'developer',
            reviewer: d.reviewer,
            model: d.model || '',
            repoPath: isPasteOnly ? '' : crState.selectedRepoPath,
            baseRef: !isPasteOnly && crState.gitRefs.isGit ? d.baseRef : '',
            headRef: !isPasteOnly && crState.gitRefs.isGit ? d.headRef : '',
            diff: d.diff,
          };
          if (isAuto) {
            payload.async = true;
          } else {
            payload.blocking = lines(d.blocking);
            payload.advisory = lines(d.advisory);
          }
          const resp = await reqJSON(url, {
            method: 'POST',
            body: JSON.stringify(payload),
          });
          let created = resp;
          if (isAuto && resp && resp.jobId) {
            crState.activeJob = resp;
            render();
            while (true) {
              await new Promise(resolve => setTimeout(resolve, 2000));
              const st = await reqJSON('/api/codereview/jobs/' + encodeURIComponent(resp.jobId));
              crState.activeJob = st;
              if (st.status === 'succeeded' && st.review) {
                created = st.review;
                break;
              }
              if (st.status === 'failed') {
                throw new Error(st.error || 'AI 审查执行失败');
              }
              render();
            }
          }
          notify('审查完成（' + created.verdict + '），共 ' + created.totalParts + ' 批');
          resetDraft();
          crState.activeJob = null;
          crState.showCreate = false;
          crState.selectedId = created.id;
          await loadCodeReviewView();
        } catch (err) {
          crState.submitError = err.message;
          crState.activeJob = null;
          notify(err.message);
        } finally {
          crState.runningAI = false;
          render();
        }
      });
    }

    const handleExportPatch = async e => {
      const btn = e.currentTarget;
      const rev = crState.detail && crState.detail.review;
      if (!rev) return;
      btn.disabled = true;
      try {
        const res = await fetch('/api/codereview/reviews/' + encodeURIComponent(rev.id) + '/patch', { credentials: 'same-origin' });
        if (!res.ok) {
          const errBody = await res.json().catch(() => ({}));
          notify('⛔ ' + (errBody.error || ('导出 Patch 失败: HTTP ' + res.status)));
          if (errBody.stale) await selectReview(rev.id);
          return;
        }
        const blob = await res.blob();
        const url = URL.createObjectURL(blob);
        const a = document.createElement('a');
        a.href = url;
        a.download = 'webuddy-review-' + rev.id + '.patch';
        document.body.appendChild(a);
        a.click();
        a.remove();
        setTimeout(() => URL.revokeObjectURL(url), 1000);
      } catch (err) {
        notify('⛔ ' + (err.message || '导出 Patch 失败'));
      } finally {
        btn.disabled = false;
      }
    };
    root.querySelectorAll('#wbCrExportPatch, [data-cr-action="export-patch"]').forEach(btn => {
      btn.addEventListener('click', handleExportPatch);
    });

    const handleMergePR = async e => {
      const btn = e.currentTarget;
      const rev = crState.detail && crState.detail.review;
      if (!rev) return;
      const okMerge = typeof window.afConfirm === 'function'
        ? await window.afConfirm({ title: '合并 PR 确认', message: '确认将此合并申请（PR）合入主分支，并完结本次需求吗？', danger: true, confirmText: '确认合并' })
        : window.confirm('确认将此合并申请（PR）合入主分支，并完结本次需求吗？');
      if (!okMerge) return;
      const srcBranch = (crState.linkedRun && crState.linkedRun.repository && crState.linkedRun.repository.workBranch) || '';
      btn.disabled = true;
      const origText = btn.textContent;
      btn.textContent = '合并中…';
      try {
        const res = await reqJSON('/api/codereview/reviews/' + encodeURIComponent(rev.id) + '/merge-pr', {
          method: 'POST',
          body: JSON.stringify({ sourceBranch: srcBranch, title: rev.title }),
        });
        notify('✅ ' + (res.message || 'PR 已合并并完结本次需求'));
        await loadCodeReviewView();
      } catch (err) {
        notify('⛔ ' + (err.message || '合并 PR 失败'));
      } finally {
        btn.disabled = false;
        btn.textContent = origText;
      }
    };
    root.querySelectorAll('#wbCrMergePR, [data-cr-action="merge"]').forEach(btn => {
      btn.addEventListener('click', handleMergePR);
    });

    const handleDeliverPR = async e => {
      const btn = e.currentTarget;
      const rev = crState.detail && crState.detail.review;
      if (!rev) return;
      const srcBranch = (crState.linkedRun && crState.linkedRun.repository && crState.linkedRun.repository.workBranch) || '';
      btn.disabled = true;
      const origText = btn.textContent;
      btn.textContent = '提交中…';
      try {
        let res;
        try {
          res = await reqJSON('/api/codereview/reviews/' + encodeURIComponent(rev.id) + '/deliver-pr', {
            method: 'POST',
            body: JSON.stringify({ sourceBranch: srcBranch, title: rev.title }),
          });
        } catch (firstErr) {
          if (!srcBranch && String(firstErr.message || '').includes('源分支名')) {
            const manualBranch = typeof window.afPrompt === 'function'
              ? await window.afPrompt({ title: '填写源分支名', message: '请输入要提交 PR 的源分支名（例如 feature/fix-1）：', placeholder: 'feature/fix-1' })
              : window.prompt('请输入要提交 PR 的源分支名（例如 feature/fix-1）：', '');
            if (!manualBranch || !manualBranch.trim()) throw firstErr;
            res = await reqJSON('/api/codereview/reviews/' + encodeURIComponent(rev.id) + '/deliver-pr', {
              method: 'POST',
              body: JSON.stringify({ sourceBranch: manualBranch.trim(), title: rev.title }),
            });
          } else {
            throw firstErr;
          }
        }
        if (res.mode === 'pr_created') {
          const url = (res.mr && res.mr.url) || res.deliveredPr || '';
          notify('✅ ' + (res.message || 'PR/MR 已创建') + (url ? '：' + url : ''));
          if (url && url.startsWith('http')) window.open(url, '_blank', 'noopener,noreferrer');
          await loadCodeReviewView();
        } else if (res.mode === 'patch_only') {
          notify('📦 ' + (res.message || '本地仓库已切换为交付 Patch 下载'));
          if (res.patchUrl) {
            const a = document.createElement('a');
            a.href = res.patchUrl;
            a.download = '';
            document.body.appendChild(a);
            a.click();
            a.remove();
          }
        }
      } catch (err) {
        notify('⛔ ' + (err.message || '发起 PR/MR 失败'));
        const fb = root.querySelector('#wbFeedbackForm');
        if (fb && String(err.message || '').includes('人工复核')) {
          fb.scrollIntoView({ behavior: 'smooth', block: 'start' });
        }
      } finally {
        btn.disabled = false;
        btn.textContent = origText;
      }
    };
    root.querySelectorAll('#wbCrDeliverPR, [data-cr-action="deliver"]').forEach(btn => {
      btn.addEventListener('click', handleDeliverPR);
    });

    root.querySelector('#wbCrCopyFixGuide')?.addEventListener('click', () => {
      const r = crState.detail && crState.detail.review;
      if (!r) return;
      const lines = [];
      if ((r.blocking || []).length) {
        lines.push('## 阻断问题 (' + r.blocking.length + ')');
        r.blocking.forEach((b, i) => lines.push((i + 1) + '. ' + b));
      }
      if (r.guide) {
        lines.push('\n## 修复建议\n' + r.guide);
      }
      if (lines.length && navigator.clipboard) {
        navigator.clipboard.writeText(lines.join('\n')).then(() => notify('已复制修复清单，可直接发给 AI 工作台修复')).catch(() => {});
      }
    });
    root.querySelector('#wbCrJumpFeedback')?.addEventListener('click', () => {
      const el = root.querySelector('#wbFeedbackForm');
      if (el) el.scrollIntoView({ behavior: 'smooth', block: 'start' });
    });

    root.querySelector('#wbCrCopyBindingFp')?.addEventListener('click', e => {
      const fp = e.currentTarget.dataset.fp || '';
      if (fp && navigator.clipboard) {
        navigator.clipboard.writeText(fp).then(() => notify('已复制复核凭证指纹 ' + fp.slice(0, 12))).catch(() => {});
      }
    });
    root.querySelectorAll('.wb-cr-reason-pill').forEach(btn => {
      btn.addEventListener('click', () => {
        const ta = root.querySelector('#wbCrFeedbackNote');
        if (ta) {
          ta.value = btn.dataset.reason || '';
          ta.dispatchEvent(new Event('input', { bubbles: true }));
          ta.focus();
        }
      });
    });

    const fbForm = root.querySelector('#wbFeedbackForm');
    const handlePublishSharedKB = async () => {
      if (!crState.detail || !crState.detail.review) return;
      const rev = crState.detail.review;
      const blockingText = (rev.blocking || []).map((b, i) => `${i + 1}. ${b}`).join('\n');
      const uncoveredText = (rev.uncovered || []).map((u, i) => `- ${u}`).join('\n');
      let bodyText = blockingText;
      if (!bodyText) {
        if (rev.verdict === 'pass' && rev.complete) {
          bodyText = `审查通过（共 ${rev.totalParts} 批 Diff 全量覆盖，Base: ${rev.baseCommit || '-'}）。`;
        } else {
          const statusLabel = rev.verdict === 'fail' ? '阻断未通过' : '待核实 / 未完全覆盖';
          bodyText = `审查结论：${statusLabel}（共 ${rev.totalParts} 批，Base: ${rev.baseCommit || '-'}）。` + (uncoveredText ? `\n\n未覆盖/异常说明：\n${uncoveredText}` : '');
        }
      }
      try {
        await reqJSON('/api/webuddy/kb/shared', {
          method: 'POST',
          body: JSON.stringify({
            title: `代码审查沉淀：${rev.title}`,
            summary: `结论: ${rev.verdict} · Writer(${rev.writer}) / Reviewer(${rev.reviewer}) · 阻断项 ${(rev.blocking || []).length} 个`,
            content: bodyText,
            sourceType: 'code_review',
            sourceProjectId: rev.projectId || '',
            commit: rev.baseCommit || '',
            tags: ['代码审查', rev.verdict || 'review'],
          }),
        });
        notify('✅ 已沉淀至当前租户「团队共享知识库」，AI 对话与团队成员均可检索');
      } catch (err) {
        notify(err.message || '沉淀失败');
      }
    };
    root.querySelectorAll('#wbCrPublishSharedKB, [data-cr-action="publish-shared-kb"]').forEach(btn => {
      btn.addEventListener('click', handlePublishSharedKB);
    });
    root.querySelectorAll('[data-cr-action="copy-evidence-md"]').forEach(btn => {
      btn.addEventListener('click', async () => {
        const rev = crState.detail && crState.detail.review;
        if (!rev) return;
        try {
          const card = await reqJSON('/api/codereview/reviews/' + encodeURIComponent(rev.id) + '/evidence-card');
          await navigator.clipboard?.writeText(card.markdown || '');
          notify('📋 已复制 PR 审查证据卡 Markdown');
        } catch (err) {
          notify(err.message || '复制 PR 审查证据卡失败');
        }
      });
    });
    root.querySelectorAll('[data-cr-action="publish-pr-comment"]').forEach(btn => {
      btn.addEventListener('click', async () => {
        const rev = crState.detail && crState.detail.review;
        if (!rev) return;
        const deliv = crState.detail && crState.detail.delivery;
        let defaultUrl = (deliv && deliv.deliveredPr) || rev.deliveredPr || '';
        if (!String(defaultUrl).startsWith('https://github.com/')) {
          try {
            const card = await reqJSON('/api/codereview/reviews/' + encodeURIComponent(rev.id) + '/evidence-card');
            if (card && card.prUrl) defaultUrl = card.prUrl;
          } catch (_) {}
        }
        const prUrl = String(defaultUrl).startsWith('https://github.com/')
          ? defaultUrl
          : (typeof window.afPrompt === 'function'
            ? await window.afPrompt({ title: '回写 GitHub PR 评论', message: '请输入要回写的 GitHub PR 地址（如 https://github.com/owner/repo/pull/12）：', placeholder: 'https://github.com/owner/repo/pull/12' })
            : window.prompt('请输入要回写的 GitHub PR 地址（如 https://github.com/owner/repo/pull/12）：', ''));
        if (!prUrl || !prUrl.trim()) return;
        try {
          const resp = await reqJSON('/api/codereview/reviews/' + encodeURIComponent(rev.id) + '/publish-pr-comment', {
            method: 'POST',
            body: JSON.stringify({ prUrl: prUrl.trim() }),
          });
          notify('✅ 审查结论与证据卡已回写至 PR 评论！' + (resp.commentUrl ? ' ' + resp.commentUrl : ''));
        } catch (err) {
          notify('回写 PR 评论失败：' + err.message);
        }
      });
    });
    root.querySelectorAll('[data-cr-action="bind-remote"]').forEach(btn => {
      btn.addEventListener('click', () => {
        if (typeof window.switchView === 'function') {
          window.switchView('projects');
          notify('请在「项目与仓库」中绑定 GitHub / Gitea / 工蜂远端地址，完成后即可一键提交并合并 PR');
        }
      });
    });
    if (fbForm && crState.detail && crState.detail.snapshot) {
      const reviewOpenedAt = Date.now();
      let clickedDecision = 'approve';
      const curRev = crState.detail.review || {};
      const curSnap = crState.detail.snapshot || {};
      const judgeUid = (window.state && window.state.currentUser && (window.state.currentUser.id || window.state.currentUser.loginName || window.state.currentUser.email)) || 'anon';
      const judgeSnapHash = String(curSnap.binding || curSnap.diffSha || curSnap.hash || curRev.diffSha || curRev.baseCommit || 'v0');
      const judgeDraftKey = 'webuddy.cr.judgeDraft.' + judgeUid + '.' + (currentProjectId() || '__all__') + '.' + String(curRev.id || '') + '.' + judgeSnapHash;
      const saveJudgeDraft = () => {
        try {
          const findingsMap = {};
          fbForm.querySelectorAll('[data-finding-id]').forEach(card => {
            const fid = card.dataset.findingId;
            if (!fid) return;
            findingsMap[fid] = {
              verdict: card.querySelector('.wb-finding-verdict')?.value || 'unassessed',
              reason: card.querySelector('.wb-finding-reason')?.value || '',
            };
          });
          const payload = {
            findings: findingsMap,
            note: fbForm.querySelector('#wbCrFeedbackNote')?.value || '',
            missed: fbForm.querySelector('#wbCrMissedInput')?.value || '',
            minutes: fbForm.querySelector('input[name="minutes"]')?.value || '',
          };
          sessionStorage.setItem(judgeDraftKey, JSON.stringify(payload));
        } catch (_) {}
      };
      const clearJudgeDraft = () => {
        try { sessionStorage.removeItem(judgeDraftKey); } catch (_) {}
      };
      const syncApproveBtnLabel = () => {
        const approveBtn = root.querySelector('#wbCrApproveSubmitBtn');
        if (!approveBtn) return;
        let unresolved = 0;
        fbForm.querySelectorAll('[data-finding-id]').forEach(card => {
          if (String(card.dataset.findingId || '').startsWith('blocking:')) {
            const v = card.querySelector('.wb-finding-verdict')?.value;
            if (v !== 'false_positive') unresolved++;
          }
        });
        approveBtn.textContent = unresolved > 0 ? ('先处理 ' + unresolved + ' 个阻断项') : '✅ 通过并签收';
      };
      // Restore snapshot-bound judgment draft (survives refresh & floating AutoTest reload without leaking across snapshots)
      try {
        const rawDraft = sessionStorage.getItem(judgeDraftKey);
        if (rawDraft) {
          const parsed = JSON.parse(rawDraft);
          if (parsed && typeof parsed === 'object') {
            if (parsed.findings && typeof parsed.findings === 'object') {
              fbForm.querySelectorAll('[data-finding-id]').forEach(card => {
                const saved = parsed.findings[card.dataset.findingId];
                if (!saved) return;
                const sel = card.querySelector('.wb-finding-verdict');
                const inp = card.querySelector('.wb-finding-reason');
                if (sel && saved.verdict) sel.value = saved.verdict;
                if (inp && typeof saved.reason === 'string') inp.value = saved.reason;
              });
            }
            const noteEl = fbForm.querySelector('#wbCrFeedbackNote');
            if (noteEl && typeof parsed.note === 'string' && parsed.note) noteEl.value = parsed.note;
            const missedEl = fbForm.querySelector('#wbCrMissedInput');
            if (missedEl && typeof parsed.missed === 'string' && parsed.missed) {
              missedEl.value = parsed.missed;
              const wrap = root.querySelector('#wbCrMissedWrap');
              if (wrap) wrap.style.display = 'block';
            }
            const minEl = fbForm.querySelector('input[name="minutes"]');
            if (minEl && typeof parsed.minutes === 'string' && parsed.minutes) minEl.value = parsed.minutes;
          }
        }
      } catch (_) {}
      syncApproveBtnLabel();
      fbForm.addEventListener('input', saveJudgeDraft);
      fbForm.addEventListener('change', saveJudgeDraft);
      fbForm.querySelectorAll('.wb-finding-verdict').forEach(sel => sel.addEventListener('change', syncApproveBtnLabel));
      root.querySelector('#wbCrMarkAllFPBtn')?.addEventListener('click', async () => {
        const reason = typeof window.afPrompt === 'function'
          ? await window.afPrompt({ title: '批量标记误报', message: '请输入将这些阻断项判定为误报的一句话理由：', defaultValue: '结合业务上下文核对，确认均为误报' })
          : window.prompt('请输入将这些阻断项判定为误报的一句话理由：', '结合业务上下文核对，确认均为误报');
        if (reason === null) return;
        const cleanReason = String(reason).trim() || '结合业务上下文核对，确认均为误报';
        fbForm.querySelectorAll('[data-finding-id]').forEach(card => {
          if (String(card.dataset.findingId || '').startsWith('blocking:')) {
            const sel = card.querySelector('.wb-finding-verdict');
            const inp = card.querySelector('.wb-finding-reason');
            if (sel) sel.value = 'false_positive';
            if (inp) inp.value = cleanReason;
          }
        });
        syncApproveBtnLabel();
        saveJudgeDraft();
        notify('✓ 已将全部阻断项标为误报，现在直接点「✅ 通过并签收」即可');
      });
      root.querySelector('#wbCrToggleMissedBtn')?.addEventListener('click', () => {
        const wrap = root.querySelector('#wbCrMissedWrap');
        if (!wrap) return;
        const nextShow = wrap.style.display === 'none';
        wrap.style.display = nextShow ? 'block' : 'none';
        if (nextShow) wrap.querySelector('textarea')?.focus();
      });
      fbForm.querySelectorAll('button[type="submit"][data-decision]').forEach(btn => {
        btn.addEventListener('click', () => {
          clickedDecision = btn.dataset.decision || 'approve';
          const decInput = fbForm.querySelector('#wbCrDecisionInput');
          if (decInput) decInput.value = clickedDecision;
        });
      });
      fbForm.addEventListener('submit', async e => {
        e.preventDefault();
        const fd = new FormData(fbForm);
        const submitterDec = (e.submitter && e.submitter.dataset && e.submitter.dataset.decision) || clickedDecision || String(fd.get('decision') || 'approve');
        if (submitterDec === 'approve') {
          let firstUnresolved = null;
          fbForm.querySelectorAll('[data-finding-id]').forEach(card => {
            if (!firstUnresolved && String(card.dataset.findingId || '').startsWith('blocking:')) {
              const v = card.querySelector('.wb-finding-verdict')?.value;
              if (v !== 'false_positive') firstUnresolved = card;
            }
          });
          if (firstUnresolved) {
            const det = root.querySelector('#wbCrFindingDetails');
            if (det) det.open = true;
            firstUnresolved.scrollIntoView({ behavior: 'smooth', block: 'center' });
            notify('请先处理未决的阻断项（可点「✓ 全部阻断项判为误报」或选择「↩️ 打回修改」）');
            return;
          }
        }
        const findings = [];
        fbForm.querySelectorAll('[data-finding-id]').forEach(card => {
          const verdict = card.querySelector('.wb-finding-verdict').value;
          let reason = String(card.querySelector('.wb-finding-reason').value || '').trim();
          if (verdict !== 'unassessed' && !reason) {
            reason = verdict === 'valid' ? '人工核对确认有效' : '结合业务上下文确认为误报';
          }
          findings.push({ id: card.dataset.findingId, verdict, reason });
        });
        const missed = String(fd.get('missed') || '').split('\n').map(x => x.trim()).filter(Boolean);
        let minutesVal = parseInt(fd.get('minutes'), 10);
        if (Number.isNaN(minutesVal) || minutesVal < 0) {
          minutesVal = Math.max(1, Math.round((Date.now() - reviewOpenedAt) / 60000));
        }
        let noteVal = String(fd.get('note') || '').trim();
        if (!noteVal) {
          if (submitterDec === 'request_changes') {
            if (missed.length > 0) {
              noteVal = '人工复核发现遗漏问题，打回修改：' + missed[0];
            } else if (findings.some(f => f.verdict === 'valid')) {
              noteVal = '人工复核确认阻断项有效，打回修改后重新发起复审。';
            } else {
              const wrap = root.querySelector('#wbCrMissedWrap');
              if (wrap) wrap.style.display = 'block';
              fbForm.querySelector('#wbCrFeedbackNote')?.focus();
              notify('请简要填写一句打回原因，或补充一条遗漏问题后再点「↩️ 打回修改」');
              return;
            }
          } else if (submitterDec === 'comment') {
            fbForm.querySelector('#wbCrFeedbackNote')?.focus();
            notify('请填写备注内容');
            return;
          } else {
            noteVal = '已通过站内代码审查工作台完成人工核对，确认无阻断风险，签收通过。';
          }
        }
        try {
          await reqJSON('/api/codereview/reviews/' + encodeURIComponent(crState.selectedId) + '/feedback', {
            method: 'POST',
            body: JSON.stringify({
              requestId: 'ui-' + Date.now() + '-' + Math.random().toString(36).slice(2, 8),
              binding: crState.detail.snapshot.binding,
              decision: submitterDec,
              minutes: minutesVal,
              findings,
              missed,
              note: noteVal,
            }),
          });
          clearJudgeDraft();
          crState.flashDecisionBanner = true;
          await loadCodeReviewView();
          if (submitterDec === 'request_changes') {
            notify('↩️ 已打回修改：交付门禁已锁定，返工清单已同步至工单与 MCP v2');
          } else if (submitterDec === 'comment') {
            notify('💬 备注已记录（不影响签收状态）');
          } else {
            const latestDetail = crState.detail || {};
            const lr = latestDetail.review || {};
            const ld = latestDetail.delivery || null;
            const lStale = !!latestDetail.stale || !!lr.stale;
            const lUncovered = !lr.complete || (lr.uncovered || []).length > 0;
            const lReqPeer = !!latestDetail.peerReviewRequired;
            const lSolo = ld ? !!ld.soloMode : !lReqPeer;
            const lLogin = String((window.state && window.state.currentUser && window.state.currentUser.loginName) || '').toLowerCase();
            const lFbs = latestDetail.feedback || [];
            const lHasPeer = lFbs.some(fb => {
              if (!fb.current) return false;
              const d = String(fb.decision || 'approve').toLowerCase();
              if (d !== 'approve') return false;
              if (!lReqPeer) return true;
              const a = String(fb.actor || '').toLowerCase();
              return a && a !== String(lr.writer || '').toLowerCase() && a !== String(lr.createdBy || '').toLowerCase();
            });
            const lCanDeliver = ld ? !!ld.gatePassed : Boolean(!lr.mergedAt && !lStale && !lr.supersededBy && !lUncovered && lr.verdict === 'pass' && lHasPeer && (lr.blocking || []).length === 0);
            if (lCanDeliver) {
              const modeAction = (ld && ld.deliveryMode === 'remote_pr') ? '提交并合并 PR' : '下载已签收 Patch';
              notify('✅ 复核签收通过！交付门禁已解锁，可直接' + modeAction);
            } else if (lUncovered || lr.verdict === 'unknown') {
              notify('✓ 已记录你的复核意见；当前审查存在未覆盖批次，请点「🔄 补齐完整审查」后再放行');
            } else if (lReqPeer && !lSolo && !lHasPeer && lLogin && (lLogin === String(lr.writer || '').toLowerCase() || lLogin === String(lr.createdBy || '').toLowerCase())) {
              notify('✓ 已记录作者自查；团队模式下需其他成员独立复核后解锁合并交付');
            } else {
              notify('✅ 人工复核签收已记录');
            }
          }
        } catch (err) {
          if (String(err.message || '').includes('阻断项') || String(err.message || '').includes('遗漏')) {
            const det = root.querySelector('#wbCrFindingDetails');
            if (det) det.open = true;
          }
          notify(err.message);
        }
      });
    }
    if (crState.flashDecisionBanner) {
      crState.flashDecisionBanner = false;
      const latestDetail = crState.detail || {};
      const unlocked = !!(latestDetail.delivery && latestDetail.delivery.gatePassed);
      const focusEl = unlocked
        ? (root.querySelector('#wbCrDeliveryPanel') || root.querySelector('#wbCrDecisionBanner'))
        : root.querySelector('#wbCrDecisionBanner');
      if (focusEl) {
        focusEl.classList.add('wb-cr-banner-flash');
        focusEl.scrollIntoView({ behavior: 'smooth', block: 'center' });
      }
    }
  }

  window.loadCodeReviewView = loadCodeReviewView;
  window.openWebuddyCodeReview = async function (reviewId) {
    crState.selectedId = reviewId || '';
    crState.showCreate = false;
    if (typeof window.switchView === 'function') window.switchView('codereview');
    else await loadCodeReviewView();
  };
  window.openNewWebuddyCodeReview = async function (opts) {
    const o = opts || {};
    const d = activeDraft();
    if (o.issueId !== undefined) d.issueId = o.issueId || '';
    if (o.runId !== undefined) d.runId = o.runId || '';
    if (o.title) d.title = o.title;
    crState.showCreate = true;
    crState.submitError = '';
    if (typeof window.switchView === 'function') window.switchView('codereview');
    else await loadCodeReviewView();
  };
})();
