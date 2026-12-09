/* Webuddy v2 Code Review & Human Effectiveness Feedback Workbench */
(function () {
  function ic(name, size, opts) {
    if (typeof window === 'undefined' || typeof window.wbIcon !== 'function') return '';
    return window.wbIcon(name, opts ? Object.assign({ size: size || 13 }, opts) : (size || 13));
  }
  function dot(tone) {
    if (typeof window === 'undefined' || typeof window.wbDot !== 'function') return '';
    return window.wbDot(tone);
  }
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
    _lastProjectId: '',
  };

  // In-memory caches to make switching reviews, files, and tabs instant (<16ms)
  const detailCache = new Map();      // reviewId -> { detail, linkedRun, ts }
  const diffParseCache = new Map();   // `${reviewId}::${diffSha}` -> { fileStatsMap, totalAddLines, totalDelLines, fileDiffRowsMap }
  const diffFileCache = new Map();    // `${reviewId}::${filePath}` -> rows[]
  const sourceFileCache = new Map();  // `${repoPath}::${filePath}::${start}::${end}` -> data
  const evidenceCardCache = new Map();// reviewId -> card

  function cacheSet(map, key, val, maxEntries) {
    if (map.has(key)) map.delete(key);
    else if (map.size >= (maxEntries || 60)) {
      const oldest = map.keys().next().value;
      if (oldest !== undefined) map.delete(oldest);
    }
    map.set(key, val);
  }

  function invalidateReviewCache(reviewId) {
    if (!reviewId) return;
    detailCache.delete(reviewId);
    evidenceCardCache.delete(reviewId);
    const prefix = reviewId + '::';
    for (const k of diffFileCache.keys()) {
      if (k.startsWith(prefix)) diffFileCache.delete(k);
    }
  }

  function clearAllReviewCaches() {
    detailCache.clear();
    diffParseCache.clear();
    diffFileCache.clear();
    sourceFileCache.clear();
    evidenceCardCache.clear();
  }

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
    const res = await fetch(url, Object.assign({ headers: { 'Content-Type': 'application/json' }, credentials: 'same-origin' }, opts));
    const data = await res.json().catch(() => ({}));
    if (!res.ok) {
      const err = new Error(data.error || ('请求失败: ' + res.status));
      err.status = res.status;
      err.payload = data;
      throw err;
    }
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

  const VIEW_MODEL_FIELDS = [
    'effectiveStatus',
    'humanSignedOff',
    'humanDecision',
    'verificationSummary',
    'riskTier',
    'exempt409',
    'exempt409Reason',
    'blindSpots',
    'unacknowledgedBlindSpots',
    'hasPickupReceipt',
    'pickupReceipt',
    'businessSignoffStatus',
    'businessEndorsement',
    'displayState',
    'allowedActions',
    'blockingReasons',
  ];

  function syncMirroredViewModelFields(detail) {
    if (!detail || !detail.review) return;
    VIEW_MODEL_FIELDS.forEach(k => {
      if (detail.review[k] === undefined && detail[k] !== undefined) {
        detail.review[k] = detail[k];
      }
    });
  }

  function extractFileRef(txt) {
    const s = String(txt || '');
    const mBase = s.match(/([A-Za-z0-9_./-]+\.[A-Za-z0-9]{1,8}):base:L(\d+)/);
    if (mBase) return { file: mBase[1], line: Number(mBase[2]) };
    const m = s.match(/([A-Za-z0-9_./-]+\.[A-Za-z0-9]{1,8}):(\d+)/);
    return m ? { file: m[1], line: Number(m[2]) } : null;
  }

  function inspectApprovalGate(run) {
    if (!run) return { hasRun: false, waiting: false, nodeId: '', nodeName: '', status: '' };
    const status = String(run.status || '');
    const nodes = run.nodes || {};
    const nodeId = status === 'waiting'
      ? (Object.keys(nodes).find(id => nodes[id] && nodes[id].status === 'waiting_approval') || '')
      : '';
    const waiting = Boolean(nodeId);
    const wfNodes = (run.workflowSnapshot && run.workflowSnapshot.nodes) || [];
    const nodeDef = wfNodes.find(n => n.id === nodeId);
    const nodeName = (nodeDef && nodeDef.name) || nodeId;
    return { hasRun: true, waiting, nodeId, nodeName, status };
  }

  function deriveReviewViewModel(detail, linkedRun) {
    const d = detail || {};
    const r = d.review || {};
    const field = (k, fallback) => {
      if (r[k] !== undefined && r[k] !== null) return r[k];
      if (d[k] !== undefined && d[k] !== null) return d[k];
      return fallback;
    };

    const rawDisplayState = String(field('displayState', '') || '').toLowerCase();
    const rawAllowed = field('allowedActions', null);
    const allowedSet = Array.isArray(rawAllowed) ? new Set(rawAllowed.map(x => String(x || ''))) : null;
    const hasAction = (act, fallbackBool) => (allowedSet ? allowedSet.has(act) : Boolean(fallbackBool));

    const blindSpots = Array.isArray(field('blindSpots', [])) ? field('blindSpots', []) : [];
    const unacknowledgedBlindSpots = field('unacknowledgedBlindSpots', null) != null
      ? Number(field('unacknowledgedBlindSpots', 0))
      : blindSpots.filter(b => b && b.status !== 'acknowledged').length;
    const riskTier = String(field('riskTier', '') || '').toUpperCase();
    const exempt409 = Boolean(field('exempt409', false));
    const exempt409Reason = String(field('exempt409Reason', '') || '');
    const hasPickupReceipt = Boolean(field('hasPickupReceipt', false));
    const pickupReceipt = field('pickupReceipt', null);
    const businessSignoffStatus = String(field('businessSignoffStatus', '') || '').toLowerCase();
    const businessEndorsement = String(field('businessEndorsement', '') || '');
    const blockingReasons = Array.isArray(field('blockingReasons', [])) ? field('blockingReasons', []) : [];

    const feedbacks = d.feedback || [];
    const requirePeer = Boolean(d.peerReviewRequired);
    const delivery = d.delivery || null;
    const isSoloMode = delivery ? Boolean(delivery.soloMode) : !requirePeer;
    const serverStale = Boolean(d.stale || r.stale);
    const isStale = rawDisplayState ? rawDisplayState === 'stale' : Boolean(serverStale && !exempt409);

    const normalizeFbDecision = fb => {
      const dec = String((fb && fb.decision) || '').trim().toLowerCase();
      if (dec === 'approve' || dec === 'request_changes' || dec === 'comment') return dec;
      if (fb && fb.missed && fb.missed.length > 0) return 'request_changes';
      const hasValidBlocker = ((fb && fb.findings) || []).some(f => String(f.id || '').startsWith('blocking:') && String(f.verdict || '').toLowerCase() === 'valid');
      return hasValidBlocker ? 'request_changes' : 'approve';
    };
    const isSelfFeedback = fb => {
      const a = String((fb && fb.actor) || '').trim().toLowerCase();
      if (!a) return false;
      return a === String(r.createdBy || '').trim().toLowerCase() || a === String(r.writer || '').trim().toLowerCase();
    };

    const latestCurrentByActor = new Map();
    if (!isStale) {
      feedbacks.forEach(fb => {
        if (!fb.current || normalizeFbDecision(fb) === 'comment') return;
        const ak = String(fb.actor || fb.id || '').trim().toLowerCase();
        if (!latestCurrentByActor.has(ak)) latestCurrentByActor.set(ak, fb);
      });
    }
    const latestCurrentFbs = [...latestCurrentByActor.values()];
    const rejectedFbs = latestCurrentFbs.filter(fb => normalizeFbDecision(fb) === 'request_changes');
    const qualifyingFbs = latestCurrentFbs.filter(fb => normalizeFbDecision(fb) === 'approve' && (!requirePeer || !isSelfFeedback(fb)));
    const selfCurrentFbs = requirePeer
      ? latestCurrentFbs.filter(fb => normalizeFbDecision(fb) === 'approve' && isSelfFeedback(fb))
      : [];

    const isMerged = rawDisplayState ? rawDisplayState === 'merged' : Boolean(r.mergedAt);
    const isSuperseded = rawDisplayState ? rawDisplayState === 'superseded' : Boolean(r.supersededBy);
    const isRejected = rawDisplayState ? rawDisplayState === 'changes_requested' : rejectedFbs.length > 0;
    const isBlindSpotsPending = rawDisplayState ? rawDisplayState === 'blindspots_pending' : unacknowledgedBlindSpots > 0;
    const hasCurrentFb = qualifyingFbs.length > 0 || rawDisplayState === 'approved' || rawDisplayState === 'ready_to_deliver';

    const curLogin = String((window.state && window.state.currentUser && window.state.currentUser.loginName) || '').toLowerCase();
    const isAuthorSelf = Boolean(curLogin && (curLogin === String(r.writer || '').toLowerCase() || curLogin === String(r.createdBy || '').toLowerCase()));
    const isAuthorSelfBlocked = Boolean(requirePeer && !isSoloMode && isAuthorSelf && !hasCurrentFb);
    const hasUncovered = !r.complete || (r.uncovered || []).length > 0;
    const blockingList = r.blocking || [];

    const gatePassed = rawDisplayState
      ? rawDisplayState === 'ready_to_deliver'
      : (delivery ? Boolean(delivery.gatePassed) : Boolean(!isStale && !isRejected && !isSuperseded && !hasUncovered && unacknowledgedBlindSpots === 0 && r.verdict === 'pass' && hasCurrentFb && blockingList.length === 0));

    const isRemotePRMode = delivery ? delivery.deliveryMode === 'remote_pr' : Boolean(r.deliveredPr);
    const deliveredPRUrl = String((delivery && delivery.deliveredPr) || r.deliveredPr || '').trim();
    const gate = inspectApprovalGate(linkedRun);

    const canRereview = hasAction('rereview', !isMerged && !isSuperseded);
    const canEnrich = hasAction('enrich', !isMerged && !isSuperseded);
    const canAckBlindSpots = hasAction('ack_blindspots', unacknowledgedBlindSpots > 0);
    const canPushBusinessSignoff = unacknowledgedBlindSpots === 0 && !isMerged && !isSuperseded && !isStale && hasAction('push_business_signoff', true);
    const canApprove = hasAction('approve', !isMerged && !isSuperseded && !isStale && !isAuthorSelfBlocked);
    const canRequestChanges = hasAction('request_changes', !isMerged && !isSuperseded);
    const canComment = hasAction('comment', !isMerged && !isSuperseded);
    const canDeliverPR = hasAction('deliver_pr', delivery ? delivery.canDeliverPr : (!isMerged && gatePassed && isRemotePRMode));
    const canMergePR = hasAction('merge_pr', delivery ? delivery.canMergePR : (!isMerged && gatePassed && isRemotePRMode && deliveredPRUrl));
    const canCompleteLocal = hasAction('complete_local', !isMerged && gatePassed && !isRemotePRMode);
    const canExportPatch = hasAction('export_patch', delivery ? delivery.canExportPatch : gatePassed);
    const canEjectCursor = hasAction('eject_cursor', !isMerged && !isSuperseded);

    const displayState = rawDisplayState || (
      isMerged ? 'merged'
        : isSuperseded ? 'superseded'
        : isStale ? 'stale'
        : isRejected ? 'changes_requested'
        : unacknowledgedBlindSpots > 0 ? 'blindspots_pending'
        : blockingList.length > 0 ? 'blocking_unresolved'
        : gatePassed ? 'ready_to_deliver'
        : hasCurrentFb ? 'approved'
        : 'awaiting_signoff'
    );

    const deliveryReason = (blockingReasons.length > 0 ? blockingReasons.join('；') : '') || (delivery && delivery.gateReason) || '';
    const needsRerun = !isMerged && !isSuperseded && (isStale || isRejected || hasUncovered || r.verdict === 'unknown') && canRereview;

    return {
      review: r,
      displayState,
      allowedSet,
      blockingReasons,
      riskTier,
      exempt409,
      exempt409Reason,
      blindSpots,
      unacknowledgedBlindSpots,
      hasPickupReceipt,
      pickupReceipt,
      businessSignoffStatus,
      businessEndorsement,
      feedbacks,
      requirePeer,
      isSoloMode,
      isStale,
      staleReason: String(d.staleReason || r.staleReason || ''),
      isMerged,
      isSuperseded,
      isRejected,
      isBlindSpotsPending,
      hasCurrentFb,
      isAuthorSelfBlocked,
      hasUncovered,
      gatePassed,
      isRemotePRMode,
      deliveredPRUrl,
      deliveryReason,
      needsRerun,
      gate,
      latestCurrentFbs,
      rejectedFbs,
      qualifyingFbs,
      selfCurrentFbs,
      normalizeFbDecision,
      isSelfFeedback,
      canRereview,
      canEnrich,
      canAckBlindSpots,
      canPushBusinessSignoff,
      canApprove,
      canRequestChanges,
      canComment,
      canDeliverPR,
      canMergePR,
      canCompleteLocal,
      canExportPatch,
      canEjectCursor,
    };
  }

  async function resolveLinkedRun(review, signal) {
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
      const full = await reqJSON('/api/runs/' + encodeURIComponent(targetRunId), signal ? { signal } : {});
      if (full && full.id) return full;
    } catch (err) {
      if (err && err.name === 'AbortError') throw err;
    }
    return crState.runs.find(rn => rn.id === targetRunId) || null;
  }

  let loadViewSeq = 0;
  let selectSeq = 0;
  let selectAbort = null;

  function detailSignature(detail, linkedRun) {
    if (!detail || !detail.review) return '';
    const r = detail.review;
    const vs = r.verificationSummary || {};
    return [
      r.id,
      r.displayState || detail.displayState || '',
      r.effectiveStatus || '',
      r.verdict || '',
      r.humanSignedOff ? 1 : 0,
      r.humanDecision || '',
      r.mergedAt || '',
      r.supersededBy || '',
      r.deliveredPr || '',
      r.stale || detail.stale ? 1 : 0,
      r.exempt409 || detail.exempt409 ? 1 : 0,
      r.riskTier || detail.riskTier || '',
      r.unacknowledgedBlindSpots != null ? r.unacknowledgedBlindSpots : (detail.unacknowledgedBlindSpots || 0),
      r.hasPickupReceipt || detail.hasPickupReceipt ? 1 : 0,
      r.businessSignoffStatus || detail.businessSignoffStatus || '',
      r.diffSha256 || '',
      (r.blocking || []).length,
      (detail.feedback || []).length,
      (r.guidance && r.guidance.generatedAt) || '',
      (r.codeMap && r.codeMap.available) ? 1 : 0,
      vs.status || '',
      vs.passed || 0,
      vs.total || 0,
      vs.lastRunAt || '',
      (detail.delivery && detail.delivery.gatePassed) ? 1 : 0,
      (linkedRun && linkedRun.status) || '',
    ].join('|');
  }

  function syncActiveListItemDOM(selectedId) {
    const root = document.getElementById('codereviewRoot');
    if (!root) return;
    root.querySelectorAll('.wb-list-item[data-cr-id]').forEach(btn => {
      btn.classList.toggle('active', !crState.showCreate && btn.dataset.crId === selectedId);
    });
  }

  function renderDetailHost() {
    const root = document.getElementById('codereviewRoot');
    const host = root && root.querySelector('#wbCrDetailHost');
    if (!root || !host) {
      render();
      return;
    }
    host.innerHTML = renderDetail();
    syncReviewHubCounts();
    bindDetailEvents(root);
  }

  async function loadCodeReviewView() {
    const root = document.getElementById('codereviewRoot');
    if (!root) return;
    const myLoadSeq = ++loadViewSeq;
    const rawPid = currentProjectId();
    const pid = encodeURIComponent(rawPid);
    if (crState._lastProjectId !== rawPid) {
      crState._lastProjectId = rawPid;
      clearAllReviewCaches();
      crState.detail = null;
      crState.linkedRun = null;
      crState.reviews = [];
    }
    if (crState.reviews.length === 0) {
      crState.loading = true;
      render();
    }
    try {
      // Primary fast path: load list + summary without blocking on secondary metadata
      const [listData, sumData] = await Promise.all([
        reqJSON('/api/codereview/reviews?projectId=' + pid),
        reqJSON('/api/codereview/summary?projectId=' + pid),
      ]);
      if (myLoadSeq !== loadViewSeq || currentProjectId() !== rawPid) return;
      crState.reviews = listData.reviews || [];
      crState.summary = sumData;

      if (crState.selectedId && !crState.reviews.some(r => r.id === crState.selectedId)) {
        crState.selectedId = '';
        crState.detail = null;
        crState.linkedRun = null;
      }
      if (!crState.selectedId && crState.reviews.length > 0) {
        crState.selectedId = crState.reviews[0].id;
      }
      if (crState.selectedId && detailCache.has(crState.selectedId)) {
        const cached = detailCache.get(crState.selectedId);
        crState.detail = cached.detail;
        crState.linkedRun = cached.linkedRun;
      } else if (!crState.selectedId) {
        crState.detail = null;
        crState.linkedRun = null;
      }
      crState.loading = false;
      render();

      // Kick off selected review detail & secondary metadata in parallel (non-blocking)
      if (crState.selectedId && !crState.showCreate) {
        selectReview(crState.selectedId, { fromLoadView: true });
      }

      const shellData = (window.state && window.state.data) || {};
      Promise.all([
        reqJSON('/api/codereview/executors').catch(() => ({ executors: [] })),
        reqJSON('/api/webuddy/kb/repos').catch(() => ({ repos: [] })),
        Array.isArray(shellData.issues) && shellData.issues.length ? Promise.resolve(shellData.issues) : reqJSON('/api/issues').catch(() => []),
        Array.isArray(shellData.tasks) && shellData.tasks.length ? Promise.resolve(shellData.tasks) : reqJSON('/api/tasks').catch(() => []),
        Array.isArray(shellData.runs) && shellData.runs.length ? Promise.resolve(shellData.runs) : reqJSON('/api/runs').catch(() => []),
      ]).then(async ([execData, repoData, issuesData, tasksData, runsData]) => {
        if (myLoadSeq !== loadViewSeq || currentProjectId() !== rawPid) return;
        crState.executors = execData.executors || [];
        crState.canPickDir = !!execData.canPickDir;
        crState.serverHost = execData.host || repoData.host || '';
        crState.repos = repoData.repos || [];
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
          crState.selectedRepoPath = '';
          crState.gitRefs = { isGit: false, branches: [], commits: [] };
        } else if (!crState.selectedRepoPath && crState.repos.length > 0) {
          const hit = crState.repos.find(r => r.exists && r.isGit) || crState.repos[0];
          if (hit) {
            crState.selectedRepoPath = hit.localPath;
            await loadGitRefs(crState.selectedRepoPath);
          }
        }
        if (myLoadSeq !== loadViewSeq || currentProjectId() !== rawPid) return;
        if (crState.showCreate) {
          renderDetailHost();
        } else if (crState.detail && crState.detail.review && !crState.linkedRun && crState.detail.review.issueId) {
          resolveLinkedRun(crState.detail.review).then(lr => {
            if (lr && crState.detail && crState.detail.review && crState.detail.review.id === crState.selectedId) {
              crState.linkedRun = lr;
              renderDetailHost();
            }
          }).catch(() => {});
        }
      }).catch(() => {});
    } catch (err) {
      crState.loading = false;
      notify(err.message);
      render();
    }
  }

  async function selectReview(id, opts) {
    const o = opts || {};
    const seq = ++selectSeq;
    const reqPid = currentProjectId();
    crState.selectedId = id;
    try { sessionStorage.setItem('webuddy.cr.selectedId', id || ''); } catch (_) {}
    crState.showCreate = false;

    // Optimistically update active list item immediately (<16ms)
    syncActiveListItemDOM(id);

    const cached = detailCache.get(id);
    const renderedSig = (crState.detail && crState.detail.review && crState.detail.review.id === id)
      ? detailSignature(crState.detail, crState.linkedRun)
      : '';
    if (cached && !o.force) {
      crState.detail = cached.detail;
      crState.linkedRun = cached.linkedRun;
      if (!o.fromLoadView || !renderedSig) {
        renderDetailHost();
      }
    } else if (!o.fromLoadView || !renderedSig) {
      // Instant placeholder from list item while fetching detail
      const listRec = crState.reviews.find(x => x.id === id);
      const host = document.querySelector('#codereviewRoot #wbCrDetailHost');
      if (host) {
        host.innerHTML =
          '<div class="wb-panel" style="padding:18px">' +
            '<div style="display:flex;align-items:center;gap:8px;margin-bottom:8px">' +
              ic('loader-2', 14, { spin: true }) +
              '<strong style="font-size:14px">' + esc((listRec && listRec.title) || '正在加载审查详情…') + '</strong>' +
              (listRec ? reviewStatusBadge(listRec) : '') +
            '</div>' +
            '<div style="font-size:12.5px;color:var(--muted,#64748b)">正在读取改动快照与审查详情…</div>' +
          '</div>';
      }
    }

    if (selectAbort) { try { selectAbort.abort(); } catch (_) {} }
    selectAbort = typeof AbortController === 'function' ? new AbortController() : null;
    const signal = selectAbort ? selectAbort.signal : undefined;
    try {
      const detail = await reqJSON('/api/codereview/reviews/' + encodeURIComponent(id), signal ? { signal } : {});
      const linkedRun = await resolveLinkedRun(detail && detail.review, signal);
      if (seq !== selectSeq || crState.selectedId !== id || currentProjectId() !== reqPid) return;
      syncMirroredViewModelFields(detail);
      cacheSet(detailCache, id, { detail, linkedRun, ts: Date.now() }, 50);
      const nextSig = detailSignature(detail, linkedRun);
      const curDisplayedSig = (crState.detail && crState.detail.review && crState.detail.review.id === id)
        ? detailSignature(crState.detail, crState.linkedRun)
        : '';
      if (detail && detail.review) {
        const idx = crState.reviews.findIndex(x => x.id === detail.review.id);
        if (idx >= 0) crState.reviews[idx] = detail.review;
        if (!cached || o.force || nextSig !== curDisplayedSig) {
          syncListItemAndKPI(detail.review);
        }
      }
      crState.detail = detail;
      crState.linkedRun = linkedRun;
      if (!cached || o.force || nextSig !== curDisplayedSig || !renderedSig) {
        renderDetailHost();
      }
    } catch (err) {
      if (seq !== selectSeq || (err && err.name === 'AbortError')) return;
      if (!cached) notify(err.message);
    }
  }

  function reviewStatusBadge(r) {
    if (!r) return '<span class="wb-badge neutral">待人工核对</span>';
    const ds = String(r.displayState || '').toLowerCase();
    const eff = String(r.effectiveStatus || '').toLowerCase();
    const hDec = String(r.humanDecision || '').toLowerCase();
    const blockingLen = Array.isArray(r.blocking) ? r.blocking.length : 0;
    const unacked = Number(r.unacknowledgedBlindSpots || 0);
    const verdict = String(r.verdict || '').toLowerCase();

    if (ds === 'merged' || eff === 'merged' || r.mergedAt) {
      const label = (r.deliveredPr && r.deliveredPr !== 'local-delivered') ? '已合并' : '已交付';
      return '<span class="wb-badge state-signoff">' + ic('shield-check', 11) + ' ' + label + '</span>';
    }
    if (ds === 'superseded' || eff === 'superseded' || r.supersededBy) {
      return '<span class="wb-badge neutral">已取代</span>';
    }
    if (ds === 'stale') {
      return '<span class="wb-badge state-stale">' + ic('alert-triangle', 11) + ' 已过期</span>';
    }
    if (ds === 'changes_requested' || eff === 'changes_requested' || hDec === 'request_changes') {
      return '<span class="wb-badge fail">已打回</span>';
    }
    if (ds === 'blindspots_pending' || (!ds && unacked > 0)) {
      return '<span class="wb-badge state-stale">' + ic('alert-triangle', 11) + ' 盲区待认领' + (unacked > 0 ? ' ' + unacked : '') + '</span>';
    }
    if (ds === 'blocking_unresolved' || eff === 'fail' || verdict === 'fail' || blockingLen > 0) {
      return '<span class="wb-badge fail">' + (blockingLen > 0 ? ('阻断 ' + blockingLen) : '阻断') + '</span>';
    }
    if (ds === 'ready_to_deliver' || ds === 'approved' || eff === 'approved' || r.humanSignedOff || hDec === 'approve') {
      return '<span class="wb-badge state-signoff">' + ic('shield-check', 11) + ' ' + (ds === 'ready_to_deliver' ? '已签收·可交付' : '已签收') + '</span>';
    }
    if (verdict === 'skipped') {
      return '<span class="wb-badge state-skipped">' + ic('alert-triangle', 11) + ' 已跳过·未验证</span>';
    }
    if (eff === 'pass' || verdict === 'pass') {
      return '<span class="wb-badge state-executed">' + ic('check', 11) + ' AI 执行完成</span>';
    }
    return '<span class="wb-badge neutral">待人工核对</span>';
  }

  function partVerdictBadge(v) {
    const norm = String(v || '').toLowerCase();
    if (norm === 'pass') return '<span class="wb-badge state-executed">' + ic('check', 11) + ' 执行通过</span>';
    if (norm === 'skipped') return '<span class="wb-badge state-skipped">' + ic('alert-triangle', 11) + ' 已跳过·未验证</span>';
    if (norm === 'fail') return '<span class="wb-badge fail">阻断</span>';
    return '<span class="wb-badge neutral">待人工核对</span>';
  }

  function renderSummary() {
    const s = crState.summary || {};
    const all = crState.reviews || [];
    const active = all.filter(r => !r.supersededBy && String(r.effectiveStatus || '').toLowerCase() !== 'superseded');
    const supCount = all.length - active.length;
    const deliveredCount = all.filter(r => r.mergedAt || String(r.effectiveStatus || '').toLowerCase() === 'merged').length;
    const blockedCount = active.filter(r => {
      const eff = String(r.effectiveStatus || '').toLowerCase();
      return eff === 'fail' || eff === 'changes_requested' || r.verdict === 'fail' || (r.blocking || []).length > 0;
    }).length;
    const signedCount = active.filter(r => {
      const eff = String(r.effectiveStatus || '').toLowerCase();
      return !r.mergedAt && eff !== 'merged' && (eff === 'approved' || r.humanSignedOff || String(r.humanDecision || '').toLowerCase() === 'approve');
    }).length;
    const waitingCount = Math.max(0, active.length - deliveredCount - blockedCount - signedCount);
    const verifiedCount = active.filter(r => r.verificationSummary && (r.verificationSummary.status === 'passed' || r.verificationSummary.status === 'healed')).length;
    const hasPrecisionData = s.validRate != null || (s.valid || 0) > 0 || (s.falsePositive || 0) > 0 || (s.unassessed || 0) > 0 || (s.missed || 0) > 0 || (s.minutes != null && s.minutes > 0);

    const cards = [
      '<div class="wb-kpi-card"><span class="wb-kpi-label">活跃审查' + (supCount > 0 ? '（已取代 ' + supCount + '）' : '') + '</span><span class="wb-kpi-val">' + active.length + '</span></div>',
      '<div class="wb-kpi-card"><span class="wb-kpi-label">' + (signedCount > 0 ? '待核对 / 待交付' : '待人工核对') + '</span><span class="wb-kpi-val">' + (signedCount > 0 ? (waitingCount + ' / ' + signedCount) : waitingCount) + '</span></div>',
      '<div class="wb-kpi-card"><span class="wb-kpi-label">' + (blockedCount > 0 ? '已交付 / 阻断' : '已完成交付') + '</span><span class="wb-kpi-val">' + (blockedCount > 0 ? (deliveredCount + ' / ' + blockedCount) : deliveredCount) + '</span></div>',
      '<div class="wb-kpi-card"><span class="wb-kpi-label">自动验证通过</span><span class="wb-kpi-val">' + (active.length > 0 ? (verifiedCount + ' / ' + active.length) : 0) + '</span></div>',
    ];
    if (hasPrecisionData) {
      const rateVal = s.validRate != null ? (s.validRate + '%') : ((s.valid || 0) + ' 有效 / ' + (s.falsePositive || 0) + ' 误报');
      cards.push('<div class="wb-kpi-card"><span class="wb-kpi-label">AI 问题有效率' + (s.minutes ? ' · ' + s.minutes + '分钟' : '') + '</span><span class="wb-kpi-val">' + esc(rateVal) + '</span></div>');
    }
    return '<div class="wb-kpi-grid">' + cards.join('') + '</div>';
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
        (crState.submitError ? '<div class="wb-cr-banner-card is-rejected" style="margin-bottom:10px;max-width:100%;box-sizing:border-box;"><div class="wb-cr-status-err" style="font-size:12.5px;line-height:1.5;white-space:normal;word-break:break-word;overflow-wrap:anywhere;"><strong>审查失败：</strong>' + esc(crState.submitError) + '</div></div>' : '') +
        (crState.runningAI && crState.activeJob ? (function () {
          const j = crState.activeJob;
          const total = j.totalBatches || 0;
          const done = j.completedBatches || 0;
          const pct = total > 0 ? Math.min(99, Math.max(5, Math.round((done / total) * 100))) : 8;
          const label = total > 0 ? ('正在审查第 ' + Math.min(done + 1, total) + ' / ' + total + ' 批') : '正在读取 Diff 并打包分批…';
          return (
            '<div class="wb-cr-banner-card" style="margin-bottom:10px;border-color:var(--blue);background:var(--blue-soft)">' +
              '<div class="wb-item-top" style="margin-bottom:6px"><strong class="wb-cr-status-info" style="font-size:13px">' + ic('loader-2', 13, { spin: true }) + ' ' + esc(label) + '</strong><span class="wb-meta" style="margin:0">已耗时 ' + (j.elapsedSec || 0) + 's</span></div>' +
              '<div class="wb-budget-track" style="margin-bottom:6px"><div class="wb-budget-fill" style="width:' + pct + '%"></div></div>' +
              '<div style="font-size:12px;color:var(--muted);white-space:normal;word-break:break-word">' + esc(j.currentHeader || '准备中…') + '</div>' +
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
      ? '<div class="wb-cr-banner-card is-warn" style="margin-bottom:12px">' +
          '<div class="wb-item-top" style="margin-bottom:6px"><strong class="wb-cr-status-warn" style="font-size:13px">' + ic('alert-triangle', 14) + ' 人工重点关注 · 疑似门禁或测试弱化 (' + signals.length + ')</strong></div>' +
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

  function getParsedDiffPreview(review) {
    if (!review) return { fileStatsMap: {}, totalAddLines: 0, totalDelLines: 0, fileDiffRowsMap: new Map() };
    const diffStr = String(review.diffPreview || '');
    const key = (review.id || '') + '::' + (review.diffSha256 || ('len:' + diffStr.length));
    if (diffParseCache.has(key)) return diffParseCache.get(key);

    const fileStatsMap = {};
    const fileDiffRowsMap = new Map();
    let totalAddLines = 0;
    let totalDelLines = 0;
    let curF = '';
    let curRows = null;
    let inH = false;
    let oldLn = 0;
    let newLn = 0;

    diffStr.split('\n').forEach(ln => {
      if (ln.startsWith('diff --git ')) {
        const idx = ln.indexOf(' b/');
        curF = idx >= 0 ? ln.slice(idx + 3).trim() : '';
        inH = false;
        oldLn = 0;
        newLn = 0;
        if (curF) {
          if (!fileStatsMap[curF]) fileStatsMap[curF] = { add: 0, del: 0 };
          curRows = fileDiffRowsMap.get(curF);
          if (!curRows) {
            curRows = [];
            fileDiffRowsMap.set(curF, curRows);
          }
        } else {
          curRows = null;
        }
        return;
      }
      if (!curF || !curRows) return;
      if (ln.startsWith('+++ ') || ln.startsWith('--- ') || ln.startsWith('index ') || ln.startsWith('new file mode ') || ln.startsWith('deleted file mode ') || ln.startsWith('old mode ') || ln.startsWith('new mode ') || ln.startsWith('similarity index ') || ln.startsWith('rename ')) {
        return;
      }
      const hm = ln.match(/^@@ -(\d+)(?:,\d+)? \+(\d+)(?:,\d+)? @@/);
      if (hm) {
        inH = true;
        oldLn = Number(hm[1]);
        newLn = Number(hm[2]);
        curRows.push({ kind: 'hunk', oldLn: '', newLn: '', text: ln });
        return;
      }
      if (!inH) return;
      if (ln.startsWith('\\')) {
        curRows.push({ kind: 'meta', oldLn: '', newLn: '', text: ln });
        return;
      }
      if (ln.startsWith('+') && !ln.startsWith('+++')) {
        fileStatsMap[curF].add++;
        totalAddLines++;
        curRows.push({ kind: 'add', oldLn: '', newLn: newLn, text: ln });
        newLn++;
      } else if (ln.startsWith('-') && !ln.startsWith('---')) {
        fileStatsMap[curF].del++;
        totalDelLines++;
        curRows.push({ kind: 'del', oldLn: oldLn, newLn: '', text: ln });
        oldLn++;
      } else {
        curRows.push({ kind: 'ctx', oldLn: oldLn, newLn: newLn, text: ln });
        oldLn++;
        newLn++;
      }
    });

    const res = { fileStatsMap, totalAddLines, totalDelLines, fileDiffRowsMap };
    cacheSet(diffParseCache, key, res, 50);
    return res;
  }

  function extractTMHAutoTestContext(review, suggestedBaseUrl, suggestedAuthPath) {
    const rev = review || {};
    const pid = rev.projectId || currentProjectId() || '';
    const cm = (rev.codeMap && rev.codeMap.available) ? rev.codeMap : null;
    const entrypoints = [];
    const seenEp = new Set();
    const changedFiles = [];
    if (cm && Array.isArray(cm.files)) {
      cm.files.forEach(fi => {
        if (fi && fi.file) changedFiles.push(fi.file);
        (fi && fi.entrypoints || []).forEach(ep => {
          const name = String((ep && ep.name) || '').trim();
          if (name && !seenEp.has(name)) {
            seenEp.add(name);
            entrypoints.push(name);
          }
        });
      });
    }
    if (cm && Array.isArray(cm.flows)) {
      cm.flows.forEach(fl => {
        const name = String((fl && fl.name) || '').trim();
        if (name && !seenEp.has(name)) {
          seenEp.add(name);
          entrypoints.push(name);
        }
      });
    }
    if (!changedFiles.length) {
      const parsed = getParsedDiffPreview(rev);
      Object.keys(parsed.fileStatsMap).forEach(fp => changedFiles.push(fp));
    }
    const baseUrl = String(suggestedBaseUrl || '').trim() ||
      (pid ? (window.location.origin + '/app-preview/' + encodeURIComponent(pid) + '/') : window.location.origin + '/');
    const epPart = entrypoints.length ? ('；重点验证 TMH 波及入口：' + entrypoints.slice(0, 5).join('、')) : '';
    const filePart = changedFiles.length ? ('；涉及改动文件：' + changedFiles.slice(0, 5).map(fp => fp.split('/').pop()).join('、')) : '';
    return {
      reviewId: rev.id || '',
      projectId: pid,
      issueId: rev.issueId || '',
      title: '验证：' + (rev.title || '当前代码改动'),
      baseUrl,
      preconditionUrl: String(suggestedAuthPath || '').trim(),
      entrypoints,
      changedFiles,
      naturalRequirement: '针对代码审查「' + (rev.title || '当前改动') + '」开展页面冒烟与契约断言' + epPart + filePart,
    };
  }

  function getReviewVerificationState(review, evCard) {
    const vs = (review && review.verificationSummary) || null;
    const at = (evCard && evCard.autoTest) || null;
    const status = String((vs && vs.status) || (at && at.status) || '').toLowerCase();
    const passed = (vs && typeof vs.passed === 'number') ? vs.passed : ((status === 'passed' || status === 'healed') ? 1 : 0);
    const total = (vs && typeof vs.total === 'number') ? vs.total : (at && at.runId ? 1 : 0);
    if (status === 'passed' || status === 'healed') {
      return {
        tone: 'pass',
        status,
        label: '自动验证 · 通过' + (total > 0 ? ' (' + passed + '/' + total + ')' : ''),
        lastRunAt: (vs && vs.lastRunAt) || '',
      };
    }
    if (status === 'partial') {
      return {
        tone: 'partial',
        status,
        label: '自动验证 · 部分通过' + (total > 0 ? ' (' + passed + '/' + total + ')' : ''),
        lastRunAt: (vs && vs.lastRunAt) || '',
      };
    }
    if (status === 'failed') {
      return { tone: 'fail', status, label: '自动验证 · 失败', lastRunAt: (vs && vs.lastRunAt) || '' };
    }
    return { tone: 'neutral', status: 'unverified', label: '自动验证 · 未验证', lastRunAt: '' };
  }

  function renderVerifyPillHTML(review, evCard) {
    const v = getReviewVerificationState(review, evCard);
    const cls = v.tone === 'pass' ? 'is-pass' : (v.tone === 'fail' ? 'is-fail' : (v.tone === 'partial' ? 'is-partial' : ''));
    const iconName = v.tone === 'pass' ? 'check-circle-2' : (v.tone === 'fail' ? 'x-circle' : 'flask-conical');
    return '<button type="button" id="wbCrVerifyPill" class="wb-cr-verify-pill ' + cls + '" title="点击打开自动验证抽屉，预绑定项目、预览地址与 TMH 波及入口">' +
      ic(iconName, 12) + ' ' + esc(v.label) +
    '</button>';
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

    const vm = deriveReviewViewModel(crState.detail, crState.linkedRun);
    const r = vm.review;
    const snap = crState.detail.snapshot;
    const feedbacks = vm.feedbacks;
    const isStale = vm.isStale;
    const staleReason = vm.staleReason;
    const isRejected = vm.isRejected;
    const isSuperseded = vm.isSuperseded;
    const isMerged = vm.isMerged;
    const requirePeer = vm.requirePeer;
    const rejectedFbs = vm.rejectedFbs;
    const qualifyingFbs = vm.qualifyingFbs;
    const selfCurrentFbs = vm.selfCurrentFbs;
    const hasCurrentFb = vm.hasCurrentFb;
    const isSoloMode = vm.isSoloMode;
    const hasUncovered = vm.hasUncovered;
    const isAuthorSelfBlocked = vm.isAuthorSelfBlocked;
    const gatePassed = vm.gatePassed;
    const delivery = (crState.detail && crState.detail.delivery) || null;
    const isRemotePRMode = vm.isRemotePRMode;
    const deliveredPRUrl = vm.deliveredPRUrl;
    const deliveryReason = vm.deliveryReason;
    const needsRerun = vm.needsRerun;
    const gate = vm.gate;
    const targetRunId = (crState.linkedRun && crState.linkedRun.id) || r.runId || '';

    const partsRows = (r.parts || []).map(p =>
      '<tr><td>#' + p.part + '</td><td class="wb-code" style="border:none;padding:4px;background:transparent">' + esc(p.file) + '</td><td>' + p.characters + '</td><td>' + partVerdictBadge(p.verdict) + '</td><td><code>' + esc((p.sha256 || '').slice(0, 10)) + '</code></td></tr>'
    ).join('');

    const findings = (snap && snap.findings) || [];
    const renderFindingCard = f => {
      const isBlocking = f.kind === 'blocking' || String(f.id || '').startsWith('blocking:');
      const ref = extractFileRef(f.detail);
      const lineAnchorHTML = ref
        ? '<button type="button" class="wb-cr-line-anchor" data-cr-jump-file="' + esc(ref.file) + '" data-cr-jump-line="' + ref.line + '" title="点击跳转到 Diff 对应行">' + ic('crosshair', 11) + ' ' + esc(ref.file) + ':' + ref.line + '</button>'
        : '';
      const badgeCls = isBlocking ? 'fail' : 'state-advisory';
      const badgeLabel = isBlocking ? '阻断' : '建议 (model_advisory)';
      const reasonPh = isBlocking ? '填写判断依据（有效/误报必填）' : '选填备注（非阻断建议免填理由）';
      return (
        '<div class="wb-finding-card" data-finding-id="' + esc(f.id) + '" data-finding-kind="' + (isBlocking ? 'blocking' : 'advisory') + '">' +
          '<div class="wb-item-top" style="flex-wrap:wrap;gap:6px">' +
            '<span class="wb-badge ' + badgeCls + '">' + esc(badgeLabel) + ' · ' + esc(f.id) + '</span>' +
            lineAnchorHTML +
          '</div>' +
          '<div style="font-size:13px">' + esc(f.detail) + '</div>' +
          '<div class="wb-form-row">' +
            '<select class="wb-finding-verdict">' +
              '<option value="unassessed" selected>未确认</option>' +
              '<option value="valid">' + (isBlocking ? '确实有问题' : '已知 / 采纳') + '</option>' +
              '<option value="false_positive">AI 误判</option>' +
            '</select>' +
            '<input type="text" class="wb-finding-reason" placeholder="' + reasonPh + '">' +
          '</div>' +
        '</div>'
      );
    };
    const blockingFindings = findings.filter(f => f.kind === 'blocking' || String(f.id || '').startsWith('blocking:'));
    const advisoryFindings = findings.filter(f => !(f.kind === 'blocking' || String(f.id || '').startsWith('blocking:')));
    const blockingInputsHTML = blockingFindings.map(renderFindingCard).join('');
    const advisoryInputsHTML = advisoryFindings.length
      ? '<details id="wbCrAdvisoryGroup" style="border:1px solid var(--line);border-radius:8px;padding:7px 10px;background:var(--bg-soft)">' +
          '<summary style="cursor:pointer;display:flex;align-items:center;justify-content:space-between;gap:8px;list-style:none;font-size:12px;font-weight:600;color:var(--text)">' +
            '<span><span class="wb-badge state-advisory">' + ic('lightbulb', 11) + ' 非阻断建议 (' + advisoryFindings.length + ' · 免填理由)</span></span>' +
            '<button type="button" class="button ghost small" id="wbCrAckAllAdvisoryBtn" style="font-size:11px;padding:2px 8px">' + ic('check-check', 12) + ' 全部建议已知</button>' +
          '</summary>' +
          '<div style="display:flex;flex-direction:column;gap:8px;margin-top:8px">' + advisoryFindings.map(renderFindingCard).join('') + '</div>' +
        '</details>'
      : '';

    const fbHistory = feedbacks.length === 0
      ? '<div class="wb-empty" style="padding:12px">暂无人工复核效果记录</div>'
      : feedbacks.map(fb => {
          const isSelf = requirePeer && vm.isSelfFeedback(fb);
          const dec = vm.normalizeFbDecision(fb);
          const decBadge = dec === 'request_changes'
            ? '<span class="wb-badge fail">' + ic('undo-2', 12) + ' 打回修改</span>'
            : (dec === 'comment'
                ? '<span class="wb-badge neutral">' + ic('message-square', 12) + ' 仅备注</span>'
                : '<span class="wb-badge state-signoff">' + ic('shield-check', 12) + ' 通过签收</span>');
          const roleBadge = requirePeer
            ? (isSelf
                ? '<span class="wb-badge state-skipped">作者自查·不计放行</span>'
                : '<span class="wb-badge info">独立复核</span>')
            : '';
          return '<div class="wb-finding-card">' +
            '<div class="wb-item-top"><div style="display:flex;align-items:center;gap:6px;flex-wrap:wrap"><strong>' + esc(fb.actor) + '</strong>' + decBadge + roleBadge + '</div><span class="wb-badge ' + (fb.current ? 'state-signoff' : (isStale ? 'state-stale' : 'neutral')) + '">' + (fb.current ? '绑定当前快照' : (isStale ? '已作废（代码已变更）' : '历史快照')) + '</span></div>' +
            '<div class="wb-meta"><span>耗时 ' + fb.minutes + ' 分钟</span><span>遗漏 ' + (fb.missed || []).length + ' 项</span><span>' + esc(new Date(fb.createdAt).toLocaleString()) + '</span></div>' +
            '<div style="font-size:13px">' + esc(fb.note) + '</div>' +
          '</div>';
        }).join('');

    const gateTrackHTML = window.WebuddyVisuals ? window.WebuddyVisuals.renderReviewGateTrack(r, crState.summary) : '';
    const rerunLabel = isRejected
      ? (ic('refresh-cw', 13) + ' 改完再查一轮（第 ' + ((r.round || 1) + 1) + ' 轮）')
      : (hasUncovered || r.verdict === 'unknown' ? (ic('refresh-cw', 13) + ' 补齐完整审查') : (ic('refresh-cw', 13) + ' 重新检查最新代码'));

    const supersededBannerHTML = isSuperseded
      ? '<div class="wb-cr-banner-card is-superseded">' +
          '<div class="wb-item-top" style="margin-bottom:4px">' +
            '<div style="display:flex;align-items:center;gap:8px"><strong class="wb-cr-status-info">' + ic('repeat-2', 14) + ' 当前审查已被新轮次取代</strong><span class="wb-badge neutral">第 ' + (r.round || 1) + ' 轮历史记录</span></div>' +
            '<button type="button" class="button primary small" id="wbCrOpenSupersededBtn" data-cr-action="open-superseded" data-review-id="' + esc(r.supersededBy) + '">查看最新一轮复审 →</button>' +
          '</div>' +
          '<div style="font-size:12.5px;color:var(--muted)">本轮记录仅作历史留档，交付与签收请以最新一轮审查（<code>' + esc(r.supersededBy) + '</code>）为准。</div>' +
        '</div>'
      : '';

    const staleBannerHTML = (isStale && !isMerged)
      ? '<div class="wb-cr-banner-card is-stale">' +
          '<div class="wb-item-top" style="margin-bottom:6px">' +
            '<div style="display:flex;align-items:center;gap:8px"><strong class="wb-cr-status-warn">' + ic('alert-triangle', 14) + ' 审查快照已过期 · 实质改动 409 门禁锁</strong><span class="wb-badge state-stale">已拦截交付/导出</span></div>' +
          '</div>' +
          '<div style="font-size:13px;color:var(--text)">' + esc(staleReason || '仓库代码或工作区相对本次审查已发生实质变更，请基于最新改动重新发起代码审查。') + '</div>' +
        '</div>'
      : '';

    const pickupStatusBadgeHTML = vm.hasPickupReceipt
      ? '<span class="wb-badge state-signoff">' + ic('check-circle-2', 11) + ' 开发助手已领取处理中' + (vm.pickupReceipt && vm.pickupReceipt.client ? (' · ' + esc(vm.pickupReceipt.client)) : '') + '</span>'
      : '<span class="wb-badge state-executed">' + ic('clock', 11) + ' 返工清单已保存，等待开发助手读取</span>';
    const receiptHTML = isRejected
      ? '<div class="wb-cr-banner-card is-rejected">' +
          '<div class="wb-item-top" style="margin-bottom:6px;flex-wrap:wrap;gap:8px">' +
            '<div style="display:flex;align-items:center;gap:8px;flex-wrap:wrap"><strong class="wb-cr-status-err">' + ic('undo-2', 14) + ' 已打回修改 · 等待返工</strong><span class="wb-badge fail">暂不可交付</span>' + pickupStatusBadgeHTML + '</div>' +
            '<div class="wb-actions">' +
              (!vm.hasPickupReceipt ? '<button type="button" class="button ghost small" id="wbCrMarkPickupBtn">' + ic('check', 12) + ' 确认开发助手已读取</button>' : '') +
              '<button type="button" class="button primary small" id="wbCrCopyReworkBannerBtn">' + ic('clipboard-copy', 13) + ' 复制给 AI 返工</button>' +
              (!isSuperseded && vm.canRereview ? '<button type="button" class="button ghost small" id="wbCrRerunBannerBtn" ' + (crState.rereviewPending ? 'disabled' : '') + '>' + ic('refresh-cw', 13) + ' 改完再查一轮（第 ' + ((r.round || 1) + 1) + ' 轮）</button>' : '') +
            '</div>' +
          '</div>' +
          rejectedFbs.map(fb =>
            '<div style="margin-bottom:6px">' +
              '<div class="wb-meta" style="margin-bottom:4px"><span>打回人：<b>' + esc(fb.actor) + '</b></span><span>人工遗漏：' + (fb.missed || []).length + ' 项</span><span>' + esc(new Date(fb.createdAt).toLocaleString()) + '</span></div>' +
              (fb.note ? '<div class="wb-cr-note-box">' + esc(fb.note) + '</div>' : '') +
              ((fb.missed || []).length
                ? '<ul style="margin:6px 0 0;padding-left:18px;font-size:12.5px" class="wb-cr-status-err">' + fb.missed.map(m => '<li>' + esc(m) + '</li>').join('') + '</ul>'
                : '') +
            '</div>'
          ).join('') +
        '</div>'
      : (qualifyingFbs.length > 0
      ? '<div class="wb-cr-banner-card is-approved">' +
          '<div class="wb-item-top" style="margin-bottom:6px">' +
            '<div style="display:flex;align-items:center;gap:8px"><strong class="wb-cr-status-ok">' + ic('shield-check', 14) + ' 已人工复核签收</strong><span class="wb-badge state-signoff">绑定当前快照</span></div>' +
            '<button type="button" class="button ghost small" id="wbCrCopyBindingFp" data-fp="' + esc(r.binding || '') + '">复制凭证指纹 ' + esc((r.binding || '').slice(0, 10)) + '</button>' +
          '</div>' +
          qualifyingFbs.map(fb =>
            '<div style="margin-bottom:6px">' +
              '<div class="wb-meta" style="margin-bottom:4px"><span>签收人：<b>' + esc(fb.actor) + '</b>（' + (requirePeer ? '独立同伴复核' : '复核人') + '）</span><span>复核耗时：' + fb.minutes + ' 分钟</span><span>发现遗漏：' + (fb.missed || []).length + ' 项</span><span>' + esc(new Date(fb.createdAt).toLocaleString()) + '</span></div>' +
              (fb.note ? '<div class="wb-cr-note-box">' + esc(fb.note) + '</div>' : '') +
            '</div>'
          ).join('') +
        '</div>'
      : (selfCurrentFbs.length > 0
          ? '<div class="wb-cr-banner-card is-warn">' +
              '<div class="wb-item-top" style="margin-bottom:6px">' +
                '<div style="display:flex;align-items:center;gap:8px"><strong class="wb-cr-status-warn">' + ic('alert-triangle', 14) + ' 仅收到作者自查备注 · 待同伴复核签收</strong><span class="wb-badge state-skipped">不可放行交付</span></div>' +
                '<button type="button" class="button ghost small" id="wbCrCopyBindingFp" data-fp="' + esc(r.binding || '') + '">复制凭证指纹 ' + esc((r.binding || '').slice(0, 10)) + '</button>' +
              '</div>' +
              '<div style="font-size:13px;color:var(--text);margin-bottom:6px">作者本人提交的自查反馈不能解锁 PR / Patch 交付，请由团队内其他成员完成独立人工复核签收。</div>' +
              selfCurrentFbs.map(fb =>
                '<div style="margin-bottom:4px">' +
                  '<div class="wb-meta" style="margin-bottom:4px"><span>自查人：<b>' + esc(fb.actor) + '</b></span><span>耗时：' + fb.minutes + ' 分钟</span><span>' + esc(new Date(fb.createdAt).toLocaleString()) + '</span></div>' +
                  (fb.note ? '<div class="wb-cr-note-box">' + esc(fb.note) + '</div>' : '') +
                '</div>'
              ).join('') +
            '</div>'
          : ''));

    const blockingList = r.blocking || [];
    const advisoryList = r.advisory || [];
    const codeMap = (r && r.codeMap && r.codeMap.available) ? r.codeMap : null;
    const guidance = (r && r.guidance) ? r.guidance : null;
    const fileImpactByPath = {};
    if (codeMap && Array.isArray(codeMap.files)) {
      codeMap.files.forEach(fi => {
        if (fi && fi.file) fileImpactByPath[fi.file] = fi;
      });
    }

    const parsedPreview = getParsedDiffPreview(r);
    const fileStatsMap = parsedPreview.fileStatsMap;
    const totalAddLines = parsedPreview.totalAddLines;
    const totalDelLines = parsedPreview.totalDelLines;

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
      ...highRiskFiles.map(fp => ({ fp, tier: 'high', badge: '必看' })),
      ...bizFiles.map(fp => ({ fp, tier: 'biz', badge: '业务' })),
      ...lowRiskFiles.map(fp => ({ fp, tier: 'low', badge: '辅助' })),
    ];

    // Confirmed impact anchors for Blind-Spot-First Banner
    const confirmedAnchors = [];
    const seenAnchorKey = new Set();
    if (codeMap && Array.isArray(codeMap.files)) {
      codeMap.files.forEach(fi => {
        (fi.referencedBy || []).forEach(c => {
          const ln = (c.lines && c.lines[0]) ? c.lines[0] : 1;
          const k = c.file + ':' + ln;
          if (!seenAnchorKey.has(k)) {
            seenAnchorKey.add(k);
            confirmedAnchors.push({ file: c.file, line: ln });
          }
        });
        (fi.entrypoints || []).forEach(ep => {
          if (ep && ep.file) {
            const ln = ep.line || 1;
            const k = ep.file + ':' + ln;
            if (!seenAnchorKey.has(k)) {
              seenAnchorKey.add(k);
              confirmedAnchors.push({ file: ep.file, line: ln });
            }
          }
        });
      });
    }
    if (confirmedAnchors.length === 0) {
      orderedFiles.slice(0, 6).forEach(f => {
        const k = f.fp + ':1';
        if (!seenAnchorKey.has(k)) {
          seenAnchorKey.add(k);
          confirmedAnchors.push({ file: f.fp, line: 1 });
        }
      });
    }
    const confirmedBlastCount = Math.max(
      confirmedAnchors.length,
      Number((codeMap && codeMap.stats && ((codeMap.stats.upstreamFiles || 0) + (codeMap.stats.affectedEntrypoints || 0))) || 0)
    );

    const blindSpotKindLabel = kind => {
      const m = {
        dynamic_sql: '动态 SQL 盲区',
        reflection: '反射/动态调用',
        stored_proc: '存储过程盲区',
        cross_repo_rpc: '跨仓 RPC 调用',
        depth_truncated: '调用深度截断',
        unknown: '未穿透动态边界',
      };
      return m[String(kind || '').toLowerCase()] || '未穿透静态盲区';
    };

    const blindSpots = vm.blindSpots;
    const unackedBS = vm.unacknowledgedBlindSpots;
    const pushBizDisabled = unackedBS > 0 || !vm.canPushBusinessSignoff || vm.businessSignoffStatus === 'signed_off';
    const pushBizTitle = unackedBS > 0
      ? ('尚有 ' + unackedBS + ' 处技术盲区未经研发认领，请先完成研发兜底后再推送业务方')
      : (vm.isStale ? '代码已变更 (409 门禁锁)，请先重新审查' : '推送脱敏业务摘要与临界核验单给业务方签字');

    const blindSpotStripHTML =
      '<div id="wbCrBlindspotStrip" class="wb-cr-blindspot-strip ' + (unackedBS > 0 ? 'has-pending' : 'is-clear') + '">' +
        '<div class="wb-cr-blindspot-head">' +
          '<div class="wb-cr-blindspot-counts">' +
            '<span>' + ic('check-circle-2', 14) + ' 已确认波及 ' + confirmedBlastCount + ' 处（带 file:line）</span>' +
            '<span style="color:var(--muted)">｜</span>' +
            '<span class="' + (unackedBS > 0 ? 'wb-cr-status-warn' : 'wb-cr-status-ok') + '">' +
              ic(unackedBS > 0 ? 'alert-triangle' : 'shield-check', 14) +
              ' 未穿透盲区 ' + unackedBS + ' 处' + (blindSpots.length > 0 && unackedBS === 0 ? '（已全部研发认领兜底）' : '') +
            '</span>' +
          '</div>' +
          '<div class="wb-actions">' +
            (vm.businessSignoffStatus === 'pushed' ? '<span class="wb-badge info">' + ic('send', 11) + ' 已推送业务方签字</span>' : '') +
            (vm.businessSignoffStatus === 'signed_off' ? '<span class="wb-badge state-signoff">' + ic('shield-check', 11) + ' 业务方已签字</span>' : '') +
            '<button type="button" class="button primary small" id="wbCrPushBizSignoffBtn" data-cr-action="push-business-signoff" ' + (pushBizDisabled ? 'disabled' : '') + ' title="' + esc(pushBizTitle) + '">' +
              ic(unackedBS > 0 ? 'lock' : 'send', 12) + ' 推送业务方签字' + (unackedBS > 0 ? '（需先认领 ' + unackedBS + ' 处盲区）' : '') +
            '</button>' +
          '</div>' +
        '</div>' +
        (confirmedAnchors.length
          ? '<div style="display:flex;align-items:center;gap:6px;flex-wrap:wrap;font-size:11.5px">' +
              '<span style="color:var(--muted);font-weight:600">波及锚点：</span>' +
              confirmedAnchors.slice(0, 8).map(a =>
                '<button type="button" class="wb-cr-line-anchor" data-cr-jump-file="' + esc(a.file) + '" data-cr-jump-line="' + a.line + '">' + esc(a.file) + ':' + a.line + '</button>'
              ).join('') +
            '</div>'
          : '') +
        (blindSpots.length
          ? '<div style="display:flex;flex-direction:column;gap:8px">' +
              blindSpots.map(bs => {
                const acked = bs.status === 'acknowledged';
                const bsLine = bs.line ? Number(bs.line) : 1;
                return (
                  '<div class="wb-cr-blindspot-item ' + (acked ? 'is-acked' : '') + '" data-bs-id="' + esc(bs.id) + '">' +
                    '<div class="wb-item-top" style="flex-wrap:wrap;gap:6px">' +
                      '<div style="display:flex;align-items:center;gap:6px;flex-wrap:wrap">' +
                        '<span class="wb-badge ' + (acked ? 'state-signoff' : 'state-stale') + '">' +
                          ic(acked ? 'shield-check' : 'alert-triangle', 11) + ' ' + esc(blindSpotKindLabel(bs.kind)) +
                        '</span>' +
                        '<strong>' + esc(bs.title || bs.id) + '</strong>' +
                        (bs.file ? '<button type="button" class="wb-cr-line-anchor" data-cr-jump-file="' + esc(bs.file) + '" data-cr-jump-line="' + bsLine + '">' + esc(bs.file) + ':' + bsLine + '</button>' : '') +
                      '</div>' +
                      (acked
                        ? '<span class="wb-badge state-signoff">已兜底认领 · ' + esc(bs.ackedBy || '研发') + '</span>'
                        : '<span class="wb-badge fail">未认领 · 锁死业务签字</span>') +
                    '</div>' +
                    (bs.description ? '<div style="font-size:12px;color:var(--muted)">' + esc(bs.description) + '</div>' : '') +
                    (acked
                      ? '<div style="font-size:12px" class="wb-cr-status-ok">' +
                          '认领动作：' + esc(bs.ackAction === 'spot_check' ? '登记抽查' : '人工核查兜底') +
                          (bs.verifier ? ' · 验证人：' + esc(bs.verifier) : '') +
                          (bs.ackNote ? ' · 说明：' + esc(bs.ackNote) : '') +
                        '</div>'
                      : '<div style="display:flex;gap:6px;flex-wrap:wrap;align-items:center">' +
                          '<select class="wb-bs-action" style="font-size:12px;padding:4px 8px;border-radius:6px;border:1px solid var(--line-strong);background:var(--panel);color:var(--text)">' +
                            '<option value="manual_verified">我已人工核查，兜底负责</option>' +
                            '<option value="spot_check">登记抽查动作与验证人</option>' +
                          '</select>' +
                          '<input type="text" class="wb-bs-verifier" placeholder="验证人（选填）" style="width:130px;font-size:12px;padding:4px 8px;border-radius:6px;border:1px solid var(--line-strong);background:var(--panel);color:var(--text)">' +
                          '<input type="text" class="wb-bs-note" placeholder="必填：填写核查范围或兜底说明…" style="flex:1;min-width:190px;font-size:12px;padding:4px 8px;border-radius:6px;border:1px solid var(--line-strong);background:var(--panel);color:var(--text)">' +
                          '<button type="button" class="button primary small wb-bs-ack-btn" data-bs-ack-id="' + esc(bs.id) + '">' + ic('check', 12) + ' 确认兜底认领</button>' +
                        '</div>') +
                  '</div>'
                );
              }).join('') +
            '</div>'
          : '') +
      '</div>';

    const summaryTakeaway = (() => {
      const parts = [];
      if (blockingList.length > 0) {
        parts.push('发现 ' + blockingList.length + ' 项阻断风险，建议先点左侧红标项逐一核对。');
      } else if (r.verdict === 'pass') {
        parts.push('AI 执行未发现阻断项，共改动 ' + orderedFiles.length + ' 个文件（+' + totalAddLines + ' / -' + totalDelLines + ' 行），快速过目核心文件后由人工签收。');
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
          '<div style="font-size:11.5px;font-weight:700;color:var(--muted);margin-bottom:6px;text-transform:uppercase">' + ic('crosshair', 12) + ' 重点核查清单 (' + (blockingList.length + advisoryList.length) + ')</div>' +
          '<div style="display:flex;flex-direction:column;gap:5px">' +
            blockingList.map((item, idx) => {
              const ref = extractFileRef(item);
              const fp = ref ? ref.file : '';
              const ln = ref ? ref.line : 1;
              return '<button type="button" class="wb-cr-nav-item" data-file="' + esc(fp) + '" data-line="' + ln + '" data-mode="diff" data-full-text="' + esc(item) + '" style="text-align:left;padding:7px 9px;border-radius:8px;border:1px solid rgba(239,68,68,0.34);background:rgba(239,68,68,0.06);color:var(--text);cursor:pointer;font-size:12px;line-height:1.45">' +
                '<div style="display:flex;justify-content:space-between;align-items:center;gap:4px;margin-bottom:2px"><span class="wb-cr-status-err" style="font-weight:700">' + dot('danger') + '阻断 #' + (idx + 1) + '</span>' + (ref ? '<code class="wb-cr-status-info" style="font-size:10.5px">' + esc(ref.file.split('/').pop()) + ':' + ref.line + '</code>' : '') + '</div>' +
                '<div style="color:var(--text);display:-webkit-box;-webkit-line-clamp:2;-webkit-box-orient:vertical;overflow:hidden">' + esc(item) + '</div>' +
              '</button>';
            }).join('') +
            (advisoryList.length
              ? '<details style="border:1px solid var(--line);border-radius:8px;padding:4px 6px;background:var(--bg-soft)">' +
                  '<summary style="cursor:pointer;font-size:11.5px;font-weight:600;color:var(--muted)">' + ic('lightbulb', 12) + ' 建议项 (' + advisoryList.length + ' · 折叠)</summary>' +
                  '<div style="display:flex;flex-direction:column;gap:4px;margin-top:5px">' +
                    advisoryList.map((item, idx) => {
                      const ref = extractFileRef(item);
                      const fp = ref ? ref.file : '';
                      const ln = ref ? ref.line : 1;
                      return '<button type="button" class="wb-cr-nav-item" data-file="' + esc(fp) + '" data-line="' + ln + '" data-mode="diff" data-full-text="' + esc(item) + '" style="text-align:left;padding:6px 8px;border-radius:7px;border:1px solid var(--line);background:var(--panel);color:var(--text);cursor:pointer;font-size:11.5px;line-height:1.4">' +
                        '<div style="display:flex;justify-content:space-between;align-items:center;gap:4px;margin-bottom:2px"><span class="wb-badge state-advisory" style="padding:0 6px;font-size:10.5px">' + ic('lightbulb', 11) + ' 建议 #' + (idx + 1) + '</span>' + (ref ? '<code style="font-size:10.5px;color:var(--muted)">L' + ref.line + '</code>' : '') + '</div>' +
                        '<div style="color:var(--muted);display:-webkit-box;-webkit-line-clamp:2;-webkit-box-orient:vertical;overflow:hidden">' + esc(item) + '</div>' +
                      '</button>';
                    }).join('') +
                  '</div>' +
                '</details>'
              : '') +
          '</div>' +
        '</div>'
      : '';

    const leftFilesHTML =
      '<div>' +
        '<div style="display:flex;justify-content:space-between;align-items:center;margin-bottom:6px">' +
          '<span style="font-size:11.5px;font-weight:700;color:var(--muted)">' + ic('folder', 12) + ' 改动文件 (' + orderedFiles.length + ')</span>' +
          '<span id="wbCrReadProgress" class="wb-cr-status-ok" style="font-size:11px;font-weight:600">已阅 0/' + orderedFiles.length + '</span>' +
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
                  (callerCnt > 0 ? '<span class="wb-badge info" style="font-size:10px;padding:0 5px">↑' + callerCnt + ' 调用方</span>' : '') +
                  (entryCnt > 0 ? '<span class="wb-badge state-stale" style="font-size:10px;padding:0 5px">' + entryCnt + ' 入口</span>' : '') +
                '</div>'
              : '';
            return '<div class="wb-cr-file-row" data-file="' + esc(f.fp) + '" style="display:flex;align-items:center;gap:6px;padding:6px 8px;border-radius:8px;border:1px solid ' + (idx === 0 ? 'var(--blue)' : 'var(--line)') + ';background:' + (idx === 0 ? 'var(--blue-soft)' : 'var(--panel)') + ';color:var(--text);cursor:pointer">' +
              '<input type="checkbox" class="wb-cr-file-check" data-file="' + esc(f.fp) + '" title="标记此文件已人工复核" style="margin:0;cursor:pointer;flex-shrink:0">' +
              '<div style="flex:1;min-width:0">' +
                '<div style="font-size:12px;font-weight:600;white-space:nowrap;overflow:hidden;text-overflow:ellipsis" title="' + esc(f.fp) + '">' + dot(f.tier === 'high' ? 'danger' : f.tier === 'biz' ? 'warn' : 'muted') + esc(base) + '</div>' +
                (dir ? '<div style="font-size:10.5px;color:var(--muted);white-space:nowrap;overflow:hidden;text-overflow:ellipsis">' + esc(dir) + '</div>' : '') +
                blastHTML +
              '</div>' +
              '<span style="font-size:10.5px;white-space:nowrap;flex-shrink:0"><span class="wb-cr-status-ok">+' + st.add + '</span> <span class="wb-cr-status-err">-' + st.del + '</span></span>' +
            '</div>';
          }).join('') +
        '</div>' +
      '</div>';

    const activeJobBannerHTML = (crState.activeJob && crState.activeJob.jobId)
      ? (function () {
          const j = crState.activeJob;
          const total = j.totalBatches || 0;
          const done = j.completedBatches || 0;
          const pct = total > 0 ? Math.min(99, Math.max(6, Math.round((done / total) * 100))) : 10;
          const stLow = String(j.status || '').toLowerCase();
          const label = stLow === 'timeout'
            ? '复审耗时较长，仍在后台继续执行'
            : stLow === 'disconnected'
              ? '暂时与服务端失联，后台复审可能仍在执行'
              : ('正在执行新一轮复审' + (total ? '（' + done + '/' + total + ' 批）' : '…'));
          return (
            '<div class="wb-cr-banner-card" id="wbCrActiveJobBanner" style="border-color:var(--blue);background:var(--blue-soft)">' +
              '<div style="display:flex;align-items:center;justify-content:space-between;gap:8px;flex-wrap:wrap;margin-bottom:6px">' +
                '<strong class="wb-cr-status-info">' + ic('loader-2', 14, { spin: stLow !== 'timeout' && stLow !== 'disconnected' }) + ' ' + esc(label) + '</strong>' +
                (stLow === 'timeout' || stLow === 'disconnected'
                  ? '<button type="button" class="button primary small" id="wbCrResumePollBtn">继续查看进度</button>'
                  : '<span class="wb-badge info">' + esc(j.currentHeader || '分析代码改动中') + '</span>') +
              '</div>' +
              '<div class="wb-budget-track"><div class="wb-budget-fill" style="width:' + pct + '%"></div></div>' +
            '</div>'
          );
        })()
      : '';

    const execBannerHTML = (() => {
      const stats = (codeMap && codeMap.stats) || {};
      const tmhBadge = codeMap
        ? '<span class="wb-badge state-executed" title="TMH 静态代码图谱确定性Facts">' + ic('git-fork', 12) + ' TMH · ' + (stats.changedFiles || orderedFiles.length) + '文件 / ↑' + (stats.upstreamFiles || 0) + '调用方 / ' + (stats.affectedEntrypoints || 0) + '入口 / ' + (stats.touchedTables || 0) + '表</span>'
        : '<span class="wb-badge neutral">' + ic('git-fork', 12) + ' TMH：待扫描</span>';
      const isLLMSynth = Boolean(guidance && (guidance.source === 'tmh+llm' || guidance.source === 'llm'));
      const isFallbackRule = Boolean(guidance && !isLLMSynth);
      const llmBadge = guidance
        ? '<span class="wb-badge ' + (isLLMSynth ? 'state-advisory' : 'neutral') + '">' +
            (guidance.source === 'tmh+llm'
              ? (ic('cpu', 12) + ' TMH+独立LLM导读')
              : guidance.source === 'llm'
                ? (ic('cpu', 12) + ' 独立LLM导读')
                : guidance.source === 'tmh_only'
                  ? (ic('git-fork', 12) + ' TMH规则导读')
                  : (ic('file-text', 12) + ' 改动结构导读')) +
            (guidance.reviewer ? ' · ' + esc(guidance.reviewer) : '') +
          '</span>'
        : '<span class="wb-badge neutral">' + ic('cpu', 12) + ' 导读待生成</span>';
      const enrichBtnCls = (isFallbackRule || !guidance) ? 'button primary small' : 'button ghost small';
      const enrichBtnText = crState.enriching
        ? (ic('loader-2', 13, { spin: true }) + ' 正在分析…')
        : (isFallbackRule ? (ic('cpu', 13) + ' 升级为独立 LLM 导读') : ((guidance || codeMap) ? (ic('refresh-cw', 13) + ' 刷新导读') : (ic('cpu', 13) + ' 生成 TMH+LLM 导读')));
      const leadText = (guidance && guidance.executiveSummary) ? guidance.executiveSummary : summaryTakeaway;
      const fallbackNoteHTML = (isFallbackRule && guidance && guidance.fallbackReason)
        ? '<div class="wb-cr-status-warn" style="margin-top:4px;font-size:11.5px;display:flex;align-items:center;gap:4px">' + ic('alert-triangle', 12) + '<span>' + esc(guidance.fallbackReason) + '</span></div>'
        : '';
      return (
        '<div class="wb-cr-exec-banner" id="wbCrExecBanner">' +
          '<div style="flex:1;min-width:260px">' +
            '<div style="display:flex;align-items:center;gap:6px;flex-wrap:wrap;margin-bottom:4px">' +
              '<strong style="font-size:12.5px">' + ic('book-open-check', 14) + ' 可信导读与影响总结</strong>' + tmhBadge + llmBadge +
            '</div>' +
            '<div style="font-size:12.5px;line-height:1.5;color:var(--text)">' + esc(leadText) + '</div>' +
            fallbackNoteHTML +
          '</div>' +
          '<div class="wb-actions" style="flex-shrink:0">' +
            '<button type="button" class="' + enrichBtnCls + '" id="wbCrEnrichBtn" ' + (crState.enriching || !vm.canEnrich ? 'disabled' : '') + '>' +
              enrichBtnText +
            '</button>' +
          '</div>' +
        '</div>'
      );
    })();

    const activeSideTab = crState.guidanceTab || 'features';
    const sideSummaryShellHTML =
      '<div class="wb-cr-side-summary" id="wbCrSideSummary">' +
        '<div class="wb-cr-guidance-tabs" style="margin-bottom:8px;padding-bottom:6px">' +
          '<button type="button" class="wb-cr-guidance-tab ' + (activeSideTab === 'features' ? 'is-active' : '') + '" data-gtab="features">' + ic('layers', 13) + ' 总结与导读</button>' +
          '<button type="button" class="wb-cr-guidance-tab ' + (activeSideTab === 'relations' ? 'is-active' : '') + '" data-gtab="relations">' + ic('network', 13) + ' 代码关系</button>' +
        '</div>' +
        '<div id="wbCrSideSummaryBody" style="display:' + (activeSideTab === 'features' ? 'block' : 'none') + '"></div>' +
        '<div id="wbCrSideRelationsBody" style="display:' + (activeSideTab === 'relations' ? 'block' : 'none') + '"></div>' +
      '</div>';

    const roundNum = Math.max(1, r.round || 1);
    const deltaSummaryPillHTML = (r.round > 1 && r.delta)
      ? '<span class="wb-badge state-executed" title="第 ' + roundNum + ' 轮复审差量">已修 ' + (r.delta.fixedItems || []).length + ' · 仍存 ' + (r.delta.persistedItems || []).length + ' · 新增 ' + (r.delta.newItems || []).length + '</span>'
      : '';
    const riskTierBadgeHTML = vm.riskTier === 'RED_LINE'
      ? '<span class="wb-badge tier-redline" title="触及 DDL / 资金状态机 / 鉴权 / 断言红线，强制独立他审">' + ic('shield-alert', 11) + ' RED_LINE · 高危红线</span>'
      : (vm.riskTier === 'FAST_TRACK'
          ? '<span class="wb-badge tier-fast" title="低危低摩擦快速通道">' + ic('check', 11) + ' FAST_TRACK · 低危快通</span>'
          : '');
    const exempt409BadgeHTML = vm.exempt409
      ? '<span class="wb-badge state-signoff" title="AST 仅检测到注释或格式微调，原签收继续有效">' + ic('shield-check', 11) + ' AST 纯注释豁免 409</span>'
      : (isStale
          ? '<span class="wb-badge state-stale" title="检测到实质代码改动，409 门禁锁已激活">' + ic('lock', 11) + ' 实质改动 409 门禁锁</span>'
          : '');

    const focusedReviewWorkbenchHTML =
      activeJobBannerHTML +
      '<div class="wb-panel" style="padding:14px">' +
        '<div class="wb-item-top" style="margin-bottom:10px;flex-wrap:wrap;gap:8px;align-items:center">' +
          '<div style="min-width:0;flex:1">' +
            '<div style="display:flex;align-items:center;gap:8px;flex-wrap:wrap">' +
              '<h3 style="margin:0;font-size:15.5px">' + esc(r.title) + '</h3>' +
              '<span class="wb-badge ' + (isSuperseded ? 'neutral' : 'info') + '">第 ' + roundNum + ' 轮</span>' +
              reviewStatusBadge(r) +
              riskTierBadgeHTML +
              exempt409BadgeHTML +
              '<span class="wb-meta" style="font-size:12px">' + orderedFiles.length + ' 文件 · +' + totalAddLines + ' / -' + totalDelLines + '</span>' +
              renderVerifyPillHTML(r, evidenceCardCache.get(r.id)) +
              deltaSummaryPillHTML +
            '</div>' +
          '</div>' +
          '<div class="wb-actions" style="flex-wrap:wrap;gap:6px">' +
            (vm.canEjectCursor ? '<button type="button" class="button ghost small" id="wbCrEjectCursorBtn" title="暂停云端并拉回本地 Cursor 接管">' + ic('terminal', 13) + ' Eject to Local Cursor</button>' : '') +
            '<button type="button" class="button ghost small" id="wbCrJumpKB" title="右侧浮动展开业务说明">业务说明</button>' +
            '<button type="button" class="button ghost small" id="wbCrJumpAutoTest" title="右侧浮动运行自动化验证">自动验证</button>' +
            (r.projectId ? '<button type="button" class="button ghost small" id="wbCrJumpPreview" title="右侧浮动实时预览">实时预览</button>' : '') +
          '</div>' +
        '</div>' +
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

    const inlineSopOptionHTML = (gate.waiting && gate.nodeId && targetRunId && !isStale && !isAuthorSelfBlocked)
      ? '<label class="wb-cr-inline-sop-opt">' +
          '<input type="checkbox" id="wbCrAlsoApproveSOP" checked>' +
          '<span>签收通过后同步放行关联 SOP 门禁「' + esc(gate.nodeName || '人工确认') + '」</span>' +
        '</label>'
      : '';

    const feedbackFormHTML =
      '<form id="wbFeedbackForm" class="wb-form" style="gap:8px">' +
        '<input type="hidden" name="decision" id="wbCrDecisionInput" value="approve">' +
        '<div class="wb-cr-unified-row">' +
          '<div style="flex:1;min-width:240px">' +
            '<textarea name="note" id="wbCrFeedbackNote" rows="1" placeholder="一句结论（点通过时留空自动生成；打回时写原因）" style="width:100%;min-height:38px;resize:vertical"></textarea>' +
          '</div>' +
          '<div class="wb-actions" style="flex-wrap:wrap;gap:6px;align-items:center">' +
            '<button type="submit" class="button primary small" id="wbCrApproveSubmitBtn" data-decision="approve" ' + (!vm.canApprove ? 'disabled' : '') + '>' + (blockingFindings.length > 0 ? '先处理 ' + blockingFindings.length + ' 个阻断项' : (ic('shield-check', 13) + ' 通过并签收')) + '</button>' +
            '<button type="submit" class="button ghost small" data-decision="request_changes" ' + (!vm.canRequestChanges ? 'disabled' : '') + ' style="color:var(--red);border-color:rgba(239,68,68,0.45)">' + ic('undo-2', 13) + ' 打回修改</button>' +
          '</div>' +
        '</div>' +
        inlineSopOptionHTML +
        '<div style="display:flex;align-items:center;gap:12px;flex-wrap:wrap;font-size:11.5px;color:var(--muted)">' +
          (blockingFindings.length > 0 ? '<button type="button" id="wbCrMarkAllFPBtn" style="border:none;background:none;color:var(--blue);font-size:11.5px;cursor:pointer;padding:0">' + ic('check', 12) + ' 全部阻断项判为误报</button>' : '') +
          '<button type="button" id="wbCrToggleMissedBtn" style="border:none;background:none;color:var(--blue);font-size:11.5px;cursor:pointer;padding:0">＋ 补充遗漏</button>' +
          '<button type="submit" data-decision="comment" ' + (!vm.canComment ? 'disabled' : '') + ' style="border:none;background:none;color:var(--muted);font-size:11.5px;cursor:pointer;padding:0">' + ic('message-square', 12) + ' 仅留备注</button>' +
          ((hasUncovered || r.verdict === 'unknown') ? '<span>· AI 存在未覆盖批次，可直接人工确认签收或点右上角 ⋯ 重跑补全</span>' : '') +
        '</div>' +
        '<div id="wbCrMissedWrap" style="display:none">' +
          '<textarea name="missed" id="wbCrMissedInput" rows="2" placeholder="输入 AI 漏报的问题（每行一条），填写后点击「打回修改」即可同步给研发与 Agent" style="width:100%"></textarea>' +
        '</div>' +
        advisoryInputsHTML +
        (blockingFindings.length
          ? '<details id="wbCrFindingDetails" style="border:1px dashed var(--line-strong);border-radius:8px;padding:6px 10px;background:var(--bg-soft)">' +
              '<summary style="cursor:pointer;font-size:11.5px;color:var(--muted);font-weight:600">展开阻断项判断明细（' + blockingFindings.length + ' 项 · 与上方 Diff 行内批注同步）</summary>' +
              '<div style="display:flex;flex-direction:column;gap:8px;margin-top:8px">' + blockingInputsHTML + '</div>' +
            '</details>'
          : '<div id="wbCrFindingDetails" style="display:none"></div>') +
      '</form>';

    const unifiedActionCardHTML = (() => {
      const providerNames = {
        github: 'GitHub',
        gitea: 'Gitea / Forgejo',
        gitbucket: 'GitBucket',
        gitlab: 'GitLab',
        bitbucket: 'Bitbucket',
        bitbucket_server: 'Bitbucket Server',
        gongfeng: '工蜂 / Git',
        git: 'Git 远端',
        generic_https: 'HTTPS Git',
      };
      const providerLabel = (delivery && delivery.remoteProvider && providerNames[delivery.remoteProvider]) || '远端 Git';
      const remoteRepoName = (delivery && delivery.remoteProject) || '';
      const srcBr = (delivery && delivery.sourceBranch) || ((crState.linkedRun && crState.linkedRun.repository && crState.linkedRun.repository.workBranch) || '');
      const tgtBr = (delivery && delivery.targetBranch) || 'main';

      const nextUnmergedRev = (crState.reviews || []).find(item => item && item.id !== r.id && !item.mergedAt && !item.supersededBy);
      const nextReviewBtnHTML = nextUnmergedRev
        ? '<button type="button" class="button ghost small" data-cr-action="next-review" data-review-id="' + esc(nextUnmergedRev.id) + '">查看下一条待审 →</button>'
        : '';

      const s1State = isRejected ? 'blocked' : (r.verdict === 'pass' ? 'done' : 'active');
      const s2State = isRejected ? 'blocked' : ((gatePassed && (hasCurrentFb || !isAuthorSelfBlocked)) ? 'done' : 'active');
      const s3State = isMerged ? 'done' : (deliveredPRUrl ? 'done' : (vm.canExportPatch ? 'active' : 'locked'));
      const s4State = isMerged ? 'done' : (gatePassed ? 'active' : 'locked');
      const pill = (label, st) => '<span class="wb-cr-step-pill is-' + st + '">' + label + '</span>';

      const overflowItems =
        (needsRerun ? '<button type="button" class="button ghost small" data-cr-action="rerun" ' + (crState.rereviewPending ? 'disabled' : '') + '>' + (gatePassed ? (ic('refresh-cw', 13) + ' 补全 AI 记录') : rerunLabel) + '</button>' : '') +
        (vm.canExportPatch ? '<button type="button" class="button ghost small" id="wbCrExportPatch" data-cr-action="export-patch">' + ic('download', 13) + ' 下载 Patch (.patch)</button>' : '') +
        '<button type="button" class="button ghost small" data-cr-action="copy-evidence-md">' + ic('clipboard-copy', 13) + ' 复制 PR 证据卡</button>' +
        (isRemotePRMode ? '<button type="button" class="button ghost small" data-cr-action="publish-pr-comment">' + ic('message-square', 13) + ' 回写 PR 评论</button>' : '') +
        '<button type="button" class="button ghost small" id="wbCrPublishSharedKB" data-cr-action="publish-shared-kb">' + ic('book-open', 13) + ' 存为团队知识</button>' +
        (gate.waiting && gate.nodeId && targetRunId ? '<button type="button" class="button ghost small" id="wbCrDeliveryApprovalBtn" data-run-id="' + esc(targetRunId) + '" data-cr-run-id="' + esc(targetRunId) + '">' + ic('shield-check', 13) + ' 查看流程确认详情</button>' : '') +
        (r.issueId ? '<button type="button" class="button ghost small" id="wbCrOpenIssue">打开关联需求</button>' : '') +
        (targetRunId ? '<button type="button" class="button ghost small" id="wbCrOpenRun">打开关联运行</button>' : '') +
        (!isRemotePRMode ? '<button type="button" class="button ghost small" data-cr-action="bind-remote">' + ic('link-2', 13) + ' 绑定 Git 仓库开启 PR</button>' : '');

      const approvalBtnHTML = (gate.waiting && gate.nodeId && targetRunId && !isStale)
        ? '<button type="button" class="button primary small" id="wbCrApproveLinkedSOPBtn" data-run-id="' + esc(targetRunId) + '" data-node-id="' + esc(gate.nodeId) + '">' + ic('check-circle-2', 13) + ' 一键放行 SOP（' + esc(gate.nodeName || '人工门禁') + '）</button>'
        : (gate.waiting && targetRunId
            ? '<button type="button" class="button ghost small" id="wbCrDeliveryApprovalBtn" data-run-id="' + esc(targetRunId) + '" data-cr-run-id="' + esc(targetRunId) + '">查看流程确认</button>'
            : '');

      let bodyHTML = '';
      if (isMerged) {
        const isLocalDone = deliveredPRUrl === 'local-delivered';
        const doneText = !isLocalDone
          ? ' 本次变更已合入主分支，关联需求已自动完结交付'
          : ' 本次变更已完成本地交付并完结，关联需求已自动关闭';
        bodyHTML =
          '<div class="wb-cr-unified-row">' +
            '<div class="wb-cr-status-ok" style="font-weight:600;font-size:13.5px">' + ic(isLocalDone ? 'shield-check' : 'git-merge', 14) + doneText + '</div>' +
            '<div class="wb-actions">' +
              (deliveredPRUrl && deliveredPRUrl.startsWith('http') ? '<a class="button primary small" href="' + esc(deliveredPRUrl) + '" target="_blank" rel="noopener" style="text-decoration:none">查看 PR ' + ic('external-link', 12) + '</a>' : '') +
              nextReviewBtnHTML +
              approvalBtnHTML +
            '</div>' +
          '</div>';
      } else if (isSuperseded) {
        const supersededText = ' 当前审查已被更新的复审取代（<code>' + esc(r.supersededBy) + '</code>）';
        bodyHTML =
          '<div class="wb-cr-unified-row">' +
            '<div class="wb-cr-status-info" style="font-weight:600;font-size:13.5px">' + ic('repeat-2', 14) + supersededText + '</div>' +
            '<button type="button" class="button primary small" data-cr-action="open-superseded" data-review-id="' + esc(r.supersededBy) + '">查看最新一轮复审 →</button>' +
          '</div>';
      } else if (isStale) {
        bodyHTML =
          '<div class="wb-cr-unified-row">' +
            '<div class="wb-cr-status-warn" style="font-weight:600;font-size:13.5px">' + ic('alert-triangle', 14) + ' ' + esc(staleReason || '实质代码已变化 (409 门禁锁)，旧签收已失效，请重新审查') + '</div>' +
            '<button type="button" class="button primary small" data-cr-action="rerun" ' + (crState.rereviewPending ? 'disabled' : '') + '>' + ic('refresh-cw', 13) + ' 重新检查最新代码</button>' +
          '</div>';
      } else if (isRejected) {
        bodyHTML =
          '<div class="wb-cr-unified-row">' +
            '<div class="wb-cr-status-err" style="font-weight:600;font-size:13.5px">' + ic('undo-2', 14) + ' 已打回修改 · ' + (vm.hasPickupReceipt ? '开发助手已领取处理中' : '返工清单已保存，等待开发助手读取') + '</div>' +
            '<div class="wb-actions">' +
              '<button type="button" class="button ghost small" data-cr-action="copy-rework">' + ic('clipboard-copy', 13) + ' 复制给 AI 返工</button>' +
              '<button type="button" class="button primary small" data-cr-action="rerun" ' + (crState.rereviewPending ? 'disabled' : '') + '>' + rerunLabel + '</button>' +
            '</div>' +
          '</div>';
      } else if (gatePassed) {
        const latestFb = qualifyingFbs[0] || selfCurrentFbs[0] || null;
        const signoffText = latestFb
          ? (ic('shield-check', 14) + ' ' + esc(latestFb.actor) + (isSoloMode ? ' 已签收通过' : ' 已独立复核通过'))
          : (ic('shield-check', 14) + ' 审查与门禁已全部就绪');
        if (isRemotePRMode) {
          if (deliveredPRUrl && deliveredPRUrl !== 'local-delivered') {
            const branchText = '<code>' + esc(srcBr || '当前工作分支') + '</code> → <code>' + esc(tgtBr) + '</code>';
            const prLinkHTML = deliveredPRUrl.startsWith('http')
              ? '<a href="' + esc(deliveredPRUrl) + '" target="_blank" rel="noopener" class="wb-cr-status-info" style="text-decoration:none;font-weight:600">查看 PR ' + ic('external-link', 12) + '</a>'
              : '<code>' + esc(deliveredPRUrl) + '</code>';
            bodyHTML =
              '<div class="wb-cr-unified-row">' +
                '<div style="display:flex;flex-direction:column;gap:4px">' +
                  '<div style="display:flex;align-items:center;gap:8px;flex-wrap:wrap;font-size:13px">' +
                    '<strong class="wb-cr-status-ok">' + signoffText + '</strong>' +
                    '<span class="wb-badge info">' + esc(providerLabel) + '</span>' +
                    '<span><code>' + esc(remoteRepoName || '-') + '</code> · ' + branchText + '</span>' +
                    prLinkHTML +
                  '</div>' +
                  '<div style="font-size:12px;color:var(--muted)">PR 已创建并附带审查凭证，下一步：确认合并到主分支并完结本次需求</div>' +
                '</div>' +
                '<div class="wb-actions">' +
                  '<button type="button" class="button primary small" id="wbCrMergePR" data-cr-action="merge" ' + (!vm.canMergePR ? 'disabled' : '') + '>' + ic('git-merge', 13) + ' 确认合并 PR 到 ' + esc(tgtBr) + '</button>' +
                  '<button type="button" class="button ghost small" data-cr-action="publish-pr-comment">' + ic('message-square', 13) + ' 同步证据到 PR 评论</button>' +
                  approvalBtnHTML +
                '</div>' +
              '</div>';
          } else {
            bodyHTML =
              '<div class="wb-cr-unified-row" style="align-items:flex-end">' +
                '<div style="display:flex;flex-direction:column;gap:6px;flex:1;min-width:260px">' +
                  '<div style="display:flex;align-items:center;gap:8px;flex-wrap:wrap;font-size:13px">' +
                    '<strong class="wb-cr-status-ok">' + signoffText + '</strong>' +
                    '<span class="wb-badge info">' + esc(providerLabel) + '</span>' +
                    '<code>' + esc(remoteRepoName || '-') + '</code>' +
                  '</div>' +
                  '<div style="font-size:12px;color:var(--muted)">下一步：确认工作分支并一键提交 PR（自动推送分支并附带审查凭证），或直接一键合并。</div>' +
                  '<div style="display:flex;align-items:center;gap:6px;flex-wrap:wrap;font-size:12px">' +
                    '<span style="color:var(--muted)">分支</span>' +
                    '<input type="text" id="wbCrDeliverSrcBranch" class="input" value="' + esc(srcBr) + '" placeholder="源分支名（例如 feature/fix-1）" style="width:170px;height:28px;font-size:12px;padding:2px 8px">' +
                    '<span>→</span>' +
                    '<input type="text" id="wbCrDeliverTgtBranch" class="input" value="' + esc(tgtBr) + '" placeholder="main" style="width:110px;height:28px;font-size:12px;padding:2px 8px">' +
                  '</div>' +
                '</div>' +
                '<div class="wb-actions">' +
                  '<button type="button" class="button primary small" id="wbCrDeliverPR" data-cr-action="deliver" ' + (!vm.canDeliverPR ? 'disabled' : '') + '>' + ic('git-pull-request', 13) + ' 提交 PR（附审查凭证）</button>' +
                  '<button type="button" class="button ghost small" id="wbCrMergePR" data-cr-action="merge">' + ic('git-merge', 13) + ' 一键提交并合并到 ' + esc(tgtBr) + '</button>' +
                  '<button type="button" class="button ghost small" data-cr-action="complete-local">' + ic('check-circle-2', 13) + ' 仅标记已交付完结</button>' +
                  approvalBtnHTML +
                '</div>' +
              '</div>';
          }
        } else {
          bodyHTML =
            '<div class="wb-cr-unified-row">' +
              '<div style="display:flex;flex-direction:column;gap:4px">' +
                '<div style="display:flex;align-items:center;gap:8px;flex-wrap:wrap;font-size:13px">' +
                  '<strong class="wb-cr-status-ok">' + signoffText + '</strong>' +
                  '<span class="wb-badge neutral">本地/压缩包仓库</span>' +
                '</div>' +
                '<div style="font-size:12px;color:var(--muted)">签收已通过！当前仓库未绑定远端 Git，下一步可下载 Patch、直接确认本地交付完结，或绑定远端仓库提交 PR。</div>' +
              '</div>' +
              '<div class="wb-actions">' +
                '<button type="button" class="button primary small" data-cr-action="complete-local" ' + (!vm.canCompleteLocal ? 'disabled' : '') + '>' + ic('check-circle-2', 13) + ' 确认本地交付并完结</button>' +
                '<button type="button" class="button ghost small" data-cr-action="export-patch">' + ic('download', 13) + ' 下载已签收 Patch</button>' +
                '<button type="button" class="button ghost small" data-cr-action="bind-remote">' + ic('link-2', 13) + ' 绑定 Git 仓库开启 PR</button>' +
                approvalBtnHTML +
              '</div>' +
            '</div>';
        }
        bodyHTML += '<details style="margin-top:8px"><summary style="cursor:pointer;font-size:11.5px;color:var(--muted)">补充一条新的复核意见 ▾</summary><div style="margin-top:8px">' + feedbackFormHTML + '</div></details>';
      } else if (isAuthorSelfBlocked) {
        const latestFb = selfCurrentFbs[0];
        bodyHTML =
          '<div class="wb-cr-unified-row">' +
            '<div class="wb-cr-status-warn" style="font-size:13px"><strong>' + ic('clock', 13) + ' 已保存 ' + esc(latestFb ? latestFb.actor : '') + ' 的作者自查</strong> · 团队模式下需另一位成员独立复核签收</div>' +
            '<div class="wb-actions">' +
              '<button type="button" class="button primary small" id="wbCrCopyReviewLink">' + ic('link-2', 13) + ' 复制链接邀请复核</button>' +
              approvalBtnHTML +
            '</div>' +
          '</div>' +
          '<details style="margin-top:8px"><summary style="cursor:pointer;font-size:11.5px;color:var(--muted)">展开操作表单（可由复核人提交） ▾</summary><div style="margin-top:8px">' + feedbackFormHTML + '</div></details>';
      } else if (hasCurrentFb || selfCurrentFbs.length > 0 || vm.isBlindSpotsPending) {
        const latestFb = qualifyingFbs[0] || selfCurrentFbs[0] || null;
        const missingRepoBinding = !r.repoPath || !r.baseCommit || r.baseCommit === 'manual-diff' || !r.headCommit;
        const recoveryActions =
          (hasUncovered || r.verdict === 'unknown' ? '<button type="button" class="button primary small" data-cr-action="rerun" ' + (crState.rereviewPending ? 'disabled' : '') + '>' + rerunLabel + '</button>' : '') +
          (missingRepoBinding ? '<button type="button" class="button primary small" data-cr-action="open-new-review">' + ic('play', 13) + ' 基于代码仓库发起新审查</button>' : '') +
          (vm.canExportPatch ? '<button type="button" class="button ghost small" data-cr-action="export-patch">' + ic('download', 13) + ' 下载 Patch</button>' : '') +
          approvalBtnHTML;
        bodyHTML =
          '<div class="wb-cr-unified-row">' +
            '<div style="display:flex;flex-direction:column;gap:4px;flex:1;min-width:240px">' +
              '<div class="wb-cr-status-warn" style="font-size:13px"><strong>' + ic('alert-triangle', 13) + ' ' + (latestFb ? ('已记录 ' + esc(latestFb.actor) + ' 的签收，但交付门禁暂未解锁') : '存在前置门禁条件未满足') + '</strong></div>' +
              '<div style="font-size:12.5px;color:var(--text)">' + esc(deliveryReason || '请按提示补齐前置条件后再发起 PR / 交付。') + '</div>' +
            '</div>' +
            '<div class="wb-actions">' + recoveryActions + '</div>' +
          '</div>' +
          '<details style="margin-top:8px"' + (!hasCurrentFb ? ' open' : '') + '><summary style="cursor:pointer;font-size:11.5px;color:var(--muted)">' + (hasCurrentFb ? '补充一条新的复核意见 ▾' : '人工复核操作表单 ▾') + '</summary><div style="margin-top:8px">' + feedbackFormHTML + '</div></details>';
      } else {
        bodyHTML = feedbackFormHTML;
      }

      const inlineHintBlocks = [];
      if (hasUncovered && !isMerged && !isSuperseded && !isStale && !isRejected) {
        const firstUncov = String((r.uncovered || [])[0] || 'AI 审查存在未完整覆盖批次').split('\n')[0].slice(0, 96);
        inlineHintBlocks.push(
          '<div class="wb-cr-banner-card is-warn" style="display:flex;align-items:center;justify-content:space-between;gap:8px;flex-wrap:wrap;margin-bottom:8px;padding:6px 10px;font-size:12px">' +
            '<span style="min-width:0;flex:1">' + ic('alert-triangle', 13) + ' ' + esc(firstUncov) + ((r.uncovered || []).length > 1 ? '（共 ' + r.uncovered.length + ' 项）' : '') + '</span>' +
            '<button type="button" class="button ghost small" data-cr-action="rerun" style="flex-shrink:0" ' + (crState.rereviewPending ? 'disabled' : '') + '>' + rerunLabel + '</button>' +
          '</div>'
        );
      }
      if (r.carry && r.carry.length) {
        inlineHintBlocks.push(
          '<details style="margin-bottom:8px;font-size:12px">' +
            '<summary style="cursor:pointer;font-weight:600" class="wb-cr-status-err">' + ic('pin', 12) + ' 继承上轮待验证 (' + r.carry.length + ') ▾</summary>' +
            '<ul style="margin:4px 0 0;padding-left:18px" class="wb-cr-status-err">' +
              r.carry.map(c => {
                const ref = extractFileRef(c.detail);
                return '<li>' + esc(c.detail) + (ref ? ' <button type="button" class="wb-cr-line-anchor" data-cr-jump-file="' + esc(ref.file) + '" data-cr-jump-line="' + ref.line + '">' + esc(ref.file) + ':' + ref.line + '</button>' : '') + '</li>';
              }).join('') +
            '</ul>' +
          '</details>'
        );
      }

      return (
        '<div id="wbCrUnifiedActionCard" class="wb-panel wb-cr-unified-card">' +
          '<div class="wb-cr-stepper-bar">' +
            '<div style="display:flex;align-items:center;gap:6px;flex-wrap:wrap">' +
              pill('① 审查', s1State) +
              '<span class="wb-cr-step-arrow">→</span>' +
              pill('② 签收', s2State) +
              '<span class="wb-cr-step-arrow">→</span>' +
              pill(isRemotePRMode ? '③ 提交 PR' : '③ 导出/交付', s3State) +
              '<span class="wb-cr-step-arrow">→</span>' +
              pill(isRemotePRMode ? '④ 合并' : '④ 完结', s4State) +
            '</div>' +
            '<div style="display:flex;align-items:center;gap:8px">' +
              '<span class="wb-badge info" style="font-size:11px">' + (isSoloMode ? '单人空间' : '团队复核') + '</span>' +
              '<details style="position:relative;display:inline-block">' +
                '<summary class="button ghost small" style="list-style:none;cursor:pointer;padding:2px 9px">⋯</summary>' +
                '<div class="wb-cr-overflow-menu">' + overflowItems + '</div>' +
              '</details>' +
            '</div>' +
          '</div>' +
          inlineHintBlocks.join('') +
          bodyHTML +
        '</div>'
      );
    })();

    const promoteActionTop = Boolean(isMerged || isRejected || gatePassed || isAuthorSelfBlocked || hasCurrentFb || selfCurrentFbs.length > 0);
    return (
      '<div style="display:flex;flex-direction:column;gap:12px">' +
        supersededBannerHTML +
        staleBannerHTML +
        receiptHTML +
        blindSpotStripHTML +
        '<div id="wbCrBudgetHost" data-ticket-id="' + esc(r.issueId || targetRunId || r.id) + '" data-project-id="' + esc(r.projectId || '') + '"></div>' +
        (promoteActionTop ? unifiedActionCardHTML : '') +
        focusedReviewWorkbenchHTML +
        (promoteActionTop ? '' : unifiedActionCardHTML) +
        '<div id="wbCrTraceReplayHost" data-review-id="' + esc(r.id) + '"></div>' +
        '<div id="wbCrRoiLedgerHost" data-ticket-id="' + esc(r.issueId || targetRunId || r.id) + '" data-review-id="' + esc(r.id) + '"></div>' +

        '<details class="wb-panel" style="cursor:default">' +
          '<summary style="cursor:pointer;font-weight:700;font-size:13.5px;display:flex;align-items:center;justify-content:space-between">' +
            '<span>' + ic('clipboard-check', 14) + ' 交付证据卡、PR 回写与技术明细（' + r.totalParts + ' 批 · 反馈 ' + feedbacks.length + ' 条）</span>' +
            '<span style="font-size:12px;color:var(--muted);font-weight:400">点击展开</span>' +
          '</summary>' +
          '<div style="display:flex;flex-direction:column;gap:12px;margin-top:12px">' +
            '<div class="wb-panel" id="wbCrEvidenceCardBox" data-review-id="' + esc(r.id) + '">' +
              '<div class="wb-item-top">' +
                '<h3 style="margin:0;font-size:14px">' + ic('award', 14) + ' 三合一交付证据卡（代码审查 + 人工签收 + 真机回归截图）</h3>' +
                '<div class="wb-actions"><span style="font-size:12px;color:var(--muted)">加载中…</span></div>' +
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
            ((r.uncovered || []).length ? '<div class="wb-cr-status-warn" style="font-size:12.5px">未覆盖提示：' + esc(r.uncovered.join('；')) + '</div>' : '') +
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

  function formatShortTime(ts) {
    if (!ts) return '';
    const d = new Date(ts);
    if (isNaN(d.getTime())) return '';
    const pad = n => String(n).padStart(2, '0');
    return pad(d.getMonth() + 1) + '-' + pad(d.getDate()) + ' ' + pad(d.getHours()) + ':' + pad(d.getMinutes());
  }

  function renderListItemHTML(r) {
    const rnd = Math.max(1, r.round || 1);
    const ds = String(r.displayState || '').toLowerCase();
    const isSup = Boolean(ds === 'superseded' || r.supersededBy || String(r.effectiveStatus || '').toLowerCase() === 'superseded');
    const isMerged = Boolean(ds === 'merged' || r.mergedAt || String(r.effectiveStatus || '').toLowerCase() === 'merged');
    const isStaleItem = Boolean(ds ? ds === 'stale' : (r.stale && !r.exempt409 && !isSup && !isMerged));
    const gSrc = r.guidance && r.guidance.source;
    const synthTag = (gSrc === 'tmh+llm' || gSrc === 'llm')
      ? '<span class="wb-badge state-advisory" style="font-size:10px;padding:1px 5px">LLM</span>'
      : (gSrc ? '<span class="wb-badge neutral" style="font-size:10px;padding:1px 5px">规则</span>' : '');
    const vs = r.verificationSummary;
    const verifyTag = (vs && (vs.status === 'passed' || vs.status === 'healed'))
      ? '<span class="wb-badge state-executed" style="font-size:10px;padding:1px 5px">自动执行通过</span>'
      : ((vs && vs.status === 'failed')
          ? '<span class="wb-badge fail" style="font-size:10px;padding:1px 5px">验证失败</span>'
          : ((vs && vs.status === 'skipped') ? '<span class="wb-badge state-skipped" style="font-size:10px;padding:1px 5px">已跳过·未验证</span>' : ''));
    const tierTag = String(r.riskTier || '').toUpperCase() === 'RED_LINE'
      ? '<span class="wb-badge tier-redline" style="font-size:10px;padding:1px 5px">红线</span>'
      : '';
    const shortTm = formatShortTime(r.createdAt);
    return (
      '<button type="button" class="wb-list-item ' + (r.id === crState.selectedId && !crState.showCreate ? 'active' : '') + '" data-cr-id="' + esc(r.id) + '" style="' + (isSup ? 'opacity:0.72' : '') + '">' +
        '<div class="wb-item-top">' +
          '<span class="wb-item-title">' + esc(r.title) + '</span>' +
          '<span class="wb-actions">' +
            '<span class="wb-badge ' + (isSup ? 'neutral' : 'info') + '">第' + rnd + '轮' + (isSup ? '' : '·最新') + '</span>' +
            tierTag +
            (isStaleItem && ds !== 'stale' ? '<span class="wb-badge state-stale">已过期</span>' : '') +
            reviewStatusBadge(r) +
          '</span>' +
        '</div>' +
        '<div class="wb-meta">' +
          '<span>' + esc(r.writer) + ' → ' + esc(r.reviewer) + '</span>' +
          '<span>' + r.totalParts + ' 批 · 阻断 ' + (r.blocking || []).length + '</span>' +
          verifyTag +
          synthTag +
          (shortTm ? '<span>' + esc(shortTm) + '</span>' : '') +
        '</div>' +
      '</button>'
    );
  }

  function syncReviewHubCounts() {
    const crPending = (crState.reviews || []).filter(r =>
      r && !r.mergedAt && !r.supersededBy && !['merged', 'superseded'].includes(String(r.effectiveStatus || '').toLowerCase())
    ).length;
    const apPending = typeof window.approvalItems === 'function' ? window.approvalItems().length : 0;
    document.querySelectorAll('[data-review-hub-count="codereview"]').forEach(el => {
      el.hidden = !crPending;
      el.textContent = crPending || '';
    });
    document.querySelectorAll('[data-review-hub-count="approvals"]').forEach(el => {
      el.hidden = !apPending;
      el.textContent = apPending || '';
    });
  }

  function syncListItemAndKPI(review) {
    const root = document.getElementById('codereviewRoot');
    if (!root) return;
    const kpiHost = root.querySelector('#wbCrKpiHost');
    if (kpiHost) kpiHost.innerHTML = renderSummary();
    if (review && review.id) {
      const existing = [...root.querySelectorAll('.wb-list-item[data-cr-id]')].find(el => el.dataset.crId === review.id);
      if (existing) {
        const tmp = document.createElement('div');
        tmp.innerHTML = renderListItemHTML(review);
        const nextBtn = tmp.firstElementChild;
        if (nextBtn) {
          nextBtn.addEventListener('click', () => selectReview(nextBtn.dataset.crId));
          existing.replaceWith(nextBtn);
        }
      }
    }
    syncReviewHubCounts();
  }

  function render() {
    const root = document.getElementById('codereviewRoot');
    if (!root) return;
    const listHTML = crState.reviews.length === 0
      ? '<div class="wb-empty">暂无审查记录</div>'
      : crState.reviews.map(renderListItemHTML).join('');

    root.innerHTML =
      '<div class="wb-page">' +
        '<div class="wb-review-hub-tabs" role="tablist" aria-label="审查工作区">' +
          '<button type="button" role="tab" class="wb-review-hub-tab is-active" data-review-hub="codereview" aria-selected="true">' +
            '<span>代码审查</span>' +
            '<span class="wb-review-hub-count" data-review-hub-count="codereview" hidden></span>' +
          '</button>' +
          '<button type="button" role="tab" class="wb-review-hub-tab" data-review-hub="approvals" aria-selected="false">' +
            '<span>流程确认</span>' +
            '<span class="wb-review-hub-count is-warn" data-review-hub-count="approvals" hidden></span>' +
          '</button>' +
        '</div>' +
        '<div class="wb-header">' +
          '<div><h1>代码审查</h1><p class="wb-subtitle">选好项目，点一下让 AI 自动检查最新代码改动。</p></div>' +
          '<div class="wb-actions">' +
            '<button type="button" class="button ghost small" id="wbCrToggleListBtn">' + (crState.listCollapsed ? (ic('layout-list', 13) + ' 展开列表') : (ic('panel-left', 13) + ' 收起列表')) + '</button>' +
            '<button type="button" class="button ghost" id="wbRefreshCR">刷新</button>' +
            '<button type="button" class="button primary" id="wbNewCRBtn">' + ic('play', 13) + ' 发起审查</button>' +
          '</div>' +
        '</div>' +
        '<div id="wbCrKpiHost">' + renderSummary() + '</div>' +
        '<div class="wb-split ' + (crState.listCollapsed ? 'is-list-collapsed' : '') + '">' +
          '<div class="wb-panel wb-cr-list-panel"><h3>审查列表</h3><div class="wb-list">' + listHTML + '</div></div>' +
          '<div id="wbCrDetailHost">' + renderDetail() + '</div>' +
        '</div>' +
      '</div>';
    syncReviewHubCounts();

    root.querySelector('#wbCrToggleListBtn')?.addEventListener('click', ev => {
      crState.listCollapsed = !crState.listCollapsed;
      const split = root.querySelector('.wb-split');
      if (split) split.classList.toggle('is-list-collapsed', crState.listCollapsed);
      ev.currentTarget.innerHTML = crState.listCollapsed ? (ic('layout-list', 13) + ' 展开列表') : (ic('panel-left', 13) + ' 收起列表');
    });

    root.querySelector('#wbRefreshCR')?.addEventListener('click', () => {
      clearAllReviewCaches();
      loadCodeReviewView();
    });
    root.querySelector('#wbNewCRBtn')?.addEventListener('click', () => {
      crState.showCreate = true;
      syncActiveListItemDOM('');
      renderDetailHost();
    });
    root.querySelectorAll('[data-cr-id]').forEach(btn => {
      btn.addEventListener('click', () => selectReview(btn.dataset.crId));
    });
    bindDetailEvents(root);
  }

  function bindDetailEvents(root) {
    if (!root) return;
    root.querySelector('#wbEmptyNewCR')?.addEventListener('click', () => {
      crState.showCreate = true;
      syncActiveListItemDOM('');
      renderDetailHost();
    });
    root.querySelector('#wbSampleCRBtn')?.addEventListener('click', createSampleReview);
    root.querySelector('#wbCancelCreateReview')?.addEventListener('click', () => {
      resetDraft();
      crState.showCreate = false;
      syncActiveListItemDOM(crState.selectedId);
      renderDetailHost();
    });

    root.querySelectorAll('[data-cr-mode]').forEach(btn => {
      btn.addEventListener('click', () => { syncDraftFromDOM(); crState.createMode = btn.dataset.crMode; renderDetailHost(); });
    });
    root.querySelector('#wbCrOpenApprovalCard')?.addEventListener('click', ev => {
      const rid = ev.currentTarget.dataset.runId || '';
      if (rid && typeof window.openApprovalForRun === 'function') window.openApprovalForRun(rid);
      else if (typeof window.switchView === 'function') window.switchView('approvals');
    });
    root.querySelectorAll('#wbCrOpenSupersededBtn, [data-cr-action="open-superseded"]').forEach(btn => {
      btn.addEventListener('click', ev => {
        const nextId = ev.currentTarget.dataset.reviewId || '';
        if (nextId) selectReview(nextId);
      });
    });
    const copyReworkBrief = async () => {
      if (!crState.selectedId) return;
      try {
        const brief = await reqJSON('/api/codereview/reviews/' + encodeURIComponent(crState.selectedId) + '/rework-brief');
        const md = (brief && brief.markdown) || '';
        if (navigator.clipboard && md) await navigator.clipboard.writeText(md);
        notify('已复制返工清单，直接粘贴给 AI 或写代码的人即可开始修改');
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
        notify('已复制审查页面链接，发给团队其他成员即可直接复核签收');
      } catch (_) {
        notify('请直接复制浏览器地址栏链接分享给团队成员复核');
      }
    });
    root.querySelectorAll('#wbCrOpenApprovalCard, #wbCrBannerApprovalBtn, #wbCrDeliveryApprovalBtn').forEach(btn => {
      btn.addEventListener('click', ev => {
        const rid = ev.currentTarget.dataset.crRunId || ev.currentTarget.dataset.runId || '';
        if (rid && typeof window.openApprovalForRun === 'function') window.openApprovalForRun(rid);
        else if (typeof window.switchView === 'function') window.switchView('approvals');
      });
    });
    root.querySelector('#wbCrApproveLinkedSOPBtn')?.addEventListener('click', async ev => {
      const btn = ev.currentTarget;
      const runId = btn.dataset.runId || '';
      const nodeId = btn.dataset.nodeId || '';
      if (!runId || !nodeId) return;
      const origHTML = btn.innerHTML;
      btn.disabled = true;
      btn.innerHTML = ic('loader-2', 13, { spin: true }) + ' 放行中…';
      try {
        await reqJSON('/api/runs/' + encodeURIComponent(runId) + '/approve', {
          method: 'POST',
          body: JSON.stringify({ nodeId }),
        });
        invalidateReviewCache(crState.selectedId);
        try {
          const runs = await reqJSON('/api/runs');
          if (Array.isArray(runs) && window.state && window.state.data) {
            window.state.data.runs = runs;
            if (typeof window.updateApprovalBadge === 'function') window.updateApprovalBadge();
          }
        } catch (_) {}
        if (crState.selectedId) await selectReview(crState.selectedId, { force: true });
        syncReviewHubCounts();
        notify('已放行关联 SOP 门禁，流程继续执行');
      } catch (err) {
        notify((err && err.message) || '放行 SOP 门禁失败');
      } finally {
        if (document.body.contains(btn)) {
          btn.disabled = false;
          btn.innerHTML = origHTML;
        }
      }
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
            const finishedId = (st && st.review && st.review.id) || '';
            crState.activeJob = st;
            if (status === 'succeeded' && finishedId) {
              crState.activeJob = null;
              crState.rereviewPending = false;
              saveRereviewJob(pid, null);
              invalidateReviewCache(pid);
              invalidateReviewCache(finishedId);
              notify('新一轮代码审查已完成');
              await loadCodeReviewView();
              await selectReview(finishedId, { force: true });
              return;
            }
            if (status === 'failed') {
              crState.activeJob = null;
              crState.rereviewPending = false;
              saveRereviewJob(pid, null);
              notify('复审失败：' + ((st && st.error) || '请稍后重试'));
              renderDetailHost();
              return;
            }
            renderDetailHost();
          } catch (err) {
            const msg = String((err && err.message) || '');
            const code = err && err.status;
            if (code === 401 || code === 403 || /401|403|未登录|无权/.test(msg)) {
              crState.activeJob = null;
              crState.rereviewPending = false;
              saveRereviewJob(pid, null);
              notify('鉴权失效，请重新登录后查看复审结果');
              render();
              return;
            }
            if (code === 404 || /404|不存在|not found/i.test(msg)) {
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
          notify('正在基于原基准提交发起第 ' + ((r.round || 1) + 1) + ' 轮复审（自动继承打回与遗漏清单）…');
          const job = await reqJSON('/api/codereview/reviews/' + encodeURIComponent(r.id) + '/rereview?async=1', {
            method: 'POST',
            body: JSON.stringify({ headRef: 'HEAD', async: true }),
          });
          invalidateReviewCache(r.id);
          if (job && job.jobId) {
            crState.activeJob = job;
            saveRereviewJob(r.id, job);
            renderDetailHost();
            pollCodeReviewJob(job.jobId, r.id);
          } else if (job && (job.review?.id || job.id)) {
            crState.rereviewPending = false;
            await selectReview(job.review?.id || job.id, { force: true });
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
              '<button type="button" class="button small wb-cr-drawer-tab" data-tab="kb">' + ic('map', 13) + ' TMH 业务图谱</button>' +
              '<button type="button" class="button small wb-cr-drawer-tab" data-tab="autotest">' + ic('flask-conical', 13) + ' 真机回归</button>' +
              (pid ? '<button type="button" class="button small wb-cr-drawer-tab" data-tab="preview">' + ic('globe', 13) + ' 实时预览</button>' : '') +
            '</div>' +
            '<div style="display:flex;align-items:center;gap:8px">' +
              '<button type="button" class="button ghost small" id="wbCrDrawerPopoutBtn" style="font-size:11.5px">独立页面打开 ↗</button>' +
              '<button type="button" class="button ghost small" id="wbCrDrawerCloseBtn" aria-label="关闭">' + ic('x', 13) + ' 关闭</button>' +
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
          window.__wbPendingAutoTestContext = extractTMHAutoTestContext(curRev, '', '');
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
              ? '<div style="margin-bottom:12px"><div style="font-weight:700;font-size:13px;margin-bottom:6px">' + ic('package', 13) + ' 业务域一览</div><div style="display:flex;flex-wrap:wrap;gap:6px">' +
                  domains.slice(0, 20).map(d => '<span class="wb-badge info">' + esc(typeof d === 'string' ? d : (d.name || d.title || d.id || '')) + '</span>').join('') +
                '</div></div>'
              : '') +
            (flows.length
              ? '<div style="margin-bottom:12px"><div style="font-weight:700;font-size:13px;margin-bottom:6px">' + ic('git-fork', 13) + ' 关键业务流程</div><div style="display:flex;flex-direction:column;gap:6px">' +
                  flows.slice(0, 12).map(fl => '<div class="wb-panel" style="padding:8px 10px;font-size:12.5px"><strong>' + esc(typeof fl === 'string' ? fl : (fl.name || fl.title || fl.id || '')) + '</strong>' + (fl && fl.summary ? '<div style="color:var(--muted,#64748b);margin-top:2px">' + esc(fl.summary) + '</div>' : '') + '</div>').join('') +
                '</div></div>'
              : '') +
            (tables.length
              ? '<div><div style="font-weight:700;font-size:13px;margin-bottom:6px">' + ic('database', 13) + ' 数据表结构</div><div style="display:flex;flex-wrap:wrap;gap:6px">' +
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
              resEl.innerHTML = '<div class="wb-cr-status-err" style="font-size:12px">检索失败：' + esc(e.message) + '</div>';
            }
          };
          body.querySelector('#wbCrDrawerKbSearchBtn')?.addEventListener('click', doSearch);
          body.querySelector('#wbCrDrawerKbQuery')?.addEventListener('keydown', ev => { if (ev.key === 'Enter') doSearch(); });
        } catch (err) {
          body.innerHTML = '<div class="wb-empty wb-cr-status-warn" style="padding:18px">加载 TMH 业务图谱失败：' + esc(err.message) + '</div>';
        }
      };

      const refreshReviewVerificationLive = async (reviewId) => {
        if (!reviewId) return;
        invalidateReviewCache(reviewId);
        try {
          const [detail, card] = await Promise.all([
            reqJSON('/api/codereview/reviews/' + encodeURIComponent(reviewId)),
            reqJSON('/api/codereview/reviews/' + encodeURIComponent(reviewId) + '/evidence-card').catch(() => null),
          ]);
          if (card) cacheSet(evidenceCardCache, reviewId, card, 50);
          if (detail && detail.review) {
            const linkedRun = await resolveLinkedRun(detail.review);
            cacheSet(detailCache, reviewId, { detail, linkedRun, ts: Date.now() }, 50);
            const idx = crState.reviews.findIndex(x => x.id === detail.review.id);
            if (idx >= 0) crState.reviews[idx] = detail.review;
            if (crState.selectedId === reviewId) {
              crState.detail = detail;
              crState.linkedRun = linkedRun;
              syncListItemAndKPI(detail.review);
              renderDetailHost();
            } else {
              syncListItemAndKPI(detail.review);
            }
          }
        } catch (_) {}
      };

      const renderAutoTestTab = async () => {
        body.innerHTML = '<div style="padding:18px;color:var(--muted,#64748b)">正在加载项目回归用例与预览环境…</div>';
        try {
          const ov = await reqJSON('/api/webuddy/autotest/overview?projectId=' + encodeURIComponent(pid));
          const cases = Array.isArray(ov.cases) ? ov.cases : [];
          const recentRuns = Array.isArray(ov.recentRuns) ? ov.recentRuns : [];
          const ctx = extractTMHAutoTestContext(curRev, ov.suggestedBaseUrl, ov.suggestedAuthPath);
          const chromeOK = ov.chromeAvailable !== false;
          const matchedReviewRun = recentRuns.find(rn => rn && curRev.id && rn.reviewId === curRev.id) || null;

          const epPillsHTML = ctx.entrypoints.length
            ? ctx.entrypoints.slice(0, 6).map(ep => '<span class="wb-badge info" style="font-size:11px">' + ic('globe', 11) + ' ' + esc(ep) + '</span>').join('')
            : (ctx.changedFiles.length
                ? ctx.changedFiles.slice(0, 5).map(fp => '<span class="wb-badge neutral" style="font-size:11px">' + ic('file-code-2', 11) + ' ' + esc(fp.split('/').pop()) + '</span>').join('')
                : '<span style="font-size:11.5px;color:var(--muted,#64748b)">暂未提取到特定入口，将按预览首页做端到端核验</span>');

          body.innerHTML =
            '<div class="wb-cr-at-context">' +
              '<div style="display:flex;align-items:center;justify-content:space-between;gap:8px;flex-wrap:wrap;margin-bottom:8px">' +
                '<div style="display:flex;align-items:center;gap:6px;flex-wrap:wrap">' +
                  '<strong style="font-size:13px">' + ic('flask-conical', 14) + ' 预绑定自动验证上下文</strong>' +
                  '<span class="wb-badge ' + (chromeOK ? 'pass' : 'neutral') + '">' + (chromeOK ? '真机 Chrome 就绪' : 'HTTP 轻量引擎') + '</span>' +
                  (ctx.projectId ? '<span class="wb-badge info">项目 ' + esc(ctx.projectId) + '</span>' : '') +
                  (curRev.id ? '<span class="wb-badge neutral">审查 ' + esc(curRev.id.slice(0, 12)) + '</span>' : '') +
                '</div>' +
                '<button type="button" class="button primary small" id="wbCrDrawerOneClickVerifyBtn">' + ic('play', 13) + ' 一键验证当前改动</button>' +
              '</div>' +
              '<div style="display:grid;grid-template-columns:1.4fr 1fr;gap:8px;margin-bottom:8px">' +
                '<div><label style="display:block;font-size:11px;color:var(--muted,#64748b);margin-bottom:3px">预览 / 测试地址</label><input type="text" id="wbCrDrawerAtUrl" value="' + esc(ctx.baseUrl) + '" placeholder="https://..." style="width:100%;font-size:12px"></div>' +
                '<div><label style="display:block;font-size:11px;color:var(--muted,#64748b);margin-bottom:3px">免登录路径（可选）</label><input type="text" id="wbCrDrawerAtAuth" value="' + esc(ctx.preconditionUrl) + '" placeholder="/auth/dev?..." style="width:100%;font-size:12px"></div>' +
              '</div>' +
              '<div style="display:flex;align-items:center;gap:6px;flex-wrap:wrap;font-size:11.5px">' +
                '<span style="color:var(--muted,#64748b);font-weight:600">' + (ctx.entrypoints.length ? 'TMH 波及入口：' : '改动文件：') + '</span>' +
                epPillsHTML +
              '</div>' +
            '</div>' +
            '<div id="wbCrDrawerAtRunResult" style="margin-bottom:12px"></div>' +
            '<div style="display:flex;align-items:center;justify-content:space-between;gap:8px;margin-bottom:8px;flex-wrap:wrap">' +
              '<strong style="font-size:12.5px">项目固化回归用例 (' + cases.length + ')</strong>' +
              '<div class="wb-actions">' +
                '<button type="button" class="button ghost small" id="wbCrDrawerGenCaseBtn">' + ic('plus', 12) + ' 基于当前改动生成并验证</button>' +
                (cases.length > 1 ? '<button type="button" class="button ghost small" id="wbCrDrawerRunSuiteBtn">' + ic('play', 12) + ' 全部回归</button>' : '') +
              '</div>' +
            '</div>' +
            (cases.length === 0
              ? '<div class="wb-empty" style="padding:18px">当前项目尚未固化回归用例。点击上方「一键验证当前改动」，将自动探测预览页并结合 TMH 波及入口生成首条回归用例并关联证据卡。</div>'
              : '<div style="display:flex;flex-direction:column;gap:8px">' +
                  cases.map(tc =>
                    '<div class="wb-panel" style="padding:10px 12px;display:flex;align-items:center;justify-content:space-between;gap:10px;flex-wrap:wrap">' +
                      '<div style="min-width:0;flex:1">' +
                        '<div style="font-weight:700;font-size:13px">' + esc(tc.title) + '</div>' +
                        '<div style="font-size:11.5px;color:var(--muted,#64748b);margin-top:2px">' + esc(tc.baseUrl || '') + ' · ' + ((tc.steps || []).length) + ' 步</div>' +
                      '</div>' +
                      '<button type="button" class="button ghost small wb-cr-drawer-run-case" data-case-id="' + esc(tc.id) + '">' + ic('play', 12) + ' 就地回归</button>' +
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
                  '<strong>' + (ok ? (ic('check-circle-2', 14) + ' 回归通过') : (ic('x-circle', 14) + ' 回归失败')) + ' · ' + esc(run.caseTitle || '') + '</strong>' +
                  '<span class="wb-badge ' + (ok ? 'pass' : 'fail') + '">' + esc(run.status) + '</span>' +
                  '<span class="wb-badge info">' + (run.engine === 'headless-chrome-cdp' ? '真机 Chrome' : esc(run.engine || '')) + ' · ' + (run.durationMs || 0) + 'ms · 0 Token</span>' +
                  (run.reviewId ? '<span class="wb-badge pass">已关联本审查</span>' : '') +
                '</div>' +
                (run.escalationReason ? '<div class="wb-cr-status-err" style="font-size:12px;margin-top:5px">' + esc(run.escalationReason) + '</div>' : '') +
                (shots.length
                  ? '<div style="display:flex;gap:8px;flex-wrap:wrap;margin-top:8px">' +
                      shots.map((u, i) => '<a href="' + esc(u) + '" target="_blank" rel="noopener" style="border:1px solid var(--line,#e2e8f0);border-radius:6px;overflow:hidden;width:130px"><img src="' + esc(u) + '" alt="步骤 ' + (i + 1) + '" style="width:100%;height:74px;object-fit:cover;display:block"></a>').join('') +
                    '</div>'
                  : '') +
              '</div>';
          };

          if (matchedReviewRun) showRunResult(matchedReviewRun);

          const generateAndVerifyCurrentChange = async (triggerBtn, origHTML) => {
            const targetUrl = String((body.querySelector('#wbCrDrawerAtUrl') || {}).value || '').trim();
            const authPath = String((body.querySelector('#wbCrDrawerAtAuth') || {}).value || '').trim();
            if (!targetUrl) {
              notify('请先填写有效的预览或测试地址 (URL)');
              return;
            }
            triggerBtn.disabled = true;
            triggerBtn.innerHTML = ic('loader-2', 13, { spin: true }) + ' 正在生成并验证…';
            try {
              const gen = await reqJSON('/api/webuddy/autotest/cases/generate', {
                method: 'POST',
                body: JSON.stringify({
                  projectId: pid,
                  reviewId: curRev.id || '',
                  title: ctx.title,
                  baseUrl: targetUrl,
                  preconditionUrl: authPath,
                  linkedIssueId: curRev.issueId || '',
                  naturalRequirement: ctx.naturalRequirement,
                }),
              });
              let finalRun = gen.run || null;
              if (curRev.id && gen.case && gen.case.id && (!finalRun || !finalRun.reviewId)) {
                try {
                  const bound = await reqJSON('/api/webuddy/autotest/cases/' + encodeURIComponent(gen.case.id) + '/run', {
                    method: 'POST',
                    body: JSON.stringify({ mode: 'replay_zero_token', reviewId: curRev.id }),
                  });
                  if (bound && (bound.run || bound.id)) finalRun = bound.run || bound;
                } catch (_) {}
              }
              if (finalRun) showRunResult(finalRun);
              notify('已基于当前改动生成自动验证用例并同步证据卡');
              await refreshReviewVerificationLive(curRev.id);
              await renderAutoTestTab();
            } catch (e) {
              notify('自动验证失败：' + e.message);
            } finally {
              if (triggerBtn.isConnected) {
                triggerBtn.disabled = false;
                triggerBtn.innerHTML = origHTML;
              }
            }
          };

          const runSuiteLinked = async (triggerBtn, origHTML) => {
            triggerBtn.disabled = true;
            triggerBtn.innerHTML = ic('loader-2', 13, { spin: true }) + ' 正在回归验证…';
            try {
              const res = await reqJSON('/api/webuddy/autotest/suites/run', {
                method: 'POST',
                body: JSON.stringify({ projectId: pid, reviewId: curRev.id || '' }),
              });
              const runs = res.runs || [];
              if (runs[0]) showRunResult(runs[0]);
              notify('回归验证完成：通过 ' + (res.passed || 0) + ' / 自愈 ' + (res.healed || 0) + ' / 失败 ' + (res.failed || 0));
              await refreshReviewVerificationLive(curRev.id);
            } catch (e) {
              notify('回归验证失败：' + e.message);
            } finally {
              if (triggerBtn.isConnected) {
                triggerBtn.disabled = false;
                triggerBtn.innerHTML = origHTML;
              }
            }
          };

          body.querySelector('#wbCrDrawerOneClickVerifyBtn')?.addEventListener('click', ev => {
            const btn = ev.currentTarget;
            if (cases.length > 0) runSuiteLinked(btn, ic('play', 13) + ' 一键验证当前改动');
            else generateAndVerifyCurrentChange(btn, ic('play', 13) + ' 一键验证当前改动');
          });
          body.querySelector('#wbCrDrawerGenCaseBtn')?.addEventListener('click', ev => {
            const btn = ev.currentTarget;
            generateAndVerifyCurrentChange(btn, ic('plus', 12) + ' 基于当前改动生成并验证');
          });
          body.querySelector('#wbCrDrawerRunSuiteBtn')?.addEventListener('click', ev => {
            const btn = ev.currentTarget;
            runSuiteLinked(btn, ic('play', 12) + ' 全部回归');
          });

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
                notify('0-Token 真机回归完成并已关联至本审查证据卡');
                await refreshReviewVerificationLive(curRev.id);
              } catch (e) {
                notify('回归失败：' + e.message);
              } finally {
                if (btn.isConnected) {
                  btn.disabled = false;
                  btn.innerHTML = ic('play', 12) + ' 就地回归';
                }
              }
            });
          });
        } catch (err) {
          body.innerHTML = '<div class="wb-empty wb-cr-status-warn" style="padding:18px">加载回归用例失败：' + esc(err.message) + '</div>';
        }
      };

      const renderPreviewTab = () => {
        if (!pid) {
          body.innerHTML = '<div class="wb-empty" style="padding:18px">当前审查未关联项目，暂无可预览应用。</div>';
          return;
        }
        const url = '/app-preview/' + encodeURIComponent(pid) + '/';
        body.innerHTML =
          '<div class="wb-tr-slot-bar" style="margin-bottom:8px">' +
            '<div style="display:flex;align-items:center;gap:6px;flex-wrap:wrap">' +
              '<span class="wb-badge info">' + ic('globe', 11) + ' 轻量选配预览：1/2 槽位</span>' +
              '<span class="wb-badge state-executed">' + ic('clock', 11) + ' 短租约 15:00</span>' +
              '<span style="font-size:11.5px;color:var(--muted)">老系统可直接用「临界真单红黑核验单」完成签收</span>' +
            '</div>' +
            '<button type="button" class="button ghost small" id="wbCrDrawerReloadPreview">' + ic('refresh-cw', 12) + ' 刷新预览</button>' +
          '</div>' +
          '<iframe id="wbCrDrawerPreviewFrame" src="' + esc(url) + '" style="width:100%;height:calc(100vh - 170px);border:1px solid var(--line);border-radius:8px;background:var(--panel)"></iframe>';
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
    root.querySelector('#wbCrVerifyPill')?.addEventListener('click', () => openCrFloatDrawer('autotest'));
    root.querySelector('#wbCrJumpPreview')?.addEventListener('click', () => openCrFloatDrawer('preview'));

    const publishPRCommentForReview = async (reviewId, presetUrl) => {
      if (!reviewId) return;
      let defaultUrl = presetUrl || '';
      if (!/^https?:\/\//i.test(String(defaultUrl))) {
        const deliv = crState.detail && crState.detail.delivery;
        const rev = crState.detail && crState.detail.review;
        defaultUrl = (deliv && deliv.deliveredPr) || (rev && rev.deliveredPr) || '';
      }
      if (!/^https?:\/\//i.test(String(defaultUrl))) {
        try {
          const card = await reqJSON('/api/codereview/reviews/' + encodeURIComponent(reviewId) + '/evidence-card');
          if (card && card.prUrl) defaultUrl = card.prUrl;
        } catch (_) {}
      }
      const prUrl = /^https?:\/\//i.test(String(defaultUrl))
        ? defaultUrl
        : (typeof window.afPrompt === 'function'
          ? await window.afPrompt({ title: '回写 PR / MR 评论', message: '请输入 PR / MR 地址（支持 GitHub / Gitea / GitBucket / GitLab / Bitbucket）：', placeholder: 'http://192.168.33.139:3000/cloudwave/ai-seat-gateway/pulls/1' })
          : window.prompt('请输入 PR / MR 地址（支持 GitHub / Gitea / GitBucket / GitLab / Bitbucket）：', ''));
      if (!prUrl || !prUrl.trim()) return;
      try {
        const resp = await reqJSON('/api/codereview/reviews/' + encodeURIComponent(reviewId) + '/publish-pr-comment', {
          method: 'POST',
          body: JSON.stringify({ prUrl: prUrl.trim() }),
        });
        notify('审查结论与证据卡已回写至 PR 评论！' + (resp.commentUrl ? ' ' + resp.commentUrl : ''));
      } catch (err) {
        notify('回写 PR 评论失败：' + err.message);
      }
    };

    const evBox = root.querySelector('#wbCrEvidenceCardBox');
    if (evBox && evBox.dataset.reviewId) {
      const evReviewId = evBox.dataset.reviewId;
      const renderEvBox = (card) => {
        if (!evBox.isConnected || evBox.dataset.reviewId !== evReviewId) return;
        const gateCls = card.gatePassed ? 'pass' : 'fail';
        const signCls = card.signoff && card.signoff.hasQualifyingPeerSignoff ? 'pass' : 'neutral';
        const at = card.autoTest || {};
        const revObj = crState.detail && crState.detail.review;
        const vs = (revObj && revObj.id === evReviewId && revObj.verificationSummary) || null;
        const effectiveAtStatus = String(at.status || (vs && vs.status) || '').toLowerCase();
        const atPassed = effectiveAtStatus === 'passed' || effectiveAtStatus === 'healed';
        const atCls = atPassed ? 'pass' : (effectiveAtStatus === 'failed' ? 'fail' : (effectiveAtStatus === 'partial' ? 'info' : 'neutral'));
        const atStatusLabel = effectiveAtStatus === 'passed'
          ? '已通过'
          : (effectiveAtStatus === 'healed'
              ? '自愈通过'
              : (effectiveAtStatus === 'failed'
                  ? '验证失败'
                  : (effectiveAtStatus === 'partial' ? '部分通过' : '未验证')));
        const atDetailParts = [];
        if (at.runId) {
          atDetailParts.push(atStatusLabel);
          atDetailParts.push(at.engine === 'headless-chrome-cdp' ? '真机 Chrome' : 'HTTP 轻量');
          if (at.durationMs) atDetailParts.push(at.durationMs + 'ms');
          atDetailParts.push(at.bindingKind === 'review_linked' ? '已关联本审查' : '项目最近验证');
        } else if (vs && vs.status && vs.status !== 'unverified') {
          atDetailParts.push(atStatusLabel);
          if (vs.total) atDetailParts.push(vs.passed + '/' + vs.total);
        } else {
          atDetailParts.push('未关联自动验证');
        }

        const pillEl = root.querySelector('#wbCrVerifyPill');
        if (pillEl && revObj && revObj.id === evReviewId && (!revObj.verificationSummary || revObj.verificationSummary.status === 'unverified')) {
          const freshPillHTML = renderVerifyPillHTML(revObj, card);
          const tmp = document.createElement('div');
          tmp.innerHTML = freshPillHTML;
          const nextPill = tmp.firstElementChild;
          if (nextPill) {
            nextPill.addEventListener('click', () => openCrFloatDrawer('autotest'));
            pillEl.replaceWith(nextPill);
          }
        }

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
            '<h3 style="margin:0;font-size:14.5px">' + ic('award', 15) + ' 三合一交付证据卡（Review + 人工签收 + 真机截图）</h3>' +
            '<div class="wb-actions">' +
              '<span class="wb-badge ' + gateCls + '">' + (card.gatePassed ? (ic('check-circle-2', 12) + ' 门禁通过') : (ic('ban', 12) + ' 门禁拦截')) + '</span>' +
              (!atPassed ? '<button type="button" class="button ghost small" id="wbCrEvRunAutoTestBtn">' + ic('flask-conical', 13) + ' 去自动验证</button>' : '') +
              '<button type="button" class="button ghost small" id="wbCrCopyEvidenceMd">' + ic('clipboard-copy', 13) + ' 复制 PR 证据卡</button>' +
              '<button type="button" class="button primary small" id="wbCrPublishPRComment" data-cr-action="publish-pr-comment">' + ic('send', 13) + ' 回写至 PR 评论</button>' +
            '</div>' +
          '</div>' +
          '<div style="display:flex;gap:10px;flex-wrap:wrap;font-size:12.5px">' +
            '<span class="wb-badge ' + (card.review && card.review.verdict === 'pass' ? 'pass' : 'fail') + '">1. 审查: ' + esc((card.review && card.review.verdict) || 'unknown') + ' (第' + ((card.review && card.review.round) || 1) + '轮)</span>' +
            '<span class="wb-badge ' + signCls + '">2. 同行签收: ' + ((card.signoff && card.signoff.hasQualifyingPeerSignoff) ? '已签收' : '待签收') + '</span>' +
            '<span class="wb-badge ' + atCls + '">3. 自动验证: ' + esc(atDetailParts.join(' · ')) + '</span>' +
          '</div>' +
          shotsHTML;
        evBox.querySelector('#wbCrEvRunAutoTestBtn')?.addEventListener('click', () => openCrFloatDrawer('autotest'));
        evBox.querySelector('#wbCrCopyEvidenceMd')?.addEventListener('click', () => {
          navigator.clipboard?.writeText(card.markdown || '').then(() => notify('已复制三合一交付证据卡 Markdown')).catch(() => notify('复制失败'));
        });
        evBox.querySelector('#wbCrPublishPRComment')?.addEventListener('click', () => {
          publishPRCommentForReview(evReviewId, card.prUrl || '');
        });
      };

      if (evidenceCardCache.has(evReviewId)) {
        renderEvBox(evidenceCardCache.get(evReviewId));
      } else {
        reqJSON('/api/codereview/reviews/' + encodeURIComponent(evReviewId) + '/evidence-card').then(card => {
          cacheSet(evidenceCardCache, evReviewId, card, 50);
          renderEvBox(card);
        }).catch(err => {
          if (evBox.isConnected) {
            evBox.innerHTML = '<div class="wb-cr-status-err" style="font-size:12.5px">加载三合一交付证据卡失败：' + esc(err && err.message || '网络异常') + '</div>';
          }
        });
      }
    }

    // Eject to Local Cursor Modal
    const openEjectCursorModal = async () => {
      const rev = (crState.detail && crState.detail.review) || {};
      if (!rev.id) return;
      const oldMask = document.getElementById('wbCrEjectModalMask');
      if (oldMask) oldMask.remove();

      const mask = document.createElement('div');
      mask.id = 'wbCrEjectModalMask';
      mask.className = 'wb-modal-mask';
      mask.innerHTML =
        '<div class="wb-modal" role="dialog" aria-modal="true" aria-labelledby="wbCrEjectTitle">' +
          '<div style="display:flex;align-items:center;justify-content:space-between;gap:8px">' +
            '<h3 id="wbCrEjectTitle" style="margin:0;font-size:16px">' + ic('terminal', 15) + ' Eject to Local Cursor（本地热插拔接管）</h3>' +
            '<button type="button" class="button ghost small" id="wbCrEjectClose">' + ic('x', 13) + ' 关闭</button>' +
          '</div>' +
          '<div id="wbCrEjectBody" style="font-size:13px;color:var(--muted)">正在暂停云端托管并打包本地接管上下文（分支 / Diff / 盲区 / 阻断诊断）…</div>' +
        '</div>';
      document.body.appendChild(mask);

      const closeModal = () => {
        mask.remove();
        document.removeEventListener('keydown', onEsc);
      };
      const onEsc = ev => { if (ev.key === 'Escape') closeModal(); };
      document.addEventListener('keydown', onEsc);
      mask.addEventListener('click', ev => { if (ev.target === mask) closeModal(); });
      mask.querySelector('#wbCrEjectClose')?.addEventListener('click', closeModal);

      const bodyEl = mask.querySelector('#wbCrEjectBody');
      try {
        let res;
        try {
          res = await reqJSON('/api/codereview/reviews/' + encodeURIComponent(rev.id) + '/eject', {
            method: 'POST',
            body: JSON.stringify({}),
          });
        } catch (firstErr) {
          const spaceId = rev.issueId || (crState.linkedRun && crState.linkedRun.id) || '';
          if (spaceId) {
            res = await reqJSON('/api/spaces/' + encodeURIComponent(spaceId) + '/eject', {
              method: 'POST',
              body: JSON.stringify({}),
            });
          } else {
            throw firstErr;
          }
        }
        const gitCmd = res.gitCheckoutCommand || ('git checkout ' + (res.branch || 'HEAD'));
        const mcpCmd = res.mcpCommand || ('wb_task_pickup(ticket="' + (res.ticketId || rev.id) + '", ejectToLocal=true)');
        const deepLink = String(res.cursorDeepLink || '').trim();
        let companionLink = String(res.companionDeepLink || '').trim();
        if (companionLink && !/[?&]server=/.test(companionLink) && window.location && window.location.origin) {
          companionLink += (companionLink.includes('?') ? '&' : '?') + 'server=' + encodeURIComponent(window.location.origin);
        }
        const bsList = Array.isArray(res.blindSpots) ? res.blindSpots : [];
        const blkList = Array.isArray(res.blockingFindings) ? res.blockingFindings : [];
        bodyEl.innerHTML =
          '<div style="display:flex;flex-direction:column;gap:10px;color:var(--text)">' +
            '<div class="wb-cr-banner-card is-approved" style="padding:9px 11px;font-size:12.5px">' +
              ic('check-circle-2', 14) + ' <strong>已锁定分支并导出本地接管包</strong>' +
              (res.runPaused ? ' · 云端运行已安全暂停' : '') +
              (res.ticketId ? (' · 票据 <code>' + esc(res.ticketId) + '</code>') : '') +
            '</div>' +
            '<div>' +
              '<div style="font-size:12px;color:var(--muted);margin-bottom:4px">1. 本地检出工作分支：</div>' +
              '<div class="wb-eject-cmd">' + esc(gitCmd) + '</div>' +
            '</div>' +
            '<div>' +
              '<div style="font-size:12px;color:var(--muted);margin-bottom:4px">2. Cursor / IDE 内通过 MCP v2 热插拔加载上下文：</div>' +
              '<div class="wb-eject-cmd">' + esc(mcpCmd) + '</div>' +
            '</div>' +
            ((blkList.length || bsList.length || res.failureDiagnosis)
              ? '<div class="wb-cr-note-box" style="font-size:12px">' +
                  (res.failureDiagnosis ? ('<div><strong>诊断摘要：</strong>' + esc(res.failureDiagnosis) + '</div>') : '') +
                  '<div><strong>已打包携带：</strong>阻断项 ' + blkList.length + ' 项 · 技术盲区 ' + bsList.length + ' 处</div>' +
                '</div>'
              : '') +
            '<div style="display:flex;align-items:center;gap:8px;flex-wrap:wrap;justify-content:flex-end;margin-top:4px">' +
              '<button type="button" class="button ghost small" id="wbCrEjectCopyAll">' + ic('clipboard-copy', 12) + ' 一键复制检出 + MCP 指令</button>' +
              (deepLink ? '<a class="button ghost small" href="' + esc(deepLink) + '" style="text-decoration:none">' + ic('external-link', 12) + ' 在本地 Cursor 打开</a>' : '') +
              (companionLink ? '<a class="button primary small" href="' + esc(companionLink) + '" style="text-decoration:none">' + ic('zap', 12) + ' 唤醒 Webuddy Companion</a>' : '') +
            '</div>' +
          '</div>';
        bodyEl.querySelector('#wbCrEjectCopyAll')?.addEventListener('click', () => {
          const txt = gitCmd + '\n' + mcpCmd;
          navigator.clipboard?.writeText(txt).then(() => notify('已复制本地 Cursor 接管指令，本地修改 Push 后将自动续跑')).catch(() => {});
        });
      } catch (err) {
        bodyEl.innerHTML = '<div class="wb-cr-banner-card is-rejected wb-cr-status-err">打包 Eject 上下文失败：' + esc(err.message || '请稍后重试') + '</div>';
      }
    };
    root.querySelector('#wbCrEjectCursorBtn')?.addEventListener('click', openEjectCursorModal);

    // Blind-Spot Developer Acknowledgment + Hard-Locked Business Signoff Push
    root.querySelectorAll('.wb-bs-ack-btn').forEach(btn => {
      btn.addEventListener('click', async () => {
        const rev = crState.detail && crState.detail.review;
        const bsId = btn.dataset.bsAckId || '';
        const itemEl = btn.closest('.wb-cr-blindspot-item');
        if (!rev || !bsId || !itemEl) return;
        const action = itemEl.querySelector('.wb-bs-action')?.value || 'manual_verified';
        const verifier = String(itemEl.querySelector('.wb-bs-verifier')?.value || '').trim();
        const note = String(itemEl.querySelector('.wb-bs-note')?.value || '').trim();
        if (!note) {
          itemEl.querySelector('.wb-bs-note')?.focus();
          notify('请先填写盲区人工核查或兜底说明（必填）');
          return;
        }
        const orig = btn.innerHTML;
        btn.disabled = true;
        btn.innerHTML = ic('loader-2', 12, { spin: true }) + ' 认领中…';
        try {
          const resp = await reqJSON('/api/codereview/reviews/' + encodeURIComponent(rev.id) + '/blindspots/ack', {
            method: 'POST',
            body: JSON.stringify({ blindSpotId: bsId, action, note, verifier }),
          });
          invalidateReviewCache(rev.id);
          if (resp && resp.review && crState.detail) {
            crState.detail.review = Object.assign({}, crState.detail.review, resp.review);
            crState.detail.blindSpots = resp.blindSpots || resp.review.blindSpots;
            crState.detail.unacknowledgedBlindSpots = resp.unacknowledgedBlindSpots;
          }
          notify(resp.unacknowledgedBlindSpots === 0
            ? '全部技术盲区已完成研发兜底认领，现已解锁「推送业务方签字」'
            : ('已认领该盲区，还剩 ' + resp.unacknowledgedBlindSpots + ' 处待认领'));
          await selectReview(rev.id, { force: true });
        } catch (err) {
          notify(err.message || '盲区认领失败');
          if (btn.isConnected) {
            btn.disabled = false;
            btn.innerHTML = orig;
          }
        }
      });
    });

    root.querySelector('#wbCrPushBizSignoffBtn')?.addEventListener('click', async ev => {
      const btn = ev.currentTarget;
      const rev = crState.detail && crState.detail.review;
      if (!rev) return;
      const vmNow = deriveReviewViewModel(crState.detail, crState.linkedRun);
      if (vmNow.unacknowledgedBlindSpots > 0) {
        notify('尚有 ' + vmNow.unacknowledgedBlindSpots + ' 处技术盲区未经研发认领，禁止推送业务方签字');
        return;
      }
      const orig = btn.innerHTML;
      btn.disabled = true;
      btn.innerHTML = ic('loader-2', 12, { spin: true }) + ' 推送中…';
      try {
        await reqJSON('/api/codereview/reviews/' + encodeURIComponent(rev.id) + '/push-business-signoff', {
          method: 'POST',
          body: JSON.stringify({}),
        });
        invalidateReviewCache(rev.id);
        notify('已生成脱敏业务背书并推送给业务方签字');
        await selectReview(rev.id, { force: true });
      } catch (err) {
        notify(err.message || '推送业务方签字失败');
        if (btn.isConnected) {
          btn.disabled = false;
          btn.innerHTML = orig;
        }
      }
    });

    root.querySelector('#wbCrMarkPickupBtn')?.addEventListener('click', async ev => {
      const btn = ev.currentTarget;
      const rev = crState.detail && crState.detail.review;
      if (!rev) return;
      btn.disabled = true;
      try {
        await reqJSON('/api/codereview/reviews/' + encodeURIComponent(rev.id) + '/pickup-receipt', {
          method: 'POST',
          body: JSON.stringify({ client: 'cursor-ide', ticketId: rev.issueId || rev.id }),
        });
        invalidateReviewCache(rev.id);
        notify('已记录开发助手真实领取回执');
        await selectReview(rev.id, { force: true });
      } catch (err) {
        notify(err.message || '更新领取状态失败');
        btn.disabled = false;
      }
    });

    // Per-Ticket Token Budget Bar
    const budgetHost = root.querySelector('#wbCrBudgetHost');
    if (budgetHost && budgetHost.dataset.ticketId) {
      const ticketId = budgetHost.dataset.ticketId;
      const renderBudget = (b) => {
        if (!budgetHost.isConnected || !b || !b.tokenLimit) return;
        const pct = Math.min(100, Math.round(Number(b.usagePct || ((b.tokensUsed || 0) / b.tokenLimit) * 100)));
        const status = String(b.status || (pct >= 100 ? 'tripped' : (pct >= 80 ? 'warning' : 'normal'))).toLowerCase();
        const isTripped = status === 'tripped' || Boolean(b.circuitBroken);
        const isWarn = !isTripped && (status === 'warning' || pct >= 80);
        const wrapCls = isTripped ? 'is-tripped' : (isWarn ? 'is-warning' : '');
        const spaceTarget = b.spaceId || ticketId;
        budgetHost.innerHTML =
          '<div class="wb-budget-bar-wrap ' + wrapCls + '">' +
            '<div style="display:flex;align-items:center;justify-content:space-between;gap:8px;flex-wrap:wrap">' +
              '<div style="display:flex;align-items:center;gap:8px;flex-wrap:wrap;font-size:12.5px">' +
                '<strong>' + ic(isTripped ? 'alert-octagon' : 'activity', 13) + ' 单工单 Token 预算</strong>' +
                '<span>已用 ' + Number(b.tokensUsed || 0).toLocaleString() + ' / 上限 ' + Number(b.tokenLimit || 0).toLocaleString() + ' Tokens (' + pct + '%)</span>' +
                (b.costCny ? '<span class="wb-badge neutral">¥' + Number(b.costCny).toFixed(2) + '</span>' : '') +
                (isTripped ? '<span class="wb-badge fail">已触达熔断上限 · 自动暂停</span>' : (isWarn ? '<span class="wb-badge state-stale">80% 琥珀警戒</span>' : '')) +
              '</div>' +
              (isTripped || isWarn
                ? '<div class="wb-actions">' +
                    '<button type="button" class="button ghost small" id="wbCrBudgetIncreaseBtn">' + ic('plus', 12) + ' 申请追加额度继续</button>' +
                    '<button type="button" class="button primary small" id="wbCrBudgetEjectBtn">' + ic('terminal', 12) + ' Eject to Local Cursor</button>' +
                  '</div>'
                : '') +
            '</div>' +
            '<div class="wb-budget-track"><div class="wb-budget-fill" style="width:' + pct + '%"></div></div>' +
          '</div>';
        budgetHost.querySelector('#wbCrBudgetEjectBtn')?.addEventListener('click', openEjectCursorModal);
        budgetHost.querySelector('#wbCrBudgetIncreaseBtn')?.addEventListener('click', async () => {
          try {
            const updated = await reqJSON('/api/spaces/' + encodeURIComponent(spaceTarget) + '/budget', {
              method: 'PUT',
              body: JSON.stringify({ additionalTokens: 50000, resetCircuitBreaker: true }),
            });
            notify('已追加 50,000 Tokens 额度并解除熔断');
            renderBudget(updated);
          } catch (err) {
            notify(err.message || '申请追加额度失败');
          }
        });
      };
      reqJSON('/api/insights/v1/tickets/' + encodeURIComponent(ticketId) + '/budget')
        .then(renderBudget)
        .catch(() => {
          reqJSON('/api/spaces/' + encodeURIComponent(ticketId) + '/budget').then(renderBudget).catch(() => {});
        });
    }

    // Unified Delivery Sheet: Trace Replay Card & 1-Ticket ROI Ledger Card
    const traceHost = root.querySelector('#wbCrTraceReplayHost');
    if (traceHost && window.WebuddyTraceReplayCard && crState.detail && crState.detail.review) {
      const vmNow = deriveReviewViewModel(crState.detail, crState.linkedRun);
      window.WebuddyTraceReplayCard.fetchAndRender(traceHost, {
        review: crState.detail.review,
        detail: crState.detail,
        projectId: crState.detail.review.projectId || currentProjectId(),
        unacknowledgedBlindSpots: vmNow.unacknowledgedBlindSpots,
        businessSignoffStatus: vmNow.businessSignoffStatus,
        businessEndorsement: vmNow.businessEndorsement,
        onSignedOff: async () => {
          const rev = crState.detail.review;
          if (vmNow.unacknowledgedBlindSpots > 0) {
            notify('尚有未认领的技术盲区，请先完成研发兜底');
            return;
          }
          const fbFormEl = root.querySelector('#wbFeedbackForm');
          if (fbFormEl) {
            const noteEl = fbFormEl.querySelector('#wbCrFeedbackNote');
            if (noteEl && !noteEl.value.trim()) {
              noteEl.value = '已通过 60 秒临界真单红黑核验单核对，差异符合业务预期，签字确认。';
            }
            fbFormEl.requestSubmit();
          } else if (rev && rev.id) {
            await reqJSON('/api/codereview/reviews/' + encodeURIComponent(rev.id) + '/push-business-signoff', {
              method: 'POST',
              body: JSON.stringify({ note: '60 秒临界真单核验确认' }),
            });
            await selectReview(rev.id, { force: true });
          }
        },
      });
    }

    const roiHost = root.querySelector('#wbCrRoiLedgerHost');
    if (roiHost && window.WebuddyROILedgerCard && crState.detail && crState.detail.review) {
      const rev = crState.detail.review;
      const tid = roiHost.dataset.ticketId || rev.issueId || rev.id;
      if (tid) {
        window.WebuddyROILedgerCard.fetchAndRender(roiHost, {
          ticketId: tid,
          spaceId: rev.issueId || '',
          projectId: rev.projectId || currentProjectId(),
          review: rev,
        });
      }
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
            '<span style="font-weight:700;color:' + (isBlk ? '#fca5a5' : '#93c5fd') + '">' + (isBlk ? (dot('danger') + '阻断 #') : (ic('lightbulb', 12) + ' 建议 #')) + f.index + (f.line ? ' (L' + f.line + ')' : '') + '</span>' +
            '<div style="display:flex;gap:5px">' +
              '<button type="button" class="wb-inline-judge" data-fid="' + esc(f.id) + '" data-verdict="valid" style="border:1px solid #10b981;background:rgba(16,185,129,0.2);color:#6ee7b7;border-radius:5px;padding:1px 7px;font-size:11px;cursor:pointer">' + ic('check', 11) + ' 确认有效</button>' +
              '<button type="button" class="wb-inline-judge" data-fid="' + esc(f.id) + '" data-verdict="false_positive" style="border:1px solid #f59e0b;background:rgba(245,158,11,0.2);color:#fcd34d;border-radius:5px;padding:1px 7px;font-size:11px;cursor:pointer">' + ic('x', 11) + ' 误报</button>' +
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
            ? '<span class="wb-badge ' + (rk === 'high' ? 'fail' : rk === 'low' ? 'unknown' : 'info') + '">' + (rk === 'high' ? (dot('danger') + '高风险联动') : rk === 'low' ? (dot('muted') + '辅助') : (dot('warn') + '核心业务')) + '</span>'
            : (curImpact && curImpact.domain ? '<span class="wb-badge info">' + esc(curImpact.domain) + '</span>' : '');
          currentCardHTML =
            '<div class="wb-cr-current-focus-card">' +
              '<div style="display:flex;align-items:center;justify-content:space-between;gap:6px;flex-wrap:wrap;margin-bottom:5px">' +
                '<strong style="font-size:12.5px">' + ic('pin', 12) + ' 当前文件：' + esc(curFp.split('/').pop() || curFp) + '</strong>' + rkBadge +
              '</div>' +
              (matchedGroup
                ? '<div style="font-size:12px;font-weight:600;margin-bottom:3px">' + ic('layers', 12) + ' ' + esc(matchedGroup.name) + '</div>' +
                  '<div style="font-size:11.5px;line-height:1.45;color:var(--text);margin-bottom:6px">' + esc(matchedGroup.summary) + '</div>' +
                  ((matchedGroup.humanCheckpoints && matchedGroup.humanCheckpoints.length)
                    ? '<div style="font-size:11.5px;margin-bottom:6px"><span style="font-weight:600;color:var(--muted)">' + ic('eye', 12) + ' 重点确认：</span>' +
                        '<ul style="margin:2px 0 0;padding-left:16px">' + matchedGroup.humanCheckpoints.map(cp => '<li>' + esc(cp) + '</li>').join('') + '</ul>' +
                      '</div>'
                    : '')
                : '<div style="font-size:11.5px;color:var(--muted);margin-bottom:6px">' + esc(curFp) + '</div>') +
              (callers.length
                ? '<div style="font-size:11px;margin-top:4px">' +
                    '<div style="font-weight:600;color:var(--muted,#64748b);margin-bottom:4px">↑ 上游调用方 (' + callers.length + ' · 点击看上游源码)</div>' +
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
                    eps.slice(0, 3).map(ep => '<span class="wb-badge unknown" style="font-size:10.5px">' + ic('globe', 11) + ' ' + esc(ep.name) + '</span>').join('') +
                    tbls.slice(0, 3).map(tb => '<span class="wb-badge info" style="font-size:10.5px">' + ic('database', 11) + ' ' + esc(tb) + '</span>').join('') +
                  '</div>'
                : '') +
            '</div>';
        }

        if (!g && !cm) {
          sumBody.innerHTML = currentCardHTML +
            '<div style="font-size:12px;color:var(--muted,#64748b);padding:6px 2px">暂无 AI 导读与 TMH 关系数据，点击上方「生成 TMH+LLM 导读」即可补充功能总结、阅读顺序与上下游调用方。</div>';
        } else {
          const readingHTML = (g && g.readingOrder && g.readingOrder.length)
            ? '<div style="margin-bottom:10px">' +
                '<div style="font-size:11.5px;font-weight:700;color:var(--muted,#64748b);margin-bottom:5px">' + ic('list-ordered', 12) + ' 推荐阅读顺序</div>' +
                '<div style="display:flex;flex-direction:column;gap:4px">' +
                  g.readingOrder.map(st =>
                    '<button type="button" class="wb-cr-reading-step ' + (st.file === curFp ? 'is-active' : '') + '" data-file="' + esc(st.file) + '" data-line="' + (st.line || 1) + '">' +
                      '<span class="wb-cr-status-info" style="font-weight:700">#' + st.step + '</span>' +
                      '<span style="font-weight:600">' + esc((st.file || '').split('/').pop() || st.file) + '</span>' +
                      (st.reason ? '<span style="color:var(--muted);overflow:hidden;text-overflow:ellipsis;white-space:nowrap">— ' + esc(st.reason) + '</span>' : '') +
                    '</button>'
                  ).join('') +
                '</div>' +
              '</div>'
            : '';

          const otherGroups = groups.filter(fg => fg !== matchedGroup);
          const otherGroupsHTML = otherGroups.length
            ? '<div style="margin-bottom:10px">' +
                '<div style="font-size:11.5px;font-weight:700;color:var(--muted);margin-bottom:5px">' + ic('layers', 12) + ' 其余功能改动分组 (' + otherGroups.length + ')</div>' +
                '<div style="display:flex;flex-direction:column;gap:6px">' +
                  otherGroups.map(fg => {
                    const rk = fg.risk === 'high' ? 'high' : (fg.risk === 'low' ? 'low' : 'medium');
                    return '<div class="wb-cr-feature-card risk-' + rk + '" style="padding:8px 10px">' +
                      '<div style="display:flex;align-items:center;justify-content:space-between;gap:4px;flex-wrap:wrap"><strong style="font-size:12px">' + esc(fg.name) + '</strong><span class="wb-badge ' + (rk === 'high' ? 'fail' : rk === 'low' ? 'unknown' : 'info') + '">' + (fg.files || []).length + ' 文件</span></div>' +
                      '<div style="font-size:11.5px;color:var(--muted);line-height:1.45">' + esc(fg.summary) + '</div>' +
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
                  ? '<div class="wb-cr-graph-col"><div class="wb-cr-graph-col-title wb-cr-status-err">' + ic('alert-triangle', 12) + ' 需拍板风险 (' + risks.length + ')</div><ul style="margin:0;padding-left:16px;font-size:11.5px;line-height:1.45">' + risks.map(x => '<li>' + esc(x) + '</li>').join('') + '</ul></div>'
                  : '') +
                (guards.length
                  ? '<div class="wb-cr-graph-col"><div class="wb-cr-graph-col-title wb-cr-status-ok">' + ic('shield-check', 12) + ' 已核实守卫 (' + guards.length + ')</div><ul style="margin:0;padding-left:16px;font-size:11.5px;line-height:1.45">' + guards.map(x => '<li>' + esc(x) + '</li>').join('') + '</ul></div>'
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
          relBody.innerHTML = '<div style="font-size:12px;color:var(--muted,#64748b);padding:6px 2px">暂无 TMH 静态代码关系数据。点击上方「生成 TMH+LLM 导读」即可扫描仓库图谱与上下游调用链。</div>';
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
            '<div class="wb-cr-graph-col-title">' + ic('globe', 12) + ' 波及入口 & 业务链路 (' + (entrypoints.length + flows.length) + ')</div>' +
            (entrypoints.length
              ? entrypoints.map(ep =>
                  '<button type="button" class="wb-cr-rel-node" data-file="' + esc(ep.file) + '" data-line="' + (ep.line || 1) + '" data-mode="source">' +
                    '<div style="font-weight:600">' + (ep.kind === 'job' ? ic('clock', 12) : ep.kind === 'listener' ? ic('activity', 12) : ic('globe', 12)) + ' ' + esc(ep.name) + '</div>' +
                    '<div style="font-size:10.5px;color:var(--muted,#64748b)">' + esc(ep.file) + (ep.line ? ':' + ep.line : '') + '</div>' +
                  '</button>'
                ).join('')
              : '') +
            (flows.length
              ? flows.slice(0, 6).map(fl =>
                  '<button type="button" class="wb-cr-rel-node" data-file="' + esc(fl.file) + '" data-line="' + (fl.line || 1) + '" data-mode="source">' +
                    '<div style="font-weight:600">' + ic('git-fork', 12) + ' ' + esc(fl.name) + '</div>' +
                    '<div style="font-size:10.5px;color:var(--muted,#64748b)">' + esc(fl.domain || '') + (fl.file ? ' · ' + esc(fl.file) + (fl.line ? ':' + fl.line : '') : '') + '</div>' +
                  '</button>'
                ).join('')
              : '') +
            ((entrypoints.length === 0 && flows.length === 0) ? '<div style="font-size:11.5px;color:var(--muted,#64748b)">无直接匹配的外部入口或业务链</div>' : '') +
          '</div>';

        const centerChangedHTML =
          '<div class="wb-cr-graph-col">' +
            '<div class="wb-cr-graph-col-title">' + ic('pencil', 12) + ' 关联改动文件 (' + allMapFiles.length + ')</div>' +
            (allMapFiles.length
              ? allMapFiles.map(fi => {
                  const isAct = fi.file === (activeImpact && activeImpact.file);
                  return '<button type="button" class="wb-cr-rel-node ' + (isAct ? 'is-active' : '') + '" data-file="' + esc(fi.file) + '" data-line="1" data-mode="diff">' +
                    '<div style="font-weight:600">' + ic('file-code-2', 12) + ' ' + esc(fi.file.split('/').pop()) + '</div>' +
                    '<div style="font-size:10.5px;color:var(--muted,#64748b)">' + esc(fi.domain || fi.file) + ' · ↑' + ((fi.referencedBy && fi.referencedBy.length) || 0) + '</div>' +
                  '</button>';
                }).join('')
              : '<div style="font-size:11.5px;color:var(--muted,#64748b)">当前改动未命中代码图谱文件节点</div>') +
          '</div>';

        const rightCallersHTML =
          '<div class="wb-cr-graph-col">' +
            '<div class="wb-cr-graph-col-title">↑ 上游调用方（点开在中间看源码）(' + callers.length + ')</div>' +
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

        const extraFootHTML =
          '<div style="display:flex;gap:6px;flex-wrap:wrap;margin-top:8px;font-size:11px;align-items:center">' +
            tables.map(tb => '<span class="wb-badge info">' + ic('database', 11) + ' ' + esc(tb) + '</span>').join('') +
            (statecharts.length
              ? statecharts.slice(0, 4).map(sc => '<span class="wb-badge ' + (sc.status === '已确认' ? 'state-signoff' : 'neutral') + '" title="' + esc(sc.rule) + '">' + ic('pin', 11) + ' ' + esc(sc.domain || sc.title || '状态机') + ': ' + esc(String(sc.rule || '').slice(0, 44)) + '</span>').join('')
              : '<span class="wb-badge neutral">' + ic('info', 11) + ' 未检测到显式代码状态机定义</span>') +
          '</div>';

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

      let sideSummaryRenderedFor = null;
      let sideRelationsRenderedFor = null;
      let fileOpenSeq = 0;

      const syncRelationHighlight = (fp) => {
        try {
          if (activeFileImpactByPath[fp] || fileRows.some(row => row.dataset.file === fp)) {
            focusedChangedFile = fp;
          }
          const activeTab = crState.guidanceTab || 'features';
          const targetFp = focusedChangedFile || '';
          if (activeTab === 'features') {
            if (sideSummaryRenderedFor !== targetFp) {
              renderSideSummary(targetFp);
              sideSummaryRenderedFor = targetFp;
            }
          } else {
            if (sideRelationsRenderedFor !== targetFp + '::' + (crState.relationScope || 'file')) {
              renderRelationGraph(targetFp);
              sideRelationsRenderedFor = targetFp + '::' + (crState.relationScope || 'file');
            }
          }
        } catch (err) {
          console.error('syncRelationHighlight error:', err);
        }
      };

      const lookupFileDiffRows = (fp) => {
        if (!curReview || !fp) return [];
        const normTarget = String(fp).replace(/^\/+/, '');
        const parsed = getParsedDiffPreview(curReview);
        if (parsed.fileDiffRowsMap.has(normTarget)) return parsed.fileDiffRowsMap.get(normTarget);
        for (const [k, rows] of parsed.fileDiffRowsMap.entries()) {
          if (k === normTarget || k.endsWith('/' + normTarget)) return rows;
        }
        const cacheKey = (curReview.id || '') + '::' + normTarget;
        if (diffFileCache.has(cacheKey)) return diffFileCache.get(cacheKey);
        return null;
      };

      const openFileInReader = async (filePath, targetLine, preferredMode) => {
        const myFileSeq = ++fileOpenSeq;
        if (!filePath) {
          mainReader.innerHTML = '<div style="padding:24px;text-align:center;color:var(--muted,#64748b);border:1px dashed var(--line,#e2e8f0);border-radius:10px">当前审查无关联文件改动</div>';
          syncRelationHighlight('');
          return;
        }
        activeFile = filePath;
        const lnNum = Math.max(1, Number(targetLine || 1));
        srcStart = Math.max(1, lnNum - 15);
        srcEnd = lnNum + 30;

        fileRows.forEach(row => {
          const isAct = row.dataset.file === filePath;
          row.style.borderColor = isAct ? 'var(--blue)' : 'var(--line)';
          row.style.background = isAct ? 'var(--blue-soft)' : 'var(--panel)';
        });

        syncRelationHighlight(filePath);

        const cachedDiffRows = lookupFileDiffRows(filePath);
        const needsDiffFetch = cachedDiffRows === null && Boolean(curReview && curReview.id && repoPath);
        let diffRows = Array.isArray(cachedDiffRows) ? cachedDiffRows : [];
        const fileFindings = findingsForFile(curReview, filePath);
        const mode = preferredMode || ((diffRows.length || needsDiffFetch) ? 'diff' : 'source');

        const renderDiffHTML = (rowsToRender) => {
          if (!rowsToRender.length) {
            return '<div style="padding:14px 16px;color:#94a3b8;font-size:12.5px">当前文件未在预览 Diff 中，请点击上方「站内源码上下文」直接站内阅读。</div>';
          }
          const placed = new Set();
          let body = '';
          rowsToRender.forEach(row => {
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
          const srcKey = repoPath + '::' + filePath + '::' + srcStart + '::' + srcEnd;
          const renderSrcData = (data) => {
            if (myFileSeq !== fileOpenSeq || !bodyEl.isConnected) return;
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
          };
          if (sourceFileCache.has(srcKey)) {
            renderSrcData(sourceFileCache.get(srcKey));
            return;
          }
          bodyEl.innerHTML = '<div style="padding:14px 16px;color:#94a3b8">正在加载 ' + esc(filePath) + ' (L' + srcStart + '–L' + srcEnd + ') …</div>';
          try {
            const data = await reqJSON('/api/webuddy/kb/file?repoPath=' + encodeURIComponent(repoPath) + '&path=' + encodeURIComponent(filePath) + '&start=' + srcStart + '&end=' + srcEnd);
            cacheSet(sourceFileCache, srcKey, data, 120);
            renderSrcData(data);
          } catch (err) {
            if (myFileSeq === fileOpenSeq && bodyEl.isConnected) {
              bodyEl.innerHTML = '<div style="padding:14px 16px;color:#f87171">读取源码失败：' + esc(err.message) + '</div>';
            }
          }
        };

        const isRead = reviewedSet.has(filePath);
        mainReader.innerHTML =
          '<div style="border:1px solid var(--line,#e2e8f0);border-radius:10px;overflow:hidden;background:#0f172a;color:#e2e8f0;font-family:ui-monospace,SFMono-Regular,Menlo,monospace;font-size:12px;line-height:1.6">' +
            '<div style="display:flex;justify-content:space-between;align-items:center;padding:8px 12px;background:rgba(255,255,255,0.06);border-bottom:1px solid #1e293b;gap:8px;flex-wrap:wrap">' +
              '<div style="display:flex;align-items:center;gap:8px;min-width:0">' +
                '<span style="font-weight:700;color:#f8fafc;white-space:nowrap;overflow:hidden;text-overflow:ellipsis" title="' + esc(filePath) + '">' + ic('file-code-2', 13) + ' ' + esc(filePath) + (fileFindings.length ? ' · ' + fileFindings.length + ' 条批注' : '') + '</span>' +
              '</div>' +
              '<div style="display:flex;align-items:center;gap:6px;flex-wrap:wrap">' +
                '<button type="button" class="wb-peek-tab" data-mode="diff" style="border:1px solid #334155;background:' + (mode === 'diff' ? '#2563eb' : 'transparent') + ';color:#fff;border-radius:6px;padding:2px 9px;font-size:11.5px;cursor:pointer">红绿 Diff + 批注</button>' +
                '<button type="button" class="wb-peek-tab" data-mode="source" style="border:1px solid #334155;background:' + (mode === 'source' ? '#2563eb' : 'transparent') + ';color:#fff;border-radius:6px;padding:2px 9px;font-size:11.5px;cursor:pointer">站内源码上下文</button>' +
                '<button type="button" id="wbCrMarkReadNext" style="border:1px solid #10b981;background:' + (isRead ? '#059669' : 'rgba(16,185,129,0.18)') + ';color:#ecfdf5;border-radius:6px;padding:2px 10px;font-size:11.5px;cursor:pointer">' + (isRead ? (ic('check', 12) + ' 已阅（点看下一个）') : (ic('check', 12) + ' 标记已阅并看下一个')) + '</button>' +
              '</div>' +
            '</div>' +
            '<div class="wb-peek-body" style="max-height:560px;overflow:auto;padding:6px 0"></div>' +
          '</div>';

        const bodyEl = mainReader.querySelector('.wb-peek-body');
        let diffFetched = !needsDiffFetch;
        const ensureOnDemandDiff = async () => {
          if (diffFetched || !curReview || !curReview.id || !repoPath) return;
          diffFetched = true;
          const normTarget = String(filePath).replace(/^\/+/, '');
          const cacheKey = curReview.id + '::' + normTarget;
          try {
            const onDemand = await reqJSON('/api/codereview/reviews/' + encodeURIComponent(curReview.id) + '/diff?file=' + encodeURIComponent(filePath));
            const rows = (onDemand && onDemand.diff) ? extractFileUnifiedDiff(onDemand.diff, filePath) : [];
            cacheSet(diffFileCache, cacheKey, rows, 120);
            diffRows = rows;
          } catch (_) {
            diffRows = [];
          }
        };

        const showMode = async (m) => {
          mainReader.querySelectorAll('.wb-peek-tab').forEach(tb => {
            tb.style.background = tb.dataset.mode === m ? '#2563eb' : 'transparent';
          });
          if (m === 'diff') {
            if (!diffFetched) {
              bodyEl.innerHTML = '<div style="padding:14px 16px;color:#94a3b8">正在按需读取 ' + esc(filePath) + ' 的完整 Diff…</div>';
              await ensureOnDemandDiff();
              if (myFileSeq !== fileOpenSeq || !bodyEl.isConnected) return;
            }
            bodyEl.innerHTML = renderDiffHTML(diffRows);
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
            if (btn) btn.innerHTML = ic('check-check', 12) + ' 全部文件已阅';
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
      root.querySelectorAll('.wb-cr-line-anchor').forEach(anchorBtn => {
        anchorBtn.addEventListener('click', ev => {
          ev.stopPropagation();
          const targetFile = anchorBtn.dataset.crJumpFile || '';
          const targetLine = Number(anchorBtn.dataset.crJumpLine || 1);
          if (!targetFile) return;
          mainReader.scrollIntoView({ behavior: 'smooth', block: 'nearest' });
          openFileInReader(targetFile, targetLine, 'diff');
        });
      });

      root.querySelector('#wbCrQuickApproveBtn')?.addEventListener('click', () => {
        if (reviewedSet.size === 0) {
          notify('请先在右侧至少过目并勾选 1 个改动文件（「标记已阅」）后再快速签收');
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

      root.querySelector('#wbCrEnrichBtn')?.addEventListener('click', async ev => {
        if (!curReview || !curReview.id || crState.enriching) return;
        const btn = ev.currentTarget;
        crState.enriching = true;
        btn.disabled = true;
        btn.innerHTML = ic('loader-2', 13, { spin: true }) + ' 正在分析…';
        try {
          const updatedDetail = await reqJSON('/api/codereview/reviews/' + encodeURIComponent(curReview.id) + '/enrich', {
            method: 'POST',
            body: JSON.stringify({}),
          });
          invalidateReviewCache(curReview.id);
          if (updatedDetail && updatedDetail.review) {
            ['effectiveStatus', 'humanSignedOff', 'humanDecision', 'verificationSummary'].forEach(k => {
              if (updatedDetail.review[k] === undefined && updatedDetail[k] !== undefined) updatedDetail.review[k] = updatedDetail[k];
            });
            crState.detail = updatedDetail;
            cacheSet(detailCache, curReview.id, { detail: updatedDetail, linkedRun: crState.linkedRun, ts: Date.now() }, 50);
            const idx = crState.reviews.findIndex(x => x.id === updatedDetail.review.id);
            if (idx >= 0) crState.reviews[idx] = updatedDetail.review;
            syncListItemAndKPI(updatedDetail.review);
          }
          const g = updatedDetail && updatedDetail.review && updatedDetail.review.guidance;
          if (g && (g.source === 'tmh+llm' || g.source === 'llm')) {
            notify('已生成 TMH 代码关系图谱与独立 LLM 功能导读');
          } else {
            notify('独立 LLM 导读未完成，已保留规则导读' + (g && g.fallbackReason ? '：' + g.fallbackReason : ''));
          }
        } catch (err) {
          notify('生成 TMH+LLM 导读失败：' + (err && err.message || '未知错误'));
        } finally {
          crState.enriching = false;
          renderDetailHost();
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
      renderDetailHost();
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
        if (isAuto) renderDetailHost();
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
            renderDetailHost();
            let completed = false;
            for (let i = 0; i < 120; i++) {
              await new Promise(resolve => setTimeout(resolve, 2000));
              const st = await reqJSON('/api/codereview/jobs/' + encodeURIComponent(resp.jobId));
              crState.activeJob = st;
              const status = String((st && st.status) || '').toLowerCase();
              if (status === 'succeeded' && st && st.review && st.review.id) {
                created = st.review;
                completed = true;
                break;
              }
              if (status === 'failed') {
                throw new Error((st && st.error) || 'AI 审查执行失败');
              }
              renderDetailHost();
            }
            if (!completed) {
              throw new Error('AI 审查仍在后台运行（超时未完成），请稍后刷新列表查看结果');
            }
          }
          notify('审查完成（' + created.verdict + '），共 ' + created.totalParts + ' 批');
          resetDraft();
          crState.activeJob = null;
          crState.showCreate = false;
          crState.selectedId = created.id;
          invalidateReviewCache(created.id);
          await loadCodeReviewView();
        } catch (err) {
          crState.submitError = err.message;
          crState.activeJob = null;
          notify(err.message);
        } finally {
          crState.runningAI = false;
          renderDetailHost();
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
          notify(errBody.error || ('导出 Patch 失败: HTTP ' + res.status));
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
        notify(err.message || '导出 Patch 失败');
      } finally {
        btn.disabled = false;
      }
    };
    root.querySelectorAll('#wbCrExportPatch, [data-cr-action="export-patch"]').forEach(btn => {
      btn.addEventListener('click', handleExportPatch);
    });

    const readBranchInputs = () => {
      const del = (crState.detail && crState.detail.delivery) || {};
      const srcEl = root.querySelector('#wbCrDeliverSrcBranch');
      const tgtEl = root.querySelector('#wbCrDeliverTgtBranch');
      const sourceBranch = String((srcEl ? srcEl.value : '') || del.sourceBranch || (crState.linkedRun && crState.linkedRun.repository && crState.linkedRun.repository.workBranch) || '').trim();
      const targetBranch = String((tgtEl ? tgtEl.value : '') || del.targetBranch || '').trim();
      return { sourceBranch, targetBranch };
    };

    const handleMergePR = async e => {
      const btn = e.currentTarget;
      const rev = crState.detail && crState.detail.review;
      if (!rev) return;
      const branches = readBranchInputs();
      let srcBranch = branches.sourceBranch;
      const deliveredRef = String(((crState.detail && crState.detail.delivery && crState.detail.delivery.deliveredPr) || rev.deliveredPr || '')).trim();
      if (!srcBranch && !deliveredRef) {
        const srcEl = root.querySelector('#wbCrDeliverSrcBranch');
        if (srcEl) {
          srcEl.focus();
          notify('请先填写源分支名后再一键合并 PR');
          return;
        }
        const manualBranch = typeof window.afPrompt === 'function'
          ? await window.afPrompt({ title: '填写源分支名', message: '请输入要合并 PR 的源分支名（例如 feature/fix-1）：', placeholder: 'feature/fix-1' })
          : '';
        if (!manualBranch || !manualBranch.trim()) return;
        srcBranch = manualBranch.trim();
      }
      const okMerge = typeof window.afConfirm === 'function'
        ? await window.afConfirm({ title: '合并 PR 确认', message: '确认将此合并申请（PR）合入主分支，并完结本次需求吗？', danger: true, confirmText: '确认合并' })
        : window.confirm('确认将此合并申请（PR）合入主分支，并完结本次需求吗？');
      if (!okMerge) return;
      btn.disabled = true;
      const origHTML = btn.innerHTML;
      btn.textContent = '合并中…';
      try {
        const res = await reqJSON('/api/codereview/reviews/' + encodeURIComponent(rev.id) + '/merge-pr', {
          method: 'POST',
          body: JSON.stringify({ sourceBranch: srcBranch, targetBranch: branches.targetBranch, title: rev.title }),
        });
        invalidateReviewCache(rev.id);
        notify(res.message || 'PR 已合并并完结本次需求');
        await loadCodeReviewView();
      } catch (err) {
        notify(err.message || '合并 PR 失败');
      } finally {
        btn.disabled = false;
        btn.innerHTML = origHTML;
      }
    };
    root.querySelectorAll('#wbCrMergePR, [data-cr-action="merge"]').forEach(btn => {
      btn.addEventListener('click', handleMergePR);
    });

    const handleDeliverPR = async e => {
      const btn = e.currentTarget;
      const rev = crState.detail && crState.detail.review;
      if (!rev) return;
      const branches = readBranchInputs();
      const srcBranch = branches.sourceBranch;
      btn.disabled = true;
      const origHTML = btn.innerHTML;
      btn.textContent = '提交中…';
      try {
        let res;
        try {
          res = await reqJSON('/api/codereview/reviews/' + encodeURIComponent(rev.id) + '/deliver-pr', {
            method: 'POST',
            body: JSON.stringify({ sourceBranch: srcBranch, targetBranch: branches.targetBranch, title: rev.title }),
          });
        } catch (firstErr) {
          if (!srcBranch && String(firstErr.message || '').includes('源分支名')) {
            const manualBranch = typeof window.afPrompt === 'function'
              ? await window.afPrompt({ title: '填写源分支名', message: '请输入要提交 PR 的源分支名（例如 feature/fix-1）：', placeholder: 'feature/fix-1' })
              : window.prompt('请输入要提交 PR 的源分支名（例如 feature/fix-1）：', '');
            if (!manualBranch || !manualBranch.trim()) throw firstErr;
            res = await reqJSON('/api/codereview/reviews/' + encodeURIComponent(rev.id) + '/deliver-pr', {
              method: 'POST',
              body: JSON.stringify({ sourceBranch: manualBranch.trim(), targetBranch: branches.targetBranch, title: rev.title }),
            });
          } else {
            throw firstErr;
          }
        }
        if (res.mode === 'pr_created') {
          invalidateReviewCache(rev.id);
          const url = (res.mr && res.mr.url) || res.deliveredPr || '';
          notify((res.message || 'PR/MR 已创建') + (url ? '：' + url : ''));
          if (url && url.startsWith('http')) window.open(url, '_blank', 'noopener,noreferrer');
          await loadCodeReviewView();
        } else if (res.mode === 'patch_only') {
          notify(res.message || '本地仓库已切换为交付 Patch 下载');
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
        notify(err.message || '发起 PR/MR 失败');
        const fb = root.querySelector('#wbFeedbackForm');
        if (fb && String(err.message || '').includes('人工复核')) {
          fb.scrollIntoView({ behavior: 'smooth', block: 'start' });
        }
      } finally {
        btn.disabled = false;
        btn.innerHTML = origHTML;
      }
    };
    root.querySelectorAll('#wbCrDeliverPR, [data-cr-action="deliver"]').forEach(btn => {
      btn.addEventListener('click', handleDeliverPR);
    });

    const handleCompleteLocal = async e => {
      const btn = e.currentTarget;
      const rev = crState.detail && crState.detail.review;
      if (!rev) return;
      const okComplete = typeof window.afConfirm === 'function'
        ? await window.afConfirm({ title: '确认本地交付完结', message: '确认已完成本地代码/Patch 交付，并完结本次审查与关联需求？', confirmText: '确认完结' })
        : window.confirm('确认已完成本地代码/Patch 交付，并完结本次审查与关联需求？');
      if (!okComplete) return;
      btn.disabled = true;
      const origHTML = btn.innerHTML;
      btn.textContent = '完结中…';
      try {
        const res = await reqJSON('/api/codereview/reviews/' + encodeURIComponent(rev.id) + '/complete', {
          method: 'POST',
          body: JSON.stringify({}),
        });
        invalidateReviewCache(rev.id);
        notify(res.message || '已确认本地交付并完结本次审查');
        await loadCodeReviewView();
      } catch (err) {
        notify(err.message || '完结本地交付失败');
      } finally {
        btn.disabled = false;
        btn.innerHTML = origHTML;
      }
    };
    root.querySelectorAll('[data-cr-action="complete-local"]').forEach(btn => {
      btn.addEventListener('click', handleCompleteLocal);
    });
    root.querySelectorAll('[data-cr-action="next-review"]').forEach(btn => {
      btn.addEventListener('click', () => {
        const rid = btn.dataset.reviewId;
        if (rid) selectReview(rid);
      });
    });
    root.querySelectorAll('[data-cr-action="open-new-review"]').forEach(btn => {
      btn.addEventListener('click', () => {
        crState.showCreate = true;
        crState.submitError = '';
        syncActiveListItemDOM('');
        renderDetailHost();
      });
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
          const statusLabel = rev.verdict === 'fail' ? '阻断未通过' : '待人工核对 / 未完全覆盖';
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
        notify('已沉淀至当前租户「团队共享知识库」，AI 对话与团队成员均可检索');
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
          notify('已复制 PR 审查证据卡 Markdown');
        } catch (err) {
          notify(err.message || '复制 PR 审查证据卡失败');
        }
      });
    });
    root.querySelectorAll('[data-cr-action="publish-pr-comment"]').forEach(btn => {
      btn.addEventListener('click', () => {
        const rev = crState.detail && crState.detail.review;
        if (rev) publishPRCommentForReview(rev.id, '');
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
      const judgeProjectId = curRev.projectId || currentProjectId() || '__all__';
      const judgeDiffSha = String(curRev.diffSha256 || curSnap.binding || curSnap.diffSha || curSnap.hash || curRev.diffSha || curRev.baseCommit || 'v0');
      const judgeDraftKey = 'webuddy.cr.judgeDraft.' + judgeUid + '.' + judgeProjectId + '.' + String(curRev.id || '') + '.' + judgeDiffSha;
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
          const raw = JSON.stringify(payload);
          try { localStorage.setItem(judgeDraftKey, raw); } catch (_) {}
          try { sessionStorage.setItem(judgeDraftKey, raw); } catch (_) {}
        } catch (_) {}
      };
      const clearJudgeDraft = () => {
        try { localStorage.removeItem(judgeDraftKey); } catch (_) {}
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
        approveBtn.innerHTML = unresolved > 0 ? ('先处理 ' + unresolved + ' 个阻断项') : (ic('shield-check', 13) + ' 通过并签收');
      };
      // Restore snapshot-bound judgment draft (persisted by account+project+reviewId+diffSha256)
      try {
        const rawDraft = (function () {
          try { return localStorage.getItem(judgeDraftKey) || sessionStorage.getItem(judgeDraftKey); } catch (_) { return sessionStorage.getItem(judgeDraftKey); }
        })();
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
      root.querySelector('#wbCrAckAllAdvisoryBtn')?.addEventListener('click', ev => {
        ev.preventDefault();
        ev.stopPropagation();
        let count = 0;
        fbForm.querySelectorAll('[data-finding-kind="advisory"]').forEach(card => {
          const sel = card.querySelector('.wb-finding-verdict');
          if (sel) {
            sel.value = 'valid';
            count++;
          }
        });
        saveJudgeDraft();
        notify('已将全部 ' + count + ' 条建议项标为已知（免填理由，不阻塞签收）');
      });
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
        notify('已将全部阻断项标为误报，现在直接点「通过并签收」即可');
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
      let fbSubmitting = false;
      fbForm.addEventListener('submit', async e => {
        e.preventDefault();
        if (fbSubmitting) return;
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
            notify('请先处理未决的阻断项（可点「全部阻断项判为误报」或选择「打回修改」）');
            return;
          }
        }
        const findings = [];
        fbForm.querySelectorAll('[data-finding-id]').forEach(card => {
          const fid = String(card.dataset.findingId || '');
          const isBlocking = fid.startsWith('blocking:') || card.dataset.findingKind === 'blocking';
          const verdict = card.querySelector('.wb-finding-verdict').value;
          let reason = String(card.querySelector('.wb-finding-reason').value || '').trim();
          // Only blocking findings require non-empty reason when assessed; advisory findings NEVER require reason (#36 §2)
          if (isBlocking && verdict !== 'unassessed' && !reason) {
            reason = verdict === 'valid' ? '人工核对确认有效' : '结合业务上下文确认为误报';
          }
          findings.push({ id: fid, verdict, reason });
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
              notify('请简要填写一句打回原因，或补充一条遗漏问题后再点「打回修改」');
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
        const alsoApproveSOP = submitterDec === 'approve' && Boolean(fbForm.querySelector('#wbCrAlsoApproveSOP')?.checked);
        const linkedGateRunId = (crState.linkedRun && crState.linkedRun.id) || (crState.detail && crState.detail.review && crState.detail.review.runId) || '';
        const linkedGateInfo = inspectApprovalGate(crState.linkedRun);
        const linkedGateNodeId = linkedGateInfo.nodeId || '';
        const submitBtns = [...fbForm.querySelectorAll('button[type="submit"]')];
        const activeBtn = (e.submitter && submitBtns.includes(e.submitter)) ? e.submitter : submitBtns[0];
        const origBtnHTML = activeBtn ? activeBtn.innerHTML : '';
        fbSubmitting = true;
        submitBtns.forEach(b => { b.disabled = true; });
        if (activeBtn) activeBtn.innerHTML = ic('loader-2', 13, { spin: true }) + ' 提交中…';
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
          let sopReleasedInline = false;
          let sopReleaseErr = '';
          if (alsoApproveSOP && linkedGateRunId && linkedGateNodeId) {
            try {
              await reqJSON('/api/runs/' + encodeURIComponent(linkedGateRunId) + '/approve', {
                method: 'POST',
                body: JSON.stringify({ nodeId: linkedGateNodeId, context: noteVal }),
              });
              sopReleasedInline = true;
              try {
                const runs = await reqJSON('/api/runs');
                if (Array.isArray(runs) && window.state && window.state.data) {
                  window.state.data.runs = runs;
                  if (typeof window.updateApprovalBadge === 'function') window.updateApprovalBadge();
                }
              } catch (_) {}
            } catch (sopErr) {
              sopReleaseErr = (sopErr && sopErr.message) || 'SOP 放行失败';
            }
          }
          clearJudgeDraft();
          invalidateReviewCache(crState.selectedId);
          crState.flashDecisionBanner = true;
          await loadCodeReviewView();
          if (submitterDec === 'request_changes') {
            notify('已打回修改：返工清单已保存，等待开发助手读取');
          } else if (submitterDec === 'comment') {
            notify('备注已记录（不影响签收状态）');
          } else {
            const latestVm = deriveReviewViewModel(crState.detail, crState.linkedRun);
            if (sopReleasedInline) {
              notify('复核签收通过，并已同步放行关联 SOP 门禁！');
            } else if (sopReleaseErr) {
              notify('复核签收已保存，但关联 SOP 门禁放行失败：' + sopReleaseErr);
            } else if (latestVm.gatePassed) {
              const modeAction = latestVm.isRemotePRMode ? '提交并合并 PR' : '下载 Patch 或确认本地交付完结';
              notify('复核签收通过！交付门禁已解锁，可在顶部操作栏直接' + modeAction);
            } else if (latestVm.isBlindSpotsPending) {
              notify('复核签收已保存；尚有 ' + latestVm.unacknowledgedBlindSpots + ' 处技术盲区待研发认领后方可执行推送与交付');
            } else if (latestVm.hasUncovered || latestVm.review.verdict === 'unknown') {
              notify('已记录你的复核意见；当前审查存在未覆盖批次，请点「补齐完整审查」后再放行');
            } else if (latestVm.isAuthorSelfBlocked) {
              notify('已记录作者自查；团队模式下需其他成员独立复核后解锁合并交付');
            } else {
              notify(latestVm.deliveryReason || '人工复核签收已记录');
            }
          }
        } catch (err) {
          if (String(err.message || '').includes('阻断项') || String(err.message || '').includes('遗漏')) {
            const det = root.querySelector('#wbCrFindingDetails');
            if (det) det.open = true;
          }
          notify(err.message);
        } finally {
          fbSubmitting = false;
          submitBtns.forEach(b => { b.disabled = false; });
          if (activeBtn && document.body.contains(activeBtn)) activeBtn.innerHTML = origBtnHTML;
        }
      });
    }
    if (crState.flashDecisionBanner) {
      crState.flashDecisionBanner = false;
      const focusEl = root.querySelector('#wbCrUnifiedActionCard') || root.querySelector('#wbCrDecisionBanner');
      if (focusEl) {
        focusEl.classList.add('wb-cr-banner-flash');
        focusEl.scrollIntoView({ behavior: 'smooth', block: 'center' });
      }
    }
  }

  window.wbReviewStatusBadge = reviewStatusBadge;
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
