/* Webuddy v2 Knowledge Base & Code Graph Workbench */
(function () {
  function ic(name, size) {
    return typeof window !== 'undefined' && typeof window.wbIcon === 'function' ? window.wbIcon(name, size || 13) : '';
  }
  const KB_VIEW_PREFS_KEY = 'webuddy.kb.viewPrefs';
  const KB_ALL_VIEWS = [
    { id: 'docs', label: '项目知识空间', simpleLabel: '项目知识空间' },
    { id: 'blueprint', label: '看架构', simpleLabel: '资料总览' },
    { id: 'statecharts', label: '业务状态与数据流', simpleLabel: '业务状态与数据流' },
    { id: 'impact', label: '查改动影响', simpleLabel: '查改动影响' },
    { id: 'chain', label: '问业务链路', simpleLabel: '问资料 / 查链路' },
    { id: 'shared', label: '团队共享资料', simpleLabel: '团队共享资料' },
    { id: 'er', label: '数据 ER 图', simpleLabel: '数据 ER 图' },
    { id: 'flows', label: '业务流程列表', simpleLabel: '业务流程列表' },
    { id: 'tables', label: '数据表清单', simpleLabel: '数据表清单' },
    { id: 'questions', label: '待澄清问题', simpleLabel: '待澄清问题' },
    { id: 'evidence', label: '源码行号核验', simpleLabel: '源码行号核验' },
    { id: 'taste', label: '品味图谱', simpleLabel: '品味图谱' },
  ];
  const KB_VALID_VIEW_IDS = new Set(KB_ALL_VIEWS.map(v => v.id));
  const KB_DEFAULT_VIEW_PREFS = {
    pinned: ['docs', 'blueprint', 'statecharts', 'impact', 'chain', 'shared', 'taste'],
    defaultTab: 'docs',
  };

  function readKbViewPrefs() {
    const def = { pinned: KB_DEFAULT_VIEW_PREFS.pinned.slice(), defaultTab: KB_DEFAULT_VIEW_PREFS.defaultTab };
    try {
      const raw = JSON.parse(localStorage.getItem(KB_VIEW_PREFS_KEY) || 'null');
      if (!raw || typeof raw !== 'object') return def;
      const pinned = Array.isArray(raw.pinned)
        ? raw.pinned.filter((id, idx, arr) => KB_VALID_VIEW_IDS.has(id) && arr.indexOf(id) === idx)
        : def.pinned;
      const defaultTab = KB_VALID_VIEW_IDS.has(raw.defaultTab) ? raw.defaultTab : def.defaultTab;
      return {
        pinned: pinned.length ? pinned : def.pinned,
        defaultTab,
      };
    } catch (_) {
      return def;
    }
  }

  function writeKbViewPrefs(prefs) {
    try {
      const validPinned = Array.isArray(prefs?.pinned)
        ? prefs.pinned.filter((id, idx, arr) => KB_VALID_VIEW_IDS.has(id) && arr.indexOf(id) === idx)
        : KB_DEFAULT_VIEW_PREFS.pinned.slice();
      const defaultTab = KB_VALID_VIEW_IDS.has(prefs?.defaultTab) ? prefs.defaultTab : KB_DEFAULT_VIEW_PREFS.defaultTab;
      localStorage.setItem(KB_VIEW_PREFS_KEY, JSON.stringify({
        pinned: validPinned.length ? validPinned : KB_DEFAULT_VIEW_PREFS.pinned.slice(),
        defaultTab,
      }));
    } catch (_) {}
  }

  const kbState = {
    repos: [],
    repoPath: localStorage.getItem('webuddy.kb.repoPath') || '',
    tab: (function () {
      try {
        const s = sessionStorage.getItem('webuddy.kb.tab');
        if (s && KB_VALID_VIEW_IDS.has(s)) return s;
      } catch (_) {}
      return readKbViewPrefs().defaultTab || 'docs';
    })(), // docs | blueprint | statecharts | impact | chain | shared | er | flows | tables | questions | evidence
    _initializedTab: false,
    showViewPrefs: false,
    projectKnowledge: { projectId: '', loading: false, error: '', data: null, previewId: '' },
    overview: null,
    statecharts: null,
    searchQuery: '',
    searchHits: null,
    docScopeFilter: 'all',
    docStatusFilter: 'all',
    docQuickFilter: '',
    selectedDoc: null,
    docHistory: [],
    docRawMode: false,
    docContent: null,
    docInlinePin: null,
    chainQuery: '',
    chainLoading: false,
    chainResult: null,
    impactTarget: '',
    impactDepth: 3,
    impactLoading: false,
    impactResult: null,
    questions: null,
    questionsLoading: false,
    newQuestionText: '',
    newQuestionPages: '',
    evidenceRef: '',
    evidenceResult: null,
    scanning: false,
    picking: false,
    reqSeq: 0,
  };

  function cleanPlainAI(text) {
    return String(text || '')
      .replace(/\*\*([^*]+)\*\*/g, '$1')
      .replace(/`([^`]+)`/g, '$1')
      .trim();
  }

  function friendlyModelLabel(model) {
    const m = String(model || '');
    if (!m) return 'AI 助手';
    if (m.includes(':free') || m.includes('openrouter')) return '免费 AI 助手';
    return 'AI 助手';
  }

  function esc(v) {
    return String(v == null ? '' : v)
      .replace(/&/g, '&amp;')
      .replace(/</g, '&lt;')
      .replace(/>/g, '&gt;')
      .replace(/"/g, '&quot;');
  }

  async function reqJSON(url, opts) {
    const reqOpts = Object.assign({ headers: { 'Content-Type': 'application/json' } }, opts);
    const method = String(reqOpts.method || 'GET').toUpperCase();
    let res;
    try {
      res = await fetch(url, reqOpts);
    } catch (err) {
      // Only auto-retry idempotent GET reads on transient proxy/HTTP3 socket resets
      if (method !== 'GET') throw err;
      await new Promise(r => setTimeout(r, 400));
      res = await fetch(url, reqOpts);
    }
    const data = await res.json().catch(() => ({}));
    if (!res.ok) throw new Error(data.error || ('请求失败: ' + res.status));
    return data;
  }

  function notify(msg) {
    if (typeof window.toast === 'function') window.toast(msg);
    else console.log('[webuddy-kb]', msg);
  }

  async function pickAndImportLocalRepo() {
    kbState.picking = true;
    render();
    try {
      const picked = await reqJSON('/api/webuddy/kb/pick-folder', { method: 'POST', body: '{}' });
      if (picked.cancelled || !picked.path) return;
      const imported = await reqJSON('/api/webuddy/kb/import-local', {
        method: 'POST',
        body: JSON.stringify({ localPath: picked.path, name: picked.name }),
      });
      const r = imported.repo;
      if (r && r.localPath) {
        kbState.repoPath = r.localPath;
        localStorage.setItem('webuddy.kb.repoPath', kbState.repoPath);
        notify((imported.reused ? '已切换到本地项目：' : '已导入本地项目：') + r.projectName);
        if (typeof window.reloadShellProjects === 'function') {
          try { await window.reloadShellProjects(); } catch (_) {}
        }
        await loadKnowledgeBaseView();
      }
    } catch (err) {
      notify(err.message);
    } finally {
      kbState.picking = false;
      render();
    }
  }

  function activeProjectId() {
    const selectedRepo = kbState.repos.find(r => r.localPath === kbState.repoPath);
    return (selectedRepo && selectedRepo.projectId) || (window.state && window.state.projectFilter) || '';
  }

  async function loadProjectKnowledge(pid, force) {
    const projectId = String(pid || activeProjectId() || '').trim();
    if (!projectId) {
      kbState.projectKnowledge = { projectId: '', loading: false, error: '', data: null, previewId: '' };
      return;
    }
    if (!force && kbState.projectKnowledge.loading && kbState.projectKnowledge.projectId === projectId) return;
    if (!force && kbState.projectKnowledge.data && kbState.projectKnowledge.projectId === projectId) return;
    const prevPreview = kbState.projectKnowledge.projectId === projectId ? kbState.projectKnowledge.previewId : '';
    kbState.projectKnowledge = { projectId, loading: true, error: '', data: kbState.projectKnowledge.projectId === projectId ? kbState.projectKnowledge.data : null, previewId: prevPreview };
    render();
    try {
      const data = await reqJSON('/api/webuddy/kb/project-knowledge?projectId=' + encodeURIComponent(projectId));
      if (kbState.projectKnowledge.projectId !== projectId) return;
      kbState.projectKnowledge = { projectId, loading: false, error: '', data, previewId: prevPreview };
    } catch (err) {
      if (kbState.projectKnowledge.projectId !== projectId) return;
      kbState.projectKnowledge = { projectId, loading: false, error: (err && err.message) || '加载项目经验与规则失败', data: null, previewId: '' };
    }
    render();
  }

  async function loadKnowledgeBaseView() {
    const root = document.getElementById('knowledgebaseRoot');
    if (!root) return;
    if (!kbState._initializedTab) {
      kbState._initializedTab = true;
      let sessionTab = '';
      try { sessionTab = sessionStorage.getItem('webuddy.kb.tab') || ''; } catch (_) {}
      kbState.tab = (sessionTab && KB_VALID_VIEW_IDS.has(sessionTab)) ? sessionTab : (readKbViewPrefs().defaultTab || 'docs');
    }
    if (!root.innerHTML.trim()) {
      root.innerHTML = '<div class="wb-page"><div class="wb-header"><div><h1>知识库</h1><p class="wb-subtitle">正在加载项目知识图谱…</p></div></div></div>';
    }
    kbState.reqSeq = (kbState.reqSeq || 0) + 1;
    const mySeq = kbState.reqSeq;
    const expectedPid = (window.state && window.state.projectFilter) || '';
    kbState.repoLoadError = '';
    try {
      const repoData = await reqJSON('/api/webuddy/kb/repos');
      if (mySeq !== kbState.reqSeq || ((window.state && window.state.projectFilter) || '') !== expectedPid) return;
      kbState.repos = repoData.repos || [];
    } catch (err) {
      if (mySeq !== kbState.reqSeq) return;
      kbState.repoLoadError = (err && err.message) || '加载仓库列表失败';
      if (!Array.isArray(kbState.repos)) kbState.repos = [];
      if (kbState.repos.length === 0) {
        if (expectedPid && kbState.tab === 'docs') void loadProjectKnowledge(expectedPid);
        render();
        return;
      }
    }
    if (kbState.repos.length === 0) {
      kbState.repoPath = '';
      kbState.overview = null;
      kbState.statecharts = null;
      kbState.batchRunning = false;
      if (expectedPid && kbState.tab === 'docs') void loadProjectKnowledge(expectedPid);
      render();
      return;
    }
    const activePid = (window.state && window.state.projectFilter) || '';
    const storedPath = localStorage.getItem('webuddy.kb.repoPath') || '';
    if (storedPath && kbState.repos.some(r => r.localPath === storedPath && r.exists && (!activePid || r.projectId === activePid))) {
      kbState.repoPath = storedPath;
    } else if (!kbState.repos.some(r => r.localPath === kbState.repoPath && r.exists && (!activePid || r.projectId === activePid))) {
      kbState.repoPath = '';
    }
    const currentRepo = kbState.repos.find(r => r.localPath === kbState.repoPath && r.exists);
    const matchActive = activePid ? kbState.repos.find(r => r.projectId === activePid && r.exists) : null;
    if (activePid) {
      if (!currentRepo || currentRepo.projectId !== activePid) {
        if (matchActive) {
          kbState.repoPath = matchActive.localPath;
          localStorage.setItem('webuddy.kb.repoPath', kbState.repoPath);
        } else {
          // Project has no bound/ready repository yet — never bleed another project's KB!
          kbState.repoPath = '';
          kbState.overview = null;
          kbState.statecharts = null;
          kbState.batchRunning = false;
          if (kbState.tab === 'docs') void loadProjectKnowledge(activePid);
          render();
          return;
        }
      }
    } else if (!currentRepo && kbState.repos.length > 0) {
      const preferred = kbState.repos.find(r => r.exists && r.hasGraph) || kbState.repos.find(r => r.exists) || kbState.repos[0];
      kbState.repoPath = preferred.localPath;
      localStorage.setItem('webuddy.kb.repoPath', kbState.repoPath);
    }
    if (kbState.lastLoadedRepoPath !== kbState.repoPath) {
      kbState.lastLoadedRepoPath = kbState.repoPath;
      kbState.statecharts = null;
      kbState.searchHits = null;
      kbState.docContent = null;
      kbState.chainResult = null;
      kbState.impactResult = null;
    }
    const selectedPid = activeProjectId();
    try {
      const q = kbState.repoPath ? ('?repoPath=' + encodeURIComponent(kbState.repoPath)) : '';
      const needStatecharts = kbState.tab === 'statecharts';
      const [ov, sc, activeTasks] = await Promise.all([
        reqJSON('/api/webuddy/kb/overview' + q),
        needStatecharts ? reqJSON('/api/webuddy/kb/statecharts' + q).catch(() => ({ charts: [] })) : Promise.resolve(kbState.statecharts),
        reqJSON('/api/webuddy/tasks/active').catch(() => ({ tasks: [] })),
      ]);
      if (mySeq !== kbState.reqSeq || ((window.state && window.state.projectFilter) || '') !== expectedPid) return;
      kbState.overview = ov;
      if (needStatecharts) kbState.statecharts = sc;
      kbState.batchRunning = Boolean((activeTasks.tasks || []).some(t =>
        t && t.kind === 'kb_update' && t.status === 'running' && (!selectedPid || t.projectId === selectedPid)
      ));
    } catch (err) {
      notify(err.message);
    }
    if (kbState.tab === 'docs' && selectedPid) {
      void loadProjectKnowledge(selectedPid);
    } else if (kbState.tab === 'shared' && !kbState.sharedItems) {
      void loadSharedKB();
    } else if (kbState.tab === 'questions' && kbState.questions === null) {
      void loadQuestions();
    }
    render();
  }

  async function scanRepo() {
    if (!kbState.repoPath.trim()) {
      notify('请先输入本地代码仓库路径');
      return;
    }
    kbState.scanning = true;
    render();
    try {
      const rp = kbState.repoPath.trim();
      localStorage.setItem('webuddy.kb.repoPath', rp);
      await reqJSON('/api/webuddy/kb/scan', {
        method: 'POST',
        body: JSON.stringify({ repoPath: rp }),
      });
      kbState.overview = await reqJSON('/api/webuddy/kb/overview?repoPath=' + encodeURIComponent(rp));
      notify('代码图谱扫描完成：发现 ' + (kbState.overview.flowCount || 0) + ' 条业务流程，' + (kbState.overview.tableCount || 0) + ' 张数据表，' + (kbState.overview.sourceFileCount || 0) + ' 个源码文件');
    } catch (err) {
      notify(err.message);
    } finally {
      kbState.scanning = false;
      render();
    }
  }

  async function runSearch() {
    const q = kbState.searchQuery.trim();
    if (!q) {
      kbState.searchHits = null;
      render();
      return;
    }
    kbState.chainQuery = q;
    kbState.tab = 'chain';
    await runChainQuery();
  }

  function resolveRelativePath(basePath, rel) {
    if (!rel) return '';
    if (rel.startsWith('builtin:') || rel.startsWith('.tmh/')) return rel;
    const baseParts = String(basePath || '').split('/');
    baseParts.pop();
    const parts = baseParts.concat(String(rel).split('/'));
    const out = [];
    for (const p of parts) {
      if (!p || p === '.') continue;
      if (p === '..') out.pop();
      else out.push(p);
    }
    return out.join('/');
  }

  async function openDoc(path, pushHistory) {
    if (pushHistory !== false && kbState.selectedDoc && kbState.selectedDoc !== path) {
      kbState.docHistory.push(kbState.selectedDoc);
      if (kbState.docHistory.length > 20) kbState.docHistory.shift();
    }
    kbState.selectedDoc = path;
    kbState.docInlinePin = null;
    try {
      const params = new URLSearchParams({ path });
      if (kbState.repoPath.trim()) params.set('repoPath', kbState.repoPath.trim());
      kbState.docContent = await reqJSON('/api/webuddy/kb/file?' + params.toString());
    } catch (err) {
      notify(err.message);
    }
    render();
  }

  function formatInlineMd(raw, currentPath) {
    let s = esc(raw);
    // Markdown links [label](target)
    s = s.replace(/\[([^\]]+)\]\(([^)]+)\)/g, (_, label, href) => {
      if (/^https?:\/\//i.test(href)) {
        return '<a class="wb-wiki-link" href="' + href + '" target="_blank" rel="noopener">' + label + '</a>';
      }
      const target = resolveRelativePath(currentPath, href);
      return '<a href="#" class="wb-wiki-link" data-wiki-open="' + esc(target) + '">' + label + '</a>';
    });
    // Inline code with optional file:line citation detection
    s = s.replace(/`([^`]+)`/g, (_, code) => {
      if (/^[A-Za-z0-9_./-]+\.[A-Za-z0-9]{1,8}:\d+(?:-\d+)?$/.test(code)) {
        return '<button type="button" class="wb-cite-pill" data-wiki-cite="' + code + '">⌖ ' + code + '</button>';
      }
      return '<code>' + code + '</code>';
    });
    s = s.replace(/\*\*([^*]+)\*\*/g, '<strong>$1</strong>');
    return s;
  }

  function renderWikiMarkdown(content, currentPath) {
    let text = String(content || '').replace(/\r\n/g, '\n');
    let fmHTML = '';
    const fmMatch = text.match(/^---\n([\s\S]*?)\n---\n?/);
    if (fmMatch) {
      text = text.slice(fmMatch[0].length);
      const meta = {};
      fmMatch[1].split('\n').forEach(ln => {
        const idx = ln.indexOf(':');
        if (idx > 0) meta[ln.slice(0, idx).trim()] = ln.slice(idx + 1).trim();
      });
      fmHTML =
        '<div class="wb-md-frontmatter">' +
          '<div class="wb-item-top">' +
            '<strong>' + esc(meta.title || meta.id || currentPath) + '</strong>' +
            '<div class="wb-actions">' +
              (meta.status ? '<span class="wb-badge ' + (meta.status === '已确认' ? 'pass' : 'info') + '">' + esc(meta.status) + '</span>' : '') +
              (meta.updated ? '<span class="wb-meta">更新于 ' + esc(meta.updated) + '</span>' : '') +
            '</div>' +
          '</div>' +
          (meta.summary ? '<div style="font-size:13px">' + esc(meta.summary) + '</div>' : '') +
        '</div>';
    }
    // Strip HTML comments like <!-- tmh:facts:start ... -->
    text = text.replace(/<!--[\s\S]*?-->/g, '');

    const lines = text.split('\n');
    const out = [fmHTML, '<div class="wb-md">'];
    let i = 0;
    while (i < lines.length) {
      const line = lines[i];
      if (/^```/.test(line.trim())) {
        const lang = line.trim().slice(3).trim().toLowerCase();
        i++;
        const buf = [];
        while (i < lines.length && !/^```/.test(lines[i].trim())) {
          buf.push(lines[i]);
          i++;
        }
        i++;
        out.push('<pre class="wb-code" style="margin:10px 0">' + (lang ? '<div class="wb-meta" style="margin-bottom:4px">' + esc(lang) + '</div>' : '') + esc(buf.join('\n')) + '</pre>');
        continue;
      }
      // Table block
      if (line.trim().startsWith('|') && i + 1 < lines.length && /^\|[\s:|-]+\|/.test(lines[i + 1].trim())) {
        const parseRow = r => r.trim().replace(/^\|/, '').replace(/\|$/, '').split('|').map(c => c.trim());
        const headers = parseRow(line);
        i += 2;
        const rows = [];
        while (i < lines.length && lines[i].trim().startsWith('|')) {
          rows.push(parseRow(lines[i]));
          i++;
        }
        out.push(
          '<div style="overflow-x:auto;margin:10px 0"><table class="wb-table"><thead><tr>' +
          headers.map(h => '<th>' + formatInlineMd(h, currentPath) + '</th>').join('') +
          '</tr></thead><tbody>' +
          rows.map(r => '<tr>' + r.map(c => '<td>' + formatInlineMd(c, currentPath) + '</td>').join('') + '</tr>').join('') +
          '</tbody></table></div>'
        );
        continue;
      }
      if (/^###\s+/.test(line)) { out.push('<h3>' + formatInlineMd(line.replace(/^###\s+/, ''), currentPath) + '</h3>'); i++; continue; }
      if (/^##\s+/.test(line)) { out.push('<h2>' + formatInlineMd(line.replace(/^##\s+/, ''), currentPath) + '</h2>'); i++; continue; }
      if (/^#\s+/.test(line)) { out.push('<h1>' + formatInlineMd(line.replace(/^#\s+/, ''), currentPath) + '</h1>'); i++; continue; }
      if (/^>\s?/.test(line)) {
        const qbuf = [];
        while (i < lines.length && /^>\s?/.test(lines[i])) {
          qbuf.push(formatInlineMd(lines[i].replace(/^>\s?/, ''), currentPath));
          i++;
        }
        out.push('<blockquote>' + qbuf.join('<br>') + '</blockquote>');
        continue;
      }
      if (/^[-*]\s+/.test(line)) {
        const lbuf = [];
        while (i < lines.length && /^[-*]\s+/.test(lines[i])) {
          lbuf.push('<li>' + formatInlineMd(lines[i].replace(/^[-*]\s+/, ''), currentPath) + '</li>');
          i++;
        }
        out.push('<ul>' + lbuf.join('') + '</ul>');
        continue;
      }
      if (!line.trim()) { i++; continue; }
      out.push('<p>' + formatInlineMd(line, currentPath) + '</p>');
      i++;
    }
    out.push('</div>');
    return out.join('');
  }

  async function verifyEvidence() {
    if (!kbState.repoPath.trim() || !kbState.evidenceRef.trim()) {
      notify('请输入仓库路径和源码引用（例如 go.mod:1-5）');
      return;
    }
    try {
      kbState.evidenceResult = await reqJSON('/api/webuddy/kb/verify-evidence', {
        method: 'POST',
        body: JSON.stringify({ repoPath: kbState.repoPath.trim(), ref: kbState.evidenceRef.trim() }),
      });
    } catch (err) {
      kbState.evidenceResult = { valid: false, error: err.message };
    }
    render();
  }

  async function runChainQuery() {
    const repo = kbState.repoPath.trim();
    if (!repo || !kbState.chainQuery.trim()) {
      notify('请先选择仓库并输入业务问题或需求描述');
      return;
    }
    const seq = ++kbState.reqSeq;
    kbState.chainLoading = true;
    render();
    try {
      const res = await reqJSON('/api/webuddy/kb/chain', {
        method: 'POST',
        body: JSON.stringify({ repoPath: repo, query: kbState.chainQuery.trim(), flows: 6 }),
      });
      if (seq === kbState.reqSeq && kbState.repoPath.trim() === repo) kbState.chainResult = res;
    } catch (err) {
      if (seq === kbState.reqSeq && kbState.repoPath.trim() === repo) kbState.chainResult = { error: err.message };
    } finally {
      if (seq === kbState.reqSeq) {
        kbState.chainLoading = false;
        render();
      }
    }
  }

  async function runImpactAnalysis() {
    const repo = kbState.repoPath.trim();
    if (!repo || !kbState.impactTarget.trim()) {
      notify('请先选择仓库并输入文件、表名、符号或接口关键词');
      return;
    }
    const seq = ++kbState.reqSeq;
    kbState.impactLoading = true;
    render();
    try {
      const res = await reqJSON('/api/webuddy/kb/impact', {
        method: 'POST',
        body: JSON.stringify({ repoPath: repo, target: kbState.impactTarget.trim(), depth: kbState.impactDepth || 3 }),
      });
      if (seq === kbState.reqSeq && kbState.repoPath.trim() === repo) kbState.impactResult = res;
    } catch (err) {
      if (seq === kbState.reqSeq && kbState.repoPath.trim() === repo) kbState.impactResult = { error: err.message };
    } finally {
      if (seq === kbState.reqSeq) {
        kbState.impactLoading = false;
        render();
      }
    }
  }

  async function loadQuestions() {
    const repo = kbState.repoPath.trim();
    if (!repo) {
      kbState.questions = [];
      return;
    }
    const seq = ++kbState.reqSeq;
    kbState.questionsLoading = true;
    render();
    try {
      const data = await reqJSON('/api/webuddy/kb/questions?repoPath=' + encodeURIComponent(repo));
      if (seq === kbState.reqSeq && kbState.repoPath.trim() === repo) kbState.questions = data.questions || [];
    } catch (err) {
      notify(err.message);
      if (seq === kbState.reqSeq && kbState.repoPath.trim() === repo) kbState.questions = [];
    } finally {
      if (seq === kbState.reqSeq) {
        kbState.questionsLoading = false;
        render();
      }
    }
  }

  async function submitNewQuestion() {
    if (!kbState.repoPath.trim() || !kbState.newQuestionText.trim()) {
      notify('请输入待澄清问题内容');
      return;
    }
    try {
      const data = await reqJSON('/api/webuddy/kb/questions/ask', {
        method: 'POST',
        body: JSON.stringify({
          repoPath: kbState.repoPath.trim(),
          question: kbState.newQuestionText.trim(),
          pages: kbState.newQuestionPages.trim(),
        }),
      });
      kbState.questions = data.questions || [];
      kbState.newQuestionText = '';
      kbState.newQuestionPages = '';
      notify('已记录待澄清问题 #' + (data.id || ''));
    } catch (err) {
      notify(err.message);
    }
    render();
  }

  async function submitAnswerQuestion(num, text) {
    if (!kbState.repoPath.trim() || !num || !String(text || '').trim()) {
      notify('请输入回答内容');
      return;
    }
    try {
      const data = await reqJSON('/api/webuddy/kb/questions/answer', {
        method: 'POST',
        body: JSON.stringify({ repoPath: kbState.repoPath.trim(), num: Number(num), text: String(text).trim() }),
      });
      kbState.questions = data.questions || [];
      notify('已保存问题 #' + num + ' 的人工澄清结论');
    } catch (err) {
      notify(err.message);
    }
    render();
  }

  async function confirmCurrentPage(pageId) {
    if (!kbState.repoPath.trim() || !pageId) return;
    try {
      await reqJSON('/api/webuddy/kb/confirm-page', {
        method: 'POST',
        body: JSON.stringify({ repoPath: kbState.repoPath.trim(), pageId }),
      });
      notify('已人工确认知识页：' + pageId);
      const q = '?repoPath=' + encodeURIComponent(kbState.repoPath.trim());
      kbState.overview = await reqJSON('/api/webuddy/kb/overview' + q).catch(() => kbState.overview);
    } catch (err) {
      notify(err.message);
    }
    render();
  }

  function renderProjectKnowledgePanel() {
    const pid = activeProjectId();
    const pk = kbState.projectKnowledge || {};
    if (!pid) {
      return (
        '<section id="wbProjectKnowledgePanel" class="wb-panel" style="margin-bottom:14px">' +
          '<div class="wb-item-top" style="margin-bottom:6px">' +
            '<h3 style="margin:0;display:inline-flex;align-items:center;gap:6px">' + ic('book-open-check', 15) + ' 本项目已沉淀经验 / 规则</h3>' +
          '</div>' +
          '<div class="wb-empty" style="padding:12px">选择或关联项目后，可在此查看该项目沉淀的经验教训、代码审查规范与绑定规则/技能。</div>' +
        '</section>'
      );
    }

    const d = (pk.projectId === pid && pk.data) ? pk.data : null;
    const experiences = Array.isArray(d?.experiences) ? d.experiences : [];
    const rules = Array.isArray(d?.rules) ? d.rules : [];
    const skills = Array.isArray(d?.skills) ? d.skills : [];
    const conflictsCount = Number(d?.conflictsCount || 0);
    const revisionCount = Number(d?.revisionCount || 0);

    const expTypeLabel = t => ({
      experience: '项目经验',
      sop_lesson: 'SOP 教训',
      code_review: '审查沉淀',
    }[String(t || '').toLowerCase()] || '经验沉淀');
    const expTypeIcon = t => ({
      experience: 'lightbulb',
      sop_lesson: 'compass',
      code_review: 'search',
    }[String(t || '').toLowerCase()] || 'book-open');

    const headerBadges = d
      ? '<span class="wb-badge info">' + experiences.length + ' 条经验</span>' +
        '<span class="wb-badge info">' + rules.length + ' 条规则</span>' +
        '<span class="wb-badge info">' + skills.length + ' 项技能</span>' +
        (revisionCount > 0 ? '<span class="wb-badge unknown">' + ic('history', 11) + ' ' + revisionCount + ' 次修订</span>' : '') +
        (conflictsCount > 0 ? '<span class="wb-badge fail">' + ic('alert-triangle', 11) + ' ' + conflictsCount + ' 处冲突</span>' : '')
      : '';

    let body = '';
    if (pk.loading && !d) {
      body = '<div class="wb-empty" style="padding:12px">正在加载本项目已沉淀经验与规则…</div>';
    } else if (pk.error && !d) {
      body = '<div style="display:flex;align-items:center;justify-content:space-between;gap:8px;padding:8px 0">' +
        '<span class="wb-badge fail">' + ic('alert-triangle', 12) + ' ' + esc(pk.error) + '</span>' +
        '<button type="button" class="button ghost small" id="wbRefreshProjKbBtn">重试</button>' +
      '</div>';
    } else {
      const expHTML = experiences.length === 0
        ? '<div class="wb-empty" style="padding:12px">暂无项目级经验沉淀（可在「团队共享资料」沉淀经验，或在代码核验时一键钉为永久业务底线）。</div>'
        : '<div style="display:grid;gap:8px">' +
            experiences.map(it => {
              const hist = Array.isArray(it.history) ? it.history : [];
              const ver = Number(it.version || 0) || (hist.length + 1);
              const hasRev = ver > 1 || hist.length > 0;
              const isPreview = pk.previewId === it.id;
              return (
                '<div class="wb-finding-card" style="padding:10px 12px;border-color:' + (it.conflict ? 'rgba(239,68,68,0.45)' : 'var(--line,#e2e8f0)') + ';background:var(--panel)">' +
                  '<div class="wb-item-top" style="gap:8px;flex-wrap:wrap">' +
                    '<div style="display:flex;align-items:center;gap:6px;flex-wrap:wrap;min-width:0">' +
                      '<strong style="font-size:13px">' + esc(it.title || '未命名经验') + '</strong>' +
                      '<span class="wb-badge info">' + ic(expTypeIcon(it.sourceType), 11) + ' ' + esc(expTypeLabel(it.sourceType)) + '</span>' +
                      (hasRev ? '<span class="wb-badge unknown">' + ic('history', 11) + ' v' + ver + (hist.length ? ' · ' + hist.length + ' 版历史' : '') + '</span>' : '') +
                      (it.conflict ? '<span class="wb-badge fail">' + ic('alert-triangle', 11) + ' 冲突待核对</span>' : '') +
                      (it.verifiedByHuman ? '<span class="wb-badge pass">' + ic('check-circle-2', 11) + ' 已确认</span>' : '<span class="wb-badge unknown">' + ic('clock', 11) + ' 待确认</span>') +
                    '</div>' +
                    '<div class="wb-actions" style="gap:6px;flex-wrap:wrap">' +
                      '<button type="button" class="button ghost small" data-pk-preview="' + esc(it.id) + '">' + ic('eye', 12) + ' ' + (isPreview ? '收起预览' : '预览') + '</button>' +
                      (!it.verifiedByHuman ? '<button type="button" class="button primary small" data-pk-confirm="' + esc(it.id) + '">' + ic('check', 12) + ' 确认生效</button>' : '') +
                      (it.conflict ? '<button type="button" class="button ghost small" data-pk-resolve="' + esc(it.id) + '">' + ic('check-circle-2', 12) + ' 标记已核对</button>' : '') +
                      '<button type="button" class="button ghost small" data-pk-jump-shared="' + esc(it.id) + '" data-pk-title="' + esc(it.title || '') + '">' + ic('external-link', 12) + ' 共享库</button>' +
                    '</div>' +
                  '</div>' +
                  (it.conflict && it.conflictNote ? '<div style="margin-top:6px;font-size:12px;color:#b45309">' + ic('alert-triangle', 12) + ' ' + esc(it.conflictNote) + '</div>' : '') +
                  (it.summary ? '<div style="margin-top:5px;font-size:12.5px;color:var(--muted)">' + esc(it.summary) + '</div>' : '') +
                  (isPreview
                    ? '<div style="margin-top:8px;padding-top:8px;border-top:1px solid var(--line,#e2e8f0)">' +
                        (it.content ? '<pre class="wb-code" style="max-height:180px;white-space:pre-wrap">' + esc(it.content) + '</pre>' : '<div class="wb-meta">暂无正文内容</div>') +
                        (hist.length ? '<div style="margin-top:6px;font-size:12px;color:var(--muted)">历史修订（' + hist.length + ' 版）：' + hist.map(h => 'v' + h.version + (h.updatedAt ? ' (' + esc(h.updatedAt) + ')' : '')).join(' · ') + '</div>' : '') +
                      '</div>'
                    : '') +
                '</div>'
              );
            }).join('') +
          '</div>';

      const rulesHTML = rules.length === 0
        ? '<div class="wb-meta">暂无项目绑定规则</div>'
        : '<div style="display:grid;gap:6px">' +
            rules.map(r =>
              '<div style="padding:8px 10px;border-radius:8px;border:1px solid var(--line,#e2e8f0);background:var(--panel)">' +
                '<div class="wb-item-top" style="gap:6px;flex-wrap:wrap">' +
                  '<strong style="font-size:12.5px">' + ic('shield-check', 12) + ' ' + esc(r.name || r.id) + '</strong>' +
                  '<div class="wb-actions" style="gap:4px">' +
                    (r.global ? '<span class="wb-badge pass">全局规则</span>' : '<span class="wb-badge info">项目规则</span>') +
                    (r.priority ? '<span class="wb-badge unknown">P' + esc(r.priority) + '</span>' : '') +
                  '</div>' +
                '</div>' +
                (r.description ? '<div style="font-size:12px;color:var(--muted);margin-top:3px">' + esc(r.description) + '</div>' : '') +
                (r.content ? '<details style="margin-top:4px"><summary style="cursor:pointer;font-size:11.5px;color:var(--accent,#4f46e5)">查看规则正文</summary><pre class="wb-code" style="margin-top:4px;max-height:150px;white-space:pre-wrap">' + esc(r.content) + '</pre></details>' : '') +
              '</div>'
            ).join('') +
          '</div>';

      const skillsHTML = skills.length === 0
        ? '<div class="wb-meta">暂无项目绑定技能</div>'
        : '<div style="display:grid;gap:6px">' +
            skills.map(sk =>
              '<div style="padding:8px 10px;border-radius:8px;border:1px solid var(--line,#e2e8f0);background:var(--panel)">' +
                '<div class="wb-item-top" style="gap:6px;flex-wrap:wrap">' +
                  '<strong style="font-size:12.5px">' + ic('wrench', 12) + ' ' + esc(sk.name || sk.id) + '</strong>' +
                  '<span class="wb-badge info">项目技能</span>' +
                '</div>' +
                (sk.description ? '<div style="font-size:12px;color:var(--muted);margin-top:3px">' + esc(sk.description) + '</div>' : '') +
                (sk.content ? '<details style="margin-top:4px"><summary style="cursor:pointer;font-size:11.5px;color:var(--accent,#4f46e5)">查看技能说明</summary><pre class="wb-code" style="margin-top:4px;max-height:150px;white-space:pre-wrap">' + esc(sk.content) + '</pre></details>' : '') +
              '</div>'
            ).join('') +
          '</div>';

      body =
        '<div style="display:grid;grid-template-columns:minmax(260px,1.5fr) minmax(220px,1fr);gap:14px;align-items:start">' +
          '<div style="min-width:0">' +
            '<div class="wb-meta" style="margin-bottom:6px"><strong>经验与教训沉淀（experience / sop_lesson / code_review）</strong></div>' +
            expHTML +
          '</div>' +
          '<div style="min-width:0;display:grid;gap:10px">' +
            '<div><div class="wb-meta" style="margin-bottom:6px"><strong>项目绑定规则 (' + rules.length + ')</strong></div>' + rulesHTML + '</div>' +
            '<div><div class="wb-meta" style="margin-bottom:6px"><strong>项目绑定技能 (' + skills.length + ')</strong></div>' + skillsHTML + '</div>' +
          '</div>' +
        '</div>';
    }

    return (
      '<section id="wbProjectKnowledgePanel" class="wb-panel" style="margin-bottom:14px">' +
        '<div class="wb-item-top" style="margin-bottom:10px;gap:8px;flex-wrap:wrap">' +
          '<div style="display:flex;align-items:center;gap:8px;flex-wrap:wrap">' +
            '<h3 style="margin:0;display:inline-flex;align-items:center;gap:6px">' + ic('book-open-check', 15) + ' 本项目已沉淀经验 / 规则</h3>' +
            headerBadges +
          '</div>' +
          '<div class="wb-actions" style="gap:6px">' +
            '<button type="button" class="button ghost small" id="wbRefreshProjKbBtn">' + ic('refresh-cw', 12) + ' 刷新</button>' +
            '<button type="button" class="button ghost small" id="wbJumpSharedKbBtn">' + ic('globe', 12) + ' 前往团队共享库</button>' +
          '</div>' +
        '</div>' +
        body +
      '</section>'
    );
  }

  function renderDocsTab(ov) {
    const builtins = (ov && ov.builtinDocs) || [];
    const allPages = (ov && ov.pages) || [];
    const specialDocs = (ov && ov.specialDocs) || [];
    const hits = kbState.searchHits;

    const filteredPages = allPages.filter(p => {
      if (kbState.docScopeFilter !== 'all' && (p.scope || '') !== kbState.docScopeFilter) return false;
      if (kbState.docStatusFilter !== 'all' && (p.status || '待确认') !== kbState.docStatusFilter) return false;
      if (kbState.docQuickFilter.trim()) {
        const q = kbState.docQuickFilter.trim().toLowerCase();
        const hay = ((p.title || '') + ' ' + (p.name || '') + ' ' + (p.path || '') + ' ' + (p.summary || '')).toLowerCase();
        if (!hay.includes(q)) return false;
      }
      return true;
    });

    const specialPills = specialDocs.length
      ? '<div style="margin-bottom:12px"><div class="wb-meta" style="margin-bottom:6px"><strong>项目核心文档</strong></div><div style="display:flex;flex-wrap:wrap;gap:6px">' +
          specialDocs.map(sd =>
            '<button type="button" class="button ghost small" data-kb-doc="' + esc(sd.path) + '">' + esc(sd.title) + '</button>'
          ).join('') +
        '</div></div>'
      : '';

    let leftHTML = '';
    if (hits) {
      leftHTML =
        '<h3>搜索结果 (' + hits.length + ') <button type="button" class="button ghost small" id="wbClearSearch">清除</button></h3>' +
        '<div class="wb-list">' +
        (hits.length === 0 ? '<div class="wb-empty">未找到匹配结果</div>' : hits.map(h =>
          '<button type="button" class="wb-list-item ' + (h.path === kbState.selectedDoc ? 'active' : '') + '" data-kb-doc="' + esc(h.path) + '">' +
            '<div class="wb-item-top"><span class="wb-item-title">' + esc(h.title || h.path) + '</span><span class="wb-badge info">' + esc(h.source) + '</span></div>' +
            '<div class="wb-meta"><span>' + esc(h.path) + (h.line ? ':' + h.line : '') + '</span></div>' +
            (h.snippet ? '<div style="font-size:12px;color:var(--muted,#64748b)">' + esc(h.snippet) + '</div>' : '') +
          '</button>'
        ).join('')) +
        '</div>';
    } else {
      leftHTML =
        specialPills +
        '<div class="wb-item-top" style="margin-bottom:6px"><h3 style="margin:0">项目知识页 (' + filteredPages.length + '/' + (ov.pageCount || allPages.length) + ')</h3></div>' +
        '<div class="wb-toolbar" style="margin-bottom:8px;gap:6px">' +
          '<select id="wbDocScopeFilter" style="min-width:96px">' +
            '<option value="all"' + (kbState.docScopeFilter === 'all' ? ' selected' : '') + '>全部类型</option>' +
            '<option value="业务域"' + (kbState.docScopeFilter === '业务域' ? ' selected' : '') + '>业务域</option>' +
            '<option value="业务流程"' + (kbState.docScopeFilter === '业务流程' ? ' selected' : '') + '>业务流程</option>' +
            '<option value="数据实体"' + (kbState.docScopeFilter === '数据实体' ? ' selected' : '') + '>数据实体</option>' +
            '<option value="总览与规范"' + (kbState.docScopeFilter === '总览与规范' ? ' selected' : '') + '>总览与规范</option>' +
          '</select>' +
          '<select id="wbDocStatusFilter" style="min-width:90px">' +
            '<option value="all"' + (kbState.docStatusFilter === 'all' ? ' selected' : '') + '>全部状态</option>' +
            '<option value="已确认"' + (kbState.docStatusFilter === '已确认' ? ' selected' : '') + '>已确认</option>' +
            '<option value="待确认"' + (kbState.docStatusFilter === '待确认' ? ' selected' : '') + '>待确认</option>' +
          '</select>' +
          '<input type="search" id="wbDocQuickFilter" value="' + esc(kbState.docQuickFilter) + '" placeholder="过滤标题/路径…" style="flex:1;min-width:100px">' +
        '</div>' +
        '<div class="wb-list" style="max-height:32vh;margin-bottom:14px">' +
        (filteredPages.length === 0 ? '<div class="wb-empty" style="padding:12px">当前筛选下无知识页</div>' : filteredPages.slice(0, 120).map(p =>
          '<button type="button" class="wb-list-item ' + (p.path === kbState.selectedDoc ? 'active' : '') + '" data-kb-doc="' + esc(p.path) + '">' +
            '<div class="wb-item-top"><span class="wb-item-title">' + esc(p.title || p.name) + '</span><span class="wb-badge ' + (p.status === '已确认' ? 'pass' : 'info') + '">' + esc(p.status || '待确认') + '</span></div>' +
            '<div class="wb-meta"><span>' + esc(p.scope || '项目') + '</span><span>' + esc(p.path) + '</span></div>' +
          '</button>'
        ).join('')) +
        '</div>' +
        '<h3>内置领域知识库 (' + builtins.length + ')</h3>' +
        '<div class="wb-list" style="max-height:26vh">' +
        builtins.map(d =>
          '<button type="button" class="wb-list-item ' + (d.path === kbState.selectedDoc ? 'active' : '') + '" data-kb-doc="' + esc(d.path) + '">' +
            '<div class="wb-item-top"><span class="wb-item-title">' + esc(d.title) + '</span><span class="wb-badge pass">内置</span></div>' +
            '<div class="wb-meta"><span>' + esc(d.name) + '</span><span>' + d.size + ' 字符</span></div>' +
          '</button>'
        ).join('') +
        '</div>';
    }

    const doc = kbState.docContent;
    const currentPageMeta = doc ? allPages.find(p => p.path === doc.path) : null;
    const canConfirm = Boolean(currentPageMeta && currentPageMeta.pageId && currentPageMeta.status !== '已确认');
    const inlinePin = kbState.docInlinePin;
    const pinBox = inlinePin
      ? '<div class="wb-finding-card" style="margin-bottom:12px;border-color:rgba(16,185,129,0.4)">' +
          '<div class="wb-item-top"><strong>⌖ 源码定位：' + esc(inlinePin.where) + '</strong><button type="button" class="button ghost small" id="wbCloseDocPin">关闭</button></div>' +
          (inlinePin.error
            ? '<span class="wb-badge fail">' + esc(inlinePin.error) + '</span>'
            : '<pre class="wb-code" style="max-height:220px">' + esc(inlinePin.snippet || '') + '</pre>') +
        '</div>'
      : '';

    const rightHTML = doc
      ? '<div class="wb-panel">' +
          '<div class="wb-item-top" style="margin-bottom:12px">' +
            '<div class="wb-actions">' +
              (kbState.docHistory.length ? '<button type="button" class="button ghost small" id="wbDocBackBtn">← 返回上一页</button>' : '') +
              '<h3 style="margin:0">' + esc((currentPageMeta && currentPageMeta.title) || doc.path) + '</h3>' +
              (currentPageMeta ? '<span class="wb-badge ' + (currentPageMeta.status === '已确认' ? 'pass' : 'info') + '">' + esc(currentPageMeta.status || '待确认') + '</span>' : '') +
            '</div>' +
            '<div class="wb-actions">' +
              (canConfirm ? '<button type="button" class="button primary small" id="wbConfirmPageBtn" data-page-id="' + esc(currentPageMeta.pageId) + '">' + ic('check', 13) + ' 人工确认此页知识</button>' : '') +
              '<span class="wb-meta">共 ' + doc.totalLines + ' 行</span>' +
              '<button type="button" class="button ghost small" id="wbToggleDocRaw">' + (kbState.docRawMode ? '富文本阅读' : '原始 Markdown') + '</button>' +
            '</div>' +
          '</div>' +
          pinBox +
          (kbState.docRawMode
            ? '<pre class="wb-code">' + esc(doc.content) + '</pre>'
            : renderWikiMarkdown(doc.content, doc.path)) +
        '</div>'
      : '<div class="wb-panel wb-empty">点击左侧核心文档、项目知识页或内置领域知识（国密改造、数据库方言、信创 .NET 等）进行富文本 Wiki 阅读，支持人工确认、相对链接跳转与源码行号直跳。</div>';

    return renderProjectKnowledgePanel() + '<div class="wb-split"><div class="wb-panel">' + leftHTML + '</div><div>' + rightHTML + '</div></div>';
  }

  async function loadSharedKB() {
    kbState.sharedLoading = true;
    render();
    try {
      const q = kbState.sharedQuery ? '?q=' + encodeURIComponent(kbState.sharedQuery) : '';
      const res = await reqJSON('/api/webuddy/kb/shared' + q);
      kbState.sharedItems = res.items || [];
    } catch (err) {
      notify(err.message || '加载共享知识失败');
      kbState.sharedItems = [];
    } finally {
      kbState.sharedLoading = false;
      render();
    }
  }

  function renderSharedKBTab() {
    const items = kbState.sharedItems || [];
    const typeLabels = {
      kb_page: '项目知识页',
      code_review: '代码审查沉淀',
      experience: '团队经验',
      sop_lesson: 'SOP 经验',
      requirement_doc: '需求文档',
    };
    const typeIcons = {
      kb_page: 'book-open',
      code_review: 'search',
      experience: 'lightbulb',
      sop_lesson: 'compass',
      requirement_doc: 'file-text',
    };
    const reqConflicts = kbState.reqConflicts || [];
    const reqFormHTML = kbState.showReqForm
      ? '<form id="wbReqDocForm" style="display:grid;gap:8px;padding:14px;border-radius:12px;border:1px solid rgba(37,99,235,0.35);background:rgba(37,99,235,0.03);margin-bottom:14px">' +
          '<div style="display:flex;align-items:center;justify-content:space-between;gap:8px;flex-wrap:wrap">' +
            '<strong style="font-size:13px">' + ic('file-text', 14) + ' 上传或粘贴项目需求文档（保存后触发关键词预警（实验），人工确认后才作为审查参考）</strong>' +
            '<label class="button ghost small" style="cursor:pointer;margin:0">' + ic('folder-open', 13) + ' 选择 .md/.txt 文件<input type="file" id="wbReqDocFileInput" accept=".md,.txt,.markdown" style="display:none"></label>' +
          '</div>' +
          '<input name="title" id="wbReqDocTitle" type="text" placeholder="需求文档标题（如：报销系统 V2 业务需求规格）" required style="padding:8px 10px;border-radius:8px;border:1px solid #cbd5e1;font-size:13px">' +
          '<input name="docUrl" type="text" placeholder="可选：在线文档链接（如飞书 / Notion / 语雀链接）" style="padding:7px 10px;border-radius:8px;border:1px solid #cbd5e1;font-size:12.5px">' +
          '<textarea name="content" id="wbReqDocContent" rows="4" placeholder="粘贴核心需求与约束条款（例如：数据库唯一索引、管理员权限要求、接口路径 /api/...、负数金额校验等）..." style="padding:8px 10px;border-radius:8px;border:1px solid #cbd5e1;font-size:12.5px"></textarea>' +
          '<div style="display:flex;justify-content:flex-end;gap:8px">' +
            '<button type="submit" class="button primary">保存需求文档并运行关键词预警（实验）</button>' +
          '</div>' +
        '</form>'
      : '';
    const conflictsHTML = reqConflicts.length > 0
      ? '<div style="margin-bottom:14px;padding:12px 14px;border-radius:12px;border:1px solid rgba(239,68,68,0.45);background:rgba(239,68,68,0.05)">' +
          '<div style="font-weight:700;font-size:13.5px;color:#991b1b;margin-bottom:8px">' + ic('alert-triangle', 14) + ' 关键词预警（实验）：发现 ' + reqConflicts.length + ' 处需求与代码可能不一致（仅供参考，需人工核实）</div>' +
          '<div style="display:grid;gap:8px">' +
            reqConflicts.map(cf =>
              '<div style="padding:10px 12px;border-radius:8px;background:#fff;border:1px solid rgba(239,68,68,0.22);font-size:12.5px">' +
                '<div style="display:flex;align-items:center;gap:6px;flex-wrap:wrap;margin-bottom:4px">' +
                  '<span class="wb-badge ' + (cf.severity === 'high' ? 'fail' : 'unknown') + '">' + (cf.severity === 'high' ? '高危冲突' : '待核实差异') + '</span>' +
                  '<strong>' + esc(cf.requirementTitle) + '</strong>' +
                '</div>' +
                '<div style="color:#0f172a"><strong>需求要求：</strong>' + esc(cf.requirementClause) + '</div>' +
                '<div style="color:#b91c1c;margin-top:2px"><strong>代码现状：</strong>' + esc(cf.codeFact) + '</div>' +
                '<div style="color:#475569;margin-top:2px"><strong>建议：</strong>' + esc(cf.suggestion) + '</div>' +
              '</div>'
            ).join('') +
          '</div>' +
        '</div>'
      : '';
    const formHTML = kbState.showSharedForm
      ? '<form id="wbSharedPublishForm" style="display:grid;gap:8px;padding:14px;border-radius:12px;border:1px solid #cbd5e1;background:#f8fafc;margin-bottom:14px">' +
          '<input name="title" type="text" placeholder="经验标题（如：SQLite WAL 模式下备份注意事项）" required style="padding:8px 10px;border-radius:8px;border:1px solid #cbd5e1;font-size:13px">' +
          '<input name="summary" type="text" placeholder="一句话摘要（供 AI 与团队快速检索）" style="padding:7px 10px;border-radius:8px;border:1px solid #cbd5e1;font-size:12.5px">' +
          '<textarea name="content" rows="3" placeholder="详细做法、适用场景与验证依据..." style="padding:8px 10px;border-radius:8px;border:1px solid #cbd5e1;font-size:12.5px"></textarea>' +
          '<div style="display:flex;gap:8px;align-items:center">' +
            '<input name="tags" type="text" placeholder="标签（逗号分隔，如：架构, 报销, 避坑）" style="flex:1;padding:7px 10px;border-radius:8px;border:1px solid #cbd5e1;font-size:12px">' +
            '<button type="submit" class="button primary">发布到团队共享库</button>' +
          '</div>' +
        '</form>'
      : '';
    const cardsHTML = kbState.sharedLoading
      ? '<div class="wb-empty">正在加载当前租户共享知识库…</div>'
      : items.length === 0
      ? '<div class="wb-empty">当前租户暂无共享知识。点击上方「同步当前项目知识」或「+ 沉淀团队经验」即可跨项目共享并供 AI 自动检索。</div>'
      : '<div style="display:grid;gap:10px">' +
          items.map(it => {
            const hist = Array.isArray(it.history) ? it.history : [];
            const conflictBadge = it.conflict
              ? '<span class="wb-badge fail">' + ic('alert-triangle', 12) + ' 冲突</span>'
              : '';
            const historyBadge = hist.length > 0
              ? '<span class="wb-badge info">' + ic('history', 12) + ' 历史 v' + (it.version || (hist.length + 1)) + '（含 ' + hist.length + ' 版旧值）</span>'
              : '';
            const hitBadge = (it.hitCount || 0) > 1
              ? '<span class="wb-badge unknown">×' + it.hitCount + ' 次去重命中</span>'
              : '';
            const conflictBar = it.conflict
              ? '<div style="margin:6px 0;padding:6px 10px;border-radius:8px;background:rgba(239,68,68,0.06);border:1px solid rgba(239,68,68,0.28);font-size:12px;color:#991b1b;display:flex;align-items:center;justify-content:space-between;gap:8px;flex-wrap:wrap">' +
                  '<span>' + ic('alert-triangle', 13) + ' ' + esc(it.conflictNote || '新旧版本或需求与代码存在冲突，请核对') + '</span>' +
                  '<button type="button" class="button ghost small" data-resolve-conflict="' + esc(it.id) + '" style="padding:2px 8px;font-size:11px">标记已核对</button>' +
                '</div>'
              : '';
            const historyBox = hist.length > 0
              ? '<details style="margin-top:6px"><summary style="cursor:pointer;font-size:12px;color:#0369a1">' + ic('history', 12) + ' 查看历史旧值（' + hist.length + ' 个历史版本）</summary>' +
                  '<div style="display:grid;gap:6px;margin-top:6px">' +
                    hist.map(h =>
                      '<div style="padding:8px 10px;border-radius:8px;background:#f8fafc;border:1px solid #e2e8f0;font-size:12px">' +
                        '<div style="color:#64748b;margin-bottom:3px"><strong>v' + h.version + '</strong> · ' + esc(h.author || '') + ' · ' + esc(h.updatedAt || '') + '</div>' +
                        '<pre class="wb-code" style="margin:0;white-space:pre-wrap;max-height:140px">' + esc(h.content || h.summary || '') + '</pre>' +
                      '</div>'
                    ).join('') +
                  '</div>' +
                '</details>'
              : '';
            const verifiedBadge = it.sourceType === 'requirement_doc'
              ? (it.verifiedByHuman
                  ? '<span class="wb-badge pass">' + ic('check-circle-2', 12) + ' 已人工确认（审查生效）</span>'
                  : '<span class="wb-badge unknown">' + ic('clock', 12) + ' 待确认（暂不作审查约束）</span><button type="button" class="button ghost small" data-confirm-kb="' + esc(it.id) + '" style="padding:1px 7px;font-size:11px">' + ic('check', 11) + ' 确认生效</button>')
              : (it.verifiedByHuman ? '<span class="wb-badge pass">' + ic('check-circle-2', 12) + ' 已人工确认</span>' : '');
            return '<div style="padding:14px 16px;border-radius:12px;border:1px solid ' + (it.conflict ? 'rgba(239,68,68,0.45)' : 'var(--line,#e2e8f0)') + ';background:#fff">' +
              '<div style="display:flex;align-items:center;justify-content:space-between;gap:8px;flex-wrap:wrap;margin-bottom:6px">' +
                '<div style="display:flex;align-items:center;gap:8px;flex-wrap:wrap">' +
                  '<strong style="font-size:14px">' + esc(it.title) + '</strong>' +
                  '<span class="wb-badge pass">' + ic(typeIcons[it.sourceType] || 'file-text', 12) + ' ' + esc(typeLabels[it.sourceType] || it.sourceType) + '</span>' +
                  verifiedBadge +
                  conflictBadge +
                  historyBadge +
                  hitBadge +
                  (it.sourceProjectName ? '<span class="wb-badge unknown">来源: ' + esc(it.sourceProjectName) + '</span>' : '') +
                  (it.commit ? '<code>@' + esc(it.commit.slice(0, 8)) + '</code>' : '') +
                '</div>' +
                '<div style="display:flex;align-items:center;gap:8px;font-size:11.5px;color:#64748b">' +
                  '<span>' + esc(it.author || '') + '</span>' +
                  '<button type="button" class="button ghost small" data-shared-del="' + esc(it.id) + '" style="padding:2px 7px;font-size:11px">删除</button>' +
                '</div>' +
              '</div>' +
              conflictBar +
              (it.summary ? '<div style="font-size:13px;color:#334155;margin-bottom:6px">' + esc(it.summary) + '</div>' : '') +
              (it.content ? '<details><summary style="cursor:pointer;font-size:12px;color:#4f46e5">查看全文与证据</summary><pre class="wb-code" style="margin-top:6px;white-space:pre-wrap;max-height:240px">' + esc(it.content) + '</pre></details>' : '') +
              historyBox +
              ((it.tags || []).length ? '<div style="display:flex;gap:5px;flex-wrap:wrap;margin-top:6px">' + it.tags.map(t => '<span style="font-size:11px;padding:1px 7px;border-radius:999px;background:#f1f5f9;color:#475569">#' + esc(t) + '</span>').join('') + '</div>' : '') +
            '</div>';
          }).join('') +
        '</div>';
    return (
      '<div class="wb-panel">' +
        '<div style="display:flex;align-items:center;justify-content:space-between;gap:10px;flex-wrap:wrap;margin-bottom:12px">' +
          '<div><h3 style="margin:0">' + ic('globe', 15) + ' 租户级团队共享知识库</h3><p class="wb-subtitle" style="margin:2px 0 0">打回教训自动去重沉淀、保留新旧历史与冲突标记，支持需求文档与代码冲突检测。</p></div>' +
          '<div style="display:flex;gap:8px;flex-wrap:wrap">' +
            '<button type="button" class="button primary" id="wbSharedSyncProjBtn">' + ic('upload', 13) + ' 同步当前项目知识</button>' +
            '<button type="button" class="button ghost" id="wbReqToggleFormBtn">' + (kbState.showReqForm ? '收起需求文档' : (ic('file-text', 13) + ' 关联需求文档')) + '</button>' +
            '<button type="button" class="button" id="wbSharedToggleFormBtn">' + (kbState.showSharedForm ? '收起表单' : '+ 沉淀团队经验') + '</button>' +
          '</div>' +
        '</div>' +
        reqFormHTML +
        conflictsHTML +
        '<div id="wbTmhImpactBox" style="margin-bottom:14px"></div>' +
        '<div class="wb-toolbar" style="margin-bottom:12px">' +
          '<input type="search" id="wbSharedSearchInput" value="' + esc(kbState.sharedQuery || '') + '" placeholder="搜索团队共享知识 / 标签 / 项目…" style="flex:1;min-width:240px">' +
          '<button type="button" class="button ghost" id="wbSharedSearchBtn">检索</button>' +
        '</div>' +
        formHTML +
        cardsHTML +
      '</div>'
    );
  }

  function renderChainTab() {
    const res = kbState.chainResult;
    const inlinePin = kbState.docInlinePin;
    const pinBox = inlinePin
      ? '<div class="wb-finding-card" style="margin-bottom:12px;border-color:rgba(16,185,129,0.4)">' +
          '<div class="wb-item-top"><strong>⌖ 源码定位：' + esc(inlinePin.where) + '</strong><button type="button" class="button ghost small" id="wbCloseDocPin">关闭</button></div>' +
          (inlinePin.error ? '<span class="wb-badge fail">' + esc(inlinePin.error) + '</span>' : '<pre class="wb-code" style="max-height:220px">' + esc(inlinePin.snippet || '') + '</pre>') +
        '</div>'
      : '';
    let chainResultHTML = '<div class="wb-empty" style="padding:20px">输入一句业务问题，AI 结合代码图谱 3 句话直接回答，并附可点击的源码位置。</div>';
    if (res && res.error) {
      chainResultHTML = '<div class="wb-badge fail">查询失败：' + esc(res.error) + '</div>';
    } else if (res) {
      const cites = Array.isArray(res.aiCitations) ? res.aiCitations : [];
      const aiBox = res.aiAnswer
        ? '<div class="wb-finding-card" style="margin-bottom:12px;border-color:rgba(37,99,235,0.4);background:var(--panel)">' +
            '<div class="wb-item-top" style="margin-bottom:6px">' +
              '<strong style="font-size:14px">' + ic('cpu', 14) + ' AI 回答</strong>' +
              '<span class="wb-meta" style="font-size:12px" title="' + esc(res.aiModel || '') + '">' + esc(friendlyModelLabel(res.aiModel)) + (res.aiLatencyMs ? ' · ' + (res.aiLatencyMs / 1000).toFixed(1) + 's' : '') + '</span>' +
            '</div>' +
            '<div style="font-size:14px;line-height:1.65;white-space:pre-line">' + esc(cleanPlainAI(res.aiAnswer)) + '</div>' +
            (cites.length
              ? '<div style="margin-top:8px;display:flex;flex-wrap:wrap;gap:6px;align-items:center">' +
                  '<span class="wb-meta" style="font-size:12px">对应源码：</span>' +
                  cites.map(c => '<button type="button" class="wb-cite-pill" data-kb-cite="' + esc(c) + '">⌖ ' + esc(c) + '</button>').join('') +
                '</div>'
              : '') +
          '</div>'
        : (res.aiError ? '<div class="wb-badge unknown" style="margin-bottom:10px">AI 总结暂不可用（' + esc(res.aiError) + '），可展开下方原始证据查看。</div>' : '');
      const rawDetails =
        '<details style="margin-top:8px">' +
          '<summary style="cursor:pointer;font-size:12.5px;color:var(--muted,#6b7280)">查看原始知识库证据（供核查 / AI 用）</summary>' +
          '<div style="margin-top:10px">' + renderWikiMarkdown(res.markdown || '未找到匹配链路', '.tmh/knowledge/index.md') + '</div>' +
        '</details>';
      chainResultHTML = aiBox + rawDetails;
    }
    return (
      '<div class="wb-panel">' +
        '<h3>问业务链路</h3>' +
        '<p class="wb-subtitle" style="margin-bottom:12px">输入一句业务问题，AI 结合图谱 3 句话直答并定位源码。</p>' +
        '<div class="wb-toolbar" style="margin-bottom:12px">' +
          '<input type="text" id="wbChainQueryInput" value="' + esc(kbState.chainQuery) + '" placeholder="例如：怎么验证输入格式是对的、审批驳回怎么走…" style="min-width:320px;flex:1">' +
          '<button type="button" class="button primary" id="wbRunChainBtn" ' + (kbState.chainLoading ? 'disabled' : '') + '>' + (kbState.chainLoading ? 'AI 思考中…' : (ic('search', 13) + ' 问 AI')) + '</button>' +
        '</div>' +
        pinBox +
        chainResultHTML +
      '</div>'
    );
  }

  function renderImpactTab() {
    const res = kbState.impactResult;
    let outHTML = '<div class="wb-empty" style="padding:20px">输入要改的模块、功能或表名关键词（例如 <code>fill</code>、<code>report</code>、<code>审批</code>），立刻看会波及哪些业务。</div>';
    if (res && res.error) {
      outHTML = '<div class="wb-badge fail">分析失败：' + esc(res.error) + '</div>';
    } else if (res) {
      const doms = res.affectedDomains || [];
      const flows = res.affectedFlows || [];
      const tbls = res.affectedTables || [];
      const ci = res.codeImpact || {};
      const callers = Array.isArray(ci.referenced_by) ? ci.referenced_by : (Array.isArray(ci.callers) ? ci.callers : (Array.isArray(ci.files) ? ci.files : []));
      outHTML =
        (res.aiSummary
          ? '<div class="wb-finding-card" style="margin-bottom:12px;border-color:rgba(37,99,235,0.4);background:var(--panel)">' +
              '<div class="wb-item-top" style="margin-bottom:4px"><strong style="font-size:13.5px">' + ic('cpu', 14) + ' AI 影响结论</strong><span class="wb-meta" style="font-size:12px" title="' + esc(res.aiModel || '') + '">' + esc(friendlyModelLabel(res.aiModel)) + '</span></div>' +
              '<div style="font-size:13.5px;line-height:1.6;white-space:pre-line">' + esc(cleanPlainAI(res.aiSummary)) + '</div>' +
            '</div>'
          : '') +
        '<div class="wb-kpi-grid" style="margin-bottom:14px">' +
          '<div class="wb-kpi-card"><span class="wb-kpi-label">波及业务域</span><span class="wb-kpi-val">' + doms.length + '</span></div>' +
          '<div class="wb-kpi-card"><span class="wb-kpi-label">受影响业务流程</span><span class="wb-kpi-val">' + flows.length + '</span></div>' +
          '<div class="wb-kpi-card"><span class="wb-kpi-label">关联数据表</span><span class="wb-kpi-val">' + tbls.length + '</span></div>' +
          '<div class="wb-kpi-card"><span class="wb-kpi-label">调用链波及文件</span><span class="wb-kpi-val">' + callers.length + '</span></div>' +
        '</div>' +
        (doms.length ? '<div style="margin-bottom:12px;display:flex;flex-wrap:wrap;gap:6px">' + doms.map(d => '<span class="wb-badge info">' + esc(d.domain) + ' (' + d.flowCount + ' 流程)</span>').join('') + '</div>' : '') +
        (flows.length
          ? '<table class="wb-table" style="margin-bottom:14px"><thead><tr><th style="white-space:nowrap">受影响流程</th><th style="white-space:nowrap">所属域</th><th style="white-space:nowrap">涉及数据表</th><th style="white-space:nowrap">源码定位</th></tr></thead><tbody>' +
              flows.map(f =>
                '<tr><td><b>' + esc(f.name) + '</b></td><td><span class="wb-badge info">' + esc(f.domain) + '</span></td><td><code>' + esc((f.tables || []).join(', ') || '—') + '</code></td><td>' +
                (f.file && f.line ? '<button type="button" class="wb-cite-pill" data-impact-cite="' + esc(f.file + ':' + f.line) + '">⌖ ' + esc(f.file + ':' + f.line) + '</button>' : '—') +
                '</td></tr>'
              ).join('') +
            '</tbody></table>'
          : '<div class="wb-meta" style="margin-bottom:12px">未在业务流程图中直接命中该关键词。</div>') +
        (callers.length
          ? '<div><h4 style="margin:0 0 8px">调用链波及明细</h4><pre class="wb-code" style="max-height:240px">' + esc(JSON.stringify(callers.slice(0, 40), null, 2)) + '</pre></div>'
          : '');
    }
    return (
      '<div class="wb-panel">' +
        '<h3>查改动影响</h3>' +
        '<p class="wb-subtitle" style="margin-bottom:12px">输入要改的文件、接口或表名，先看会波及哪些业务。</p>' +
        '<div class="wb-toolbar" style="margin-bottom:12px">' +
          '<input type="text" id="wbImpactTargetInput" value="' + esc(kbState.impactTarget) + '" placeholder="例如：fill、report、审批、订单…" style="min-width:280px;flex:1">' +
          '<select id="wbImpactDepthSelect" style="min-width:118px;width:auto">' +
            [1, 2, 3, 4].map(d => '<option value="' + d + '"' + (Number(kbState.impactDepth) === d ? ' selected' : '') + '>深度 ' + d + ' 层</option>').join('') +
          '</select>' +
          '<button type="button" class="button primary" id="wbRunImpactBtn" ' + (kbState.impactLoading ? 'disabled' : '') + '>' + (kbState.impactLoading ? '正在分析影响面…' : '分析变更影响') + '</button>' +
        '</div>' +
        outHTML +
      '</div>'
    );
  }

  function renderQuestionsTab() {
    const qs = kbState.questions;
    const listHTML = kbState.questionsLoading
      ? '<div class="wb-empty">正在加载待澄清问题池…</div>'
      : !qs || qs.length === 0
        ? '<div class="wb-empty" style="padding:18px">当前项目暂无待澄清问题，可在上方新增一条供团队或业务方确认。</div>'
        : '<div style="display:flex;flex-direction:column;gap:10px">' + qs.map((q, idx) => {
            const num = q.n || q.id || q.num || (idx + 1);
            const answered = typeof q.open === 'boolean'
              ? !q.open
              : (String(q.status || '') === 'answered' || String(q.status || '') === '已回答' || String(q.status || '') === '已确认');
            return (
              '<div class="wb-finding-card">' +
                '<div class="wb-item-top"><strong>#' + esc(num) + ' · ' + esc(q.question || q.text || '') + '</strong><span class="wb-badge ' + (answered ? 'pass' : 'fail') + '">' + (answered ? '已澄清' : '待澄清') + '</span></div>' +
                '<div class="wb-meta">' +
                  (q.pages ? '<span>关联页：<code>' + esc(Array.isArray(q.pages) ? q.pages.join(', ') : q.pages) + '</code></span>' : '') +
                  (q.who ? '<span>提问人：' + esc(q.who) + '</span>' : '') +
                '</div>' +
                (answered && q.answer ? '<div style="font-size:13px;margin-top:4px"><strong>澄清结论：</strong>' + esc(q.answer) + '</div>' : '') +
                (!answered
                  ? '<div class="wb-toolbar" style="margin-top:8px"><input type="text" data-answer-input="' + esc(num) + '" placeholder="输入业务确认结论…" style="flex:1"><button type="button" class="button primary small" data-answer-submit="' + esc(num) + '">保存人工回答</button></div>'
                  : '') +
              '</div>'
            );
          }).join('') + '</div>';

    return (
      '<div style="display:flex;flex-direction:column;gap:14px">' +
        '<div class="wb-panel">' +
          '<h3>新增待澄清问题（写入 .tmh/knowledge/open-questions.md）</h3>' +
          '<div class="wb-toolbar">' +
            '<input type="text" id="wbNewQText" value="' + esc(kbState.newQuestionText) + '" placeholder="例如：跨租户审批驳回后是否需要重置财务凭证状态？" style="flex:2;min-width:260px">' +
            '<input type="text" id="wbNewQPages" value="' + esc(kbState.newQuestionPages) + '" placeholder="关联知识页（可选，逗号分隔）" style="flex:1;min-width:160px">' +
            '<button type="button" class="button primary" id="wbAskQBtn">记录问题</button>' +
          '</div>' +
        '</div>' +
        '<div class="wb-panel">' +
          '<div class="wb-item-top" style="margin-bottom:10px"><h3 style="margin:0">项目待澄清问题池 (' + ((qs || []).length) + ')</h3><button type="button" class="button ghost small" id="wbReloadQBtn">刷新</button></div>' +
          listHTML +
        '</div>' +
      '</div>'
    );
  }

  function renderFlowsTab(ov) {
    const flows = (ov && ov.flows) || [];
    if (!ov || !ov.built) return '<div class="wb-panel wb-empty">请先在上方输入本地代码仓库路径并点击「扫描代码图谱」。</div>';
    const rows = flows.map(f =>
      '<tr><td><b>' + esc(f.name) + '</b></td><td><span class="wb-badge info">' + esc(f.domainTitle || f.domain) + '</span></td><td><code>' + esc(f.trigger || f.kind) + '</code></td><td><code>' + esc(f.file) + (f.line ? ':' + f.line : '') + '</code></td></tr>'
    ).join('');
    return (
      '<div class="wb-panel">' +
        '<h3>业务域与流程清单 (' + flows.length + ')</h3>' +
        '<table class="wb-table"><thead><tr><th>业务流程</th><th>所属域</th><th>入口 / 触发器</th><th>源码证据</th></tr></thead><tbody>' +
        (rows || '<tr><td colspan="4" class="wb-empty">未解析到业务流程</td></tr>') +
        '</tbody></table>' +
      '</div>'
    );
  }

  function renderTablesTab(ov) {
    if (!ov || !ov.built) return '<div class="wb-panel wb-empty">请先扫描代码图谱以提取数据表、外键 ER 关系与 CRUD 矩阵。</div>';
    const tables = ov.tables || [];
    const er = ov.erEdges || [];
    const crud = ov.crudMatrix || [];
    return (
      '<div style="display:flex;flex-direction:column;gap:14px">' +
        '<div class="wb-panel">' +
          '<h3>数据表与列结构 (' + tables.length + ')</h3>' +
          '<table class="wb-table"><thead><tr><th>表名</th><th>实体</th><th>列数</th><th>引用流程数</th><th>定义位置</th></tr></thead><tbody>' +
          (tables.map(t => '<tr><td><b>' + esc(t.name) + '</b></td><td>' + esc(t.entity || '—') + '</td><td>' + (t.columns || []).length + '</td><td>' + (t.users || 0) + '</td><td><code>' + esc(t.file) + (t.line ? ':' + t.line : '') + '</code></td></tr>').join('') || '<tr><td colspan="5" class="wb-empty">未解析到数据表</td></tr>') +
          '</tbody></table>' +
        '</div>' +
        '<div class="wb-panel">' +
          '<h3>外键 ER 关系 (' + er.length + ') · CRUD 矩阵 (' + crud.length + ')</h3>' +
          (er.length ? '<div class="wb-meta" style="margin-bottom:10px">' + er.map(e => '<span class="wb-badge info">' + esc(e.fromTable + '.' + e.fromColumn + ' → ' + e.toTable + '.' + e.toColumn) + '</span>').join('') + '</div>' : '') +
          '<table class="wb-table"><thead><tr><th>业务流程</th><th>所属域</th><th>表读写操作 (CRUD)</th></tr></thead><tbody>' +
          (crud.map(c => '<tr><td><b>' + esc(c.flowName) + '</b></td><td>' + esc(c.domain) + '</td><td><code>' + esc(JSON.stringify(c.tables)) + '</code></td></tr>').join('') || '<tr><td colspan="3" class="wb-empty">暂无 CRUD 映射</td></tr>') +
          '</tbody></table>' +
        '</div>' +
      '</div>'
    );
  }

  function renderEvidenceTab() {
    const res = kbState.evidenceResult;
    return (
      '<div class="wb-panel">' +
        '<h3>源码证据防幻觉核验（kb_structure.evidence）</h3>' +
        '<p class="wb-subtitle" style="margin-bottom:12px">校验知识库或 AI 回答中的 <code>文件:行号</code> / <code>文件:起行-止行</code> 引用是否真实存在于仓库且行号未越界。</p>' +
        '<div class="wb-toolbar" style="margin-bottom:12px">' +
          '<input type="text" id="wbEvidenceRefInput" value="' + esc(kbState.evidenceRef) + '" placeholder="例如：go.mod:1-5 或 internal/httpapi/server.go:1-20" style="min-width:360px;flex:1">' +
          '<button type="button" class="button primary" id="wbVerifyEvidenceBtn">核验源码证据</button>' +
        '</div>' +
        (res ? (res.valid
          ? '<div><div class="wb-meta" style="margin-bottom:8px"><span class="wb-badge pass">证据有效</span><code>' + esc(res.file) + ':' + res.line + '-' + res.end + '</code></div><pre class="wb-code">' + esc(res.snippet) + '</pre></div>'
          : '<div class="wb-badge fail">核验失败：' + esc(res.error) + '</div>') : '') +
      '</div>'
    );
  }

  function renderProjectBriefCard(ov) {
    if (!ov || (!ov.built && !ov.projectBrief)) return '';
    const b = ov.projectBrief || {};
    const domains = Array.isArray(ov.domains) ? ov.domains : [];
    const domainPreview = domains.slice(0, 4).map(d => d.name || d.title || d.id).filter(Boolean).join('、');
    const fallbackSummary = domains.length
      ? ('涵盖 ' + domainPreview + (domains.length > 4 ? ' 等 ' + domains.length + ' 个业务域' : '') + '，共识别 ' + (ov.flowCount || 0) + ' 条业务流程、' + (ov.tableCount || 0) + ' 张数据表。')
      : '已接入当前项目仓库，可点击上方「扫描图谱」或「AI 补全知识」自动梳理业务架构与数据流。';
    const summary = String(b.summary || '').trim() || fallbackSummary;
    const techStack = Array.isArray(b.techStack) ? b.techStack : [];
    const integrations = Array.isArray(b.integrations) ? b.integrations : [];

    const pill = (text, tone) => {
      const bg = tone === 'int' ? 'rgba(99,102,241,0.09)' : 'var(--bg-subtle,rgba(148,163,184,0.12))';
      const color = tone === 'int' ? 'var(--accent,#4f46e5)' : 'var(--text,#191c1f)';
      return '<span style="display:inline-flex;align-items:center;padding:2px 8px;border-radius:999px;font-size:11.5px;background:' + bg + ';color:' + color + ';border:1px solid var(--line,#e2e8f0)">' + esc(text) + '</span>';
    };

    return (
      '<section id="wbKbProjectBriefCard" style="margin:0 0 12px;padding:12px 16px;border-radius:12px;border:1px solid var(--line,#e2e8f0);background:var(--panel,#fff);display:grid;grid-template-columns:minmax(240px,1.5fr) minmax(180px,1fr) minmax(180px,1fr);gap:14px;align-items:start">' +
        '<div style="min-width:0">' +
          '<div style="font-size:11.5px;font-weight:600;color:var(--muted,#64748b);margin-bottom:4px">项目概述' + (b.name ? (' · ' + esc(b.name)) : '') + '</div>' +
          '<div style="font-size:13px;line-height:1.55;color:var(--text,#191c1f)">' + esc(summary) + '</div>' +
        '</div>' +
        '<div style="min-width:0">' +
          '<div style="font-size:11.5px;font-weight:600;color:var(--muted,#64748b);margin-bottom:5px">技术栈</div>' +
          '<div style="display:flex;gap:5px;flex-wrap:wrap">' +
            (techStack.length ? techStack.map(t => pill(t, 'tech')).join('') : '<span style="font-size:12px;color:var(--muted)">暂未识别到构建清单</span>') +
          '</div>' +
        '</div>' +
        '<div style="min-width:0">' +
          '<div style="font-size:11.5px;font-weight:600;color:var(--muted,#64748b);margin-bottom:5px">外部接入与依赖</div>' +
          '<div style="display:flex;gap:5px;flex-wrap:wrap">' +
            (integrations.length ? integrations.map(x => pill(x, 'int')).join('') : '<span style="font-size:12px;color:var(--muted)">纯本地/内网运行（无明显外部接入）</span>') +
          '</div>' +
        '</div>' +
      '</section>'
    );
  }

  function render() {
    const root = document.getElementById('knowledgebaseRoot');
    if (!root) return;
    const ov = kbState.overview || {};

    let bodyHTML = '';
    if (kbState.tab === 'blueprint') bodyHTML = renderProjectBriefCard(ov) + '<div id="wbBlueprintMount"></div>';
    else if (kbState.tab === 'er') bodyHTML = '<div id="wbERMount"></div>';
    else if (kbState.tab === 'statecharts') bodyHTML = '<div id="wbStatechartsMount"></div>';
    else if (kbState.tab === 'chain') bodyHTML = renderChainTab();
    else if (kbState.tab === 'impact') bodyHTML = renderImpactTab();
    else if (kbState.tab === 'shared') bodyHTML = renderSharedKBTab();
    else if (kbState.tab === 'questions') bodyHTML = renderQuestionsTab();
    else if (kbState.tab === 'flows') bodyHTML = renderFlowsTab(ov);
    else if (kbState.tab === 'tables') bodyHTML = renderTablesTab(ov);
    else if (kbState.tab === 'evidence') bodyHTML = renderEvidenceTab();
    else if (kbState.tab === 'taste') bodyHTML = '<div id="wbKbTasteHost"></div>';
    else bodyHTML = renderDocsTab(ov);

    const ps = ov.pageStats || {};
    const confirmedPages = ps.confirmed || 0;
    const totalPages = ov.pageCount || (ov.pages || []).length;
    const openQs = ov.openQuestionCount || 0;
    const unanalyzedCount = (ov.pages || []).filter(p => p.status === '未分析' || p.status === 'pending' || p.stale).length;

    let customSubdirs = [];
    try { customSubdirs = JSON.parse(localStorage.getItem('webuddy.kb.customSubdirs') || '[]'); } catch (_) { customSubdirs = []; }
    if (!Array.isArray(customSubdirs)) customSubdirs = [];
    const mergedRepos = kbState.repos.slice();
    customSubdirs.forEach(p => {
      if (p && !mergedRepos.some(r => r.localPath === p)) {
        const seg = String(p).replace(/\/+$/, '').split('/').pop() || p;
        mergedRepos.push({ localPath: p, projectName: '局部目录 · ' + seg, exists: true, hasGraph: true, customSubdir: true });
      }
    });
    const repoSelectHTML =
      '<select id="wbKbProjectSelect" aria-label="选择已导入项目仓库" style="min-width:240px">' +
        (mergedRepos.length === 0
          ? '<option value="">尚未导入代码仓库，可直接点右侧「局部/子目录扫描」或上传共享文档</option>'
          : ((!kbState.repoPath ? '<option value="" selected>当前项目尚未就绪仓库（可先绑定或切换）</option>' : '') +
            mergedRepos.map(r => {
              const tag = r.customSubdir ? '（局部自由目录）' : (!r.exists ? '（目录不存在）' : r.hasGraph ? ' · 已建图谱' : r.hasKb ? ' · 有知识页' : ' · 待扫描');
              return '<option value="' + esc(r.localPath) + '" ' + (r.localPath === kbState.repoPath ? 'selected' : '') + '>' + esc(r.projectName + tag) + '</option>';
            }).join(''))) +
      '</select>' +
      ((mergedRepos.length === 0 || !kbState.repoPath) ? '<button type="button" class="button primary" id="wbKbGotoNewProjBtn">绑定 / 导入代码仓库 →</button>' : '');
    const repoErrorBanner = kbState.repoLoadError
      ? '<div style="margin-bottom:12px;padding:10px 14px;border-radius:10px;background:rgba(220,38,38,.08);border:1px solid rgba(220,38,38,.28);display:flex;align-items:center;justify-content:space-between;gap:12px"><span style="color:#b91c1c;font-size:13px">' + ic('alert-triangle', 14) + ' 加载仓库列表失败：' + esc(kbState.repoLoadError) + '</span><button type="button" class="button ghost small" id="wbKbRetryLoadBtn">重试加载</button></div>'
      : (!kbState.repoPath && !ov.built
        ? '<div style="margin-bottom:12px;padding:12px 14px;border-radius:10px;background:rgba(79,70,229,.06);border:1px solid rgba(79,70,229,.22);display:flex;align-items:center;justify-content:space-between;gap:12px;flex-wrap:wrap"><span style="font-size:13px">当前项目尚未就绪本地代码仓库（如刚绑定远端仓库，后台正在异步镜像克隆，稍后刷新即可查看图谱）。</span><button type="button" class="button ghost small" id="wbKbRetryLoadBtn">刷新检查</button></div>'
        : '');

    const scCount = (kbState.statecharts && Array.isArray(kbState.statecharts.charts)) ? kbState.statecharts.charts.length : 0;
    const isSimpleOrDoc = document.body.classList.contains('wb-simple-mode') || ov.kbMode === 'doc_fallback' || ov.kbMode === 'empty';
    const prefs = readKbViewPrefs();
    const pinnedSet = new Set(prefs.pinned);
    const viewLabel = v => {
      const base = isSimpleOrDoc && v.simpleLabel ? v.simpleLabel : v.label;
      if (v.id === 'statecharts' && scCount) return base + ' (' + scCount + ')';
      if (v.id === 'questions' && openQs) return base + ' (' + openQs + ')';
      return base;
    };
    const pinnedTabs = KB_ALL_VIEWS.filter(v => pinnedSet.has(v.id));
    const extraTabs = KB_ALL_VIEWS.filter(v => !pinnedSet.has(v.id));
    const activeExtra = extraTabs.find(t => t.id === kbState.tab);
    const viewPrefsPopoverHTML = kbState.showViewPrefs
      ? '<div id="wbKbViewPrefsPopover" role="dialog" aria-label="自定义视角" style="position:absolute;right:0;top:calc(100% + 6px);z-index:60;width:340px;max-width:90vw;padding:12px 14px;border-radius:12px;border:1px solid var(--line,#cbd5e1);background:var(--panel,#fff);color:var(--text,#0f172a);box-shadow:0 12px 32px rgba(15,23,42,0.18)">' +
          '<div style="display:flex;align-items:center;justify-content:space-between;gap:8px;margin-bottom:8px">' +
            '<strong style="font-size:13px;display:inline-flex;align-items:center;gap:6px">' + ic('sliders-horizontal', 13) + ' 自定义视角（' + KB_ALL_VIEWS.length + ' 项）</strong>' +
            '<div style="display:flex;gap:6px">' +
              '<button type="button" class="button ghost small" id="wbKbResetViewPrefsBtn" style="padding:2px 8px;font-size:11.5px">恢复默认</button>' +
              '<button type="button" class="button ghost small" id="wbKbCloseViewPrefsBtn" aria-label="关闭" style="padding:2px 6px">' + ic('x', 13) + '</button>' +
            '</div>' +
          '</div>' +
          '<p style="margin:0 0 8px;font-size:11.5px;color:var(--muted,#64748b)">勾选固定在顶部标签栏，未勾选自动收进「更多视角」，并可设置默认打开的视角。</p>' +
          '<div style="display:grid;gap:5px;max-height:320px;overflow-y:auto">' +
            KB_ALL_VIEWS.map(v => {
              const isPinned = pinnedSet.has(v.id);
              const isDef = prefs.defaultTab === v.id;
              return (
                '<div style="display:flex;align-items:center;justify-content:space-between;gap:8px;padding:5px 8px;border-radius:8px;border:1px solid var(--line,#e2e8f0)">' +
                  '<label style="display:flex;align-items:center;gap:7px;font-size:12.5px;cursor:pointer;flex:1;min-width:0">' +
                    '<input type="checkbox" data-kb-pin-toggle="' + esc(v.id) + '"' + (isPinned ? ' checked' : '') + '>' +
                    '<span style="overflow:hidden;text-overflow:ellipsis;white-space:nowrap">' + esc(v.label) + '</span>' +
                  '</label>' +
                  '<button type="button" class="button ' + (isDef ? 'primary' : 'ghost') + ' small" data-kb-set-default="' + esc(v.id) + '" style="padding:2px 8px;font-size:11px;flex-shrink:0">' +
                    (isDef ? (ic('check', 11) + ' 默认') : '设为默认') +
                  '</button>' +
                '</div>'
              );
            }).join('') +
          '</div>' +
        '</div>'
      : '';

    root.innerHTML =
      '<div class="wb-page">' +
        '<div class="wb-header">' +
          '<div><h1>' + (isSimpleOrDoc ? '我的资料与知识库' : '知识库') + '</h1><p class="wb-subtitle">' + (isSimpleOrDoc ? '上传文档、扫描任意文件夹，直接向 AI 提问并沉淀团队经验。' : '项目知识空间、看架构、业务状态与数据流、查改动影响，3 秒定位到代码。') + '</p></div>' +
          '<div class="wb-toolbar">' +
            repoSelectHTML +
            '<button type="button" class="button primary" id="wbKbQuickUploadBtn">+ 上传文档 / 资料</button>' +
            '<button type="button" class="button ' + (ov.built ? 'ghost' : 'primary') + '" id="wbKbScanBtn" ' + (kbState.scanning ? 'disabled' : '') + '>' + (kbState.scanning ? '扫描中…' : (ov.built ? '更新图谱' : '扫描图谱')) + '</button>' +
            '<button type="button" class="button ghost" id="wbKbCustomPathBtn" title="支持只扫描某个子目录（如 server/）或独立文档目录，无需绑定完整项目">' + ic('folder-open', 13) + ' 扫描文件夹</button>' +
            (ov.built
              ? '<button type="button" class="button ' + (unanalyzedCount > 0 ? 'primary' : 'ghost') + '" id="wbKbBatchAiBtn" ' + (kbState.batchRunning ? 'disabled' : '') + '>' +
                  (kbState.batchRunning ? '后台补全中…' : (unanalyzedCount > 0 ? ('AI 补全知识 (' + unanalyzedCount + ')') : 'AI 增量刷新')) +
                '</button>'
              : '') +
            '<input type="search" id="wbKbSearchInput" value="' + esc(kbState.searchQuery) + '" placeholder="搜文档 / 业务 / 关键词…">' +
            '<button type="button" class="button ghost" id="wbKbSearchBtn">搜索</button>' +
          '</div>' +
        '</div>' +
        '<div class="wb-tabs" style="align-items:center;position:relative">' +
          pinnedTabs.map(v =>
            '<button type="button" class="wb-tab ' + (kbState.tab === v.id ? 'active' : '') + '" data-kb-tab="' + esc(v.id) + '">' + esc(viewLabel(v)) + '</button>'
          ).join('') +
          (extraTabs.length
            ? ('<select id="wbKbMoreTabSelect" aria-label="更多视角" style="margin-left:auto;min-width:140px;height:32px;font-size:13px">' +
                '<option value="">更多视角</option>' +
                extraTabs.map(t => '<option value="' + esc(t.id) + '"' + (activeExtra && activeExtra.id === t.id ? ' selected' : '') + '>' + esc(viewLabel(t)) + '</option>').join('') +
              '</select>')
            : '') +
          '<span class="wb-meta" style="font-size:12px;' + (extraTabs.length ? '' : 'margin-left:auto') + '">' + (isSimpleOrDoc ? ((ov.pageCount || 0) + ' 份知识页') : (((ov.domains || []).length) + ' 域 · ' + (ov.flowCount || 0) + ' 流程 · ' + (ov.tableCount || 0) + ' 表')) + '</span>' +
          '<div id="wbKbViewPrefsWrap" style="position:relative;display:inline-flex;align-items:center">' +
            '<button type="button" class="button ghost small" id="wbKbViewPrefsBtn" aria-haspopup="dialog" aria-expanded="' + (kbState.showViewPrefs ? 'true' : 'false') + '">' + ic('sliders-horizontal', 13) + ' 自定义视角</button>' +
            viewPrefsPopoverHTML +
          '</div>' +
        '</div>' +
        repoErrorBanner +
        ((ov.kbMode === 'doc_fallback' || ov.kbMode === 'partial_fallback')
          ? '<div style="margin-bottom:12px;padding:10px 14px;border-radius:10px;background:rgba(16,185,129,.08);border:1px solid rgba(16,185,129,.28);display:flex;align-items:center;justify-content:space-between;gap:12px;flex-wrap:wrap"><span style="color:#047857;font-size:13px">' + ic('shield-check', 14) + ' <strong>已自动启用知识库保底模式（' + (ov.kbMode === 'doc_fallback' ? '非代码 / 纯文档目录' : '残缺或轻代码目录') + '）</strong>：已按目录与文档标题自动提取 ' + (ov.pageCount || 0) + ' 份保底知识页，支持直接全文行号检索与 AI 对话问答。</span></div>'
          : '') +
        bodyHTML +
      '</div>';

    root.querySelector('#wbKbRetryLoadBtn')?.addEventListener('click', () => loadKnowledgeBaseView());
    root.querySelector('#wbKbQuickUploadBtn')?.addEventListener('click', () => {
      kbState.tab = 'shared';
      kbState.showReqForm = true;
      render();
      loadSharedKB();
    });
    root.querySelector('#wbKbCustomPathBtn')?.addEventListener('click', async () => {
      const base = kbState.repoPath || '';
      const val = typeof window.afPrompt === 'function'
        ? await window.afPrompt({
            title: '自由扫描子目录或局部代码路径',
            message: '无需完整 Git 项目：输入相对当前仓库的子目录（如 server 或 src/billing）或服务器绝对路径，即可立即建立局部知识图谱。',
            defaultValue: base ? (base.replace(/\/+$/, '') + '/server') : ''
          })
        : '';
      if (!val || !String(val).trim()) return;
      let target = String(val).trim();
      if (!target.startsWith('/') && base) {
        target = base.replace(/\/+$/, '') + '/' + target.replace(/^\/+/, '');
      }
      kbState.repoPath = target;
      kbState.statecharts = null;
      localStorage.setItem('webuddy.kb.repoPath', target);
      try {
        const saved = JSON.parse(localStorage.getItem('webuddy.kb.customSubdirs') || '[]');
        const next = Array.isArray(saved) ? saved.filter(x => x !== target) : [];
        next.unshift(target);
        localStorage.setItem('webuddy.kb.customSubdirs', JSON.stringify(next.slice(0, 12)));
      } catch (_) {}
      await scanRepo();
    });

    const projSel = root.querySelector('#wbKbProjectSelect');
    if (projSel) {
      projSel.addEventListener('change', e => {
        if (e.target.value) {
          kbState.repoPath = e.target.value;
          localStorage.setItem('webuddy.kb.repoPath', kbState.repoPath);
          const pickedRepo = kbState.repos.find(r => r.localPath === kbState.repoPath);
          if (pickedRepo && pickedRepo.projectId && window.state) {
            if (typeof window.switchProject === 'function' && window.state.projectFilter !== pickedRepo.projectId) {
              window.switchProject(pickedRepo.projectId);
              return;
            }
            window.state.projectFilter = pickedRepo.projectId;
            try { localStorage.setItem('agentflow.activeProject', pickedRepo.projectId); } catch (_) {}
            const globalSel = document.getElementById('projectSwitcher') || document.getElementById('projectFilter');
            if (globalSel && globalSel.value !== pickedRepo.projectId) {
              globalSel.value = pickedRepo.projectId;
              window.HuiSelect?.sync?.(globalSel);
            }
          }
          kbState.reqSeq++;
          kbState.statecharts = null;
          kbState.searchHits = null;
          kbState.docContent = null;
          kbState.docInlinePin = null;
          kbState.chainResult = null;
          kbState.impactResult = null;
          kbState.evidenceResult = null;
          kbState.questions = null;
          kbState.projectKnowledge = { projectId: '', loading: false, error: '', data: null, previewId: '' };
          loadKnowledgeBaseView();
        }
      });
    }
    const repoInput = root.querySelector('#wbKbRepoInput');
    if (repoInput) repoInput.addEventListener('input', e => { kbState.repoPath = e.target.value; });
    const searchInput = root.querySelector('#wbKbSearchInput');
    if (searchInput) {
      searchInput.addEventListener('input', e => { kbState.searchQuery = e.target.value; });
      searchInput.addEventListener('keydown', e => { if (e.key === 'Enter') runSearch(); });
    }
    root.querySelector('#wbKbPickFolderBtn')?.addEventListener('click', pickAndImportLocalRepo);
    root.querySelector('#wbKbScanBtn')?.addEventListener('click', scanRepo);
    root.querySelector('#wbKbBatchAiBtn')?.addEventListener('click', async () => {
      const pickedRepo = kbState.repos.find(r => r.localPath === kbState.repoPath);
      const pid = (pickedRepo && pickedRepo.projectId) || (window.state && window.state.projectFilter) || '';
      if (!pid) { notify('请先选择项目仓库'); return; }
      kbState.batchRunning = true;
      render();
      try {
        const res = await reqJSON('/api/webuddy/kb/batch-update', {
          method: 'POST',
          body: JSON.stringify({ projectId: pid, limit: 3, async: true, all: true }),
        });
        if (res && res.ok) {
          notify('已启动后台知识补全与溯源校验，右下角胶囊实时显示进度，完成后本页自动刷新');
          window.dispatchEvent(new CustomEvent('webuddy:tasks-changed'));
        }
      } catch (err) {
        kbState.batchRunning = false;
        notify(err.message || '启动后台知识补全失败');
        render();
      }
    });
    root.querySelector('#wbCopyMcpBtn')?.addEventListener('click', () => {
      const url = location.origin + '/api/webuddy/kb/mcp';
      navigator.clipboard?.writeText(url).then(() => notify('已复制 MCP 地址：' + url)).catch(() => notify(url));
    });
    root.querySelector('#wbKbSearchBtn')?.addEventListener('click', runSearch);
    root.querySelector('#wbClearSearch')?.addEventListener('click', () => { kbState.searchQuery = ''; kbState.searchHits = null; render(); });
    const ensureStatecharts = () => {
      if (kbState.statecharts !== null) { render(); return; }
      const q = kbState.repoPath ? ('?repoPath=' + encodeURIComponent(kbState.repoPath)) : '';
      render();
      reqJSON('/api/webuddy/kb/statecharts' + q).then(sc => { kbState.statecharts = sc; render(); }).catch(() => { kbState.statecharts = { charts: [] }; render(); });
    };
    const selectKbTab = nextTab => {
      if (!nextTab || !KB_VALID_VIEW_IDS.has(nextTab)) return;
      kbState.tab = nextTab;
      kbState.showViewPrefs = false;
      try { sessionStorage.setItem('webuddy.kb.tab', kbState.tab); } catch (_) {}
      if (kbState.tab === 'questions' && kbState.questions === null) loadQuestions();
      else if (kbState.tab === 'shared') loadSharedKB();
      else if (kbState.tab === 'statecharts') ensureStatecharts();
      else if (kbState.tab === 'docs') {
        const pid = activeProjectId();
        if (pid && (!kbState.projectKnowledge?.data || kbState.projectKnowledge.projectId !== pid)) {
          loadProjectKnowledge(pid);
        } else {
          render();
        }
      } else render();
    };
    root.querySelectorAll('[data-kb-tab]').forEach(btn => {
      btn.addEventListener('click', () => selectKbTab(btn.dataset.kbTab));
    });
    root.querySelector('#wbKbMoreTabSelect')?.addEventListener('change', e => {
      if (!e.target.value) return;
      selectKbTab(e.target.value);
    });
    root.querySelector('#wbKbViewPrefsBtn')?.addEventListener('click', e => {
      e.stopPropagation();
      kbState.showViewPrefs = !kbState.showViewPrefs;
      render();
    });
    root.querySelector('#wbKbCloseViewPrefsBtn')?.addEventListener('click', () => {
      kbState.showViewPrefs = false;
      render();
    });
    root.querySelector('#wbKbResetViewPrefsBtn')?.addEventListener('click', () => {
      writeKbViewPrefs(KB_DEFAULT_VIEW_PREFS);
      kbState.tab = KB_DEFAULT_VIEW_PREFS.defaultTab;
      try { sessionStorage.setItem('webuddy.kb.tab', kbState.tab); } catch (_) {}
      notify('已恢复默认知识库视角与顺序');
      render();
    });
    root.querySelectorAll('[data-kb-pin-toggle]').forEach(inp => {
      inp.addEventListener('change', () => {
        const id = inp.dataset.kbPinToggle;
        const cur = readKbViewPrefs();
        const set = new Set(cur.pinned);
        if (inp.checked) {
          set.add(id);
        } else {
          if (set.size <= 1) {
            inp.checked = true;
            notify('顶部至少保留 1 个常用视角');
            return;
          }
          set.delete(id);
        }
        const nextPinned = KB_ALL_VIEWS.map(v => v.id).filter(vid => set.has(vid));
        writeKbViewPrefs({ pinned: nextPinned, defaultTab: cur.defaultTab });
        render();
      });
    });
    root.querySelectorAll('[data-kb-set-default]').forEach(btn => {
      btn.addEventListener('click', () => {
        const id = btn.dataset.kbSetDefault;
        if (!KB_VALID_VIEW_IDS.has(id)) return;
        const cur = readKbViewPrefs();
        writeKbViewPrefs({ pinned: cur.pinned, defaultTab: id });
        const label = KB_ALL_VIEWS.find(v => v.id === id)?.label || id;
        notify('已将「' + label + '」设为默认视角');
        render();
      });
    });

    root.querySelector('#wbRefreshProjKbBtn')?.addEventListener('click', () => {
      loadProjectKnowledge(activeProjectId(), true);
    });
    root.querySelector('#wbJumpSharedKbBtn')?.addEventListener('click', () => {
      kbState.sharedQuery = '';
      selectKbTab('shared');
    });
    root.querySelectorAll('[data-pk-preview]').forEach(btn => {
      btn.addEventListener('click', () => {
        const id = btn.dataset.pkPreview;
        kbState.projectKnowledge.previewId = kbState.projectKnowledge.previewId === id ? '' : id;
        render();
      });
    });
    root.querySelectorAll('[data-pk-confirm]').forEach(btn => {
      btn.addEventListener('click', async () => {
        const id = btn.dataset.pkConfirm;
        if (!id) return;
        try {
          await reqJSON('/api/webuddy/kb/shared/' + encodeURIComponent(id) + '/confirm', { method: 'POST' });
          notify('已确认生效，将在后续代码审查中作为项目参考/底线');
          await loadProjectKnowledge(activeProjectId(), true);
        } catch (err) {
          notify(err.message || '确认失败');
        }
      });
    });
    root.querySelectorAll('[data-pk-resolve]').forEach(btn => {
      btn.addEventListener('click', async () => {
        const id = btn.dataset.pkResolve;
        if (!id) return;
        try {
          await reqJSON('/api/webuddy/kb/shared/' + encodeURIComponent(id) + '/resolve-conflict', { method: 'POST' });
          notify('已标记该条经验冲突已核对');
          await loadProjectKnowledge(activeProjectId(), true);
        } catch (err) {
          notify(err.message || '操作失败');
        }
      });
    });
    root.querySelectorAll('[data-pk-jump-shared]').forEach(btn => {
      btn.addEventListener('click', () => {
        kbState.sharedQuery = btn.dataset.pkTitle || '';
        selectKbTab('shared');
      });
    });
    root.querySelector('#wbDocScopeFilter')?.addEventListener('change', e => { kbState.docScopeFilter = e.target.value; render(); });
    root.querySelector('#wbDocStatusFilter')?.addEventListener('change', e => { kbState.docStatusFilter = e.target.value; render(); });
    root.querySelector('#wbKbGotoNewProjBtn')?.addEventListener('click', () => {
      if (typeof window.switchView === 'function') window.switchView('projects');
      setTimeout(() => { if (typeof window.openProjectWizard === 'function') window.openProjectWizard(); }, 80);
    });
    const docFilterInput = root.querySelector('#wbDocQuickFilter');
    if (docFilterInput) {
      let composing = false;
      const applyDocQuickFilter = () => {
        kbState.docQuickFilter = docFilterInput.value;
        const q = (kbState.docQuickFilter || '').trim().toLowerCase();
        root.querySelectorAll('[data-open-doc]').forEach(el => {
          const text = ((el.textContent || '') + ' ' + (el.dataset.openDoc || '')).toLowerCase();
          el.style.display = (!q || text.includes(q)) ? '' : 'none';
        });
      };
      docFilterInput.addEventListener('compositionstart', () => { composing = true; });
      docFilterInput.addEventListener('compositionend', () => { composing = false; applyDocQuickFilter(); });
      docFilterInput.addEventListener('input', e => {
        if (composing || e.isComposing) return;
        applyDocQuickFilter();
      });
    }
    root.querySelector('#wbConfirmPageBtn')?.addEventListener('click', e => confirmCurrentPage(e.currentTarget.dataset.pageId));

    const chainInput = root.querySelector('#wbChainQueryInput');
    if (chainInput) {
      chainInput.addEventListener('input', e => { kbState.chainQuery = e.target.value; });
      chainInput.addEventListener('keydown', e => { if (e.key === 'Enter') runChainQuery(); });
    }
    root.querySelector('#wbRunChainBtn')?.addEventListener('click', runChainQuery);

    const impInput = root.querySelector('#wbImpactTargetInput');
    if (impInput) {
      impInput.addEventListener('input', e => { kbState.impactTarget = e.target.value; });
      impInput.addEventListener('keydown', e => { if (e.key === 'Enter') runImpactAnalysis(); });
    }
    root.querySelector('#wbImpactDepthSelect')?.addEventListener('change', e => { kbState.impactDepth = Number(e.target.value) || 3; });
    root.querySelector('#wbRunImpactBtn')?.addEventListener('click', runImpactAnalysis);
    root.querySelectorAll('[data-impact-cite]').forEach(btn => {
      btn.addEventListener('click', () => {
        kbState.evidenceRef = btn.dataset.impactCite;
        kbState.tab = 'evidence';
        verifyEvidence();
      });
    });

    root.querySelector('#wbNewQText')?.addEventListener('input', e => { kbState.newQuestionText = e.target.value; });
    root.querySelector('#wbNewQPages')?.addEventListener('input', e => { kbState.newQuestionPages = e.target.value; });

    // Shared Team Knowledge Hub bindings
    root.querySelector('#wbSharedSearchInput')?.addEventListener('keydown', e => {
      if (e.key === 'Enter') {
        kbState.sharedQuery = e.target.value;
        loadSharedKB();
      }
    });
    root.querySelector('#wbSharedSearchBtn')?.addEventListener('click', () => {
      kbState.sharedQuery = root.querySelector('#wbSharedSearchInput')?.value || '';
      loadSharedKB();
    });
    root.querySelector('#wbSharedSyncProjBtn')?.addEventListener('click', async () => {
      const picked = kbState.repos.find(r => r.localPath === kbState.repoPath);
      const pid = picked?.projectId || window.state?.projectFilter || '';
      if (!pid) { notify('请先选择一个已导入的项目'); return; }
      try {
        const res = await reqJSON('/api/webuddy/kb/shared/sync-project', {
          method: 'POST',
          body: JSON.stringify({ projectId: pid }),
        });
        notify(`已同步 ${res.synced || 0} 篇项目知识页到当前租户共享知识库`);
        loadSharedKB();
      } catch (err) {
        notify(err.message || '同步失败');
      }
    });
    const sharedForm = root.querySelector('#wbSharedPublishForm');
    if (sharedForm) {
      sharedForm.addEventListener('submit', async e => {
        e.preventDefault();
        const fd = new FormData(sharedForm);
        const picked = kbState.repos.find(r => r.localPath === kbState.repoPath);
        try {
          await reqJSON('/api/webuddy/kb/shared', {
            method: 'POST',
            body: JSON.stringify({
              title: fd.get('title'),
              summary: fd.get('summary'),
              content: fd.get('content'),
              sourceType: 'experience',
              sourceProjectId: picked?.projectId || window.state?.projectFilter || '',
              sourceProjectName: picked?.projectName || '',
              tags: String(fd.get('tags') || '').split(/[,，\s]+/).map(s => s.trim()).filter(Boolean),
            }),
          });
          notify('已发布至当前租户团队共享知识库');
          kbState.showSharedForm = false;
          loadSharedKB();
        } catch (err) {
          notify(err.message || '发布失败');
        }
      });
    }
    root.querySelector('#wbSharedToggleFormBtn')?.addEventListener('click', () => {
      kbState.showSharedForm = !kbState.showSharedForm;
      render();
    });
    root.querySelector('#wbReqToggleFormBtn')?.addEventListener('click', () => {
      kbState.showReqForm = !kbState.showReqForm;
      render();
    });
    root.querySelector('#wbReqDocFileInput')?.addEventListener('change', async ev => {
      const f = ev.target.files && ev.target.files[0];
      if (!f) return;
      const text = await f.text();
      const titleInp = root.querySelector('#wbReqDocTitle');
      const contentInp = root.querySelector('#wbReqDocContent');
      if (titleInp && !titleInp.value.trim()) titleInp.value = f.name.replace(/\.(md|txt|markdown)$/i, '');
      if (contentInp) contentInp.value = text;
    });
    const reqDocForm = root.querySelector('#wbReqDocForm');
    if (reqDocForm) {
      reqDocForm.addEventListener('submit', async e => {
        e.preventDefault();
        const fd = new FormData(reqDocForm);
        const picked = kbState.repos.find(r => r.localPath === kbState.repoPath);
        const pid = picked?.projectId || window.state?.projectFilter || 'personal-free';
        try {
          const res = await reqJSON('/api/webuddy/kb/requirements', {
            method: 'POST',
            body: JSON.stringify({
              projectId: pid,
              title: fd.get('title'),
              docUrl: fd.get('docUrl'),
              content: fd.get('content'),
            }),
          });
          kbState.reqConflicts = res.conflicts || [];
          kbState.showReqForm = false;
          notify(kbState.reqConflicts.length
            ? `需求文档已保存，检测到 ${kbState.reqConflicts.length} 处需求与代码冲突`
            : '需求文档已保存，暂未发现与代码图谱冲突');
          loadSharedKB();
        } catch (err) {
          notify(err.message || '保存需求文档失败');
        }
      });
    }
    root.querySelectorAll('[data-resolve-conflict]').forEach(btn => {
      btn.addEventListener('click', async () => {
        try {
          await reqJSON('/api/webuddy/kb/shared/' + encodeURIComponent(btn.dataset.resolveConflict) + '/resolve-conflict', { method: 'POST' });
          notify('已标记该条知识冲突已核对');
          loadSharedKB();
        } catch (err) {
          notify(err.message || '操作失败');
        }
      });
    });
    root.querySelectorAll('[data-confirm-kb]').forEach(btn => {
      btn.addEventListener('click', async () => {
        try {
          await reqJSON('/api/webuddy/kb/shared/' + encodeURIComponent(btn.dataset.confirmKb) + '/confirm', { method: 'POST' });
          notify('已人工确认，该需求文档将在后续代码审查中作为参考资料');
          loadSharedKB();
        } catch (err) {
          notify(err.message || '确认失败');
        }
      });
    });
    // Step 4: Load & render TMH Observational History Comparison (With TMH vs Without TMH)
    const tmhBox = root.querySelector('#wbTmhImpactBox');
    if (tmhBox && kbState.tab === 'shared') {
      const picked = kbState.repos.find(r => r.localPath === kbState.repoPath);
      const pid = picked?.projectId || window.state?.projectFilter || '';
      const q = pid ? ('?projectId=' + encodeURIComponent(pid)) : '';
      reqJSON('/api/codereview/tmh-impact' + q).then(rep => {
        if (!tmhBox.isConnected || !rep || !rep.ok) return;
        const w = rep.withTMH || {};
        const wo = rep.withoutTMH || {};
        const fmtPct = v => (v === null || v === undefined) ? '待积累' : (v + '%');
        const fmtMin = v => (v === null || v === undefined) ? '待积累' : (v + ' 分钟');
        const delta = rep.delta || {};
        const deltaPills = [
          delta.validRateDiffPct !== undefined ? '<span class="wb-badge pass">有效率 ' + (delta.validRateDiffPct >= 0 ? '+' : '') + delta.validRateDiffPct + '%</span>' : '',
          delta.minutesSavedPct !== undefined ? '<span class="wb-badge info">人工复核耗时 ' + (delta.minutesSavedPct >= 0 ? '节省 ' : '增加 ') + Math.abs(delta.minutesSavedPct) + '%</span>' : '',
        ].filter(Boolean).join(' ');
        tmhBox.innerHTML =
          '<details style="padding:12px 14px;border-radius:12px;border:1px solid rgba(79,70,229,0.28);background:linear-gradient(180deg,rgba(79,70,229,0.04),transparent)"' + (rep.totalReviews > 0 ? ' open' : '') + '>' +
            '<summary style="cursor:pointer;font-weight:700;font-size:13.5px;display:flex;align-items:center;justify-content:space-between;gap:8px;flex-wrap:wrap">' +
              '<span>' + ic('bar-chart-2', 14) + ' 业务图谱（TMH）历史观察数据（非对照实验 · 共 ' + (rep.totalReviews || 0) + ' 次审查）</span>' +
              '<span>' + (deltaPills || '<span class="wb-badge unknown">' + (rep.sampleSufficient ? '已达每组 ≥10 条样本' : '每组满 10 条样本后显示差值结论') + '</span>') + '</span>' +
            '</summary>' +
            '<table style="width:100%;border-collapse:collapse;font-size:12.5px;margin-top:10px">' +
              '<thead><tr style="border-bottom:1px solid #e2e8f0;text-align:left;color:#64748b"><th style="padding:6px">对比维度</th><th style="padding:6px">有图谱（TMH）</th><th style="padding:6px">无图谱</th></tr></thead>' +
              '<tbody>' +
                '<tr style="border-bottom:1px solid #f1f5f9"><td style="padding:6px">审查样本数</td><td style="padding:6px"><b>' + (w.reviewCount || 0) + '</b> 次</td><td style="padding:6px">' + (wo.reviewCount || 0) + ' 次</td></tr>' +
                '<tr style="border-bottom:1px solid #f1f5f9"><td style="padding:6px">AI 发现有效率（越高越好）</td><td style="padding:6px"><b>' + fmtPct(w.validRate) + '</b></td><td style="padding:6px">' + fmtPct(wo.validRate) + '</td></tr>' +
                '<tr style="border-bottom:1px solid #f1f5f9"><td style="padding:6px">AI 误报率（越低越好）</td><td style="padding:6px"><b>' + fmtPct(w.falsePositiveRate) + '</b></td><td style="padding:6px">' + fmtPct(wo.falsePositiveRate) + '</td></tr>' +
                '<tr style="border-bottom:1px solid #f1f5f9"><td style="padding:6px">场均人工补漏数（越低越好）</td><td style="padding:6px"><b>' + (w.feedbackReviews ? w.humanMissedPerReview : '待积累') + '</b></td><td style="padding:6px">' + (wo.feedbackReviews ? wo.humanMissedPerReview : '待积累') + '</td></tr>' +
                '<tr style="border-bottom:1px solid #f1f5f9"><td style="padding:6px">场均人工复核耗时（越低越好）</td><td style="padding:6px"><b>' + fmtMin(w.avgHumanMinutes) + '</b></td><td style="padding:6px">' + fmtMin(wo.avgHumanMinutes) + '</td></tr>' +
                '<tr><td style="padding:6px">首轮通过率</td><td style="padding:6px"><b>' + fmtPct(w.firstPassRate) + '</b></td><td style="padding:6px">' + fmtPct(wo.firstPassRate) + '</td></tr>' +
              '</tbody>' +
            '</table>' +
          '</details>';
      }).catch(() => {});
      reqJSON('/api/webuddy/kb/requirements/conflicts' + q).then(res => {
        if (res && res.ok && Array.isArray(res.conflicts) && res.conflicts.length !== (kbState.reqConflicts || []).length) {
          kbState.reqConflicts = res.conflicts;
          render();
        }
      }).catch(() => {});
    }
    root.querySelectorAll('[data-shared-del]').forEach(btn => {
      btn.addEventListener('click', async () => {
        try {
          await reqJSON('/api/webuddy/kb/shared/' + encodeURIComponent(btn.dataset.sharedDel), { method: 'DELETE' });
          notify('已删除共享知识条目');
          loadSharedKB();
        } catch (err) {
          notify(err.message || '删除失败');
        }
      });
    });
    root.querySelector('#wbAskQBtn')?.addEventListener('click', submitNewQuestion);
    root.querySelector('#wbReloadQBtn')?.addEventListener('click', loadQuestions);
    root.querySelectorAll('[data-answer-submit]').forEach(btn => {
      btn.addEventListener('click', () => {
        const num = btn.dataset.answerSubmit;
        const inp = root.querySelector('[data-answer-input="' + num + '"]');
        submitAnswerQuestion(num, inp ? inp.value : '');
      });
    });
    root.querySelectorAll('[data-kb-doc]').forEach(btn => {
      btn.addEventListener('click', () => openDoc(btn.dataset.kbDoc, true));
    });
    root.querySelector('#wbDocBackBtn')?.addEventListener('click', () => {
      const prev = kbState.docHistory.pop();
      if (prev) openDoc(prev, false);
    });
    root.querySelector('#wbToggleDocRaw')?.addEventListener('click', () => {
      kbState.docRawMode = !kbState.docRawMode;
      render();
    });
    root.querySelector('#wbCloseDocPin')?.addEventListener('click', () => {
      kbState.docInlinePin = null;
      render();
    });
    root.querySelectorAll('[data-wiki-open]').forEach(link => {
      link.addEventListener('click', e => {
        e.preventDefault();
        openDoc(link.dataset.wikiOpen, true);
      });
    });
    root.querySelectorAll('[data-wiki-cite], [data-kb-cite]').forEach(btn => {
      btn.addEventListener('click', async () => {
        const ref = btn.dataset.wikiCite || btn.dataset.kbCite;
        if (!kbState.repoPath.trim()) { notify('请先选择仓库路径'); return; }
        try {
          kbState.docInlinePin = await reqJSON('/api/webuddy/kb/verify-evidence', {
            method: 'POST',
            body: JSON.stringify({ repoPath: kbState.repoPath.trim(), ref }),
          });
        } catch (err) {
          kbState.docInlinePin = { where: ref, error: err.message };
        }
        render();
      });
    });
    const evInput = root.querySelector('#wbEvidenceRefInput');
    if (evInput) evInput.addEventListener('input', e => { kbState.evidenceRef = e.target.value; });
    root.querySelector('#wbVerifyEvidenceBtn')?.addEventListener('click', verifyEvidence);

    if (kbState.tab === 'blueprint' && window.WebuddyVisuals) {
      window.WebuddyVisuals.renderArchitectureBlueprint(root.querySelector('#wbBlueprintMount'), ov, {
        onCite: cite => {
          kbState.evidenceRef = cite;
          kbState.tab = 'evidence';
          verifyEvidence();
        },
      });
    }
    if (kbState.tab === 'er' && window.WebuddyVisuals) {
      window.WebuddyVisuals.renderERGraph(root.querySelector('#wbERMount'), ov, {
        onCite: cite => {
          kbState.evidenceRef = cite;
          kbState.tab = 'evidence';
          verifyEvidence();
        },
      });
    }
    if (kbState.tab === 'statecharts' && window.WebuddyVisuals) {
      window.WebuddyVisuals.renderStatechartsView(root.querySelector('#wbStatechartsMount'), kbState.statecharts, {
        repoPath: kbState.repoPath,
        overview: ov,
      });
    }
    if (kbState.tab === 'taste' && window.WebuddyTasteGraph) {
      window.WebuddyTasteGraph.loadReport(root.querySelector('#wbKbTasteHost'), activeProjectId());
    }
  }

  // Live incremental refresh while background KB batch analysis is running,
  // so completed module cards appear in real time instead of staying frozen until the whole batch finishes.
  if (typeof document !== 'undefined' && typeof document.createElement === 'function' && typeof fetch === 'function') {
    const kbLiveTimer = setInterval(async () => {
      if (document.hidden || !kbState.batchRunning || !kbState.repoPath) return;
      const root = document.getElementById('knowledgebaseRoot');
      if (!root || root.offsetParent === null) return;
      // Never wipe user input while they are actively typing in a form/search field inside KB.
      const act = document.activeElement;
      if (act && root.contains(act) && /^(INPUT|TEXTAREA|SELECT)$/i.test(act.tagName)) return;
      try {
        const ov = await reqJSON('/api/webuddy/kb/overview?repoPath=' + encodeURIComponent(kbState.repoPath));
        if (ov) {
          kbState.overview = ov;
          render();
        }
      } catch (_) {}
    }, 8000);
    if (kbLiveTimer && typeof kbLiveTimer.unref === 'function') kbLiveTimer.unref();
  }

  window.addEventListener('webuddy:kb-updated', e => {
    kbState.batchRunning = false;
    if (e && e.detail && e.detail.status === 'error') {
      notify('知识补全未完成：' + (e.detail.error || '请稍后重试'));
    }
    const root = document.getElementById('knowledgebaseRoot');
    if (root && root.offsetParent !== null) {
      loadKnowledgeBaseView();
    } else {
      render();
    }
  });

  if (typeof document !== 'undefined') {
    document.addEventListener('pointerdown', e => {
      if (!kbState.showViewPrefs) return;
      const wrap = document.getElementById('wbKbViewPrefsWrap');
      if (wrap && e.target instanceof Element && wrap.contains(e.target)) return;
      kbState.showViewPrefs = false;
      render();
    });
    document.addEventListener('keydown', e => {
      if (e.key === 'Escape' && kbState.showViewPrefs) {
        kbState.showViewPrefs = false;
        render();
      }
    });
  }

  window.loadKnowledgeBaseView = loadKnowledgeBaseView;
  window.renderKnowledgeBaseView = render;
})();
