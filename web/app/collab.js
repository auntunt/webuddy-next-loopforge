// Collaborative topics: Git-backed live doc, source archival, Anthropic-style high-signal AI audit cards, and lightweight batch swipe review.
const collabUI = {projectId: '', filterInitialized: false, projectSwitching: false, inFlightCreateKeys: new Set(), createNotices: {}, topics: [], detail: null, inbox: null, loadError: '', topicsCollapsed: false, topicsToggled: false, revision: 0, centerTab: 'doc', tool: '', toolExplicit: false, previewByKey: {}, swipe: {items: [], index: 0, passed: [], rejected: []}};
function collabProjects() { return state.data?.projects || []; }
function collabValidProject(id) { return !!id && collabProjects().some(p => p.id === id); }
function collabResolveCreateProject(explicit) {
  if (collabValidProject(explicit)) return explicit;
  if (collabValidProject(collabUI.projectId)) return collabUI.projectId;
  const list = collabProjects();
  if (list.length === 1) return list[0].id;
  return '';
}
function collabSafeJSON(raw) {
  if (!raw || typeof raw !== 'string') return null;
  try { return JSON.parse(raw); } catch (_) { return null; }
}
const collabIntDefaults = {maxAttempts: 3, maxDurationSec: 1800};
const collabIntBounds = {maxAttempts: [1, 10], maxDurationSec: [60, 14400]};
const collabDocFields = ['title', 'status', 'docMarkdown', 'baseBranch', 'headCommitSha', 'repositoryId', 'metricsJson', 'acceptanceCriteria', 'verifyCmd', 'maxAttempts', 'maxDurationSec'];
const collabClearableSnapshotFields = ['title', 'docMarkdown', 'baseBranch', 'headCommitSha', 'repositoryId', 'acceptanceCriteria', 'verifyCmd', 'metricsJson'];
const collabFieldLabels = {
  title: '议题标题', status: '议题状态', docMarkdown: '文档正文', baseBranch: '基线分支',
  headCommitSha: '验收 Commit SHA', repositoryId: '仓库 ID', metricsJson: '产物指标 JSON',
  acceptanceCriteria: '验收条件', verifyCmd: '自动验证命令', maxAttempts: '最大轮次', maxDurationSec: '超时（秒）',
};
function collabIsFullTopicSnapshot(raw) {
  return !!raw && typeof raw === 'object' &&
    Object.prototype.hasOwnProperty.call(raw, 'title') &&
    Object.prototype.hasOwnProperty.call(raw, 'docMarkdown') &&
    Object.prototype.hasOwnProperty.call(raw, 'status');
}
function collabNormalizeTopicSnapshot(raw) {
  if (!raw || typeof raw !== 'object') return raw;
  const out = {...raw};
  if (!collabIsFullTopicSnapshot(out)) return out;
  for (const field of collabClearableSnapshotFields) {
    if (out[field] === undefined || out[field] === null) out[field] = '';
  }
  for (const field of Object.keys(collabIntBounds)) {
    if (out[field] === undefined || out[field] === null) out[field] = 0;
  }
  return out;
}
function collabApplyTopicSnapshot(target, snapshot) {
  if (!target || !snapshot || typeof snapshot !== 'object') return target;
  Object.assign(target, collabNormalizeTopicSnapshot(snapshot));
  return target;
}
function collabNormalizeInt(value, minVal, maxVal) {
  if (value === '' || value === null || value === undefined) return 0;
  const num = typeof value === 'number' ? value : Number(String(value).trim());
  if (!Number.isFinite(num)) return 0;
  const intVal = Math.trunc(num);
  if (intVal <= 0) return 0;
  return Math.min(Math.max(intVal, minVal), maxVal);
}
function collabNormalizeDocDraft(raw) {
  if (!raw || typeof raw !== 'object') return raw;
  const out = {...raw};
  for (const [key, [minVal, maxVal]] of Object.entries(collabIntBounds)) {
    if (Object.prototype.hasOwnProperty.call(out, key)) {
      out[key] = collabNormalizeInt(out[key], minVal, maxVal);
    }
  }
  if (Object.prototype.hasOwnProperty.call(out, 'expectedContextVersion')) {
    const cv = Number(out.expectedContextVersion);
    out.expectedContextVersion = Number.isFinite(cv) && cv > 0 ? Math.trunc(cv) : 0;
    if (!out.expectedContextVersion) delete out.expectedContextVersion;
  }
  return out;
}
function collabFormatFieldValue(field, value) {
  if (Object.prototype.hasOwnProperty.call(collabIntBounds, field)) {
    const [minVal, maxVal] = collabIntBounds[field];
    const n = collabNormalizeInt(value, minVal, maxVal);
    return String(n > 0 ? n : collabIntDefaults[field]);
  }
  return String(value ?? '');
}
function collabSnapshotBaseFields(topic) {
  const snap = {};
  for (const field of collabDocFields) snap[field] = collabFormatFieldValue(field, topic?.[field]);
  return snap;
}
function collabDraftBaseField(draft, field) {
  if (draft?.baseFields && Object.prototype.hasOwnProperty.call(draft.baseFields, field)) {
    return collabFormatFieldValue(field, draft.baseFields[field]);
  }
  if (field === 'docMarkdown' && typeof draft?.baseDocMarkdown === 'string') {
    return draft.baseDocMarkdown;
  }
  return null;
}
function collabFieldDiffers(field, value, base) {
  if (field === 'expectedUpdatedAt' || field === 'expectedContextVersion' || field === 'baseDocMarkdown' || field === 'baseFields' || field === 'fieldChoices' || field === 'editedAfterConflict' || field === 'conflictSeenVersion') return false;
  if (Object.prototype.hasOwnProperty.call(collabIntBounds, field)) {
    const [minVal, maxVal] = collabIntBounds[field];
    const def = collabIntDefaults[field];
    const curNorm = collabNormalizeInt(value, minVal, maxVal) || def;
    const baseRaw = base?.[field];
    const baseNorm = collabNormalizeInt(baseRaw, minVal, maxVal) || def;
    return curNorm !== baseNorm;
  }
  return String(value ?? '') !== String(base?.[field] ?? '');
}
function collabFriendlyError(err, fallback = '操作失败，请稍后重试') {
  const raw = String(err?.message || '').trim();
  if (!raw) return fallback;
  if (/json:\s*cannot unmarshal/i.test(raw) || /invalid character/i.test(raw) || /unexpected EOF/i.test(raw)) {
    return '输入参数格式不正确（如最大轮次或超时时间需为整数），请检查后重试，已保留你的正文草稿';
  }
  if (/^HTTP 5\d\d\b/i.test(raw)) return '服务端暂时异常，请稍后重试，已保留你的正文草稿';
  if (/Failed to fetch|NetworkError/i.test(raw)) return '网络连接中断，未能到达服务端，请稍后重试';
  return raw;
}
const collabDraftKey = 'webuddy:collab:drafts:v1';
const collabDrafts = {docDrafts: {}, commentDrafts: {}, commentStance: {}, followUps: {}};
function collabHomeDraftStorageKey() {
  const uid = (typeof state !== 'undefined' && state?.currentUser?.id) ? state.currentUser.id : 0;
  return `webuddy:collab:home_drafts:v2:${uid}`;
}
function collabLegacyHomeDraftStorageKey() {
  const uid = (typeof state !== 'undefined' && state?.currentUser?.id) ? state.currentUser.id : 0;
  return `webuddy:collab:home_draft:v1:${uid}`;
}
function collabUnsavedTitlesStorageKey() {
  const uid = (typeof state !== 'undefined' && state?.currentUser?.id) ? state.currentUser.id : 0;
  return `webuddy:collab:new_titles:v1:${uid}`;
}
function collabCreateNoticesStorageKey() {
  const uid = (typeof state !== 'undefined' && state?.currentUser?.id) ? state.currentUser.id : 0;
  return `webuddy:collab:create_notices:v1:${uid}`;
}
function collabWorkbenchTransfersStorageKey() {
  const uid = (typeof state !== 'undefined' && state?.currentUser?.id) ? state.currentUser.id : 0;
  return `webuddy:collab:wb_transfers:v1:${uid}`;
}
function collabReadSessionJSON(key, fallback) {
  if (typeof sessionStorage === 'undefined') return fallback;
  try {
    const raw = sessionStorage.getItem(key);
    if (!raw) return fallback;
    const obj = JSON.parse(raw);
    return (obj && typeof obj === 'object') ? obj : fallback;
  } catch (_) {
    return fallback;
  }
}
function collabWriteSessionJSON(key, obj) {
  if (typeof sessionStorage === 'undefined') return;
  try {
    const hasKeys = obj && typeof obj === 'object' && Object.keys(obj).length > 0;
    if (!hasKeys) sessionStorage.removeItem(key);
    else sessionStorage.setItem(key, JSON.stringify(obj));
  } catch (_) {}
}
function collabReadUnsavedTitles() {
  const stored = collabReadSessionJSON(collabUnsavedTitlesStorageKey(), {});
  if (collabUI.unsavedNewTitles && typeof collabUI.unsavedNewTitles === 'object') {
    return {...stored, ...collabUI.unsavedNewTitles};
  }
  return stored;
}
function collabGetUnsavedTitle(pk) {
  const key = collabHomeDraftProjectKey(pk);
  return collabReadUnsavedTitles()[key] || null;
}
function collabSetUnsavedTitle(pk, rec) {
  const key = collabHomeDraftProjectKey(pk);
  const all = collabReadUnsavedTitles();
  if (!rec || !String(rec.title || '').trim()) {
    delete all[key];
    if (collabUI.unsavedNewTitles) delete collabUI.unsavedNewTitles[key];
  } else {
    all[key] = rec;
    if (!collabUI.unsavedNewTitles) collabUI.unsavedNewTitles = {};
    collabUI.unsavedNewTitles[key] = rec;
  }
  collabWriteSessionJSON(collabUnsavedTitlesStorageKey(), all);
}
function collabNormalizeCreateNotice(raw) {
  if (!raw) return null;
  if (typeof raw === 'string') {
    const text = raw.trim();
    return text ? {kind: 'error', text, topicId: '', topicTitle: ''} : null;
  }
  if (typeof raw === 'object') {
    const text = String(raw.text || '').trim();
    if (!text) return null;
    return {
      kind: String(raw.kind || 'error'),
      text,
      topicId: String(raw.topicId || '').trim(),
      topicTitle: String(raw.topicTitle || '').trim(),
    };
  }
  return null;
}
function collabGetCreateNotice(pk) {
  const key = collabHomeDraftProjectKey(pk);
  const stored = collabReadSessionJSON(collabCreateNoticesStorageKey(), {});
  const mem = collabUI.createNotices?.[key];
  return collabNormalizeCreateNotice(mem !== undefined ? mem : stored[key]);
}
function collabSetCreateNotice(pk, notice) {
  const key = collabHomeDraftProjectKey(pk);
  if (!collabUI.createNotices) collabUI.createNotices = {};
  const all = collabReadSessionJSON(collabCreateNoticesStorageKey(), {});
  const norm = collabNormalizeCreateNotice(notice);
  if (!norm) {
    delete collabUI.createNotices[key];
    delete all[key];
  } else {
    collabUI.createNotices[key] = norm;
    all[key] = norm;
  }
  collabWriteSessionJSON(collabCreateNoticesStorageKey(), all);
  return norm;
}
function collabReadWorkbenchTransfers() {
  const raw = collabReadSessionJSON(collabWorkbenchTransfersStorageKey(), null);
  return (raw && typeof raw === 'object')
    ? {byId: (raw.byId && typeof raw.byId === 'object') ? raw.byId : {}, lastByProject: (raw.lastByProject && typeof raw.lastByProject === 'object') ? raw.lastByProject : {}}
    : {byId: {}, lastByProject: {}};
}
function collabWriteWorkbenchTransfers(ledger) {
  if (!ledger) return;
  const hasEntries = Object.keys(ledger.byId || {}).length > 0 || Object.keys(ledger.lastByProject || {}).length > 0;
  collabWriteSessionJSON(collabWorkbenchTransfersStorageKey(), hasEntries ? ledger : {});
}
function collabRecordWorkbenchTransfer(entry) {
  if (!entry) return;
  const tid = String(entry.transferId || '').trim();
  const pk = collabHomeDraftProjectKey(entry.projectKey || entry.projectId);
  const ledger = collabReadWorkbenchTransfers();
  const rec = {
    transferId: tid,
    projectKey: pk,
    projectId: String(entry.projectId || '').trim(),
    originalText: String(entry.originalText || '').trim(),
    draftId: String(entry.draftId || '').trim(),
    clientRequestId: String(entry.clientRequestId || '').trim(),
    status: String(entry.status || 'staged'),
    createdTopicId: String(entry.createdTopicId || '').trim(),
    updatedAt: new Date().toISOString(),
  };
  if (tid) ledger.byId[tid] = rec;
  ledger.lastByProject[pk] = rec;
  collabWriteWorkbenchTransfers(ledger);
}
function collabLookupWorkbenchTransfer(projectKey, text, transferId = '') {
  const ledger = collabReadWorkbenchTransfers();
  const pk = collabHomeDraftProjectKey(projectKey);
  const trimmed = String(text || '').trim();
  const tid = String(transferId || '').trim();
  if (tid && ledger.byId[tid]) {
    const rec = ledger.byId[tid];
    if (rec.projectKey === pk && rec.originalText === trimmed) return rec;
  }
  const last = ledger.lastByProject[pk];
  if (last && last.originalText === trimmed) {
    if (!tid || !last.transferId || last.transferId === tid) return last;
  }
  return null;
}
function collabMarkWorkbenchTransferPublished({transferId = '', projectKey = '', projectId = '', originalText = '', draftId = '', topicId = ''} = {}) {
  const pk = collabHomeDraftProjectKey(projectKey || projectId);
  const ledger = collabReadWorkbenchTransfers();
  const tid = String(transferId || '').trim();
  const matched = (tid && ledger.byId[tid]) ||
    (ledger.lastByProject[pk] && (!draftId || ledger.lastByProject[pk].draftId === draftId || ledger.lastByProject[pk].originalText === String(originalText || '').trim()) ? ledger.lastByProject[pk] : null);
  const notifyText = String(originalText || matched?.originalText || '').trim();
  const notifyPid = String(projectId || matched?.projectId || '').trim();
  const notifyTid = String(tid || matched?.transferId || '').trim();
  if (matched) {
    matched.status = 'published';
    matched.createdTopicId = String(topicId || matched.createdTopicId || '').trim();
    matched.updatedAt = new Date().toISOString();
    if (matched.transferId) ledger.byId[matched.transferId] = matched;
    ledger.lastByProject[matched.projectKey || pk] = matched;
    collabWriteWorkbenchTransfers(ledger);
  } else if (notifyTid && topicId) {
    collabRecordWorkbenchTransfer({
      transferId: notifyTid,
      projectKey: pk,
      projectId: notifyPid,
      originalText: notifyText,
      draftId,
      status: 'published',
      createdTopicId: topicId,
    });
  }
  try {
    const frame = typeof document !== 'undefined' ? document.getElementById?.('chatNextFrame') : null;
    if (frame?.contentWindow && typeof location !== 'undefined') {
      frame.contentWindow.postMessage({
        type: 'webuddy-collab-draft-published',
        projectId: notifyPid,
        text: notifyText,
        topicId: String(topicId || ''),
        transferId: notifyTid,
      }, location.origin);
    }
  } catch (_) {}
}
function collabIsBackupDraftKey(k) {
  return String(k || '').startsWith('backup:');
}
function collabFindBackupDraftEntries(store, primaryKey) {
  const prefix = 'backup:' + collabHomeDraftProjectKey(primaryKey) + ':';
  const out = [];
  for (const [k, d] of Object.entries(store?.byProject || {})) {
    if (k.startsWith(prefix) && d) out.push({storageKey: k, draft: d});
  }
  out.sort((a, b) => String(b.draft.updatedAt || '').localeCompare(String(a.draft.updatedAt || '')));
  return out;
}
function collabHomeDraftProjectKey(projectId) {
  const pid = String(projectId || '').trim();
  return pid || '__unassigned__';
}
function collabNewHomeDraftId() {
  try {
    if (typeof crypto !== 'undefined' && typeof crypto.randomUUID === 'function') return crypto.randomUUID();
  } catch (_) {}
  return 'hd_' + Date.now() + '_' + Math.random().toString(36).slice(2, 9);
}
function collabDeriveDraftTitle(rawText) {
  let txt = String(rawText || '').trim();
  const sopPrefix = '请帮我实现 / 修复以下需求，先确认改动范围后按 SOP 执行并交付 PR：';
  if (txt.startsWith(sopPrefix)) {
    const rest = txt.slice(sopPrefix.length).trim();
    if (rest) txt = rest;
  }
  const firstLine = txt.split(/\r?\n/).map(s => s.trim()).find(Boolean) || '';
  return Array.from(firstLine).slice(0, 48).join('');
}
function collabNewCreateRequestId() {
  return 'creq_' + Date.now().toString(36) + '_' + Math.random().toString(36).slice(2, 10);
}
function collabDraftExplicitTarget(d) {
  return String(d?.targetProjectId || d?.projectId || '').trim();
}
function collabDraftHasUnavailableTarget(d) {
  const tp = collabDraftExplicitTarget(d);
  return !!tp && !collabValidProject(tp);
}
function collabDraftNeedsExplicitRetargetMode(d) {
  if (!d) return false;
  if (collabDraftHasUnavailableTarget(d)) return true;
  return d.retargetActive === true;
}
function collabDraftSavedExplicitTarget(d, storageKey = '') {
  if (!d) return '';
  if (d.explicitTargetCleared === true) return '';
  if (collabValidProject(d.pendingRetargetProjectId)) return d.pendingRetargetProjectId;
  if (collabValidProject(d.targetProjectId)) return d.targetProjectId;
  if (storageKey && storageKey !== '__unassigned__' && collabValidProject(storageKey)) return storageKey;
  return '';
}
function collabRetargetNoticeText(origLabel, origUnavailable, selectedProj) {
  if (selectedProj?.name) {
    return origUnavailable
      ? `原项目（${origLabel}）已不可用，草稿已保留；已选定目标项目「${selectedProj.name}」，提交后将共享给 ${selectedProj.name} 的成员。`
      : `原项目（${origLabel}）曾发生状态变更，草稿已保留；当前已选定目标项目「${selectedProj.name}」，提交后将共享给 ${selectedProj.name} 的成员。`;
  }
  return origUnavailable
    ? `原项目（${origLabel}）已不可用，草稿已保留（不会自动改投到其他项目）。重新明确选择目标项目前不可发布。`
    : `你已撤回或更改原项目（${origLabel}）的发布目标，草稿已保留（不会自动发回原项目）。重新明确选择目标项目前不可发布。`;
}
function collabNormalizeHomeDraftEntry(raw, fallbackKey = '') {
  if (!raw || typeof raw !== 'object') return null;
  const isBackup = raw.isBackup === true || collabIsBackupDraftKey(fallbackKey);
  const backupForKey = isBackup
    ? String(raw.backupForKey || String(fallbackKey || '').split(':')[1] || '').trim()
    : '';
  const effectiveKey = isBackup ? (backupForKey || '__unassigned__') : fallbackKey;
  const isUnassignedSlot = effectiveKey === '__unassigned__';
  const projectId = isUnassignedSlot
    ? ''
    : String(raw.projectId || (effectiveKey && effectiveKey !== '__unassigned__' ? effectiveKey : '')).trim();
  const targetProjectId = String(raw.targetProjectId || (isUnassignedSlot ? (raw.projectId || '') : projectId)).trim();
  const text = String(raw.text ?? '');
  const trimmed = text.trim();
  const bodyCleared = raw.bodyCleared === true;
  const title = String(raw.title ?? (trimmed ? collabDeriveDraftTitle(trimmed) : '')).trim();
  if (!trimmed && !bodyCleared && !title) return null;
  return {
    draftId: String(raw.draftId || collabNewHomeDraftId()),
    clientRequestId: String(raw.clientRequestId || collabNewCreateRequestId()),
    contentRev: Number(raw.contentRev || 0),
    text: bodyCleared && !trimmed ? '' : text.trim(),
    title,
    titleCustomized: !!raw.titleCustomized,
    bodyCleared: bodyCleared && !trimmed,
    projectId,
    targetProjectId,
    pendingRetargetProjectId: String(raw.pendingRetargetProjectId || '').trim(),
    retargetActive: raw.retargetActive === true,
    explicitTargetCleared: raw.explicitTargetCleared === true,
    targetProjectName: String(raw.targetProjectName || '').trim(),
    hasSkippedAttachments: !!raw.hasSkippedAttachments,
    sourceIssueId: String(raw.sourceIssueId || '').trim(),
    sourceIssueVersion: String(raw.sourceIssueVersion || '').trim(),
    assigneeUserId: Number(raw.assigneeUserId || 0) || 0,
    workbenchTransferId: String(raw.workbenchTransferId || '').trim(),
    workbenchOriginalText: String(raw.workbenchOriginalText || '').trim(),
    isBackup,
    backupForKey,
    createdAt: String(raw.createdAt || ''),
    updatedAt: String(raw.updatedAt || raw.createdAt || ''),
  };
}
function collabReadHomeDraftStore() {
  const empty = {pendingHandoff: null, byProject: {}};
  if (typeof sessionStorage === 'undefined') return empty;
  let store = {pendingHandoff: null, byProject: {}};
  let migrated = false;
  try {
    const raw = sessionStorage.getItem(collabHomeDraftStorageKey());
    if (raw) {
      const obj = JSON.parse(raw);
      if (obj && typeof obj === 'object') {
        if (obj.byProject && typeof obj.byProject === 'object') {
          for (const [k, v] of Object.entries(obj.byProject)) {
            const norm = collabNormalizeHomeDraftEntry(v, k);
            if (!norm) continue;
            if (norm.isBackup || collabIsBackupDraftKey(k)) {
              const bkKey = collabIsBackupDraftKey(k) ? k : ('backup:' + collabHomeDraftProjectKey(norm.backupForKey || norm.projectId) + ':' + norm.draftId);
              store.byProject[bkKey] = norm;
            } else {
              store.byProject[collabHomeDraftProjectKey(norm.projectId || k)] = norm;
            }
          }
        }
        if (obj.pendingHandoff && typeof obj.pendingHandoff === 'object') {
          const pk = collabHomeDraftProjectKey(obj.pendingHandoff.projectKey || obj.pendingHandoff.projectId);
          if (store.byProject[pk] && !collabIsBackupDraftKey(pk)) {
            store.pendingHandoff = {
              draftId: String(obj.pendingHandoff.draftId || store.byProject[pk].draftId || ''),
              projectKey: pk,
              projectId: store.byProject[pk].projectId || '',
            };
          }
        }
      }
    }
  } catch (_) {}
  try {
    const legRaw = sessionStorage.getItem(collabLegacyHomeDraftStorageKey());
    if (legRaw) {
      const legObj = JSON.parse(legRaw);
      const norm = collabNormalizeHomeDraftEntry(legObj);
      if (norm) {
        const pk = collabHomeDraftProjectKey(norm.projectId);
        store.byProject[pk] = norm;
        store.pendingHandoff = {draftId: norm.draftId, projectKey: pk, projectId: norm.projectId};
        migrated = true;
      }
      sessionStorage.removeItem(collabLegacyHomeDraftStorageKey());
    }
  } catch (_) {}
  if (migrated) collabWriteHomeDraftStore(store);
  return store;
}
function collabWriteHomeDraftStore(store) {
  if (typeof sessionStorage === 'undefined') return;
  try {
    const hasEntries = store && store.byProject && Object.keys(store.byProject).length > 0;
    if (!hasEntries) {
      sessionStorage.removeItem(collabHomeDraftStorageKey());
    } else {
      sessionStorage.setItem(collabHomeDraftStorageKey(), JSON.stringify(store));
    }
  } catch (_) {}
}
function collabClearPendingHomeHandoff() {
  const store = collabReadHomeDraftStore();
  if (!store.pendingHandoff) return;
  store.pendingHandoff = null;
  collabWriteHomeDraftStore(store);
}
function collabConsumePendingHomeHandoff() {
  const store = collabReadHomeDraftStore();
  const pending = store.pendingHandoff;
  if (!pending) return null;
  const draft = store.byProject[pending.projectKey] || null;
  store.pendingHandoff = null;
  collabWriteHomeDraftStore(store);
  return draft;
}
function collabMigrateUnassignedDraftToProject(targetPid, expectedDraftId = '') {
  const pid = String(targetPid || '').trim();
  if (!pid) return null;
  const store = collabReadHomeDraftStore();
  const src = store.byProject.__unassigned__;
  if (!src) return null;
  if (expectedDraftId && src.draftId !== expectedDraftId) return null;
  // P1-A: Never silently reassign a draft that already has an explicit targetProjectId pointing elsewhere.
  if (src.targetProjectId && src.targetProjectId !== pid) return null;
  const pk = collabHomeDraftProjectKey(pid);
  const proj = collabProjects().find(p => p.id === pid);
  const moved = {...src, projectId: pid, targetProjectId: pid, targetProjectName: proj?.name || src.targetProjectName || ''};
  store.byProject[pk] = moved;
  delete store.byProject.__unassigned__;
  if (store.pendingHandoff?.projectKey === '__unassigned__') {
    store.pendingHandoff = {draftId: moved.draftId, projectKey: pk, projectId: pid};
  }
  collabWriteHomeDraftStore(store);
  return moved;
}
function collabReadUnavailableTargetDraft() {
  const store = collabReadHomeDraftStore();
  for (const [k, d] of Object.entries(store.byProject || {})) {
    if (collabIsBackupDraftKey(k) || d?.isBackup) continue;
    if (d && collabDraftHasUnavailableTarget(d)) {
      return {storageKey: k, draft: d};
    }
  }
  return null;
}
function collabRetargetHomeDraft(oldStorageKey, newTargetPid, updates = {}) {
  const fromKey = String(oldStorageKey || '').trim();
  const nextPid = String(newTargetPid || '').trim();
  if (!fromKey || !nextPid || !collabValidProject(nextPid)) return null;
  const store = collabReadHomeDraftStore();
  const src = store.byProject[fromKey];
  if (!src) return null;
  const destKey = collabHomeDraftProjectKey(nextPid);
  const existingDest = store.byProject[destKey];
  if (destKey !== fromKey && existingDest && existingDest.draftId !== src.draftId) {
    const backupKey = 'backup:' + destKey + ':' + existingDest.draftId;
    store.byProject[backupKey] = {...existingDest, isBackup: true, backupForKey: destKey};
  }
  const proj = collabProjects().find(p => p.id === nextPid);
  const moved = {
    ...src,
    ...updates,
    projectId: nextPid,
    targetProjectId: nextPid,
    targetProjectName: proj?.name || updates.targetProjectName || src.targetProjectName || '',
    isBackup: false,
    backupForKey: '',
    updatedAt: new Date().toISOString(),
  };
  if (destKey !== fromKey) delete store.byProject[fromKey];
  store.byProject[destKey] = moved;
  if (store.pendingHandoff?.projectKey === fromKey) {
    store.pendingHandoff = {draftId: moved.draftId, projectKey: destKey, projectId: nextPid};
  }
  collabWriteHomeDraftStore(store);
  return {storageKey: destKey, draft: moved};
}
function collabReadHomeDraftEntry(projectId) {
  const store = collabReadHomeDraftStore();
  const targetPid = projectId !== undefined
    ? String(projectId || '').trim()
    : String(collabUI?.projectId || '').trim();
  const projs = collabProjects();
  if (targetPid) {
    const pk = collabHomeDraftProjectKey(targetPid);
    const direct = store.byProject[pk];
    if (direct && !direct.isBackup) return {storageKey: pk, draft: direct};
    if (projs.length === 1 && projs[0].id === targetPid && store.byProject.__unassigned__) {
      const un = store.byProject.__unassigned__;
      // P0-C: Only auto-migrate when the user never chose another target project.
      if (un.targetProjectId && un.targetProjectId !== targetPid) {
        return null;
      }
      const migrated = collabMigrateUnassignedDraftToProject(targetPid) || un;
      return {storageKey: migrated.projectId ? collabHomeDraftProjectKey(migrated.projectId) : '__unassigned__', draft: migrated};
    }
    return null;
  }
  // Under "全部项目" (curPid === ''): prioritize unassigned drafts, then archived/unavailable-target
  // drafts (which have no project option in the sidebar filter to reach them directly), then pendingHandoff.
  if (store.byProject.__unassigned__) return {storageKey: '__unassigned__', draft: store.byProject.__unassigned__};
  const orphaned = collabReadUnavailableTargetDraft();
  if (orphaned) return orphaned;
  if (store.pendingHandoff && store.byProject[store.pendingHandoff.projectKey] && !collabIsBackupDraftKey(store.pendingHandoff.projectKey)) {
    const pd = store.byProject[store.pendingHandoff.projectKey];
    if (!collabDraftHasUnavailableTarget(pd)) return {storageKey: store.pendingHandoff.projectKey, draft: pd};
  }
  if (projs.length === 1) {
    const pk = collabHomeDraftProjectKey(projs[0].id);
    if (store.byProject[pk] && !store.byProject[pk].isBackup) return {storageKey: pk, draft: store.byProject[pk]};
  }
  return null;
}
function collabReadHomeDraft(projectId) {
  return collabReadHomeDraftEntry(projectId)?.draft || null;
}
function collabOtherHomeDraftEntries(currentProjectId, activeStorageKey = '') {
  const store = collabReadHomeDraftStore();
  const curKey = activeStorageKey || collabHomeDraftProjectKey(currentProjectId);
  const projs = collabProjects();
  const out = [];
  for (const [k, d] of Object.entries(store.byProject)) {
    if (collabIsBackupDraftKey(k) || d?.isBackup) continue;
    if (k === '__unassigned__' && projs.length === 1 && curKey === collabHomeDraftProjectKey(projs[0].id) && (!d?.targetProjectId || d.targetProjectId === projs[0].id)) continue;
    if (k !== curKey && d) out.push({storageKey: k, draft: d});
  }
  return out;
}
function collabOtherHomeDraftProjects(currentProjectId, activeStorageKey = '') {
  return collabOtherHomeDraftEntries(currentProjectId, activeStorageKey).map(x => x.draft);
}
function collabRestoreBackupDraft(primaryKey, backupKey) {
  const store = collabReadHomeDraftStore();
  const bk = store.byProject[backupKey];
  if (!bk) return null;
  const pk = collabHomeDraftProjectKey(primaryKey || bk.backupForKey || bk.projectId);
  const current = store.byProject[pk];
  delete store.byProject[backupKey];
  if (current && current.draftId !== bk.draftId) {
    store.byProject['backup:' + pk + ':' + current.draftId] = {...current, isBackup: true, backupForKey: pk};
  }
  const restored = {...bk, isBackup: false, backupForKey: '', updatedAt: new Date().toISOString()};
  store.byProject[pk] = restored;
  collabWriteHomeDraftStore(store);
  return restored;
}
function collabStageHomeDraft(draft) {
  const rawText = String(draft?.text ?? '');
  const trimmedText = rawText.trim();
  const allowEmpty = !!draft?.allowEmpty;
  const bodyCleared = !!draft?.bodyCleared || (allowEmpty && !trimmedText);
  const titleVal = String(draft?.title ?? (trimmedText ? collabDeriveDraftTitle(trimmedText) : '')).trim();
  if (!trimmedText && !allowEmpty) return null;
  if (!trimmedText && !bodyCleared && !titleVal) return null;
  const projs = collabProjects();
  let pid = String(draft?.projectId || '').trim();
  const explicitSlot = draft?.storageKey ? collabHomeDraftProjectKey(draft.storageKey) : '';
  if (!pid && !explicitSlot && projs.length === 1) {
    pid = projs[0].id;
  }
  const pk = explicitSlot || collabHomeDraftProjectKey(pid);
  const storedPid = pk === '__unassigned__' ? '' : pid;
  const targetPid = String(draft?.targetProjectId !== undefined ? draft.targetProjectId : (pk === '__unassigned__' ? '' : storedPid)).trim();
  const store = collabReadHomeDraftStore();
  const prev = store.byProject[pk];
  const wbTransferId = String(draft?.workbenchTransferId || '').trim();

  // P1-A: When re-entering from workbench without editing the workbench text, preserve
  // the existing draft (including collab-side edits and clientRequestId) or route to the
  // already-created topic if this exact transfer already succeeded.
  if (draft?.fromWorkbench) {
    const existingTransfer = collabLookupWorkbenchTransfer(pk, trimmedText, wbTransferId);
    if (existingTransfer && existingTransfer.status === 'published' && existingTransfer.createdTopicId && wbTransferId && existingTransfer.transferId === wbTransferId) {
      return {...existingTransfer, alreadyPublished: true, topicId: existingTransfer.createdTopicId};
    }
    const sameActiveWorkbenchDraft = !!prev && !prev.isBackup && (
      (wbTransferId && prev.workbenchTransferId && prev.workbenchTransferId === wbTransferId) ||
      (prev.workbenchOriginalText && prev.workbenchOriginalText === trimmedText && (!wbTransferId || !prev.workbenchTransferId || prev.workbenchTransferId === wbTransferId)) ||
      (prev.text === trimmedText && (!wbTransferId || !prev.workbenchTransferId || prev.workbenchTransferId === wbTransferId))
    );
    if (sameActiveWorkbenchDraft) {
      if (wbTransferId && !prev.workbenchTransferId) {
        prev.workbenchTransferId = wbTransferId;
        if (!prev.workbenchOriginalText) prev.workbenchOriginalText = trimmedText;
        store.byProject[pk] = prev;
      }
      store.pendingHandoff = {draftId: prev.draftId, projectKey: pk, projectId: prev.projectId};
      collabWriteHomeDraftStore(store);
      collabRecordWorkbenchTransfer({
        transferId: wbTransferId || prev.workbenchTransferId,
        projectKey: pk,
        projectId: prev.projectId,
        originalText: prev.workbenchOriginalText || trimmedText,
        draftId: prev.draftId,
        clientRequestId: prev.clientRequestId,
        status: 'staged',
      });
      return prev;
    }
    // Different new workbench demand on a project that already has an unsaved private draft:
    // back up the previous unsaved draft so the user's earlier revision is never silently lost.
    if (prev && !prev.isBackup && (String(prev.text || '').trim() || String(prev.title || '').trim())) {
      const backupKey = 'backup:' + pk + ':' + prev.draftId;
      store.byProject[backupKey] = {...prev, isBackup: true, backupForKey: pk};
    }
  }

  const preserveId = !!draft?.preserveDraftId;
  const draftId = (preserveId && (draft?.draftId || prev?.draftId))
    ? String(draft?.draftId || prev.draftId)
    : collabNewHomeDraftId();
  const clientRequestId = draft?.forceNewClientRequestId
    ? collabNewCreateRequestId()
    : String((preserveId && (draft?.clientRequestId || prev?.clientRequestId)) || draft?.clientRequestId || collabNewCreateRequestId());
  const nextContentRev = draft?.contentRev !== undefined
    ? Number(draft.contentRev)
    : (preserveId ? Number(prev?.contentRev || 0) + 1 : 1);
  const targetProjObj = projs.find(p => p.id === targetPid);
  const targetProjectName = draft?.targetProjectName !== undefined
    ? String(draft.targetProjectName).trim()
    : String(targetProjObj?.name || (preserveId && prev?.targetProjectId === targetPid ? prev?.targetProjectName : '') || '').trim();
  const now = new Date().toISOString();
  const entry = {
    draftId,
    clientRequestId,
    contentRev: nextContentRev,
    text: trimmedText,
    title: titleVal,
    titleCustomized: draft?.titleCustomized !== undefined ? !!draft.titleCustomized : !!(preserveId && prev?.titleCustomized),
    bodyCleared: bodyCleared && !trimmedText,
    projectId: storedPid,
    targetProjectId: targetPid,
    pendingRetargetProjectId: String(draft?.pendingRetargetProjectId || '').trim(),
    retargetActive: draft?.retargetActive !== undefined ? !!draft.retargetActive : !!(preserveId && prev?.retargetActive),
    explicitTargetCleared: draft?.explicitTargetCleared !== undefined ? !!draft.explicitTargetCleared : !!(preserveId && prev?.explicitTargetCleared),
    targetProjectName,
    hasSkippedAttachments: !!draft?.hasSkippedAttachments,
    sourceIssueId: String(draft?.sourceIssueId !== undefined ? draft.sourceIssueId : (preserveId ? (prev?.sourceIssueId || '') : '')).trim(),
    sourceIssueVersion: String(draft?.sourceIssueVersion !== undefined ? draft.sourceIssueVersion : (preserveId ? (prev?.sourceIssueVersion || '') : '')).trim(),
    assigneeUserId: Number(draft?.assigneeUserId !== undefined ? draft.assigneeUserId : (preserveId ? (prev?.assigneeUserId || 0) : 0)) || 0,
    workbenchTransferId: wbTransferId || (preserveId ? String(prev?.workbenchTransferId || '') : ''),
    workbenchOriginalText: draft?.fromWorkbench ? trimmedText : (preserveId ? String(prev?.workbenchOriginalText || '') : String(draft?.workbenchOriginalText || '')),
    isBackup: false,
    backupForKey: '',
    createdAt: String(draft?.createdAt || (preserveId ? prev?.createdAt : '') || now),
    updatedAt: now,
  };
  store.byProject[pk] = entry;
  if (!preserveId) {
    store.pendingHandoff = {draftId, projectKey: pk, projectId: storedPid};
  }
  collabWriteHomeDraftStore(store);
  if (draft?.fromWorkbench) {
    collabRecordWorkbenchTransfer({
      transferId: entry.workbenchTransferId,
      projectKey: pk,
      projectId: storedPid,
      originalText: trimmedText,
      draftId: entry.draftId,
      clientRequestId: entry.clientRequestId,
      status: 'staged',
    });
  }
  return entry;
}
function collabClearHomeDraft(projectId, expectedDraftId = '') {
  if (typeof sessionStorage === 'undefined') return;
  try {
    sessionStorage.removeItem(collabLegacyHomeDraftStorageKey());
    if (projectId === undefined) {
      const store = collabReadHomeDraftStore();
      const activePid = String(collabUI?.projectId || '').trim();
      if (activePid) {
        const pk = collabHomeDraftProjectKey(activePid);
        if (!expectedDraftId || store.byProject[pk]?.draftId === expectedDraftId) {
          delete store.byProject[pk];
          if (store.pendingHandoff?.projectKey === pk) store.pendingHandoff = null;
          collabWriteHomeDraftStore(store);
        }
        return;
      }
      sessionStorage.removeItem(collabHomeDraftStorageKey());
      return;
    }
    const store = collabReadHomeDraftStore();
    const pk = collabHomeDraftProjectKey(projectId);
    if (expectedDraftId && store.byProject[pk]?.draftId !== expectedDraftId) {
      return;
    }
    delete store.byProject[pk];
    if (store.pendingHandoff?.projectKey === pk && (!expectedDraftId || store.pendingHandoff?.draftId === expectedDraftId)) {
      store.pendingHandoff = null;
    }
    collabWriteHomeDraftStore(store);
  } catch (_) {}
}
if (typeof window !== 'undefined') {
  window.collabStageHomeDraft = collabStageHomeDraft;
  window.collabReadHomeDraft = collabReadHomeDraft;
  window.collabClearHomeDraft = collabClearHomeDraft;
  window.collabClearPendingHomeHandoff = collabClearPendingHomeHandoff;
}
try {
  const stored = JSON.parse(sessionStorage.getItem(collabDraftKey));
  for (const key of Object.keys(collabDrafts)) {
    if (stored?.[key] && typeof stored[key] === 'object') collabDrafts[key] = stored[key];
  }
  for (const [tid, draft] of Object.entries(collabDrafts.docDrafts)) {
    collabDrafts.docDrafts[tid] = collabNormalizeDocDraft(draft);
  }
} catch (_) { /* Storage may be blocked. Keep the in-memory drafts. */ }
const {docDrafts, commentDrafts, commentStance, followUps} = collabDrafts;
const collabHandoffs = new Map();
const collabPreservedReplyDrafts = new Map();
const collabQuestionInFlight = new Set();
const collabQuestionConfirmErrors = new Map();
const collabHydratedRejectedCmds = new Set();
const COLLAB_STALE_CONFIRM_CODES = new Set([
  'workspace_digest_mismatch',
  'business_tree_mismatch',
  'round_mismatch',
  'context_version_mismatch',
  'decision_revision_mismatch',
  'confirm_review_not_allowed',
  'confirm_review_missing_digest',
  'confirm_review_missing_tree',
  'question_stale',
  'question_already_replied',
  'question_closed',
  'run_cancelled',
]);

function collabFindRejectedConfirmDraft(q, d) {
  if (!q || String(q.status || 'open').trim() !== 'open') return null;
  const cmdId = String(q.commandId || '').trim();
  if (!cmdId) return null;
  const cmds = Array.isArray(d?.commands) ? d.commands : [];
  const cmd = cmds.find(c => c && c.id === cmdId && c.status === 'rejected');
  if (!cmd) return null;
  let replyAction = '';
  try {
    const parsed = cmd.metaJson ? JSON.parse(cmd.metaJson) : null;
    replyAction = String(parsed?.replyAction || '').trim();
  } catch (_) {}
  if (replyAction !== 'confirm_review_delivery') return null;
  const text = String(cmd.payloadMarkdown || q.reply || '').trim();
  const reason = String(cmd.rejectReason || '').trim();
  return {commandId: cmdId, text, reason};
}

function collabExtractReviewConfirmContext(d) {
  const topic = d?.topic || {};
  const topicActiveRound = Math.max(
    Number(topic.activeRound || 0),
    Number(d?.workSummary?.round || 0),
  );
  const topicContextVersion = Math.max(
    Number(topic.contextVersion || 0),
    Number(d?.workSummary?.contextVersion || 0),
  );
  const sheetRev = d?.sheet?.decisionRevision?.revisionNumber;
  const wsRev = d?.workSummary?.decisionRevision;
  let hasCurrentDecisionRevision = false;
  let currentDecisionRevision = 0;
  if (Number.isInteger(sheetRev) && sheetRev >= 0) {
    hasCurrentDecisionRevision = true;
    currentDecisionRevision = sheetRev;
  } else if (Number.isInteger(wsRev) && wsRev >= 0) {
    hasCurrentDecisionRevision = true;
    currentDecisionRevision = wsRev;
  }
  return {
    ...(topicActiveRound > 0 ? {topicActiveRound} : {}),
    ...(topicContextVersion > 0 ? {topicContextVersion} : {}),
    ...(hasCurrentDecisionRevision ? {currentDecisionRevision, hasCurrentDecisionRevision: true} : {}),
  };
}

function collabEvaluateAmbiguousReviewConfirm(q, dOrCtx) {
  if (!q || String(q.reason || '').trim() !== 'auto_review_ambiguous') {
    return {isAmbiguousReview: false, eligible: false, staleReason: '', snapshot: null};
  }
  const ctx = dOrCtx && ('topic' in dOrCtx || 'sheet' in dOrCtx || 'workSummary' in dOrCtx)
    ? collabExtractReviewConfirmContext(dOrCtx)
    : (dOrCtx || {});
  const status = String(q.status || 'open').trim();
  const round = Number.isInteger(q.round) && q.round > 0 ? q.round : 0;
  const contextVersion = Number.isInteger(q.contextVersion) && q.contextVersion > 0 ? q.contextVersion : 0;
  const hasDecisionRevision = q.hasDecisionRevision === true && Number.isInteger(q.decisionRevision) && q.decisionRevision >= 0;
  const decisionRevision = hasDecisionRevision ? q.decisionRevision : -1;
  const workspaceDigest = typeof q.workspaceDigest === 'string' ? q.workspaceDigest.trim() : '';
  const businessTreeSha = typeof q.businessTreeSha === 'string' ? q.businessTreeSha.trim() : '';
  const changedFiles = Array.isArray(q.changedFiles)
    ? q.changedFiles.map(f => String(f || '').trim()).filter(Boolean)
    : [];
  const hasAllBindings = Boolean(String(q.questionId || '').trim())
    && round > 0 && contextVersion > 0 && hasDecisionRevision
    && workspaceDigest.length > 0 && businessTreeSha.length > 0;
  const snapshot = hasAllBindings ? {
    questionId: String(q.questionId).trim(),
    round,
    contextVersion,
    decisionRevision,
    workspaceDigest,
    workspaceDigestShort: workspaceDigest.length > 12 ? workspaceDigest.slice(0, 12) : workspaceDigest,
    businessTreeSha,
    businessTreeShaShort: businessTreeSha.length > 12 ? businessTreeSha.slice(0, 12) : businessTreeSha,
    changedFiles,
  } : null;
  if (status !== 'open') {
    return {isAmbiguousReview: true, eligible: false, staleReason: '该阻塞问题已答复或已关闭，不能重复确认；请刷新查看最新进展。', snapshot};
  }
  if (!snapshot) {
    return {
      isAmbiguousReview: true,
      eligible: false,
      staleReason: '当前暂停记录缺少完整快照指纹、不可变树摘要或版本绑定，已禁止直接放行；请刷新或使用「答复并继续」重新审查。',
      snapshot: null,
    };
  }
  if (Number.isInteger(ctx.topicActiveRound) && ctx.topicActiveRound > 0 && ctx.topicActiveRound !== snapshot.round) {
    return {
      isAmbiguousReview: true,
      eligible: false,
      staleReason: `任务当前已处于第 ${ctx.topicActiveRound} 轮（本快照属于第 ${snapshot.round} 轮），旧确认已失效，请刷新核对最新状态。`,
      snapshot,
    };
  }
  if (Number.isInteger(ctx.topicContextVersion) && ctx.topicContextVersion > 0 && ctx.topicContextVersion !== snapshot.contextVersion) {
    return {
      isAmbiguousReview: true,
      eligible: false,
      staleReason: `议题上下文已更新至 v${ctx.topicContextVersion}（本快照基于 v${snapshot.contextVersion}），旧确认已失效，请刷新后重新核验。`,
      snapshot,
    };
  }
  if (ctx.hasCurrentDecisionRevision && Number.isInteger(ctx.currentDecisionRevision) && ctx.currentDecisionRevision >= 0 && ctx.currentDecisionRevision !== snapshot.decisionRevision) {
    return {
      isAmbiguousReview: true,
      eligible: false,
      staleReason: `议题正式决议已更新至 R${ctx.currentDecisionRevision}（本快照基于 R${snapshot.decisionRevision}），旧确认已失效，请刷新后重新核验。`,
      snapshot,
    };
  }
  return {isAmbiguousReview: true, eligible: true, staleReason: '', snapshot};
}

function collabBuildNormalQuestionReplyPayload(replyText, requestId) {
  const reply = String(replyText || '').trim();
  const reqId = String(requestId || '').trim();
  if (!reply || !reqId) return null;
  return {reply, requestId: reqId};
}

function collabBuildConfirmReviewDeliveryPayload(q, dOrCtx, replyText, requestId) {
  const reply = String(replyText || '').trim();
  const reqId = String(requestId || '').trim();
  if (!reply || !reqId) return null;
  const evalState = collabEvaluateAmbiguousReviewConfirm(q, dOrCtx);
  if (!evalState.eligible || !evalState.snapshot) return null;
  return {
    reply,
    requestId: reqId,
    action: 'confirm_review_delivery',
    round: evalState.snapshot.round,
    contextVersion: evalState.snapshot.contextVersion,
    decisionRevision: evalState.snapshot.decisionRevision,
    workspaceDigest: evalState.snapshot.workspaceDigest,
    businessTreeSha: evalState.snapshot.businessTreeSha,
  };
}

function collabIsReviewConfirmStaleError(err) {
  if (!err || typeof err !== 'object') return false;
  if (typeof err.code === 'string' && COLLAB_STALE_CONFIRM_CODES.has(err.code)) return true;
  if (err.status === 409) return true;
  return false;
}
function collabPersist() {
  try { sessionStorage.setItem(collabDraftKey, JSON.stringify(collabDrafts)); }
  catch (_) {
    if (!collabUI.storageWarning) toast('草稿仅保存在当前页面，刷新前请先保存');
    collabUI.storageWarning = true;
  }
}
function collabDirty(fields, base) {
  return Object.entries(fields || {}).some(([key, value]) => collabFieldDiffers(key, value, base));
}
function collabUpdateFollowButton(t) {
  const form = typeof $ === 'function' ? $('#ctFollow') : null;
  const btn = form?.querySelector?.('button');
  if (!btn || !t) return;
  btn.textContent = collabDirty(docDrafts[t.id], t) ? '保存文档并提交返修' : '提交修改要求';
}
function collabIndicators(t) {
  const label = '有未保存草稿';
  $('#ctSaveState').textContent = collabDirty(docDrafts[t.id], t) ? label : '';
  $('#ctCommentState').textContent = collabDirty(commentDrafts[t.id], {kind:'comment', commitSha:t.headCommitSha}) ||
    commentStance[t.id] || followUps[t.id]?.text ? label : '';
  collabUpdateFollowButton(t);
}
function collabBindDrafts(t, doc, entry) {
  const id = t.id;
  for (const [form, fields] of [[doc, docDrafts[id]], [entry, commentDrafts[id]]]) {
    for (const [key, value] of Object.entries(fields || {})) {
      if (form.elements[key]) {
        form.elements[key].value = form === doc ? collabFormatFieldValue(key, value) : value;
      }
    }
  }
  entry.elements.stance.value = commentStance[id] || '';
  doc._composing = false;
  doc.oncompositionstart = () => { doc._composing = true; };
  doc.oncompositionend = () => { doc._composing = false; };
  doc.oninput = doc.onchange = () => {
    const prev = docDrafts[id];
    const raw = {
      ...Object.fromEntries(new FormData(doc)),
      expectedUpdatedAt: prev?.expectedUpdatedAt || t.updatedAt,
      baseDocMarkdown: prev?.baseDocMarkdown ?? String(t.docMarkdown ?? ''),
      baseFields: prev?.baseFields ? {...prev.baseFields} : collabSnapshotBaseFields(t),
    };
    const cv = prev?.expectedContextVersion || t.contextVersion || 0;
    if (cv > 0) raw.expectedContextVersion = cv;
    const rc = collabUI.detail?.topic?.id === id ? collabUI.detail?.remoteConflict : null;
    if (rc) {
      raw.editedAfterConflict = true;
      raw.conflictSeenVersion = Number(rc.contextVersion || 0);
      if (prev?.fieldChoices && typeof prev.fieldChoices === 'object') raw.fieldChoices = {...prev.fieldChoices};
    } else if (prev?.editedAfterConflict) {
      raw.editedAfterConflict = true;
      raw.conflictSeenVersion = Number(prev.conflictSeenVersion || 0);
    }
    docDrafts[id] = collabNormalizeDocDraft(raw);
    collabPersist(); collabIndicators(t);
    if (rc) collabRenderConflictPanel(t);
  };
  entry.oninput = entry.onchange = () => {
    const {stance, ...fields} = Object.fromEntries(new FormData(entry));
    commentDrafts[id] = fields;
    commentStance[id] = stance;
    collabPersist(); collabIndicators(t);
  };
  if (docDrafts[id]) {
    if (!collabDirty(docDrafts[id], t)) {
      delete docDrafts[id];
      collabPersist();
      if (collabUI.detail?.topic?.id === id) collabUI.detail.remoteConflict = null;
    } else if (collabDraftIsStale(docDrafts[id], t)) {
      if (!collabHasSubstantiveRemoteChange(docDrafts[id], t)) {
        collabRebaseStatusOnlyDraft(docDrafts[id], t, doc);
        collabPersist();
        if (collabUI.detail?.topic?.id === id) collabUI.detail.remoteConflict = null;
      } else {
        if (collabUI.detail?.topic?.id === id) collabUI.detail.remoteConflict = collabNormalizeTopicSnapshot(t);
        docDrafts[id].conflictSeenVersion = Number(t.contextVersion || 0);
        collabPersist();
        const syncEl = typeof $ === 'function' ? $('#ctSync') : null;
        if (syncEl) syncEl.textContent = `文档已被 ${t.updatedBy || '其他协作者'} 更新，请先核对后再保存或启动`;
      }
    }
  }
  collabIndicators(t);
}
function collabDraftPayload(draft) {
  const payload = collabNormalizeDocDraft(draft) || {};
  delete payload.baseDocMarkdown;
  delete payload.baseFields;
  delete payload.fieldChoices;
  delete payload.editedAfterConflict;
  delete payload.conflictSeenVersion;
  return payload;
}
function collabDraftIsStale(draft, serverTopic) {
  if (!draft || !serverTopic || !collabDirty(draft, serverTopic)) return false;
  const dcv = Number(draft.expectedContextVersion || 0);
  const scv = Number(serverTopic.contextVersion || 0);
  if (dcv > 0 && scv > 0 && dcv !== scv) return true;
  if (draft.expectedUpdatedAt && serverTopic.updatedAt) {
    const dt = Date.parse(draft.expectedUpdatedAt);
    const st = Date.parse(serverTopic.updatedAt);
    if (Number.isFinite(dt) && Number.isFinite(st)) {
      if (Math.trunc(dt) !== Math.trunc(st)) return true;
    } else if (String(draft.expectedUpdatedAt) !== String(serverTopic.updatedAt)) {
      return true;
    }
  }
  return false;
}
function collabHasSubstantiveRemoteChange(draft, remote) {
  if (!draft || !remote) return false;
  const norm = collabNormalizeTopicSnapshot(remote);
  const dcv = Number(draft.expectedContextVersion || 0);
  const rcv = Number(norm.contextVersion || 0);
  if (dcv > 0 && rcv > 0 && dcv !== rcv) return true;
  if (!draft.baseFields || typeof draft.baseFields !== 'object') return true;
  for (const field of collabDocFields) {
    if (field === 'status') continue;
    if (!collabIsFullTopicSnapshot(remote) && !Object.prototype.hasOwnProperty.call(remote, field)) continue;
    const b = collabDraftBaseField(draft, field);
    if (b === null) return true;
    const r = collabFormatFieldValue(field, norm[field]);
    if (b !== r) return true;
  }
  return false;
}
function collabRebaseStatusOnlyDraft(draft, remote, docForm) {
  if (!draft || !remote) return;
  const norm = collabNormalizeTopicSnapshot(remote);
  const prevBaseStatus = collabDraftBaseField(draft, 'status');
  if (norm.updatedAt) draft.expectedUpdatedAt = norm.updatedAt;
  if (Number(norm.contextVersion || 0) > 0) draft.expectedContextVersion = Number(norm.contextVersion);
  if (norm.status && Object.prototype.hasOwnProperty.call(draft, 'status') && prevBaseStatus !== null && String(draft.status) === prevBaseStatus) {
    draft.status = norm.status;
    if (docForm?.elements?.status) docForm.elements.status.value = norm.status;
  }
  if (collabIsFullTopicSnapshot(remote)) {
    draft.baseFields = collabSnapshotBaseFields(norm);
    draft.baseDocMarkdown = String(norm.docMarkdown ?? '');
  } else if (draft.baseFields && norm.status) {
    draft.baseFields = {...draft.baseFields, status: collabFormatFieldValue('status', norm.status)};
  }
}
function collabComputeFieldMerge(draft, remote) {
  const resolved = {};
  const conflicts = [];
  if (!draft || !remote) return {resolved, conflicts};
  const normRemote = collabNormalizeTopicSnapshot(remote);
  for (const field of collabDocFields) {
    if (!Object.prototype.hasOwnProperty.call(draft, field)) continue;
    const r = collabFormatFieldValue(field, normRemote[field]);
    const l = collabFormatFieldValue(field, draft[field]);
    const b = collabDraftBaseField(draft, field);
    if (r === l) { resolved[field] = l; continue; }
    if (b !== null) {
      if (b === r) { resolved[field] = l; continue; }
      if (b === l) { resolved[field] = r; continue; }
    }
    if (field === 'docMarkdown') {
      const m = collabMergeTexts(b, r, l);
      resolved[field] = m.text;
      if (!m.clean) resolved._docMarkdownClean = false;
      continue;
    }
    conflicts.push({field, label: collabFieldLabels[field] || field, base: b ?? '', remote: r, local: l});
  }
  return {resolved, conflicts};
}
function collabDocIncludesRemote(draft, remote) {
  if (!draft || !remote) return false;
  if (!Object.prototype.hasOwnProperty.call(draft, 'docMarkdown')) return true;
  if (!collabFieldDiffers('docMarkdown', draft.docMarkdown, remote)) return true;
  const norm = s => String(s ?? '').trim().replace(/\s+/g, ' ');
  const b = collabDraftBaseField(draft, 'docMarkdown');
  const r = collabFormatFieldValue('docMarkdown', remote.docMarkdown);
  const l = collabFormatFieldValue('docMarkdown', draft.docMarkdown);
  if (b !== null && b === r) return true;
  const dNorm = norm(l);
  const rNorm = norm(r);
  if (!rNorm) {
    return !(b !== null && b !== '' && l === b);
  }
  if (dNorm.includes(rNorm)) return true;
  if (b !== null && b && r.startsWith(b)) {
    const added = norm(r.slice(b.length));
    if (added && dNorm.includes(added)) return true;
  }
  return false;
}
function collabAllowedFieldChoices(conflict) {
  if (!conflict) return [];
  const opts = ['local', 'remote'];
  if (conflict.field === 'acceptanceCriteria' && String(conflict.local ?? '').trim() !== '' && String(conflict.remote ?? '').trim() !== '') {
    opts.push('both');
  }
  return opts;
}
function collabFieldChoiceFingerprint(conflict) {
  if (!conflict) return '';
  return JSON.stringify([
    String(conflict.base ?? ''),
    String(conflict.remote ?? ''),
    String(conflict.local ?? ''),
    collabAllowedFieldChoices(conflict),
  ]);
}
function collabReadValidFieldChoice(draft, conflict) {
  const entry = draft?.fieldChoices?.[conflict?.field];
  if (!entry || typeof entry !== 'object') return '';
  const val = String(entry.value || '');
  if (!collabAllowedFieldChoices(conflict).includes(val)) return '';
  return entry.fp === collabFieldChoiceFingerprint(conflict) ? val : '';
}
function collabFocusConflictPanel(missing) {
  const panel = typeof $ === 'function' ? $('#ctConflictPanel') : null;
  if (!panel) return;
  const firstField = missing?.[0]?.field;
  const target = (firstField && panel.querySelector?.(`[data-conflict-field="${firstField}"]`)) || panel;
  target.scrollIntoView?.();
}
function collabMergedIncludesRemote(draft, remote) {
  if (!draft || !remote) return false;
  const normRemote = collabNormalizeTopicSnapshot(remote);
  for (const field of collabDocFields) {
    if (!Object.prototype.hasOwnProperty.call(draft, field)) continue;
    if (!collabFieldDiffers(field, draft[field], normRemote)) continue;
    if (field !== 'docMarkdown') {
      const b = collabDraftBaseField(draft, field);
      const r = collabFormatFieldValue(field, normRemote[field]);
      if (b !== null && b === r) continue;
      const l = collabFormatFieldValue(field, draft[field]);
      if (collabReadValidFieldChoice(draft, {field, base: b ?? '', remote: r, local: l})) continue;
      return false;
    }
    if (!collabDocIncludesRemote(draft, normRemote)) return false;
  }
  return true;
}
function collabResolveConflictForSave(id, curTopic, curRemote, {autoMergeDoc = false, requireDocEditedAfterConflict = false, dryRun = false} = {}) {
  if (!dryRun && curTopic) collabFlushDocMarkdown(curTopic);
  const draft = id ? docDrafts[id] : null;
  if (!draft || !curRemote) return {ok: true, changed: false, clean: true, missing: []};
  const normRemote = collabNormalizeTopicSnapshot(curRemote);
  if (!collabDirty(draft, normRemote)) {
    if (!dryRun) {
      collabRebaseDraftToRemote(id, normRemote, curTopic);
      delete docDrafts[id];
      collabPersist();
    }
    return {ok: true, changed: false, clean: true, missing: []};
  }
  const liveMerge = collabComputeFieldMerge(draft, normRemote);
  const panel = typeof $ === 'function' ? $('#ctConflictPanel') : null;
  const chosenValues = {};
  const missing = [];
  for (const c of liveMerge.conflicts) {
    const fp = collabFieldChoiceFingerprint(c);
    const allowed = collabAllowedFieldChoices(c);
    let pick = collabReadValidFieldChoice(draft, c);
    if (!pick && typeof panel?.querySelector === 'function') {
      const checkedEl = panel.querySelector(`input[name="ctConflictField_${c.field}"]:checked`);
      const domVal = checkedEl?.value || '';
      const domFp = checkedEl?.dataset?.fp ?? checkedEl?.getAttribute?.('data-fp') ?? '';
      if (domVal && domFp === fp && allowed.includes(domVal)) pick = domVal;
    }
    if (pick === 'local') chosenValues[c.field] = c.local;
    else if (pick === 'remote') chosenValues[c.field] = c.remote;
    else if (pick === 'both' && allowed.includes('both')) chosenValues[c.field] = collabMergeTexts(c.base, c.remote, c.local).text;
    else missing.push(c);
  }
  let keepManualDoc = false;
  if (!autoMergeDoc && Object.prototype.hasOwnProperty.call(draft, 'docMarkdown')) {
    const bDoc = collabDraftBaseField(draft, 'docMarkdown');
    const rDoc = collabFormatFieldValue('docMarkdown', normRemote.docMarkdown);
    const lDoc = collabFormatFieldValue('docMarkdown', draft.docMarkdown);
    const docDiverged = rDoc !== lDoc && !(bDoc !== null && (bDoc === rDoc || bDoc === lDoc));
    if (docDiverged) {
      if ((requireDocEditedAfterConflict && !draft.editedAfterConflict) || !collabDocIncludesRemote(draft, normRemote)) {
        return {ok: false, reason: 'doc_unmerged', missing};
      }
      keepManualDoc = true;
    }
  }
  if (missing.length > 0) {
    return {ok: false, reason: 'missing_field_choice', missing};
  }
  const clean = liveMerge.resolved._docMarkdownClean !== false;
  if (dryRun) return {ok: true, changed: true, clean, missing: []};
  const docForm = typeof $ === 'function' ? $('#ctDoc') : null;
  const finalValues = {...liveMerge.resolved, ...chosenValues};
  if (keepManualDoc) finalValues.docMarkdown = collabFormatFieldValue('docMarkdown', draft.docMarkdown);
  for (const [field, val] of Object.entries(finalValues)) {
    if (field === '_docMarkdownClean') continue;
    draft[field] = val;
    if (field === 'docMarkdown' && typeof $ === 'function' && $('#ctMarkdown')) $('#ctMarkdown').value = val;
    if (docForm?.elements?.[field]) docForm.elements[field].value = collabFormatFieldValue(field, val);
  }
  collabRebaseDraftToRemote(id, normRemote, curTopic);
  return {ok: true, changed: true, clean, missing: []};
}
function collabConflictBlockMessage(res, actionLabel) {
  if (res?.reason === 'missing_field_choice' && res.missing?.length) {
    return `请先为「${res.missing.map(c => c.label).join('、')}」选择保留方案后再${actionLabel}`;
  }
  return `文档已被其他协作者更新，已保留你的本地草稿且未${actionLabel}，请先在上方冲突面板核对并合并后再重试`;
}
function collabMergeTexts(baseText, remoteText, localText) {
  const hasBase = baseText !== null && baseText !== undefined;
  const b = hasBase ? String(baseText) : '', r = String(remoteText ?? ''), l = String(localText ?? '');
  if (r === l) return {text: l, clean: true};
  if (hasBase && b === r) return {text: l, clean: true};
  if (hasBase && b === l) return {text: r, clean: true};
  if (!r) return {text: l, clean: true};
  if (!l || r.includes(l)) return {text: r, clean: true};
  if (l.includes(r)) return {text: l, clean: true};
  if (b && r.startsWith(b) && l.startsWith(b)) {
    return {text: r + l.slice(b.length), clean: true};
  }
  let lcp = 0;
  const lim = Math.min(r.length, l.length);
  while (lcp < lim && r[lcp] === l[lcp]) lcp++;
  if (lcp > 0 && lcp >= lim * 0.5 && /[\s。！？.!?,，；;:\n]$/.test(r.slice(0, lcp))) {
    return {text: r + l.slice(lcp), clean: true};
  }
  return {text: `${r}\n\n${l}`, clean: false};
}
function collabRebaseDraftToRemote(id, remote, t) {
  if (!id || !remote) return;
  const normRemote = collabNormalizeTopicSnapshot(remote);
  const draft = docDrafts[id];
  if (draft) {
    draft.expectedUpdatedAt = normRemote.updatedAt;
    if (Number(normRemote.contextVersion || 0) > 0) draft.expectedContextVersion = Number(normRemote.contextVersion);
    draft.baseDocMarkdown = String(normRemote.docMarkdown ?? '');
    draft.baseFields = collabSnapshotBaseFields(normRemote);
    delete draft.fieldChoices;
    delete draft.editedAfterConflict;
    delete draft.conflictSeenVersion;
    docDrafts[id] = collabNormalizeDocDraft(draft);
  }
  if (t && t.id === id) collabApplyTopicSnapshot(t, normRemote);
  if (collabUI.detail?.topic?.id === id) {
    collabApplyTopicSnapshot(collabUI.detail.topic, normRemote);
    collabUI.detail.remoteConflict = null;
  }
  collabPersist();
  const syncEl = typeof $ === 'function' ? $('#ctSync') : null;
  if (syncEl) syncEl.textContent = '';
  const panel = typeof $ === 'function' ? $('#ctConflictPanel') : null;
  if (panel) { panel.hidden = true; panel.innerHTML = ''; panel._conflictStructKey = ''; }
}
function collabRenderConflictPanel(t) {
  const panel = typeof $ === 'function' ? $('#ctConflictPanel') : null;
  if (!panel) return;
  const id = t?.id;
  const remote = id && collabUI.detail?.topic?.id === id ? collabUI.detail?.remoteConflict : null;
  const draft = id ? docDrafts[id] : null;
  if (!remote || !draft || !collabDirty(draft, remote)) {
    if (!panel.hidden || panel.innerHTML) { panel.hidden = true; panel.innerHTML = ''; }
    panel._conflictStructKey = '';
    return;
  }
  const esc = escapeHTML;
  const baseVer = Number(draft.expectedContextVersion || 1);
  const remVer = Number(remote.contextVersion || baseVer + 1);
  const who = remote.updatedBy || '其他协作者';
  const remDoc = String(remote.docMarkdown ?? '');
  const locDoc = String(draft.docMarkdown ?? '');
  const merge = collabComputeFieldMerge(draft, remote);
  const invalidatedFields = new Set();
  if (draft.fieldChoices && typeof draft.fieldChoices === 'object') {
    const byField = new Map(merge.conflicts.map(c => [c.field, c]));
    let pruned = false;
    const nextChoices = {};
    for (const [f, entry] of Object.entries(draft.fieldChoices)) {
      const c = byField.get(f);
      if (c && collabReadValidFieldChoice(draft, c)) {
        nextChoices[f] = entry;
      } else {
        if (c && entry) invalidatedFields.add(f);
        pruned = true;
      }
    }
    if (pruned) {
      if (Object.keys(nextChoices).length) draft.fieldChoices = nextChoices;
      else delete draft.fieldChoices;
      collabPersist();
    }
  }
  const extraDiffs = [];
  for (const field of collabDocFields) {
    if (field === 'docMarkdown' || !Object.prototype.hasOwnProperty.call(draft, field)) continue;
    if (!collabFieldDiffers(field, draft[field], remote)) continue;
    const lbl = collabFieldLabels[field] || field;
    const b = collabDraftBaseField(draft, field);
    const r = collabFormatFieldValue(field, remote[field]);
    const l = collabFormatFieldValue(field, draft[field]);
    if (b !== null && b === r) {
      extraDiffs.push(`${lbl}：仅本地修改（合并时将保留「${l || '空'}」）`);
    } else if (b !== null && b === l) {
      extraDiffs.push(`${lbl}：远端已更新为「${r || '空'}」（合并时将采纳）`);
    } else {
      extraDiffs.push(`${lbl}（远端）：${r || '（空）'}`);
    }
  }
  const headingText = `并发更新冲突：你的草稿基于 v${baseVer}，${who} 已保存至 v${remVer}`;
  const extraText = extraDiffs.join(' · ');
  // Exclude locDoc and local-only field values so blur/change/input never detach buttons mid-click.
  const structKey = JSON.stringify([id, baseVer, remVer, who, remDoc, merge.conflicts.map(c => [c.field, c.remote, c.base, collabAllowedFieldChoices(c)])]);
  if (panel._conflictStructKey === structKey && panel.querySelector?.('#ctConflictMergeSave')) {
    panel.hidden = false;
    const hEl = panel.querySelector('#ctConflictHeading');
    if (hEl) hEl.textContent = headingText;
    const lEl = panel.querySelector('#ctConflictLocal');
    if (lEl) lEl.textContent = locDoc;
    const eEl = panel.querySelector('#ctConflictExtra');
    if (eEl) { eEl.hidden = !extraText; eEl.textContent = extraText; }
    for (const c of merge.conflicts) {
      const fl = panel.querySelector(`#ctConflictFieldLocal_${c.field}`);
      if (fl) fl.textContent = c.local || '（空）';
      const fp = collabFieldChoiceFingerprint(c);
      const valid = collabReadValidFieldChoice(draft, c);
      panel.querySelectorAll?.('input[type="radio"]')?.forEach(radio => {
        if (radio.name !== `ctConflictField_${c.field}`) return;
        const curFp = radio.dataset?.fp ?? radio.getAttribute?.('data-fp') ?? '';
        if (curFp !== fp) {
          radio.checked = radio.value === valid;
          if (radio.dataset) radio.dataset.fp = fp;
          radio.setAttribute?.('data-fp', fp);
        }
      });
      if (invalidatedFields.has(c.field)) {
        const noteEl = panel.querySelector?.(`#ctConflictFieldNote_${c.field}`);
        if (noteEl) noteEl.textContent = '（内容已更新，请重新选择）';
      }
    }
    return;
  }
  const fieldChoicesHTML = merge.conflicts.map(c => {
    const chosen = collabReadValidFieldChoice(draft, c);
    const allowed = collabAllowedFieldChoices(c);
    const canBoth = allowed.includes('both');
    const fp = collabFieldChoiceFingerprint(c);
    const fpAttr = ` data-fp="${esc(fp)}"`;
    const cid = esc(c.field);
    const note = invalidatedFields.has(c.field) ? '（内容已更新，请重新选择）' : '';
    return `<div class="ct-conflict-field" data-conflict-field="${cid}" style="margin:6px 0;padding:6px 8px;border:1px solid var(--border,rgba(128,128,128,.25));border-radius:6px">
      <div class="ct-muted" style="margin-bottom:4px">双方同时修改了「${esc(c.label)}」，请选择保留方案：<span id="ctConflictFieldNote_${cid}">${esc(note)}</span></div>
      <label style="display:block"><input type="radio" name="ctConflictField_${cid}" value="local"${fpAttr}${chosen === 'local' ? ' checked' : ''}> 保留我的：<span id="ctConflictFieldLocal_${cid}">${esc(c.local || '（空）')}</span></label>
      <label style="display:block"><input type="radio" name="ctConflictField_${cid}" value="remote"${fpAttr}${chosen === 'remote' ? ' checked' : ''}> 采用远端：<span id="ctConflictFieldRemote_${cid}">${esc(c.remote || '（空）')}</span></label>
      ${canBoth ? `<label style="display:block"><input type="radio" name="ctConflictField_${cid}" value="both"${fpAttr}${chosen === 'both' ? ' checked' : ''}> 同时保留双方</label>` : ''}
    </div>`;
  }).join('');
  panel._conflictStructKey = structKey;
  panel.hidden = false;
  panel.innerHTML = `<div class="ct-card ct-device-card" role="region" aria-label="并发更新冲突核对">
    <strong id="ctConflictHeading">${esc(headingText)}</strong>
    <p class="ct-muted">系统已保留你的本地草稿，不会静默覆盖。请核对下方远端最新版本后选择合并方式，或在编辑器中同时保留双方内容后点击「保存文档」。</p>
    <p id="ctConflictExtra" class="ct-muted" ${extraText ? '' : 'hidden'}>${esc(extraText)}</p>
    <div id="ctConflictFields" ${fieldChoicesHTML ? '' : 'hidden'}>${fieldChoicesHTML}</div>
    <div style="display:grid;grid-template-columns:repeat(auto-fit,minmax(220px,1fr));gap:8px;margin:8px 0">
      <div><div class="ct-muted" style="margin-bottom:4px">远端最新版本（v${esc(String(remVer))} · ${esc(who)}）</div><pre id="ctConflictRemote" style="white-space:pre-wrap;margin:0;padding:8px;border:1px solid var(--border,rgba(128,128,128,.25));border-radius:6px;max-height:160px;overflow:auto">${esc(remDoc)}</pre></div>
      <div><div class="ct-muted" style="margin-bottom:4px">你的当前草稿（基于 v${esc(String(baseVer))}）</div><pre id="ctConflictLocal" style="white-space:pre-wrap;margin:0;padding:8px;border:1px solid var(--border,rgba(128,128,128,.25));border-radius:6px;max-height:160px;overflow:auto">${esc(locDoc)}</pre></div>
    </div>
    <div class="ct-card-actions">
      <button type="button" class="ct-btn-primary" id="ctConflictMergeSave">合并并保存</button>
      <button type="button" id="ctConflictUseMine">以当前内容基于 v${esc(String(remVer))} 继续</button>
      <button type="button" id="ctConflictUseRemote">放弃草稿采用远端 v${esc(String(remVer))}</button>
    </div>
  </div>`;
  panel.querySelectorAll?.('input[type="radio"]')?.forEach(radio => {
    radio.onchange = () => {
      const m = String(radio.name || '').match(/^ctConflictField_(.+)$/);
      const curDraft = docDrafts[id];
      const curRemote = collabUI.detail?.topic?.id === id ? collabUI.detail?.remoteConflict : null;
      if (!m || !curDraft || !curRemote) return;
      const field = m[1];
      const c = collabComputeFieldMerge(curDraft, curRemote).conflicts.find(x => x.field === field);
      if (!c) return;
      const val = String(radio.value || '');
      if (!collabAllowedFieldChoices(c).includes(val)) return;
      const fp = collabFieldChoiceFingerprint(c);
      if (radio.dataset) radio.dataset.fp = fp;
      radio.setAttribute?.('data-fp', fp);
      curDraft.fieldChoices = {...(curDraft.fieldChoices || {}), [field]: {value: val, fp}};
      collabPersist();
      const noteEl = panel.querySelector?.(`#ctConflictFieldNote_${field}`);
      if (noteEl) noteEl.textContent = '';
    };
  });
  const mergeBtn = panel.querySelector?.('#ctConflictMergeSave');
  if (mergeBtn) mergeBtn.onclick = collabAction(async () => {
    if (mergeBtn.disabled) return;
    const curTopic = collabUI.detail?.topic?.id === id ? collabUI.detail.topic : t;
    const curRemote = collabUI.detail?.topic?.id === id ? collabUI.detail.remoteConflict : null;
    if (!curRemote) return;
    mergeBtn.disabled = true;
    try {
      const res = collabResolveConflictForSave(id, curTopic, curRemote, {autoMergeDoc: true});
      if (!res.ok) {
        collabFocusConflictPanel(res.missing);
        toast(collabConflictBlockMessage(res, '合并保存'));
        return;
      }
      await collabSave(curTopic);
      if (docDrafts[id] && !collabDirty(docDrafts[id], curTopic)) {
        delete docDrafts[id];
        collabPersist();
      }
      if (collabUI.detail?.topic?.id === id) {
        collabRender();
        if (!docDrafts[id]) $('#ctSaveState').textContent = '已保存';
      }
      toast(res.clean ? '已合并双方修改并保存' : '已将双方内容合并并保存，请确认顺序与细节');
    } catch (err) {
      if (err?.code === 'topic_conflict' || err?.status === 409) {
        if (err?.body?.current && collabUI.detail?.topic?.id === id) collabSyncServerTopic(collabUI.detail, err.body.current);
        await collabRefreshCards(id);
        collabRenderConflictPanel(curTopic);
      }
      throw err;
    } finally {
      mergeBtn.disabled = false;
    }
  });
  const mineBtn = panel.querySelector?.('#ctConflictUseMine');
  if (mineBtn) mineBtn.onclick = () => {
    const curTopic = collabUI.detail?.topic?.id === id ? collabUI.detail.topic : t;
    const curRemote = collabUI.detail?.topic?.id === id ? collabUI.detail.remoteConflict : null;
    if (!curRemote) return;
    const ver = Number(curRemote.contextVersion || remVer);
    collabFlushDocMarkdown(curTopic);
    collabRebaseDraftToRemote(id, curRemote, curTopic);
    collabIndicators(curTopic);
    toast(`已确认 v${ver}，现在可点击「保存文档」或「接手并开始」`);
  };
  const remoteBtn = panel.querySelector?.('#ctConflictUseRemote');
  if (remoteBtn) remoteBtn.onclick = () => {
    const curTopic = collabUI.detail?.topic?.id === id ? collabUI.detail.topic : t;
    const curRemote = collabUI.detail?.topic?.id === id ? collabUI.detail.remoteConflict : null;
    if (!curRemote) return;
    const ver = Number(curRemote.contextVersion || remVer);
    const normRemote = collabNormalizeTopicSnapshot(curRemote);
    delete docDrafts[id];
    collabPersist();
    collabApplyTopicSnapshot(curTopic, normRemote);
    if (collabUI.detail?.topic?.id === id) {
      collabApplyTopicSnapshot(collabUI.detail.topic, normRemote);
      collabUI.detail.remoteConflict = null;
    }
    panel._conflictStructKey = '';
    collabRender();
    toast(`已放弃本地草稿并载入远端 v${ver}`);
  };
}
function collabFlushDocMarkdown(t) {
  const id = t?.id, doc = typeof $ === 'function' ? $('#ctDoc') : null;
  if (!id || !doc?.elements) return;
  const flushFields = ['docMarkdown', 'title', 'acceptanceCriteria', 'verifyCmd'];
  let changed = false;
  for (const field of flushFields) {
    const el = doc.elements[field];
    if (!el || el.value === undefined) continue;
    const live = String(el.value);
    if (docDrafts[id]) {
      // Keep live !== '' guard so unhydrated empty mock DOM inputs do not overwrite drafts;
      // explicit user clears in real browsers are recorded immediately by doc.oninput/onchange.
      if (live !== '' && String(docDrafts[id][field] ?? '') !== live) {
        docDrafts[id][field] = live;
        changed = true;
      }
    } else if (field === 'docMarkdown' || live !== '') {
      if (live !== String(t[field] ?? '')) {
        const raw = {
          expectedUpdatedAt: t.updatedAt,
          baseDocMarkdown: String(t.docMarkdown ?? ''),
          baseFields: collabSnapshotBaseFields(t),
          [field]: live,
        };
        if ((t.contextVersion || 0) > 0) raw.expectedContextVersion = t.contextVersion;
        docDrafts[id] = collabNormalizeDocDraft(raw);
        changed = true;
      }
    }
  }
  if (changed) collabPersist();
}
async function collabSaveBeforeAccept(d, {actionLabel = '启动执行', retryLabel = '接手并开始'} = {}) {
  const t = d?.topic;
  if (!t) return false;
  const doc = typeof $ === 'function' ? $('#ctDoc') : null;
  if (doc && typeof doc.checkValidity === 'function' && !doc.checkValidity()) {
    $('[data-center-tab="doc"]')?.click?.();
    doc.reportValidity?.();
    return false;
  }
  collabFlushDocMarkdown(t);
  if (collabUI.detail?.remoteConflict) {
    const rc = collabUI.detail.remoteConflict;
    const res = collabResolveConflictForSave(t.id, t, rc, {autoMergeDoc: false, requireDocEditedAfterConflict: true});
    if (!res.ok) {
      collabRenderConflictPanel(t);
      collabFocusConflictPanel(res.missing);
      toast(collabConflictBlockMessage(res, actionLabel));
      return false;
    }
  }
  try {
    await collabSave(t);
  } catch (err) {
    if (err?.code === 'topic_conflict' || err?.status === 409) {
      if (err?.body?.current && collabUI.detail?.topic?.id === t.id) collabSyncServerTopic(collabUI.detail, err.body.current);
      await collabRefreshCards(t.id);
      collabRenderConflictPanel(t);
      toast(`文档已被其他协作者更新，已保留你的本地草稿且未${actionLabel}，请核对后重试`);
      return false;
    }
    throw err;
  }
  if (collabUI.detail?.topic !== t) return false;
  if (typeof $('#ctSaveState') === 'object' && $('#ctSaveState')) collabIndicators(t);
  if (collabDirty(docDrafts[t.id], t)) {
    toast(`保存期间文档有新修改，已保留草稿，请再次点击${retryLabel}`);
    return false;
  }
  if (collabUI.detail?.remoteConflict) {
    toast(`文档已被其他协作者更新，已保留你的本地草稿且未${actionLabel}，请核对后重试`);
    return false;
  }
  return true;
}
async function collabSave(t) {
  const draft = docDrafts[t.id];
  if (!draft || !collabDirty(draft, t)) return;
  const payload = collabDraftPayload(draft);
  let saved;
  collabBumpRefresh();
  try {
    saved = await api(collabURL(t.id), {method:'PATCH', body:JSON.stringify(payload)});
  } catch (err) {
    const friendly = new Error(collabFriendlyError(err, '保存失败，请检查输入后重试，已保留你的正文草稿'));
    friendly.code = err?.code || '';
    friendly.status = err?.status || 0;
    friendly.body = err?.body;
    throw friendly;
  }
  const normSaved = collabNormalizeTopicSnapshot(saved);
  // A later keystroke belongs to the next save, even if this topic is no longer visible.
  if (docDrafts[t.id] === draft) delete docDrafts[t.id];
  else if (docDrafts[t.id]) {
    docDrafts[t.id].expectedUpdatedAt = normSaved.updatedAt;
    if (normSaved.contextVersion > 0) docDrafts[t.id].expectedContextVersion = normSaved.contextVersion;
    docDrafts[t.id].baseDocMarkdown = String(normSaved.docMarkdown ?? '');
    docDrafts[t.id].baseFields = collabSnapshotBaseFields(normSaved);
    delete docDrafts[t.id].fieldChoices;
    delete docDrafts[t.id].editedAfterConflict;
    delete docDrafts[t.id].conflictSeenVersion;
  }
  const prevTopicSnap = {
    repositoryId: String(t.repositoryId || ''),
    baseBranch: String(t.baseBranch || ''),
    headCommitSha: String(t.headCommitSha || ''),
    boundWorkspaceId: String(t.boundWorkspaceId || ''),
    docMarkdown: String(t.docMarkdown || ''),
    acceptanceCriteria: String(t.acceptanceCriteria || ''),
    verifyCmd: String(t.verifyCmd || ''),
    contextVersion: Number(t.contextVersion || 0),
  };
  collabPersist();
  collabApplyTopicSnapshot(t, normSaved);
  const row = collabUI.topics.find(x => x.id === t.id);
  if (row) collabApplyTopicSnapshot(row, normSaved);
  if (collabUI.detail?.topic.id === t.id) {
    collabApplyTopicSnapshot(collabUI.detail.topic, normSaved);
    collabUI.detail.remoteConflict = null;
    collabUI.detail._lastSavedTopic = normSaved;
    const execTargetChanged =
      String(normSaved.repositoryId || '') !== prevTopicSnap.repositoryId ||
      String(normSaved.baseBranch || '') !== prevTopicSnap.baseBranch ||
      String(normSaved.headCommitSha || '') !== prevTopicSnap.headCommitSha ||
      String(normSaved.boundWorkspaceId || '') !== prevTopicSnap.boundWorkspaceId ||
      String(normSaved.docMarkdown || '') !== prevTopicSnap.docMarkdown ||
      String(normSaved.acceptanceCriteria || '') !== prevTopicSnap.acceptanceCriteria ||
      String(normSaved.verifyCmd || '') !== prevTopicSnap.verifyCmd ||
      (normSaved.contextVersion > 0 && normSaved.contextVersion !== prevTopicSnap.contextVersion);
    const curCand = collabUI.detail.sheet?.currentCandidate;
    if (execTargetChanged && curCand && curCand.latestStage !== 'business_accepted') {
      curCand.stale = true;
      curCand.needsReverify = true;
      if (!curCand.reverifyReason) {
        curCand.reverifyReason = '议题要求或执行目标已更新，旧候选暂不可验收，正在刷新交付状态';
      }
    }
  }
  return normSaved;
}
function collabHashQuery() {
  const hash = String(location.hash || '');
  const qIdx = hash.indexOf('?');
  try { return new URL('http://x/?' + (qIdx >= 0 ? hash.slice(qIdx + 1) : '')).searchParams; }
  catch (_) { return {get: () => null}; }
}
function collabLinkedTopic() {
  const hash = String(location.hash || '');
  const base = hash.split('?')[0];
  if (base.startsWith('#collab:')) {
    try { return decodeURIComponent(base.slice(8)); } catch (_) { return base.slice(8); }
  }
  if (base.startsWith('#/collab/')) {
    try { return decodeURIComponent(base.slice(9)); } catch (_) { return base.slice(9); }
  }
  try { return new URL(location.href).searchParams.get('topicId') || ''; } catch (_) { return ''; }
}
function collabLinkedFocus() {
  const fromHash = collabHashQuery().get('focus');
  if (fromHash) return fromHash;
  try {
    const f = new URL(location.href).searchParams.get('focus');
    if (f) return f;
  } catch (_) {}
  return collabLinkedQuestion() ? 'questions' : '';
}
function collabLinkedQuestion() {
  const fromHash = collabHashQuery().get('question');
  if (fromHash) return fromHash;
  try { return new URL(location.href).searchParams.get('question') || ''; } catch (_) { return ''; }
}
function collabBumpRefresh() {
  collabUI.refresh = null;
  collabUI.refreshSeq = (collabUI.refreshSeq || 0) + 1;
}
function collabLinkedPrompt() {
  const fromHash = collabHashQuery().get('prompt');
  if (fromHash) return fromHash;
  try { return new URL(location.href).searchParams.get('prompt') || ''; } catch (_) { return ''; }
}
function collabLinkedTool() {
  const fromHash = collabHashQuery().get('tool');
  if (fromHash) return String(fromHash).trim().toLowerCase();
  try { return String(new URL(location.href).searchParams.get('tool') || '').trim().toLowerCase(); } catch (_) { return ''; }
}
function collabSyncHeaderProject(topicPid) {
  const pid = String(topicPid || '').trim();
  if (!pid) return;
  if (typeof state !== 'undefined' && state) state.projectFilter = pid;
  try { localStorage.setItem('agentflow.activeProject', pid); } catch (_) {}
  const sw = typeof $ === 'function' ? $('#projectSwitcher') : null;
  if (sw && sw.value !== pid) sw.value = pid;
  if (typeof renderProjectSwitcher === 'function') renderProjectSwitcher();
  try {
    const u = new URL(location.href);
    if (u.searchParams.has('projectId') && u.searchParams.get('projectId') !== pid) {
      u.searchParams.set('projectId', pid);
      history.replaceState(history.state, '', u.pathname + u.search + location.hash);
    }
  } catch (_) {}
  try {
    const frame = typeof $ === 'function' ? $('#chatNextFrame') : null;
    if (frame?.contentWindow) frame.contentWindow.postMessage({type:'agentflow-project-context', projectId:pid}, location.origin);
  } catch (_) {}
}
function collabSyncProjectScope(topicPid) {
  const pid = String(topicPid || '').trim();
  if (!pid) return;
  collabUI.projectId = pid;
  collabUI.filterInitialized = true;
  collabSyncHeaderProject(pid);
}
function collabUpdateNavBadge(inbox) {
  const badge = typeof $ === 'function' ? $('#collabNavBadge') : null;
  if (!badge) return;
  const total = Number(inbox?.summary?.totalNeedsAction ?? (Array.isArray(inbox?.needsAction) ? inbox.needsAction.length : 0));
  if (total > 0) {
    badge.textContent = total > 99 ? '99+' : String(total);
    badge.hidden = false;
  } else {
    badge.textContent = '';
    badge.hidden = true;
  }
}
async function collabFetchInbox(projectId = '', silent = true) {
  try {
    const qs = projectId ? '?view=focus&projectId=' + encodeURIComponent(projectId) : '?view=focus';
    const res = await api('/api/v1/work-items' + qs, {silent});
    const isNeedsAction = x => ['awaiting_review', 'awaiting_signoff', 'returned'].includes(x?.status) || ['awaiting_review', 'awaiting_signoff', 'returned'].includes(x?.deliveryStage);
    const isRunning = x => x?.status === 'active' || x?.deliveryStage === 'running' || x?.deliveryStage === 'verifying';
    const needsAction = Array.isArray(res?.needsAction)
      ? res.needsAction
      : (Array.isArray(res?.items) ? res.items.filter(isNeedsAction) : []);
    if (res) {
      const normalized = Array.isArray(res?.needsAction)
        ? res
        : { needsAction, running: (res.items || []).filter(isRunning), summary: { totalNeedsAction: needsAction.length } };
      collabUI.inbox = normalized;
      if (!projectId) collabUpdateNavBadge(normalized);
      collabRenderInbox();
      return normalized;
    }
  } catch (_) {}
  return null;
}
async function refreshCollabInboxBadge() {
  try {
    const res = await api('/api/v1/work-items?view=focus', {silent:true});
    const isNeedsAction = x => ['awaiting_review', 'awaiting_signoff', 'returned'].includes(x?.status) || ['awaiting_review', 'awaiting_signoff', 'returned'].includes(x?.deliveryStage);
    const isRunning = x => x?.status === 'active' || x?.deliveryStage === 'running' || x?.deliveryStage === 'verifying';
    const needsAction = Array.isArray(res?.needsAction)
      ? res.needsAction
      : (Array.isArray(res?.items) ? res.items.filter(isNeedsAction) : []);
    if (res) {
      const normalized = Array.isArray(res?.needsAction)
        ? res
        : { needsAction, running: (res.items || []).filter(isRunning), summary: { totalNeedsAction: needsAction.length } };
      collabUpdateNavBadge(normalized);
      const view = typeof $ === 'function' ? $('#collabView') : null;
      if (view?.classList?.contains?.('active') && !collabUI.loadError && !collabUI.projectId) {
        collabUI.inbox = normalized;
        collabRenderInbox();
      }
    }
  } catch (_) {}
}
if (typeof window !== 'undefined') window.refreshCollabInboxBadge = refreshCollabInboxBadge;
function collabApplyFocus(focus) {
  const f = String(focus || '').trim();
  if (!f || typeof $ !== 'function') return;
  if (f === 'questions') {
    const q = $('#ctQuestions');
    const qid = collabLinkedQuestion();
    const target = qid && typeof CSS !== 'undefined' && CSS.escape
      ? q?.querySelector?.(`[data-question="${CSS.escape(qid)}"]`)
      : null;
    (target?.querySelector?.('textarea') || q?.querySelector?.('textarea'))?.focus?.();
    (target || q)?.scrollIntoView?.({ block: 'nearest' });
  } else if (f === 'result') {
    const r = $('#ctResult');
    r?.focus?.();
    r?.scrollIntoView?.({ block: 'nearest' });
  } else if (f === 'takeover') {
    const el = $('#ctTakeoverCard') || $('#ctDevicePicker');
    el?.scrollIntoView?.({ block: 'nearest' });
  } else if (f === 'device') {
    const el = $('#ctDevicePicker');
    el?.scrollIntoView?.({ block: 'nearest' });
  }
}
function collabURL(id = collabUI.detail?.topic.id) { return '/api/v1/work-items/' + encodeURIComponent(id); }
function collabAction(fn) { return async event => { try { await fn(event); } catch (e) { toast(e.message); } }; }
function collabParseMetrics(raw) {
  if (!raw || !String(raw).trim()) return [];
  try {
    const obj = JSON.parse(raw);
    if (obj && typeof obj === 'object' && !Array.isArray(obj)) return Object.entries(obj);
  } catch (_) {}
  return [];
}
async function collabFetch(id, silent = false) {
  const url = collabURL(id);
  const options = {silent, signal:globalThis.AbortSignal?.timeout?.(12000)};
  const handoff = collabHandoffs.get(id);
  const [rawDetail, sheet] = await Promise.all([
    api(url, options),
    api(url + '/delivery-sheet', options).catch(() => null),
  ]);
  const topicObj = rawDetail?.topic || (rawDetail?.workItem ? {
    ...rawDetail.workItem,
    docMarkdown: rawDetail.workItem.intentMarkdown || rawDetail.workItem.docMarkdown || '',
    activeRound: rawDetail.workItem.activeRound || 1,
  } : null);
  const detail = topicObj ? { ...rawDetail, topic: topicObj } : rawDetail;
  let run = detail?.latestRun || sheet?.latestRun || null;
  const questions = Array.isArray(detail.questions) ? detail.questions : collabExtractQuestions(detail.entries || []);
  return {
    ...detail,
    entries: detail.entries || [],
    sources: detail.sources || [],
    commands: detail.commands || [],
    rules: detail.rules || [],
    ruleConflicts: detail.ruleConflicts || [],
    questions,
    availableDevices: Array.isArray(detail.availableDevices) ? detail.availableDevices : [],
    executorDevice: detail.executorDevice || null,
    canHandoff: detail.canHandoff === true,
    handoffStopState: detail.handoffStopState || '',
    handoffStopReason: detail.handoffStopReason || '',
    handoffId: detail.handoffId || '',
    handoffInitiatedBy: detail.handoffInitiatedBy || '',
    handoffTargetDeviceName: detail.handoffTargetDeviceName || '',
    canUndoHandoff: detail.canUndoHandoff === true,
    takeoverRequest: detail.takeoverRequest || null,
    takeoverNotification: detail.takeoverNotification || null,
    takeoverCandidates: Array.isArray(detail.takeoverCandidates) ? detail.takeoverCandidates : [],
    sheet,
    run,
    summaryUnavailable: !sheet?.latestRun && !detail?.latestRun,
  };
}
function collabExtractQuestions(entries) {
  const out = [];
  for (const e of entries || []) {
    if (e.stance !== 'question') continue;
    const meta = collabSafeJSON(e.metaJson);
    if (!meta?.questionId) continue;
    out.push({prompt: e.summary || e.bodyMarkdown, status: 'open', ...meta});
  }
  return out;
}
async function collabRefreshTopicList(silent = true) {
  if (collabUI.loadError) return;
  const pid = collabUI.projectId || '';
  try {
    const res = await api('/api/v1/work-items?projectId=' + encodeURIComponent(pid), {silent});
    const list = Array.isArray(res) ? res : (Array.isArray(res?.items) ? res.items : null);
    if (!Array.isArray(list) || (collabUI.projectId || '') !== pid) return;
    const prevKey = JSON.stringify((collabUI.topics || []).map(x => [x.id, x.title, x.status, x.sourceCount, x.auditCount, x.updatedAt]));
    const nextKey = JSON.stringify(list.map(x => [x.id, x.title, x.status, x.sourceCount, x.auditCount, x.updatedAt]));
    collabUI.topics = list;
    const toggle = typeof $ === 'function' ? $('#ctTopicsToggle') : null;
    const toggleLabel = toggle?.querySelector?.('span');
    if (toggleLabel) toggleLabel.textContent = `议题列表（${list.length}）`;
    const root = typeof $ === 'function' ? $('#collabRoot') : null;
    const nav = root?.querySelector?.('nav[aria-label="协作议题"]') || root?.querySelector?.('.ct-topics nav') || root?.querySelector?.('nav');
    if (nav && (prevKey !== nextKey || (list.length > 0 && !nav.querySelector?.('.ct-topic')))) {
      const prevScroll = Number(nav.scrollTop || 0);
      const selectedId = collabUI.detail?.topic?.id;
      const esc = escapeHTML;
      nav.innerHTML = list.map(topic => `<button class="ct-topic ${topic.id === selectedId ? 'selected' : ''}" data-topic="${esc(topic.id)}"><strong>${esc(topic.title)}<span class="ct-topic-chip" data-topic-badge="${esc(topic.id)}" hidden></span></strong><span data-topic-meta>${esc(({draft:'待开始',active:'进行中',resolved:'已解决'})[topic.status] || topic.status)} · ${topic.sourceCount} 素材 · ${topic.auditCount} 评审</span></button>`).join('') || '<p>暂无协作议题</p>';
      nav.querySelectorAll?.('[data-topic]')?.forEach?.(button => {
        button.onclick = collabAction(() => collabSelect(button.dataset.topic));
      });
      try { nav.scrollTop = prevScroll; } catch (_) {}
      collabRenderInbox();
    }
  } catch (_) {}
}
function collabPoll(id) {
  collabUI.stopPoll?.();
  const view = $('#collabView');
  if (!view?.classList.contains('active')) return;
  let busy = false;
  const timer = setInterval(async () => {
    if (document.hidden || busy) return;
    busy = true;
    try {
      if (id) await collabRefreshCards(id, true);
      await collabRefreshTopicList(true);
      await collabFetchInbox(collabUI.projectId, true);
    }
    catch (_) {
      const syncEl = collabUI.stopPoll === stop ? $('#ctSync') : null;
      if (syncEl) syncEl.textContent = '刷新失败，稍后重试';
    }
    finally { busy = false; }
  }, 6000);
  const observer = new MutationObserver(() => { if (!view.classList.contains('active')) stop(); });
  function stop() {
    clearInterval(timer);
    observer.disconnect();
    collabUI.stopPoll = null;
  }
  observer.observe(view, {attributes:true, attributeFilter:['class']});
  collabUI.stopPoll = stop;
}
async function loadCollabView() {
  collabUI.stopPoll?.();
  collabUI.loadError = '';
  const linkedId = collabLinkedTopic();
  if (typeof window !== 'undefined' && window.WebuddyADE && typeof window.WebuddyADE.mountFocusWorkspace === 'function') {
    await window.WebuddyADE.mountFocusWorkspace('#collabRoot', linkedId);
    void refreshCollabInboxBadge();
    return;
  }
  const linkedFocus = collabLinkedFocus();
  const linkedPrompt = collabLinkedPrompt();
  const linkedTool = collabLinkedTool();
  const revision = ++collabUI.revision;
  try {
    if (linkedId) {
      let detail;
      try {
        detail = await collabFetch(linkedId);
      } catch (err) {
        if (revision === collabUI.revision) {
          collabUI.detail = null;
          collabUI.topics = [];
          collabUI.loadError = err?.message || '无权查看或议题不存在';
          collabRender();
        }
        toast(err?.message || '无权查看或议题不存在');
        return;
      }
      if (revision !== collabUI.revision) return;
      if (detail?.topic?.projectId) collabSyncProjectScope(detail.topic.projectId);
      if (linkedTool === 'codex' || linkedTool === 'claude') {
        collabUI.tool = linkedTool;
        collabUI.toolExplicit = true;
      } else {
        collabUI.tool = '';
        collabUI.toolExplicit = false;
      }
      if (linkedPrompt === 'takeover' && !detail.run && detail.takeoverRequest?.status !== 'open') {
        const devs = Array.isArray(detail.availableDevices) ? detail.availableDevices : [];
        const wantExplicit = linkedTool === 'codex' || linkedTool === 'claude';
        const wantTool = wantExplicit ? linkedTool : (detail.topic?.executorTool || '');
        const compat = wantTool ? devs.filter(dev => collabDeviceSupportsTool(dev, wantTool)) : devs;
        if (compat.length > 1) {
          detail.devicePrompt = {code: 'device_required', message: '检测到多台可用执行设备，请选择执行设备', devices: compat, tool: wantTool, toolExplicit: wantExplicit};
        } else if (compat.length === 1) {
          detail.devicePrompt = {code: 'device_required', message: '请确认要使用的执行设备', devices: compat, tool: wantTool, toolExplicit: wantExplicit};
        } else if (devs.length > 0 && wantTool) {
          detail.devicePrompt = {code: 'tool_not_supported', message: `当前在线设备不支持 ${wantTool}，请切换工具或请同事接手`, devices: [], tool: wantTool, toolExplicit: true};
        } else {
          detail.devicePrompt = {code: 'no_available_device', message: '当前没有可用的执行设备，请同事接手或连接本机 Companion', devices: [], tool: wantTool, toolExplicit: wantExplicit};
        }
      }
      const [rawTopics, inbox] = await Promise.all([
        api('/api/v1/work-items?projectId=' + encodeURIComponent(collabUI.projectId)),
        collabFetchInbox(collabUI.projectId, true),
      ]);
      const topics = Array.isArray(rawTopics) ? rawTopics : (Array.isArray(rawTopics?.items) ? rawTopics.items : []);
      if (revision !== collabUI.revision) return;
      collabUI.projectSwitching = false;
      collabUI.topics = Array.isArray(topics) ? topics : [];
      if (inbox && Array.isArray(inbox.needsAction)) collabUI.inbox = inbox;
      collabUI.detail = detail;
      collabRender();
      if (linkedFocus) collabApplyFocus(linkedFocus);
      void refreshCollabInboxBadge();
      return;
    }
    const pendingHandoff = collabConsumePendingHomeHandoff();
    const urlPid = (() => { try { return new URL(location.href).searchParams.get('projectId') || ''; } catch (_) { return ''; } })();
    if (pendingHandoff) {
      collabUI.focusedDraftKey = '';
      if (collabValidProject(pendingHandoff.projectId)) {
        collabUI.projectId = pendingHandoff.projectId;
      } else if (collabProjects().length === 1 && !collabDraftHasUnavailableTarget(pendingHandoff)) {
        const solePid = collabProjects()[0].id;
        collabMigrateUnassignedDraftToProject(solePid, pendingHandoff.draftId);
        collabUI.projectId = solePid;
      } else {
        // Multi-project unassigned handoff or unavailable target: keep original target intact without auto-migrating.
        collabUI.projectId = collabProjects().length === 1 ? collabProjects()[0].id : '';
      }
      collabUI.filterInitialized = true;
    } else if (collabValidProject(urlPid) && !collabUI.projectSwitching) {
      collabUI.projectId = urlPid;
      collabUI.filterInitialized = true;
    } else if (!collabUI.filterInitialized) {
      collabUI.projectId = collabValidProject(collabUI.projectId) ? collabUI.projectId
        : collabValidProject(state.projectFilter) ? state.projectFilter
        : (collabProjects().length === 1 ? collabProjects()[0].id : '');
      collabUI.filterInitialized = true;
    }
    collabUI.projectSwitching = true;
    collabUI.topics = [];
    collabUI.detail = null;
    collabRender();
    const targetProjectId = collabUI.projectId;
    const [rawTopics, inbox] = await Promise.all([
      api('/api/v1/work-items?projectId=' + encodeURIComponent(targetProjectId)),
      collabFetchInbox(targetProjectId, true),
    ]);
    const topics = Array.isArray(rawTopics) ? rawTopics : (Array.isArray(rawTopics?.items) ? rawTopics.items : []);
    if (revision !== collabUI.revision || collabUI.projectId !== targetProjectId) return;
    if (inbox && Array.isArray(inbox.needsAction)) collabUI.inbox = inbox;
    const list = Array.isArray(topics) ? topics : [];
    const id = list[0]?.id;
    const detail = id ? await collabFetch(id) : null;
    if (revision !== collabUI.revision || collabUI.projectId !== targetProjectId) return;
    collabUI.projectSwitching = false;
    if (id !== collabUI.detail?.topic?.id) {
      collabUI.tool = '';
      collabUI.toolExplicit = false;
    }
    collabUI.topics = list; collabUI.detail = detail; collabRender();
    void refreshCollabInboxBadge();
  } catch (e) {
    if (revision === collabUI.revision) {
      collabUI.projectSwitching = false;
      $('#collabRoot').textContent = e.message;
      toast(e.message);
    }
  }
}
async function collabSelect(id, focus = '') {
  const revision = ++collabUI.revision;
  try {
    const detail = await collabFetch(id);
    if (revision !== collabUI.revision) return;
    const topicPid = detail?.topic?.projectId || '';
    if (topicPid && collabUI.projectId && topicPid !== collabUI.projectId) {
      collabSyncProjectScope(topicPid);
      const rawTopics = await api('/api/v1/work-items?projectId=' + encodeURIComponent(topicPid)).catch(() => null);
      const topics = Array.isArray(rawTopics) ? rawTopics : (Array.isArray(rawTopics?.items) ? rawTopics.items : null);
      if (revision !== collabUI.revision) return;
      if (Array.isArray(topics)) collabUI.topics = topics;
      void collabFetchInbox(topicPid, true);
    } else if (topicPid && !collabUI.projectId && collabValidProject(topicPid)) {
      // Keep collabUI.projectId='' ("全部项目") while syncing global header switcher to opened topic's project.
      collabSyncHeaderProject(topicPid);
    }
    if (id !== collabUI.detail?.topic?.id) {
      collabUI.tool = '';
      collabUI.toolExplicit = false;
    }
    collabUI.projectSwitching = false;
    collabUI.loadError = '';
    collabUI.detail = detail;
    const nextHash = '#collab:' + encodeURIComponent(id) + (focus ? '?focus=' + encodeURIComponent(focus) : '');
    history.pushState(null, '', nextHash);
    collabRender();
    if (focus) collabApplyFocus(focus);
  } finally {
    if (revision === collabUI.revision && collabUI.projectSwitching) {
      collabUI.projectSwitching = false;
      collabRender();
    }
  }
}
function collabFormatDeviceLabel(name) {
  const n = String(name || '').trim();
  if (!n) return '执行设备';
  return n.startsWith('设备') ? n : '设备 ' + n;
}
function collabWaitDeviceText(prefix, name, suffix) {
  const label = collabFormatDeviceLabel(name);
  const tail = /[A-Za-z0-9]$/.test(label) ? ' ' + suffix : suffix;
  return prefix + label + tail;
}
const collabTrivialReceiptNotes = new Set([
  'ok', 'lgtm', 'pass', 'passed', 'approved', 'confirm', 'confirmed', 'done', 'yes',
  '通过', '确认', '确认完成', '同意', '已验收', '验收通过', '没问题', '可以', '好的', '完成',
  'business_accepted', 'tech_ready',
]);
function collabPromotableKind(e) {
  if (!e) return '';
  const meta = collabSafeJSON(e.metaJson);
  if (meta?.isSingleTaskDecision) return '';
  if (e.stance === 'decision') {
    const txt = String(e.bodyMarkdown || e.summary || '').trim();
    return txt ? 'decision' : '';
  }
  if (e.kind === 'acceptance_receipt') {
    if (!meta || meta.stage === 'returned') return '';
    const note = String(meta.note || '').trim();
    const lower = note.toLowerCase();
    if (!note || collabTrivialReceiptNotes.has(lower) || lower.startsWith('business_accepted') || lower.startsWith('tech_ready') || Array.from(note).length < 4) {
      return '';
    }
    return 'receipt';
  }
  return '';
}
function collabIsPromotableEntry(e) {
  return !!collabPromotableKind(e);
}
function collabRuleEntryText(e) {
  if (!e) return '';
  if (e.kind === 'acceptance_receipt') {
    const meta = collabSafeJSON(e.metaJson);
    return String(meta?.note || '').trim();
  }
  return String(e.bodyMarkdown || e.summary || '').trim();
}
function collabPromotableChoices(entries) {
  const list = entries || [];
  const decisions = list.filter(e => collabPromotableKind(e) === 'decision');
  if (decisions.length) return decisions;
  return list.filter(e => collabPromotableKind(e) === 'receipt');
}
function collabUpdatePromoteHint() {
  const btn = $('#ctPromoteRule');
  if (!btn) return;
  const choices = collabPromotableChoices(collabUI.detail?.entries);
  if (choices.length === 1) {
    btn.title = '即将固化：' + collabRuleEntryText(choices[0]).slice(0, 80);
  } else if (choices.length > 1) {
    btn.title = `有 ${choices.length} 条正式决议，点击选择要固化的一条`;
  } else {
    btn.title = '需先发布正式决议（普通签收凭条与草稿不会自动固化）';
  }
}
function collabArtifactFormat(c) {
  const exts = new Set(['CSV', 'XLSX', 'XLS', 'PDF', 'JSON', 'DOCX', 'PPTX', 'TSV', 'MD', 'HTML']);
  for (const a of (c?.artifacts || [])) {
    const p = String(typeof a === 'string' ? a : (a?.path || a?.name || '')).trim();
    const dot = p.lastIndexOf('.');
    if (dot > 0) {
      const ext = p.slice(dot + 1).toUpperCase();
      if (exts.has(ext)) return ext;
    }
  }
  return '';
}
const collabInboxCatLabels = {
  needs_reply: '待答复',
  ready_for_acceptance: '待验收',
  takeover_requested: '待接手',
  stop_unconfirmed: '待确认停止',
  executor_offline: '可换机',
  failed: '处理失败',
  needs_reverify: '待复验',
};
function collabRenderInbox() {
  const host = typeof $ === 'function' ? $('#ctInbox') : null;
  const inbox = collabUI.inbox;
  const items = Array.isArray(inbox?.needsAction) ? inbox.needsAction : [];
  const byTopic = new Map();
  for (const it of items) {
    if (it?.topicId && !byTopic.has(it.topicId)) byTopic.set(it.topicId, it);
  }
  const root = typeof $ === 'function' ? $('#collabRoot') : null;
  root?.querySelectorAll?.('[data-topic-badge]')?.forEach?.(el => {
    const it = byTopic.get(el.dataset.topicBadge);
    if (it) {
      el.textContent = collabInboxCatLabels[it.category] || '待处理';
      el.dataset.cat = it.category || '';
      el.hidden = false;
    } else {
      el.textContent = '';
      el.hidden = true;
    }
  });
  if (!host) return;
  if (!items.length) {
    host.hidden = true;
    if (host.innerHTML) { host.innerHTML = ''; host.renderKey = ''; }
    return;
  }
  const s = inbox?.summary || {};
  const countOf = (k, cat) => Number(s[k] ?? items.filter(x => x.category === cat).length);
  const pills = [
    ['needs_reply', '待答复', countOf('needsReply', 'needs_reply')],
    ['ready_for_acceptance', '待验收', countOf('readyForAcceptance', 'ready_for_acceptance')],
    ['takeover_requested', '待接手', countOf('takeoverRequested', 'takeover_requested')],
    ['stop_unconfirmed', '待确认停止', countOf('stopUnconfirmed', 'stop_unconfirmed')],
    ['executor_offline', '可换机', countOf('executorOffline', 'executor_offline')],
    ['failed', '处理失败', countOf('failed', 'failed')],
    ['needs_reverify', '待复验', countOf('needsReverify', 'needs_reverify')],
  ].filter(([, , n]) => n > 0);
  const mine = items.filter(x => x.forMe);
  const team = items.filter(x => !x.forMe);
  const key = JSON.stringify([pills, items.map(x => [x.topicId, x.category, x.headline, x.forMe, x.assigneeName, x.projectName, x.focus])]);
  host.hidden = false;
  if (host.renderKey === key) return;
  host.renderKey = key;
  const esc = escapeHTML;
  const renderItem = it => {
    const label = collabInboxCatLabels[it.category] || '待处理';
    const rawHeadline = String(it.headline || '');
    let cleanHeadline = it.assigneeName
      ? rawHeadline.replace(/\s*·\s*责任人：[^·\n]+$/, '').trim()
      : rawHeadline;
    if (it.category === 'executor_offline') {
      cleanHeadline = cleanHeadline.replace(/\s*·\s*可换机(?=（|$)/, '').trim();
    }
    const personPart = it.acceptedBy
      ? `签收人：${it.acceptedBy}`
      : (it.assigneeName ? `责任人：${it.assigneeName}` : '');
    const meta = [it.projectName, it.versionLabel, personPart].filter(Boolean).join(' · ');
    return `<button type="button" class="ct-inbox-item" data-inbox-topic="${esc(it.topicId)}" data-inbox-focus="${esc(it.focus || '')}">
      <strong>${esc(label)} · ${esc(it.title || it.topicId)}</strong>
      <span class="ct-inbox-line">${esc(cleanHeadline)}</span>
      ${meta ? `<span class="ct-inbox-meta">${esc(meta)}</span>` : ''}
    </button>`;
  };
  host.innerHTML = `<div class="ct-inbox-head"><span>协作待办</span><span class="ct-muted">${items.length}</span></div>
    <div class="ct-inbox-pills">${pills.map(([cat, label, n]) => `<span class="ct-inbox-pill" data-cat="${esc(cat)}">${esc(label)} ${n}</span>`).join('')}</div>
    ${mine.length ? `<div class="ct-inbox-group-title">等我处理（${mine.length}）</div>${mine.map(renderItem).join('')}` : ''}
    ${team.length ? `<div class="ct-inbox-group-title">团队可见（${team.length}）· 同项目成员可协助</div>${team.map(renderItem).join('')}` : ''}`;
  host.querySelectorAll?.('[data-inbox-topic]')?.forEach?.(btn => {
    btn.onclick = collabAction(() => collabSelect(btn.dataset.inboxTopic, btn.dataset.inboxFocus || ''));
  });
}
function collabCreateNoticeHTML(notice) {
  if (!notice || !notice.text) return '';
  const esc = escapeHTML;
  let actions = '';
  if (notice.kind === 'created_list_stale') {
    actions = `<div class="ct-card-actions" style="margin-top:4px">${notice.topicId ? `<button type="button" data-open-created-topic="${esc(notice.topicId)}">打开议题</button>` : ''}<button type="button" data-refresh-topics-list>刷新列表</button></div>`;
  } else if (notice.kind === 'conflict_409') {
    actions = `<div class="ct-card-actions" style="margin-top:4px">${notice.topicId ? `<button type="button" data-open-conflict-topic="${esc(notice.topicId)}">打开已有议题</button>` : ''}<button type="button" data-create-as-new>作为新议题继续创建</button></div>`;
  }
  return `<div>${esc(notice.text)}</div>${actions}`;
}
function collabRender() {
  const root = $('#collabRoot'), d = collabUI.detail, t = d?.topic;
  const curPid = collabUI.projectId || '';
  const draftStore = collabReadHomeDraftStore();
  let focusedEntry = null;
  if (collabUI.focusedDraftKey) {
    const fd = draftStore.byProject[collabUI.focusedDraftKey];
    if (fd && !fd.isBackup) {
      focusedEntry = {storageKey: collabUI.focusedDraftKey, draft: fd};
    } else {
      collabUI.focusedDraftKey = '';
    }
  }
  const directEntry = focusedEntry ? null : collabReadHomeDraftEntry(curPid);
  const orphanedEntry = (!focusedEntry && !directEntry) ? collabReadUnavailableTargetDraft() : null;
  const activeEntry = focusedEntry || directEntry || orphanedEntry;
  const homeDraft = activeEntry ? activeEntry.draft : null;
  const isUnavailableTargetDraft = !!homeDraft && collabDraftHasUnavailableTarget(homeDraft);
  const isOrphanedDraft = !!homeDraft && collabDraftNeedsExplicitRetargetMode(homeDraft);
  const curDraftId = homeDraft?.draftId || '';
  const curDraftProjKey = activeEntry ? activeEntry.storageKey : collabHomeDraftProjectKey(curPid);
  const prevForm = $('#ctNew');
  const prevSameContext = !!prevForm &&
    (prevForm.dataset?.draftProject || '') === curDraftProjKey &&
    (prevForm.dataset?.draftId || '') === curDraftId;
  const savedTitleEntry = !homeDraft ? collabGetUnsavedTitle(curDraftProjKey) : null;
  const prevNewTitle = prevSameContext
    ? (prevForm?.elements?.title?.value || savedTitleEntry?.title || '')
    : (savedTitleEntry?.title || '');
  const prevNewBody = prevSameContext ? prevForm?.elements?.docMarkdown?.value : undefined;
  const prevNewProj = prevSameContext ? String(prevForm?.elements?.projectId?.value || '') : '';
  collabPoll(t?.id);
  const esc = escapeHTML;
  const metrics = t ? collabParseMetrics(t.metricsJson) : [];
  const projects = state.data?.projects || [];
  const hasSelectedProjOpt = !collabUI.projectId || projects.some(p => p.id === collabUI.projectId);
  const focusedDifferentProject = !!focusedEntry && activeEntry.storageKey !== curPid;
  const hasExplicitRetargetChoice = !!homeDraft && (
    homeDraft.explicitTargetCleared === true ||
    (collabValidProject(homeDraft.pendingRetargetProjectId) && homeDraft.pendingRetargetProjectId !== curPid) ||
    (activeEntry?.storageKey === '__unassigned__' && (projects.length > 1 || collabValidProject(homeDraft.targetProjectId)))
  );
  const showExplicitProjPicker = (!collabUI.projectId && projects.length > 1) || isOrphanedDraft || focusedDifferentProject || hasExplicitRetargetChoice;
  const prevHasProjPicker = prevSameContext && !!prevForm?.elements?.projectId;
  const selectedNewProj = isOrphanedDraft
    ? (collabValidProject(homeDraft?.pendingRetargetProjectId) ? homeDraft.pendingRetargetProjectId : '')
    : (showExplicitProjPicker
      ? (prevHasProjPicker
        ? (collabValidProject(prevNewProj) ? prevNewProj : '')
        : collabDraftSavedExplicitTarget(homeDraft, activeEntry?.storageKey))
      : '');
  const needsExplicitRetarget = isOrphanedDraft && !selectedNewProj;
  const origUnavailableLabel = isOrphanedDraft
    ? (projects.find(p => p.id === collabDraftExplicitTarget(homeDraft))?.name || homeDraft?.targetProjectName || homeDraft?.targetProjectId || homeDraft?.projectId || '原项目')
    : '';
  const targetCreatePid = showExplicitProjPicker
    ? (collabValidProject(selectedNewProj) ? selectedNewProj : '')
    : (collabUI.projectId || (projects.length === 1 ? projects[0].id : ''));
  const targetCreateProj = projects.find(p => p.id === targetCreatePid);
  const topicProjName = t?.projectId ? (projects.find(p => p.id === t.projectId)?.name || t.projectId) : '';
  const otherDraftEntries = collabOtherHomeDraftEntries(curPid, curDraftProjKey);
  const otherDraftNames = otherDraftEntries.map(({draft: od}) => projects.find(p => p.id === od.projectId)?.name || od.targetProjectName || od.projectId || '未分配项目').join('、');
  const backupDrafts = collabFindBackupDraftEntries(draftStore, curDraftProjKey);
  const isCreateSubmitting = !!collabUI.createSubmitting;
  const createBtnLabel = collabUI.projectSwitching
    ? '正在切换项目...'
    : isCreateSubmitting
      ? '正在创建，请稍候...'
      : needsExplicitRetarget
        ? '请重新选择目标项目'
        : (targetCreateProj?.name ? `在 ${targetCreateProj.name} 创建并共享` : '+ 新建协作议题');
  const createNotice = collabGetCreateNotice(curDraftProjKey);
  const retargetNoticeText = isOrphanedDraft
    ? collabRetargetNoticeText(origUnavailableLabel, isUnavailableTargetDraft, targetCreateProj)
    : '';
  if (!collabUI.topicsToggled && typeof window !== 'undefined' && window.innerWidth > 0 && window.innerWidth <= 700 && t) {
    collabUI.topicsCollapsed = true;
  }
  root.innerHTML = `<div class="ct-workspace">
    <aside class="ct-topics"><label>项目<select id="ctProject"><option value="">全部项目</option>${projects.map(p => `<option value="${esc(p.id)}" ${collabUI.projectId === p.id ? 'selected' : ''}>${esc(p.name)}</option>`).join('')}${!hasSelectedProjOpt ? `<option value="${esc(collabUI.projectId)}" selected>${esc(collabUI.projectId)}</option>` : ''}</select></label>
    <div id="ctInbox" class="ct-inbox" hidden></div>
    <button type="button" id="ctTopicsToggle" class="ct-topics-toggle" aria-expanded="${collabUI.topicsCollapsed ? 'false' : 'true'}"><span>议题列表（${collabUI.topics.length}）</span><span>${collabUI.topicsCollapsed ? '展开' : '收起'}</span></button>
    <div class="ct-topics-nav-wrap ${collabUI.topicsCollapsed ? 'collapsed' : ''}" id="ctTopicsNavWrap"><nav aria-label="协作议题">${collabUI.projectSwitching ? '<p class="ct-muted">正在加载项目议题...</p>' : (collabUI.topics.map(topic => `<button class="ct-topic ${topic.id === t?.id ? 'selected' : ''}" data-topic="${esc(topic.id)}"><strong>${esc(topic.title)}<span class="ct-topic-chip" data-topic-badge="${esc(topic.id)}" hidden></span></strong><span data-topic-meta>${esc(({draft:'待开始',active:'进行中',resolved:'已解决'})[topic.status] || topic.status)} · ${topic.sourceCount} 素材 · ${topic.auditCount} 评审</span></button>`).join('') || '<p>暂无协作议题</p>')}</nav></div>
    ${collabUI.loadError ? '' : `<form id="ctNew"><label>议题标题<input name="title" required placeholder="新议题标题"></label>${isOrphanedDraft ? `<div class="ct-muted" data-unavailable-target-notice style="font-size:12px;color:${targetCreateProj ? '#1d4ed8' : '#b45309'}">${esc(retargetNoticeText)}</div>` : ''}${homeDraft ? `<div class="ct-muted" data-home-draft-notice style="font-size:12px">私有草稿（提交前仅本人可见，不会自动发布给团队）</div><label>需求正文草稿<textarea id="ctNewBody" name="docMarkdown" rows="3" placeholder="输入需求说明（提交创建后写入 doc.md）">${esc(prevNewBody !== undefined ? prevNewBody : (homeDraft.text || ''))}</textarea></label>${homeDraft.hasSkippedAttachments ? '<div class="ct-muted" style="font-size:12px">工作台未发送的附件未自动共享；创建后可在右侧「源头素材箱」手动上传。</div>' : ''}` : ''}${showExplicitProjPicker ? `<label>所属项目<select name="projectId" id="ctNewProject"><option value="">${isOrphanedDraft ? '请选择新目标项目（必选）' : '请选择项目（必选）'}</option>${collabProjects().map(p => `<option value="${esc(p.id)}" ${selectedNewProj === p.id ? 'selected' : ''}>${esc(p.name)}</option>`).join('')}</select></label>` : ''}<div class="ct-muted" data-create-error-notice style="font-size:12px;color:${createNotice?.kind === 'created_list_stale' ? '#15803d' : '#b45309'};margin-top:4px" ${createNotice ? '' : 'hidden'}>${collabCreateNoticeHTML(createNotice)}</div><div class="ct-card-actions" style="margin-top:6px"><button type="submit" ${(collabUI.projectSwitching || isCreateSubmitting || needsExplicitRetarget) ? 'disabled' : ''}>${esc(createBtnLabel)}</button>${homeDraft ? '<button type="button" id="ctClearHomeDraft">清除草稿</button>' : ''}${backupDrafts.length ? `<button type="button" id="ctRestoreBackupDraft" data-backup-key="${esc(backupDrafts[0].storageKey)}">恢复上次草稿</button>` : ''}</div><div class="ct-muted" style="font-size:12px;margin-top:4px">项目成员可见，创建后可再安排处理</div>${otherDraftEntries.length ? `<div class="ct-muted" data-other-drafts-hint style="font-size:11px;margin-top:4px">已保留其他项目的私有草稿（${esc(otherDraftNames)}），切回对应项目或点击下方入口可继续编辑</div><div class="ct-card-actions" data-other-drafts-switch style="margin-top:4px;flex-wrap:wrap">${otherDraftEntries.map(({storageKey: odKey, draft: od}) => { const odUnavail = collabDraftHasUnavailableTarget(od); const odName = projects.find(p => p.id === od.projectId)?.name || od.targetProjectName || od.projectId || '未分配项目'; return `<button type="button" data-open-other-draft="${esc(odKey)}">打开 ${esc(odName)} 草稿${odUnavail ? '（原项目已不可用）' : ''}</button>`; }).join('')}</div>` : ''}</form>`}</aside>
    ${t ? `<main class="ct-document">
      <div class="ct-factbar" aria-label="实时事实状态条">
        ${topicProjName ? `<span class="ct-pill ct-pill-project" data-topic-project="${esc(t.projectId)}">项目 ${esc(topicProjName)}</span>` : ''}
        <span class="ct-pill ct-pill-status">${esc(({draft:'待开始',active:'进行中',resolved:'已解决'})[t.status] || t.status)}</span>
        ${t.baseBranch ? `<span class="ct-pill ct-pill-mono">分支 ${esc(t.baseBranch)}</span>` : ''}
        ${t.headCommitSha ? `<span class="ct-pill ct-pill-mono">HEAD ${esc(t.headCommitSha)}</span>` : ''}
        <span class="ct-pill" id="ctSourceCount">${(d.sources || []).filter(s => !String(s.caption || '').startsWith('artifact:')).length} 素材</span>
        <span class="ct-pill" id="ctReviewCount"></span>
        ${metrics.map(([k, v]) => `<span class="ct-pill ct-pill-metric"><strong>${esc(k)}</strong> ${esc(String(v))}</span>`).join('')}
      </div>
      <div class="ct-toolbar" style="flex-wrap:wrap">
        <span id="ctProgress" role="status"></span>
        <span id="ctSync" class="ct-muted"></span>
        <span id="ctSaveState" class="ct-muted" role="status"></span>
        <button type="submit" form="ctDoc" id="ctSave">保存文档</button>
        <button type="button" id="ctAstraReview">Astra 自动审查</button>
        <select id="ctTool" aria-label="处理工具" style="width:auto"><option value="claude">Claude Code</option><option value="codex">Codex</option></select>
        <button type="button" id="ctStart" class="ct-btn-primary">开始处理</button>
      </div>
      <div id="ctDevicePicker" class="ct-device-picker" hidden></div>
      <div id="ctPromotePicker" class="ct-device-picker" hidden></div>
      <textarea id="ctManual" readonly hidden aria-label="手动复制 Drop 指令" rows="5"></textarea>
      <div class="ct-mode-tabs" role="tablist">
        <button type="button" role="tab" class="ct-tab ${collabUI.centerTab === 'doc' ? 'active' : ''}" data-center-tab="doc">文档 &amp; 源头素材</button>
        <button type="button" role="tab" class="ct-tab ${collabUI.centerTab === 'swipe' ? 'active' : ''}" data-center-tab="swipe">快筛审校视图</button>
      </div>
      <div id="ctDocPane" ${collabUI.centerTab === 'doc' ? '' : 'hidden'}>
        <div id="ctConflictPanel" class="ct-device-picker" hidden></div>
        <form id="ctDoc"><div class="ct-toolbar" style="flex-wrap:wrap"><input name="title" aria-label="议题标题" required value="${esc(t.title)}"><select name="status" aria-label="议题状态">${['draft','active','resolved'].map(s => `<option ${s===t.status?'selected':''} value="${s}">${({draft:'待开始',active:'进行中',resolved:'已解决'})[s]}</option>`).join('')}</select><button type="button" id="ctPromoteRule">${topicProjName ? `固化为 ${esc(topicProjName)} 团队规则` : '固化为团队规则'}</button><button type="button" id="ctDeleteTopic">删除议题</button></div>
        <div class="ct-toolbar"><code>doc.md</code><button type="button" id="ctPreviewToggle" aria-pressed="false">预览</button></div>
        <textarea id="ctMarkdown" name="docMarkdown" aria-label="文档 Markdown" spellcheck="false">${esc(t.docMarkdown)}</textarea><div id="ctPreview" class="markdown-body" hidden></div>
        <div class="ct-meta"><label>基线分支<input name="baseBranch" value="${esc(t.baseBranch)}"></label><label>验收 Commit SHA<input name="headCommitSha" value="${esc(t.headCommitSha)}"></label><label>仓库 ID<input name="repositoryId" value="${esc(t.repositoryId)}"></label></div>
        <details class="ct-advanced-meta"><summary>验收条件、验证命令与预算（可选）</summary><label>验收条件<textarea name="acceptanceCriteria" rows="2" placeholder="如：仅导出已核验记录；空输入保留表头">${esc(t.acceptanceCriteria || '')}</textarea></label><div class="ct-meta"><label>自动验证命令<input name="verifyCmd" placeholder="如：python3 -m unittest" value="${esc(t.verifyCmd || '')}"></label><label>最大轮次<input name="maxAttempts" type="number" min="1" max="10" value="${esc(t.maxAttempts || 3)}"></label><label>超时（秒）<input name="maxDurationSec" type="number" min="60" max="14400" value="${esc(t.maxDurationSec || 1800)}"></label></div><label>产物指标 JSON（可选）<input name="metricsJson" placeholder='{"题库总数":572,"基础题":"11%"}' value="${esc(t.metricsJson || '')}"></label></details>
        </form>
        <section class="ct-sources" id="ctSources" tabindex="0" aria-label="源头素材箱，可拖放文件或粘贴图片"><div class="ct-toolbar"><h2>源头素材箱 <code>sources/</code></h2><label class="ct-upload">上传文件<input id="ctFiles" type="file" multiple></label></div><p>拖入文件，或在此粘贴图片 · 每个文件最多 15 MB</p><div id="ctSourceList"></div></section>
      </div>
      <div id="ctSwipePane" ${collabUI.centerTab === 'swipe' ? '' : 'hidden'}></div>
    </main>
    <aside class="ct-timeline">
      <div id="ctQuestions"></div>
      <div id="ctResult" tabindex="-1"></div>
      <div id="ctCandidatePreview" class="ct-preview-host" hidden></div>
      <div id="ctFollowNotice" class="ct-device-picker" hidden></div>
      <form id="ctFollow" hidden><label>继续修改<textarea name="text" ${Number(collabUI.detail?.workSummary?.lateFeedbackCount || 0) > 0 ? '' : 'required'} rows="4"></textarea></label><button class="ct-btn-primary">提交修改要求</button></form>
      <form id="ctEntry"><span id="ctCommentState" class="ct-muted" role="status"></span>
      <label>立场<select name="stance"><option value="">普通评论</option><option value="question">提问</option><option value="disagree">有异议</option><option value="agree">同意</option><option value="proposal">建议</option><option value="decision">决议</option></select></label><label>时间线<select name="kind"><option value="comment">评论</option><option value="ai_audit">发布 AI 评审卡（自动分级）</option><option value="ai_session">发布 AI 会话卡</option><option value="fix_receipt">修复回执</option></select></label><div class="ct-meta"><label>Agent 名称<input name="agentName" placeholder="如 Claude · 林伊默"></label><label>验收 Commit SHA<input name="commitSha" value="${esc(t.headCommitSha)}"></label></div><label>摘要<input name="summary" placeholder="一句话概括结论"></label><label>内容 Markdown（支持 [BUG]/[NIT]/[PRE-EXISTING] 前缀自动分级）<textarea name="bodyMarkdown" required rows="5"></textarea></label><details><summary>完整 AI 会话记录（可选）</summary><textarea name="sessionTranscript" aria-label="完整 AI 会话记录" rows="5"></textarea></details><button type="submit" class="ct-btn-primary">发布</button></form><div id="ctEntries"></div></aside>` : (collabUI.loadError ? `<main class="ct-error-box" role="alert"><h2>无法打开该协作议题</h2><p>${esc(collabUI.loadError)}</p></main>` : '<main class="ct-empty">创建议题，开始编写协作文档。</main>')}
    </div>`;
  $('#ctProject').onchange = collabAction(async e => {
    const nextPid = e.target.value;
    if (nextPid === collabUI.projectId && !collabUI.loadError) return;
    collabClearPendingHomeHandoff();
    collabUI.focusedDraftKey = '';
    collabUI.projectId = nextPid; collabUI.filterInitialized = true; collabUI.projectSwitching = true; collabUI.topics = []; collabUI.detail = null; collabUI.loadError = '';
    if (collabUI.projectId) collabSyncProjectScope(collabUI.projectId);
    const url = new URL(location.href); url.searchParams.delete('topicId'); url.searchParams.delete('projectId'); url.hash = '/collab'; history.replaceState(null, '', url);
    collabRender();
    await loadCollabView();
  });
  const toggleBtn = $('#ctTopicsToggle');
  if (toggleBtn) toggleBtn.onclick = () => {
    collabUI.topicsToggled = true;
    collabUI.topicsCollapsed = !collabUI.topicsCollapsed;
    $('#ctTopicsNavWrap')?.classList?.toggle?.('collapsed', collabUI.topicsCollapsed);
    toggleBtn.setAttribute?.('aria-expanded', collabUI.topicsCollapsed ? 'false' : 'true');
  };
  root.querySelectorAll('[data-topic]').forEach(button => button.onclick = collabAction(() => {
    if (collabUI.projectSwitching) return;
    return collabSelect(button.dataset.topic);
  }));
  const newForm = $('#ctNew');
  if (newForm) {
    if (!newForm.dataset) newForm.dataset = {};
    let liveDraft = homeDraft;
    let liveStorageKey = curDraftProjKey;
    let liveOrphaned = isOrphanedDraft;
    let liveUnavailableOrig = isUnavailableTargetDraft;
    newForm.dataset.draftId = curDraftId;
    newForm.dataset.draftProject = liveStorageKey;
    newForm.dataset.orphanedDraft = liveOrphaned ? '1' : '';
    newForm.dataset.focusedDraft = focusedDifferentProject ? '1' : '';
    newForm.dataset.explicitPicker = showExplicitProjPicker ? '1' : '';
    newForm.querySelectorAll?.('[data-open-other-draft]')?.forEach?.(btn => {
      btn.onclick = () => {
        const nextKey = String(btn.dataset?.openOtherDraft || '').trim();
        if (!nextKey) return;
        collabUI.focusedDraftKey = nextKey;
        collabRender();
      };
    });
    const initialTitle = prevNewTitle || homeDraft?.title || '';
    if (initialTitle && newForm.elements?.title) newForm.elements.title.value = initialTitle;
    const bindCreateNoticeActions = () => {
      const noticeEl = newForm.querySelector?.('[data-create-error-notice]');
      if (!noticeEl) return;
      const openCreated = noticeEl.querySelector?.('[data-open-created-topic]');
      if (openCreated) openCreated.onclick = collabAction(() => {
        collabSetCreateNotice(liveStorageKey, null);
        return collabSelect(openCreated.dataset.openCreatedTopic);
      });
      const refreshBtn = noticeEl.querySelector?.('[data-refresh-topics-list]');
      if (refreshBtn) refreshBtn.onclick = collabAction(() => {
        collabSetCreateNotice(liveStorageKey, null);
        return loadCollabView();
      });
      const openConflict = noticeEl.querySelector?.('[data-open-conflict-topic]');
      if (openConflict) openConflict.onclick = collabAction(() => {
        collabSetCreateNotice(liveStorageKey, null);
        return collabSelect(openConflict.dataset.openConflictTopic);
      });
      const createAsNew = noticeEl.querySelector?.('[data-create-as-new]');
      if (createAsNew) createAsNew.onclick = () => {
        if (liveDraft) {
          const updated = collabStageHomeDraft({
            ...liveDraft,
            storageKey: liveStorageKey,
            preserveDraftId: true,
            forceNewClientRequestId: true,
            allowEmpty: true,
          });
          if (updated) liveDraft = updated;
        } else {
          const prevRec = collabGetUnsavedTitle(liveStorageKey);
          if (prevRec) collabSetUnsavedTitle(liveStorageKey, {...prevRec, clientRequestId: collabNewCreateRequestId()});
        }
        collabSetCreateNotice(liveStorageKey, null);
        collabRender();
      };
    };
    const renderLiveCreateNotice = notice => {
      const noticeEl = newForm.querySelector?.('[data-create-error-notice]');
      if (!noticeEl) return;
      if (!notice) {
        noticeEl.hidden = true;
        noticeEl.innerHTML = '';
        noticeEl.textContent = '';
        return;
      }
      noticeEl.hidden = false;
      if (noticeEl.style) noticeEl.style.color = notice.kind === 'created_list_stale' ? '#15803d' : '#b45309';
      noticeEl.innerHTML = collabCreateNoticeHTML(notice);
      if (noticeEl.textContent === '' && notice.text) noticeEl.textContent = notice.text;
      bindCreateNoticeActions();
    };
    bindCreateNoticeActions();
    const syncTitleOnlyInput = () => {
      const val = String(newForm.elements?.title?.value || '');
      const prevRec = collabGetUnsavedTitle(liveStorageKey);
      const rotate = !!newForm._submitting;
      if (!val.trim()) {
        collabSetUnsavedTitle(liveStorageKey, null);
        return;
      }
      collabSetUnsavedTitle(liveStorageKey, {
        title: val,
        contentRev: Number(prevRec?.contentRev || 0) + 1,
        clientRequestId: (!rotate && prevRec?.clientRequestId) ? prevRec.clientRequestId : collabNewCreateRequestId(),
      });
    };
    const syncHomeDraftFromForm = (fromTitle = false) => {
      if (!liveDraft || !newForm.elements?.docMarkdown) return;
      const rawBody = String(newForm.elements.docMarkdown?.value || '');
      const trimmedBody = rawBody.trim();
      const formTitle = String(newForm.elements.title?.value || '').trim();
      const nextTitleCustomized = fromTitle ? true : !!liveDraft.titleCustomized;
      const resolvedTitle = nextTitleCustomized ? formTitle : (formTitle || (trimmedBody ? collabDeriveDraftTitle(trimmedBody) : liveDraft.title || ''));
      const hasPickerEl = !!newForm.elements?.projectId;
      const explicitPickerVal = hasPickerEl ? String(newForm.elements.projectId.value || '').trim() : '';
      const validExplicitPid = collabValidProject(explicitPickerVal) ? explicitPickerVal : '';
      const explicitTargetCleared = hasPickerEl
        ? !validExplicitPid
        : (liveDraft.explicitTargetCleared === true);
      const pendingRetargetPid = hasPickerEl
        ? validExplicitPid
        : String(liveDraft.pendingRetargetProjectId || '').trim();
      const selectedTargetPid = liveOrphaned
        ? (liveDraft.targetProjectId || '')
        : (hasPickerEl
          ? (liveStorageKey === '__unassigned__' ? validExplicitPid : (liveDraft.projectId || liveStorageKey))
          : String(liveDraft.targetProjectId || (liveStorageKey !== '__unassigned__' ? liveStorageKey : '')).trim());
      const targetProjObj = projects.find(p => p.id === (pendingRetargetPid || selectedTargetPid));
      const nextTargetProjName = (liveStorageKey === '__unassigned__' && explicitTargetCleared)
        ? ''
        : (targetProjObj?.name || (liveOrphaned ? liveDraft.targetProjectName : '') || '');
      const editedWhileSubmitting = !!newForm._submitting || !!collabUI.createSubmitting;
      const keepRetargetActive = liveOrphaned || liveDraft.retargetActive === true;
      const staged = collabStageHomeDraft({
        ...liveDraft,
        storageKey: liveStorageKey,
        preserveDraftId: !editedWhileSubmitting,
        forceNewClientRequestId: editedWhileSubmitting,
        allowEmpty: true,
        bodyCleared: !trimmedBody,
        titleCustomized: nextTitleCustomized,
        title: resolvedTitle,
        text: trimmedBody,
        projectId: liveStorageKey === '__unassigned__' ? '' : liveStorageKey,
        targetProjectId: selectedTargetPid,
        pendingRetargetProjectId: pendingRetargetPid,
        retargetActive: keepRetargetActive,
        explicitTargetCleared,
        targetProjectName: nextTargetProjName,
      });
      if (staged) {
        liveDraft = staged;
        newForm.dataset.draftId = staged.draftId;
      }
    };
    if (homeDraft && newForm.elements?.docMarkdown) {
      newForm.elements.docMarkdown.oninput = () => syncHomeDraftFromForm(false);
      if (newForm.elements.title) newForm.elements.title.oninput = () => syncHomeDraftFromForm(true);
      const clearBtn = newForm.querySelector('#ctClearHomeDraft');
      if (clearBtn) clearBtn.onclick = () => {
        collabClearHomeDraft(liveStorageKey, liveDraft?.draftId || curDraftId);
        if (collabUI.focusedDraftKey === liveStorageKey) collabUI.focusedDraftKey = '';
        collabSetCreateNotice(liveStorageKey, null);
        collabSetUnsavedTitle(liveStorageKey, null);
        if (newForm.elements?.title) newForm.elements.title.value = '';
        if (newForm.elements?.docMarkdown) newForm.elements.docMarkdown.value = '';
        collabRender();
      };
    } else if (newForm.elements?.title) {
      newForm.elements.title.oninput = () => syncTitleOnlyInput();
    }
    const restoreBackupBtn = newForm.querySelector('#ctRestoreBackupDraft');
    if (restoreBackupBtn) restoreBackupBtn.onclick = () => {
      const bkKey = restoreBackupBtn.dataset?.backupKey || '';
      if (bkKey && collabRestoreBackupDraft(liveStorageKey, bkKey)) {
        collabSetCreateNotice(liveStorageKey, null);
        collabRender();
      }
    };
    const newProjSel = newForm.querySelector('#ctNewProject');
    if (newProjSel) newProjSel.onchange = () => {
      const btn = newForm.querySelector('button[type="submit"]');
      const picked = String(newProjSel.value || '').trim();
      const pickedProj = projects.find(p => p.id === picked) || null;
      // Keep the draft in its source slot until formally published so reversible target
      // switches (e.g. P -> R or P -> "") never overwrite other project drafts or desync submit.
      if (liveDraft) syncHomeDraftFromForm(false);
      const noticeBanner = newForm.querySelector?.('[data-unavailable-target-notice]');
      if (noticeBanner && liveOrphaned) {
        noticeBanner.textContent = collabRetargetNoticeText(origUnavailableLabel, liveUnavailableOrig, pickedProj);
        if (noticeBanner.style) noticeBanner.style.color = pickedProj ? '#1d4ed8' : '#b45309';
      }
      if (btn && !collabUI.projectSwitching) {
        if (newForm._submitting || collabUI.createSubmitting) {
          btn.disabled = true;
          btn.textContent = '正在创建，请稍候...';
          renderLiveCreateNotice({
            kind: 'submitting',
            text: '正在创建上一条议题，请稍候完成；当前草稿修改已保留。',
          });
          return;
        }
        const pName = pickedProj?.name || '';
        if (liveOrphaned && !collabValidProject(picked)) {
          btn.disabled = true;
          btn.textContent = '请重新选择目标项目';
        } else {
          btn.disabled = false;
          btn.textContent = pName ? `在 ${pName} 创建并共享` : '+ 新建协作议题';
        }
      }
    };
    newForm.onsubmit = collabAction(async e => {
      e.preventDefault(); const form = e.currentTarget;
      if (collabUI.projectSwitching) throw new Error('正在切换项目，请稍候');
      const activePid = String(collabUI.projectId || '').trim();
      const orphanedMode = form?.dataset?.orphanedDraft === '1';
      const focusedDiffMode = form?.dataset?.focusedDraft === '1';
      const explicitPickerMode = form?.dataset?.explicitPicker === '1';
      const hasProjPicker = (explicitPickerMode || orphanedMode || focusedDiffMode || (!activePid && collabProjects().length > 1)) && !!form.elements?.projectId;
      const explicitProj = hasProjPicker ? String(form.elements.projectId.value || '').trim() : '';
      if ((orphanedMode && !collabValidProject(explicitProj)) || (hasProjPicker && !explicitProj)) {
        form.elements.projectId?.focus?.();
        throw new Error(orphanedMode ? '原项目已不可用或已撤回目标，请重新选择目标项目后再创建' : '请先选择该议题所属项目');
      }
      const projectId = hasProjPicker
        ? collabResolveCreateProject(explicitProj)
        : collabResolveCreateProject(activePid);
      if (!projectId && (orphanedMode || hasProjPicker || collabProjects().length > 1)) {
        throw new Error(orphanedMode ? '原项目已不可用或已撤回目标，请重新选择目标项目后再创建' : '请先选择该议题所属项目');
      }
      if (hasProjPicker && !collabValidProject(projectId)) {
        form.elements.projectId?.focus?.();
        throw new Error(orphanedMode ? '原项目已不可用或已撤回目标，请重新选择目标项目后再创建' : '请先选择该议题所属项目');
      }
      const dsProj = String(form?.dataset?.draftProject || '').trim();
      const dsDraftId = String(form?.dataset?.draftId || '').trim();
      if (!hasProjPicker && dsProj === '__unassigned__' && collabProjects().length > 1) {
        collabRender();
        throw new Error('请先为未分配草稿明确选择目标项目后再创建');
      }
      if (!orphanedMode && !focusedDiffMode && !hasProjPicker && dsProj && dsProj !== '__unassigned__' && projectId && dsProj !== projectId) {
        collabRender();
        throw new Error('项目已切换，请核对当前项目和草稿内容后再创建');
      }
      const draftBucketKey = dsProj || collabHomeDraftProjectKey(projectId);
      const titleVal = String(form.elements?.title?.value || '');
      const docMarkdown = String(form.elements?.docMarkdown?.value || '');
      const submittedTitle = titleVal.trim();
      const submittedBody = docMarkdown.trim();
      const submittedDraft = dsDraftId ? collabReadHomeDraftStore().byProject[draftBucketKey] : null;
      const submittedContentRev = submittedDraft && submittedDraft.draftId === dsDraftId ? Number(submittedDraft.contentRev || 0) : 0;
      const titleOnlyRec = !dsDraftId ? collabGetUnsavedTitle(draftBucketKey) : null;
      const submittedTitleRev = Number(titleOnlyRec?.contentRev || 0);
      const clientRequestId = (submittedDraft && submittedDraft.draftId === dsDraftId && submittedDraft.clientRequestId)
        ? submittedDraft.clientRequestId
        : (titleOnlyRec?.clientRequestId || collabNewCreateRequestId());
      if (!dsDraftId && titleVal.trim()) {
        collabSetUnsavedTitle(draftBucketKey, {
          title: titleVal,
          contentRev: submittedTitleRev,
          clientRequestId,
        });
      }
      const intentKey = [projectId, dsProj, dsDraftId, submittedTitle, submittedBody].join('\x00');
      if (!collabUI.inFlightCreateKeys) collabUI.inFlightCreateKeys = new Set();
      if (form._submitting || collabUI.createSubmitting || collabUI.inFlightCreateKeys.has(intentKey)) {
        renderLiveCreateNotice({
          kind: 'submitting',
          text: '上一条议题仍在提交中，请稍候完成；当前草稿内容已保留。',
        });
        toast('上一条议题仍在提交中，请稍候完成');
        return;
      }
      const submitRevision = collabUI.revision;
      const submitScopePid = collabUI.projectId;
      const submitBtn = form.querySelector?.('button[type="submit"]');
      form._submitting = true;
      collabUI.createSubmitting = true;
      collabUI.inFlightCreateKeys.add(intentKey);
      if (submitBtn) {
        submitBtn.disabled = true;
        submitBtn.textContent = '正在创建，请稍候...';
      }
      renderLiveCreateNotice({
        kind: 'submitting',
        text: '正在创建议题，请稍候...',
      });
      let createdTopic = null;
      try {
        const proj = collabProjects().find(p => p.id === projectId);
        const payload = {title: titleVal, projectId, clientRequestId};
        if (submittedBody) payload.docMarkdown = docMarkdown;
        if (proj?.defaultRepositoryId) payload.repositoryId = proj.defaultRepositoryId;
        if (submittedDraft?.sourceIssueId) {
          payload.sourceIssueId = submittedDraft.sourceIssueId;
          if (submittedDraft.sourceIssueVersion) payload.sourceIssueVersion = submittedDraft.sourceIssueVersion;
        }
        if (Number(submittedDraft?.assigneeUserId || 0) > 0) {
          payload.assigneeUserId = Number(submittedDraft.assigneeUserId);
        }
        const createdRes = await api('/api/v1/work-items', {method:'POST', body:JSON.stringify(payload)});
        createdTopic = createdRes?.workItem || createdRes;
      } catch (err) {
        const msg = String(err?.message || err || '');
        if (err?.status === 409 && err?.code === 'source_issue_changed') {
          const curIss = err?.body?.currentIssue || {};
          const notice = collabSetCreateNotice(draftBucketKey, {
            kind: 'source_issue_changed',
            text: `原需求${curIss.title ? '「' + curIss.title + '」' : ''}已有新改动，已保留你当前的未提交内容且未覆盖；请核对差异后再提交。`,
          });
          renderLiveCreateNotice(notice);
        } else if (err?.status === 409 && (err?.code === 'client_request_id_conflict' || err?.body?.existingTopic)) {
          const ex = err?.body?.existingTopic || {};
          const notice = collabSetCreateNotice(draftBucketKey, {
            kind: 'conflict_409',
            text: `此前同一提交已创建议题${ex.title ? '「' + ex.title + '」' : ''}，当前修改稿已保留；可打开已有议题，或作为新议题继续创建。`,
            topicId: ex.id || '',
            topicTitle: ex.title || '',
          });
          renderLiveCreateNotice(notice);
        } else if (/Failed to fetch|NetworkError|Load failed|fetch|network|connection/i.test(msg)) {
          const notice = collabSetCreateNotice(draftBucketKey, {
            kind: 'network_unconfirmed',
            text: '网络连接中断（' + msg + '），未能确认是否已创建成功；草稿已保留，再次点击创建将自动去重。',
          });
          renderLiveCreateNotice(notice);
        }
        throw err;
      } finally {
        form._submitting = false;
        collabUI.createSubmitting = false;
        collabUI.inFlightCreateKeys.delete(intentKey);
        const liveForm = (typeof $ === 'function' ? $('#ctNew') : null) || form;
        const liveBtn = liveForm?.querySelector?.('button[type="submit"]') || submitBtn;
        const liveNoticeEl = liveForm?.querySelector?.('[data-create-error-notice]');
        const liveBucketKey = String(liveForm?.dataset?.draftProject || draftBucketKey);
        if (!collabGetCreateNotice(liveBucketKey)) {
          if (liveForm === form) {
            renderLiveCreateNotice(null);
          } else if (liveNoticeEl) {
            liveNoticeEl.hidden = true;
            liveNoticeEl.innerHTML = '';
            liveNoticeEl.textContent = '';
          }
        }
        if (liveBtn && !collabUI.projectSwitching) {
          const pickedNow = String(liveForm?.elements?.projectId?.value || '').trim();
          const needPickNow = liveForm?.dataset?.orphanedDraft === '1' && !collabValidProject(pickedNow);
          liveBtn.disabled = needPickNow;
          const nowPid = pickedNow || (liveForm?.dataset?.orphanedDraft === '1' ? '' : (collabUI.projectId || (collabProjects().length === 1 ? collabProjects()[0].id : '')));
          const nowProj = collabProjects().find(p => p.id === nowPid);
          liveBtn.textContent = needPickNow
            ? '请重新选择目标项目'
            : (nowProj?.name ? `在 ${nowProj.name} 创建并共享` : '+ 新建协作议题');
        }
      }
      // POST /api/v1/work-items succeeded! Decouple creation success from list refresh failure.
      collabSetCreateNotice(draftBucketKey, null);
      if (collabUI.focusedDraftKey === draftBucketKey) collabUI.focusedDraftKey = '';
      collabMarkWorkbenchTransferPublished({
        transferId: submittedDraft?.workbenchTransferId || '',
        projectKey: draftBucketKey,
        projectId: createdTopic?.projectId || projectId,
        originalText: submittedDraft?.workbenchOriginalText || submittedBody,
        draftId: dsDraftId,
        topicId: createdTopic?.id || '',
      });
      // Only clear the source draft if its exact submitted snapshot (draftId + contentRev + content) was NOT edited while in flight.
      let editedInFlight = false;
      if (dsDraftId) {
        const latestStored = collabReadHomeDraftStore().byProject[draftBucketKey];
        const sameStoredSnapshot = !!latestStored &&
          latestStored.draftId === dsDraftId &&
          Number(latestStored.contentRev || 0) === submittedContentRev &&
          String(latestStored.title || '').trim() === submittedTitle &&
          String(latestStored.text || '').trim() === submittedBody;
        if (sameStoredSnapshot) {
          collabClearHomeDraft(draftBucketKey, dsDraftId);
        } else if (latestStored) {
          editedInFlight = true;
        }
      } else {
        const latestTitleRec = collabGetUnsavedTitle(draftBucketKey);
        const liveDomTitle = String(form.elements?.title?.value || '').trim();
        const titleEditedInFlight = (!!latestTitleRec && (Number(latestTitleRec.contentRev || 0) !== submittedTitleRev || String(latestTitleRec.title || '').trim() !== submittedTitle)) ||
          (liveDomTitle !== '' && liveDomTitle !== submittedTitle);
        if (!titleEditedInFlight) {
          collabSetUnsavedTitle(draftBucketKey, null);
        } else {
          editedInFlight = true;
          if (!latestTitleRec && liveDomTitle) {
            collabSetUnsavedTitle(draftBucketKey, {title: String(form.elements?.title?.value || ''), contentRev: submittedTitleRev + 1, clientRequestId: collabNewCreateRequestId()});
          }
        }
      }
      const stillSameView =
        submitRevision === collabUI.revision &&
        collabUI.projectId === submitScopePid &&
        (typeof activeViewName !== 'function' || activeViewName() === 'collab');
      if (!stillSameView) return;
      const domTitleNow = String(form.elements?.title?.value || '').trim();
      const domBodyNow = form.elements?.docMarkdown ? String(form.elements.docMarkdown.value || '').trim() : '';
      if (!editedInFlight && domTitleNow === submittedTitle && form.elements?.title) form.elements.title.value = '';
      if (!editedInFlight && domBodyNow === submittedBody && form.elements?.docMarkdown) form.elements.docMarkdown.value = '';
      if (!editedInFlight && form.elements?.projectId) form.elements.projectId.value = '';
      if (createdTopic?.id && (!collabUI.projectId || collabUI.projectId === createdTopic.projectId)) {
        if (!collabUI.topics.some(x => x.id === createdTopic.id)) {
          collabUI.topics = [createdTopic, ...collabUI.topics];
        }
      }
      try {
        const refreshedRes = await api('/api/v1/work-items?projectId=' + encodeURIComponent(collabUI.projectId));
        const refreshedTopics = Array.isArray(refreshedRes) ? refreshedRes : (Array.isArray(refreshedRes?.items) ? refreshedRes.items : []);
        if (submitRevision !== collabUI.revision || collabUI.projectId !== submitScopePid) return;
        collabUI.topics = Array.isArray(refreshedTopics) ? refreshedTopics : collabUI.topics;
        await collabSelect(createdTopic.id);
      } catch (_) {
        if (submitRevision !== collabUI.revision || collabUI.projectId !== submitScopePid) return;
        const notice = collabSetCreateNotice(draftBucketKey, {
          kind: 'created_list_stale',
          text: `议题「${createdTopic?.title || submittedTitle}」已创建成功，但列表刷新失败；可直接打开议题或刷新列表。`,
          topicId: createdTopic?.id || '',
          topicTitle: createdTopic?.title || submittedTitle,
        });
        toast('议题已创建成功，列表刷新失败，可点刷新列表或直接打开议题');
        collabRender();
        renderLiveCreateNotice(notice);
      }
    });
  }
  collabRenderInbox();
  if (!t) return;
  const doc = $('#ctDoc'), entry = $('#ctEntry');
  // HTML strips a leading newline in textarea markup.
  doc.elements.docMarkdown.value = t.docMarkdown || '';
  if (!d.sheet || d.summaryUnavailable) $('#ctSync').textContent = '部分进度暂不可用';
  collabBindDrafts(t, doc, entry);
  collabRenderConflictPanel(t);
  collabBindFollowUp(t);
  collabRenderProgress();
  root.querySelectorAll('[data-center-tab]').forEach(btn => btn.onclick = () => {
    collabUI.centerTab = btn.dataset.centerTab;
    $('#ctDocPane').hidden = collabUI.centerTab !== 'doc';
    $('#ctSwipePane').hidden = collabUI.centerTab !== 'swipe';
    root.querySelectorAll('[data-center-tab]').forEach(tab => tab.classList.toggle('active', tab === btn));
  });
  const trExplicitTool = d.takeoverRequest?.status === 'open' && d.takeoverRequest?.toolExplicit ? String(d.takeoverRequest.requestedTool || '').toLowerCase() : '';
  let defaultTool = (collabUI.toolExplicit ? collabUI.tool : '') || trExplicitTool || t.executorTool || collabUI.tool || '';
  if (!defaultTool && (d.availableDevices || []).length === 1) {
    const tools = (d.availableDevices[0].tools || []).map(x => String(x || '').toLowerCase());
    if (tools.length > 0 && !tools.includes('claude')) {
      defaultTool = tools.find(x => x === 'codex' || x === 'claude') || '';
    }
  }
  $('#ctTool').value = defaultTool || 'claude';
  $('#ctTool').onchange = e => {
    collabUI.tool = e.target.value;
    collabUI.toolExplicit = true;
    if (collabUI.detail?.devicePrompt && !collabUI.detail.devicePrompt.handoff) {
      collabUI.detail.devicePrompt = null;
      collabRenderProgress();
    }
  };
  $('#ctAstraReview').onclick = collabAction(() => collabAstraReview(t));
  $('#ctStart').onclick = collabAction(() => collabStart(t));
  doc.onsubmit = collabAction(async e => {
    e.preventDefault();
    if ($('#ctSave').disabled) return;
    const save = $('#ctSave'), start = $('#ctStart');
    save.disabled = start.disabled = true;
    try {
      collabFlushDocMarkdown(t);
      const rc = collabUI.detail?.topic === t ? collabUI.detail?.remoteConflict : null;
      if (rc) {
        const res = collabResolveConflictForSave(t.id, t, rc, {autoMergeDoc: false, requireDocEditedAfterConflict: false});
        if (!res.ok) {
          collabRenderConflictPanel(t);
          collabFocusConflictPanel(res.missing);
          throw new Error(collabConflictBlockMessage(res, '保存'));
        }
      }
      await collabSave(t);
      if (collabUI.detail?.topic !== t) return;
      collabRender();
      if (!docDrafts[t.id]) $('#ctSaveState').textContent = '已保存';
      if (collabUI.detail?.sheet?.currentCandidate) {
        const freshSheet = await api(collabURL(t.id) + '/delivery-sheet', {silent: true}).catch(() => null);
        if (freshSheet && collabUI.detail?.topic?.id === t.id) {
          collabUI.detail.sheet = freshSheet;
          collabRenderProgress();
        }
      }
    } catch (err) {
      if (err?.code === 'topic_conflict' || err?.status === 409) {
        if (err?.body?.current && collabUI.detail?.topic?.id === t.id) collabSyncServerTopic(collabUI.detail, err.body.current);
        await collabRefreshCards(t.id);
        collabRenderConflictPanel(t);
      }
      throw err;
    } finally {
      const curSave = $('#ctSave'), curStart = $('#ctStart');
      if (curSave) curSave.disabled = false;
      if (curStart) curStart.disabled = curStart.dataset?.waitBlocked === '1';
      save.disabled = false;
      start.disabled = start.dataset?.waitBlocked === '1';
    }
  });
  collabUpdatePromoteHint();
  $('#ctPromoteRule').onclick = collabAction(async () => {
    const choices = collabPromotableChoices(collabUI.detail?.entries);
    if (!choices.length) {
      toast('当前议题尚无包含业务规则的正式决议（普通签收凭条、单次答复和草稿不会自动固化）');
      return;
    }
    const doPromote = async entryItem => {
      const quote = collabRuleEntryText(entryItem).replace(/\s+/g, ' ').slice(0, 80);
      const res = await collabPost(t.id, '/rules/promote', {
        sourceEntryId: entryItem.id,
        scope: 'project',
        approve: true,
      });
      toast(`已固化并批准${topicProjName ? ' ' + topicProjName + ' ' : ''}项目规则（v${res?.item?.version || 1}）：${quote}`);
      const picker = $('#ctPromotePicker');
      if (picker) { picker.hidden = true; picker.innerHTML = ''; }
      await collabRefreshCards(t.id);
    };
    if (choices.length === 1) {
      await doPromote(choices[0]);
      return;
    }
    const picker = $('#ctPromotePicker');
    if (!picker) {
      await doPromote(choices.at(-1));
      return;
    }
    const esc = escapeHTML;
    const latestId = choices.at(-1).id;
    picker.hidden = false;
    picker.innerHTML = `<div class="ct-card ct-device-card">
      <strong>请选择要固化为团队规则的正式决议（共 ${choices.length} 条）</strong>
      <div class="ct-promote-list">${[...choices].reverse().map(item => {
        const text = collabRuleEntryText(item).replace(/\s+/g, ' ').slice(0, 140);
        return `<label class="ct-promote-opt"><input type="radio" name="ctPromoteChoice" value="${esc(item.id)}" ${item.id === latestId ? 'checked' : ''}><span>${esc(text)}</span></label>`;
      }).join('')}</div>
      <div class="ct-card-actions"><button type="button" class="ct-btn-primary" id="ctPromoteConfirm">确认固化所选决议</button><button type="button" id="ctPromoteCancel">取消</button></div>
    </div>`;
    picker.querySelector('#ctPromoteConfirm').onclick = collabAction(async () => {
      const selectedId = picker.querySelector('input[name="ctPromoteChoice"]:checked')?.value || latestId;
      const chosen = choices.find(x => x.id === selectedId) || choices.at(-1);
      await doPromote(chosen);
    });
    picker.querySelector('#ctPromoteCancel').onclick = () => { picker.hidden = true; picker.innerHTML = ''; };
  });
  $('#ctPreviewToggle').onclick = () => {
    const editor = $('#ctMarkdown'), preview = $('#ctPreview');
    editor.hidden = !editor.hidden; preview.hidden = !editor.hidden;
    if (editor.hidden) preview.innerHTML = renderMarkdown(editor.value);
    $('#ctPreviewToggle').textContent = editor.hidden ? '编辑' : '预览'; $('#ctPreviewToggle').setAttribute('aria-pressed', String(editor.hidden));
  };
  $('#ctDeleteTopic').onclick = collabAction(async () => {
    if (!(await afConfirm('删除议题及其全部附件和时间线？'))) return;
    await api(collabURL(t.id), {method:'DELETE'}); collabUI.detail = null;
    const url = new URL(location.href); url.hash = '/collab'; url.searchParams.delete('topicId'); history.replaceState(null, '', url); await loadCollabView();
  });
  $('#ctFiles').onchange = collabAction(async e => { await collabUpload(Array.from(e.target.files), t.id); e.target.value = ''; });
  const box = $('#ctSources');
  box.ondragover = e => { e.preventDefault(); box.classList.add('dragging'); };
  box.ondragleave = () => box.classList.remove('dragging');
  box.ondrop = collabAction(async e => { e.preventDefault(); box.classList.remove('dragging'); await collabUpload(Array.from(e.dataTransfer.files), t.id); });
  box.onpaste = collabAction(async e => {
    const files = Array.from(e.clipboardData.items).filter(x => x.kind === 'file' && x.type.startsWith('image/')).map(x => x.getAsFile()).filter(Boolean);
    if (files.length) { e.preventDefault(); await collabUpload(files.map(f => new File([f], `${crypto.randomUUID()}-${f.name}`, {type:f.type})), t.id); }
  });
  entry.onsubmit = collabAction(async e => {
    e.preventDefault();
    const draft = commentDrafts[t.id], submit = entry.querySelector('[type=submit]');
    if (submit.disabled) return;
    submit.disabled = true;
    try {
      await collabPost(t.id, '/entries', Object.fromEntries(new FormData(entry)));
      if (commentDrafts[t.id] === draft) {
        delete commentDrafts[t.id]; delete commentStance[t.id]; collabPersist();
        if (collabUI.detail?.topic.id === t.id) {
          $('#ctEntry').reset(); collabIndicators(collabUI.detail.topic);
        }
      }
      await collabRefreshCards(t.id);
    } finally { submit.disabled = false; }
  });
  collabRenderSources(); collabRenderEntries(); collabRenderSwipe(t);
}
async function collabUpload(files, topicId) {
  for (const file of files) {
    if (file.size > 15 * 1024 * 1024) throw new Error(`${file.name} 超过 15 MB`);
    const data = new FormData(); data.append('file', file); await api(collabURL(topicId) + '/sources', {method:'POST', body:data});
    await collabRefreshCards(topicId);
  }
}
function collabSyncServerTopic(current, rawFresh) {
  if (!current?.topic || !rawFresh || typeof rawFresh !== 'object') return 'none';
  const topicId = current.topic.id;
  if (!topicId) return 'none';
  const isFullFresh = collabIsFullTopicSnapshot(rawFresh);
  const freshTopic = collabNormalizeTopicSnapshot(rawFresh);
  const curRound = Number(current.topic.activeRound || 0);
  const freshRound = Number(freshTopic.activeRound || 0);
  if (curRound > 0 && freshRound > 0 && freshRound < curRound) return 'stale';
  const curCV = Number(current.topic.contextVersion || 0);
  const freshCV = Number(freshTopic.contextVersion || 0);
  if (curCV > 0 && freshCV > 0 && freshCV < curCV && freshRound <= curRound) return 'stale';
  if (current.topic.updatedAt && freshTopic.updatedAt) {
    const curTS = Date.parse(current.topic.updatedAt);
    const freshTS = Date.parse(freshTopic.updatedAt);
    if (Number.isFinite(curTS) && Number.isFinite(freshTS) && Math.trunc(freshTS) < Math.trunc(curTS) && (freshCV <= curCV || curCV === 0)) {
      return 'stale';
    }
  }
  const remoteChanged =
    freshTopic.updatedAt !== current.topic.updatedAt ||
    freshCV !== curCV ||
    freshTopic.docMarkdown !== current.topic.docMarkdown ||
    (freshTopic.status !== undefined && freshTopic.status !== current.topic.status) ||
    (isFullFresh && collabDocFields.some(f => f !== 'status' && collabFieldDiffers(f, freshTopic[f], current.topic)));
  const docForm = typeof $ === 'function' ? $('#ctDoc') : null;
  const statusLabels = {draft:'待开始', active:'进行中', resolved:'已解决'};
  if (remoteChanged) {
    const hasDirtyDoc = collabDirty(docDrafts[topicId], current.topic);
    const active = typeof document !== 'undefined' ? document.activeElement : null;
    const focusedInDoc = !!(docForm && active && docForm.contains?.(active));
    const hasLiveUnrecordedEdit = !hasDirtyDoc && !!(docForm?.elements && collabDocFields.some(field => {
      const el = docForm.elements[field];
      return el && el.value !== undefined && collabFieldDiffers(field, el.value, current.topic);
    }));
    if (!hasDirtyDoc && !hasLiveUnrecordedEdit && !(focusedInDoc && docForm._composing)) {
      // Atomically update memory version and visible DOM values together so expectedUpdatedAt
      // can never diverge from the visible text; preserve cursor/selection when focused.
      if (docDrafts[topicId]) {
        delete docDrafts[topicId];
        collabPersist();
      }
      collabApplyTopicSnapshot(current.topic, freshTopic);
      current.remoteConflict = null;
      if (docForm?.elements) {
        for (const field of collabDocFields) {
          const el = docForm.elements[field];
          if (!el || (!isFullFresh && freshTopic[field] === undefined)) continue;
          const nextVal = collabFormatFieldValue(field, current.topic[field]);
          if (String(el.value ?? '') === nextVal) continue;
          const isFocusedEl = focusedInDoc && active === el && typeof el.selectionStart === 'number';
          const selStart = isFocusedEl ? el.selectionStart : null;
          const selEnd = isFocusedEl ? el.selectionEnd : null;
          const selDir = isFocusedEl ? el.selectionDirection : undefined;
          el.value = nextVal;
          if (isFocusedEl && typeof el.setSelectionRange === 'function') {
            const maxLen = nextVal.length;
            try { el.setSelectionRange(Math.min(selStart, maxLen), Math.min(selEnd, maxLen), selDir); } catch (_) {}
          }
        }
      }
      const statusPill = typeof $ === 'function' ? $('.ct-pill-status') : null;
      if (statusPill) statusPill.textContent = collabStatusPillText(current.topic, collabProgress(current), statusLabels);
      collabSyncTopicNavMeta(current.topic);
      return 'synced';
    }
    if (hasDirtyDoc && !collabHasSubstantiveRemoteChange(docDrafts[topicId], freshTopic)) {
      collabRebaseStatusOnlyDraft(docDrafts[topicId], freshTopic, docForm);
      collabApplyTopicSnapshot(current.topic, freshTopic);
      current.remoteConflict = null;
      collabPersist();
      const statusPill = typeof $ === 'function' ? $('.ct-pill-status') : null;
      if (statusPill) statusPill.textContent = collabStatusPillText(current.topic, collabProgress(current), statusLabels);
      collabSyncTopicNavMeta(current.topic);
      return 'synced';
    }
    current.remoteConflict = freshTopic;
    if (docDrafts[topicId]) {
      docDrafts[topicId].conflictSeenVersion = freshCV;
      collabPersist();
    }
    return 'conflict';
  }
  // Keep server continuity metadata (status, linkedIssueId, executorDevice, activeRound) fresh.
  for (const k of ['status','linkedIssueId','executorDeviceId','executorDeviceName','executorTool','activeRunId','activeRound','contextVersion']) {
    if (freshTopic[k] !== undefined) current.topic[k] = freshTopic[k];
  }
  const statusEl = docForm?.elements?.status;
  if (statusEl && freshTopic.status !== undefined && !collabDirty(docDrafts[topicId], current.topic) && !docForm._composing) {
    const nextStatus = collabFormatFieldValue('status', current.topic.status);
    if (String(statusEl.value ?? '') !== nextStatus) statusEl.value = nextStatus;
  }
  const statusPill = typeof $ === 'function' ? $('.ct-pill-status') : null;
  if (statusPill) statusPill.textContent = collabStatusPillText(current.topic, collabProgress(current), statusLabels);
  collabSyncTopicNavMeta(current.topic);
  return 'unchanged';
}
function collabSyncTopicNavMeta(topic) {
  if (!topic?.id) return;
  const sl = ({draft:'待开始',active:'进行中',resolved:'已解决'})[topic.status] || topic.status || '';
  const listed = (collabUI.topics || []).find(item => item.id === topic.id);
  if (listed) {
    if (topic.status) listed.status = topic.status;
    if (typeof topic.sourceCount === 'number') listed.sourceCount = topic.sourceCount;
  }
  if (typeof document !== 'undefined' && typeof document.querySelectorAll === 'function') {
    document.querySelectorAll('.ct-topic').forEach(btn => {
      if (btn?.dataset?.topic !== topic.id) return;
      const meta = btn.querySelector?.('[data-topic-meta]');
      if (!meta || typeof meta.textContent !== 'string') return;
      let next = meta.textContent;
      if (sl) next = next.replace(/^(待开始|草稿|进行中|已解决)/, sl);
      if (typeof topic.sourceCount === 'number') next = next.replace(/\d+\s*素材/, `${topic.sourceCount} 素材`);
      meta.textContent = next;
    });
  }
}
async function collabRefreshCards(topicId, background = false) {
  const current = collabUI.detail;
  if (current?.topic.id !== topicId) return false;
  const refreshSeq = collabUI.refreshSeq || 0;
  const request = collabUI.refresh = {};
  const fresh = await collabFetch(topicId, true);
  if (current !== collabUI.detail || request !== collabUI.refresh || refreshSeq !== (collabUI.refreshSeq || 0) ||
      (background && (document.hidden || !collabUI.stopPoll))) return 'superseded';
  const curMaxRound = Math.max(Number(current.topic?.activeRound || 0), Number(current.run?.round || 0));
  const freshMaxRound = Math.max(Number(fresh.topic?.activeRound || 0), Number(fresh.run?.round || 0));
  if (curMaxRound > 0 && freshMaxRound > 0 && freshMaxRound < curMaxRound) return 'stale';
  const curRunRound = Number(current.run?.round || 0);
  const freshRunRound = Number(fresh.run?.round || 0);
  if (curRunRound > 0 && freshRunRound > 0 && freshRunRound < curRunRound) return 'stale';
  // Sync newer server topic when there is no unsaved local doc draft; preserve
  // dirty drafts and surface real conflicts instead of silently mixing versions.
  const topicSync = fresh.topic ? collabSyncServerTopic(current, fresh.topic) : 'none';
  if (topicSync === 'stale') return 'stale';
  const wasSyncPending = !!current.reopenSyncPending;
  if (fresh.topic) current.reopenSyncPending = false;
  if (fresh.sheet) current.sheet = fresh.sheet;
  if (!fresh.summaryUnavailable) current.run = fresh.run;
  if (fresh.commands) current.commands = fresh.commands;
  if (fresh.questions) current.questions = fresh.questions;
  if (Array.isArray(fresh.availableDevices)) current.availableDevices = fresh.availableDevices;
  if (fresh.executorDevice !== undefined) current.executorDevice = fresh.executorDevice;
  if (fresh.canHandoff !== undefined) current.canHandoff = fresh.canHandoff === true;
  current.handoffStopState = fresh.handoffStopState || '';
  current.handoffStopReason = fresh.handoffStopReason || '';
  current.handoffId = fresh.handoffId || '';
  current.handoffInitiatedBy = fresh.handoffInitiatedBy || '';
  current.handoffTargetDeviceName = fresh.handoffTargetDeviceName || '';
  current.canUndoHandoff = fresh.canUndoHandoff === true;
  current.takeoverRequest = fresh.takeoverRequest || null;
  current.takeoverNotification = fresh.takeoverNotification || null;
  if (Array.isArray(fresh.takeoverCandidates)) current.takeoverCandidates = fresh.takeoverCandidates;
  if (fresh.rules) current.rules = fresh.rules;
  if (fresh.ruleConflicts) current.ruleConflicts = fresh.ruleConflicts;
  if (fresh.linkedIssue !== undefined) current.linkedIssue = fresh.linkedIssue;
  if (fresh.notificationConfigured !== undefined) current.notificationConfigured = fresh.notificationConfigured;
  if (fresh.pendingDecisionAdoption !== undefined) current.pendingDecisionAdoption = fresh.pendingDecisionAdoption;
  $('#ctSync').textContent = current.remoteConflict
    ? `文档已被 ${current.remoteConflict.updatedBy || '其他协作者'} 更新，请先核对后再保存或启动`
    : (!fresh.sheet || fresh.summaryUnavailable ? '部分进度暂不可用' : '');
  collabRenderConflictPanel(current.topic);
  for (const [key, selector, render] of [['sources','#ctSourceList',collabRenderSources], ['entries','#ctEntries',collabRenderEntries]]) {
    if (JSON.stringify(current[key]) === JSON.stringify(fresh[key])) continue;
    if (background && $(selector).contains(document.activeElement)) continue;
    current[key] = fresh[key] || [];
    render();
  }
  collabRenderProgress();
  if (wasSyncPending && !current.reopenSyncPending) collabSyncFollowUpForm(current.topic);
  collabUpdatePromoteHint();
  if (!background) {
    await collabFetchInbox(collabUI.projectId, true);
    void refreshCollabInboxBadge();
  }
  return !!(fresh.topic && topicSync !== 'stale');
}
function collabRenderSources() {
  const {sources, topic} = collabUI.detail;
  const visible = (sources || []).filter(s => !String(s.caption || '').startsWith('artifact:'));
  const countPill = typeof $ === 'function' ? $('#ctSourceCount') : null;
  if (countPill) countPill.textContent = `${visible.length} 素材`;
  if (topic) {
    topic.sourceCount = visible.length;
    collabSyncTopicNavMeta(topic);
  }
  $('#ctSourceList').innerHTML = visible.map(s => `<article class="ct-source">${s.mimeType.startsWith('image/') ? `<a href="${escapeHTML(s.downloadUrl)}" target="_blank" rel="noopener"><img src="${escapeHTML(s.downloadUrl)}" alt="${escapeHTML(s.fileName)}" loading="lazy"></a>` : ''}<a href="${escapeHTML(s.downloadUrl)}" download>${escapeHTML(s.fileName)}</a><code>${escapeHTML(s.repoRelativePath)}</code><button data-delete-source="${escapeHTML(s.id)}">删除</button></article>`).join('');
  $('#ctSourceList').querySelectorAll('[data-delete-source]').forEach(button => button.onclick = collabAction(async () => {
    if (!(await afConfirm('删除此附件？'))) return; await api(collabURL(topic.id) + '/sources/' + encodeURIComponent(button.dataset.deleteSource), {method:'DELETE'}); await collabRefreshCards(topic.id);
  }));
}
function collabRenderAuditRow(item) {
  const esc = escapeHTML;
  const cat = item.category || 'bug';
  const sev = item.severity || (cat === 'bug' ? 'medium' : 'low');
  const sevLabel = ({high:'高危', medium:'中危', low:'低'})[sev] || sev;
  return `<div data-item="${esc(item.id)}" class="ct-audit-item ct-cat-${esc(cat)} ${item.dismissed ? 'dismissed' : ''}">
    <div class="ct-audit-head">
      <span class="ct-sev ct-sev-${esc(sev)}">${esc(sevLabel)}</span>
      ${item.filePath ? `<code class="ct-loc">${esc(item.filePath)}</code>` : ''}
      <select name="category" aria-label="问题分级" class="ct-cat-select">
        <option value="bug" ${cat === 'bug' ? 'selected' : ''}>Bug</option>
        <option value="nit" ${cat === 'nit' ? 'selected' : ''}>Nit</option>
        <option value="pre_existing" ${cat === 'pre_existing' ? 'selected' : ''}>历史遗留</option>
      </select>
    </div>
    <p>${esc(item.text)}</p>
    <div class="ct-audit-controls">
      <label><input type="checkbox" name="checked" ${item.checked ? 'checked' : ''}>采纳</label>
      <label><input type="checkbox" name="dismissed" ${item.dismissed ? 'checked' : ''}>划掉暂不处理</label>
    </div>
    <input name="humanNote" aria-label="人工批注" placeholder="人工批注（如：全局排查同类问题）" value="${esc(item.humanNote || '')}">
  </div>`;
}
function collabRenderAuditGroups(items) {
  const bugs = items.filter(i => !i.category || i.category === 'bug');
  const nits = items.filter(i => i.category === 'nit');
  const pre = items.filter(i => i.category === 'pre_existing');
  let html = '';
  if (bugs.length) {
    html += `<div class="ct-group ct-group-bug"><div class="ct-group-title">高信号 Bug（${bugs.length}）</div>${bugs.map(collabRenderAuditRow).join('')}</div>`;
  }
  if (nits.length) {
    html += `<details class="ct-group ct-group-nit"><summary class="ct-group-title">Nit 建议（${nits.length} · 默认折叠）</summary>${nits.map(collabRenderAuditRow).join('')}</details>`;
  }
  if (pre.length) {
    html += `<details class="ct-group ct-group-pre"><summary class="ct-group-title">历史遗留 Pre-existing（${pre.length} · 不阻断）</summary>${pre.map(collabRenderAuditRow).join('')}</details>`;
  }
  return html || '<p class="ct-muted">暂无拆条项</p>';
}
function collabRenderEntries() {
  const {entries, topic} = collabUI.detail, esc = escapeHTML;
  $('#ctReviewCount').textContent = entries.filter(e => e.kind === 'ai_audit' || e.kind === 'ai_review').length + ' 评审';
  const list = $('#ctEntries');
  const editing = new Map(Array.from(list.querySelectorAll('[data-editing]'), card => [card.dataset.entry, card]));
  list.innerHTML = [...entries].reverse().map(e => `<article class="ct-card ct-kind-${esc(e.kind)} ${e.kind === 'fix_receipt' ? 'ct-receipt' : ''}" data-entry="${esc(e.id)}"><header><div class="ct-card-top"><strong>${esc(({comment:'评论',ai_audit:'AI 评审',ai_review:'代码审查',ai_session:'AI 会话',fix_receipt:'修复回执',delivery_candidate:'交付候选',acceptance_receipt:'验收记录',debate_reply:'回复',orchestrator_note:'调度记录'})[e.kind] || e.kind)}</strong>${e.commitSha ? `<code class="ct-sha">${esc(e.commitSha)}</code>` : ''}</div><span>${esc(e.agentName || e.authorName)} · ${esc(new Date(e.createdAt).toLocaleString())}</span></header>${e.summary ? `<h3>${esc(e.summary)}</h3>` : ''}${e.kind === 'ai_audit' ? `<div class="ct-checklist">${collabRenderAuditGroups(e.items || [])}</div><div class="ct-card-actions"><button data-save-items>保存批注</button><button data-drop class="ct-btn-primary">生成并复制 Drop 指令</button></div><details><summary>查看评审原文</summary><div class="markdown-body">${renderMarkdown(e.bodyMarkdown)}</div></details>` : `<div class="markdown-body">${renderMarkdown(e.bodyMarkdown)}</div>${e.kind === 'ai_session' ? '<div class="ct-card-actions"><button data-drop class="ct-btn-primary">生成并复制 Drop 指令</button></div>' : ''}${collabIsPromotableEntry(e) ? '<div class="ct-card-actions"><button type="button" data-promote-entry>沉淀为规则</button></div>' : ''}`}${e.sessionTranscript ? `<details><summary>查看完整会话</summary><pre>${esc(e.sessionTranscript)}</pre></details>` : ''}</article>`).join('');
  $('#ctEntries').querySelectorAll('[data-entry]').forEach(card => {
    const entryId = card.dataset.entry;
    if (editing.has(entryId)) {
      card.replaceWith(editing.get(entryId));
      return;
    }
    card.oninput = card.onchange = () => { card.dataset.editing = 'true'; };
    const save = async () => {
      const items = Array.from(card.querySelectorAll('[data-item]')).map(row => ({
        id: row.dataset.item,
        category: row.querySelector('[name=category]')?.value || 'bug',
        checked: row.querySelector('[name=checked]').checked,
        dismissed: row.querySelector('[name=dismissed]').checked,
        humanNote: row.querySelector('[name=humanNote]').value,
      }));
      await api(collabURL(topic.id) + '/entries/' + encodeURIComponent(entryId), {method:'PATCH', body:JSON.stringify({items})});
      delete card.dataset.editing;
    };
    card.querySelectorAll('[name=dismissed]').forEach(input => input.onchange = () => input.closest('[data-item]').classList.toggle('dismissed', input.checked));
    const saveButton = card.querySelector('[data-save-items]');
    if (saveButton) saveButton.onclick = collabAction(async () => { await save(); await collabRefreshCards(topic.id); toast('批注已保存'); });
    const drop = card.querySelector('[data-drop]');
    if (drop) drop.onclick = collabAction(async () => {
      if (saveButton) await save();
      const {bundle} = await api(collabURL(topic.id) + '/entries/' + encodeURIComponent(entryId) + '/build-drop', {method:'POST', body:'{}'});
      await navigator.clipboard.writeText(bundle.promptMarkdown); toast('Drop 指令已复制');
    });
    const promoteBtn = card.querySelector('[data-promote-entry]');
    if (promoteBtn) promoteBtn.onclick = collabAction(async () => {
      const res = await collabPost(topic.id, '/rules/promote', {sourceEntryId: entryId, scope: 'project', approve: true});
      toast(`已沉淀并批准项目规则（v${res?.item?.version || 1}）`);
      await collabRefreshCards(topic.id);
    });
  });
}
function collabRenderSwipe(topic) {
  const pane = $('#ctSwipePane');
  if (!pane) return;
  const sw = collabUI.swipe, esc = escapeHTML;
  const cur = sw.items[sw.index];
  pane.innerHTML = `<div class="ct-swipe-box">
    <div class="ct-toolbar"><h2>非研发快筛审校（如题库/产物逐条过审）</h2><span class="ct-pill">已通过 ${sw.passed.length} · 已驳回 ${sw.rejected.length}</span></div>
    ${sw.items.length === 0 ? `<label>粘贴 JSON 数组（如 <code>[{"title":"题1","content":"..."}]</code>）或每行一条待审条目<textarea id="ctSwipeInput" rows="7" placeholder='[{"title":"AI基础-01","content":"什么是Transformer注意力机制？"}]'></textarea></label><button type="button" id="ctSwipeLoad" class="ct-btn-primary">开始快筛</button>` :
      cur ? `<div class="ct-swipe-card"><div class="ct-swipe-progress">第 ${sw.index + 1} / ${sw.items.length} 条</div><h3>${esc(cur.title || ('条目 #' + (sw.index + 1)))}</h3><pre>${esc(cur.content || JSON.stringify(cur, null, 2))}</pre><input id="ctSwipeReason" placeholder="若驳回，一句话写原因（可选）"><div class="ct-card-actions"><button type="button" id="ctSwipeReject">✕ 驳回（进修改清单）</button><button type="button" id="ctSwipePass" class="ct-btn-primary">✓ 通过</button><button type="button" id="ctSwipeReset">重新导入</button></div></div>` :
      `<div class="ct-swipe-done"><h3>本批 ${sw.items.length} 条已全部筛完</h3><p>通过 ${sw.passed.length} 条，驳回 ${sw.rejected.length} 条。</p><div class="ct-card-actions">${sw.rejected.length ? '<button type="button" id="ctSwipePublish" class="ct-btn-primary">将驳回项发布为 AI 评审卡</button>' : ''}<button type="button" id="ctSwipeReset">开始下一批</button></div></div>`}
  </div>`;
  const loadBtn = $('#ctSwipeLoad');
  if (loadBtn) loadBtn.onclick = () => {
    const raw = $('#ctSwipeInput').value.trim();
    if (!raw) return;
    let items = [];
    try {
      const parsed = JSON.parse(raw);
      if (Array.isArray(parsed)) items = parsed.map((x, idx) => typeof x === 'string' ? {title: `条目 #${idx + 1}`, content: x} : x);
    } catch (_) {
      items = raw.split('\n').map(s => s.trim()).filter(Boolean).map((line, idx) => ({title: `条目 #${idx + 1}`, content: line}));
    }
    collabUI.swipe = {items, index: 0, passed: [], rejected: []};
    collabRenderSwipe(topic);
  };
  const passBtn = $('#ctSwipePass');
  if (passBtn) passBtn.onclick = () => { sw.passed.push(cur); sw.index++; collabRenderSwipe(topic); };
  const rejectBtn = $('#ctSwipeReject');
  if (rejectBtn) rejectBtn.onclick = () => { sw.rejected.push({item: cur, reason: $('#ctSwipeReason').value.trim() || '质量不达标需重修'}); sw.index++; collabRenderSwipe(topic); };
  const resetBtn = $('#ctSwipeReset');
  if (resetBtn) resetBtn.onclick = () => { collabUI.swipe = {items: [], index: 0, passed: [], rejected: []}; collabRenderSwipe(topic); };
  const pubBtn = $('#ctSwipePublish');
  if (pubBtn) pubBtn.onclick = collabAction(async () => {
    const body = sw.rejected.map((r, i) => `${i + 1}. [BUG] ${r.item.title || ('条目 ' + (i + 1))}：${r.reason}`).join('\n');
    await api(collabURL(topic.id) + '/entries', {method:'POST', body:JSON.stringify({
      kind: 'ai_audit',
      authorKind: 'human',
      agentName: '快筛审校清单',
      commitSha: topic.headCommitSha || '',
      summary: `快筛审校：通过 ${sw.passed.length} / 驳回 ${sw.rejected.length}`,
      bodyMarkdown: body,
    })});
    collabUI.swipe = {items: [], index: 0, passed: [], rejected: []};
    collabUI.centerTab = 'doc';
    await collabRefreshCards(topic.id);
    collabRender();
    toast('已将驳回项发布为评审卡');
  });
}

function collabRequestId() {
  return crypto.randomUUID?.() || Array.from(crypto.getRandomValues(new Uint32Array(4))).join('-');
}
function collabPost(id, path, payload) {
  collabBumpRefresh();
  return api(collabURL(id) + path, {method:'POST', body:JSON.stringify(payload)});
}
function collabPrompt({topic:t, entries, sources, rules}) {
  const context = entries.map(e => [
    e.kind, e.stance, e.summary, e.kind === 'ai_audit' && e.items?.length ? '' : e.bodyMarkdown,
    ...(e.items || []).filter(i => !i.dismissed).map(i => [i.text, i.humanNote].join(' ')),
  ].filter(Boolean).join('\n'));
  const ruleLines = (rules || []).map(r => `- [${r.id}@v${r.version || 1} | ${r.scope || 'project'}] ${r.title}：${r.content || ''}${r.acceptanceCheck ? '（验收项：' + r.acceptanceCheck + '）' : ''}`);
  return [
    '# 协作议题：' + t.title, '议题 ' + t.id, t.repositoryId, t.baseBranch, t.headCommitSha,
    t.contextVersion ? '上下文版本：v' + t.contextVersion : '',
    '请按以下已批准规则和最新决议处理文档，将结果、产物位置和验证情况回写到同一议题。',
    ruleLines.length ? '## 本次生效的已批准规则\n' + ruleLines.join('\n') : '',
    t.docMarkdown, '## 源头素材', ...sources.map(s => s.repoRelativePath || s.fileName),
    '## 时间线（以最新修改要求为准，排除已划掉的评审项）', ...context,
  ].filter(Boolean).join('\n\n');
}
async function collabAstraReview(t) {
  const button = $('#ctAstraReview');
  if (button.disabled) return;
  const workspacePath = (await afPrompt({
    title:'Astra 自动审查', label:'本机工作区路径',
    message:'审查未提交的改动，并将结果发布到当前议题。',
    defaultValue:button.dataset.workspacePath || '',
  }))?.trim();
  if (!workspacePath || collabUI.detail?.topic !== t) return;
  button.disabled = true;
  button.textContent = '审查中…';
  try {
    let response;
    try {
      response = await fetch('http://127.0.0.1:17390' + collabURL(t.id) + '/astra-review', {
        method:'POST', credentials:'omit', redirect:'error', signal:AbortSignal.timeout(195000),
        headers:{'Content-Type':'application/json'},
        body:JSON.stringify({workspacePath, uncommitted:true}),
      });
    } catch (err) {
      toast(err.name === 'TimeoutError' ? '审查请求超时，请刷新议题查看结果' : '无法连接本机 Companion，请确认已启动并允许当前页面访问');
      return;
    }
    const result = await response.json().catch(() => null);
    if (!response.ok || !result?.ok) throw new Error(result?.error || 'Astra 审查失败，请检查 Companion 版本');
    button.dataset.workspacePath = workspacePath;
    await collabRefreshCards(t.id);
  } finally {
    button.disabled = false;
    button.textContent = 'Astra 自动审查';
  }
}
function collabMarkRunning(t, loop) {
  const d = collabUI.detail;
  if (d?.topic !== t) return;
  d.run = {id:loop.id, status:'running', createdAt:loop.updatedAt || new Date().toISOString()};
  collabUI.refresh = null;
  collabHandoffs.set(t.id, {id:loop.id, at:Date.now(), snapshot:collabSnapshot(d)});
  collabRenderProgress();
  collabUpdatePromoteHint();
}
function collabLoopActive(loop) {
  return ['queued','running','verifying'].includes(loop?.status);
}
async function collabStart(t, overrideDeviceId = '') {
  collabBumpRefresh();
  const start = $('#ctStart'), save = $('#ctSave'), tool = $('#ctTool').value;
  if (start.dataset?.busy === '1') return;
  const curDetail = collabUI.detail?.topic === t ? collabUI.detail : null;
  const curProgress = curDetail ? collabProgress(curDetail) : null;
  if (!overrideDeviceId && curProgress && collabStartForbidden(curProgress)) return;
  if (!overrideDeviceId && (start.disabled || start.dataset?.waitBlocked === '1' || start.dataset?.queuedBlocked === '1')) return;
  const openTR = collabUI.detail?.takeoverRequest?.status === 'open' ? collabUI.detail.takeoverRequest : null;
  let confirmToolSwitch = false;
  if (openTR && openTR.toolExplicit && openTR.requestedTool) {
    const want = String(openTR.requestedTool).trim().toLowerCase();
    const chosen = String(tool || '').trim().toLowerCase();
    if (want && chosen && chosen !== want) {
      const fromLbl = want === 'codex' ? 'Codex' : (want === 'claude' ? 'Claude Code' : want);
      const toLbl = chosen === 'codex' ? 'Codex' : (chosen === 'claude' ? 'Claude Code' : chosen);
      if (typeof afConfirm === 'function' && !(await afConfirm(`发起人已明确指定使用 ${fromLbl}，确认改用 ${toLbl} 接手？`))) return;
      confirmToolSwitch = true;
    }
  }
  if (!$('#ctDoc').checkValidity()) {
    $('[data-center-tab="doc"]').click();
    $('#ctDoc').reportValidity();
    return;
  }
  if (!start.dataset) start.dataset = {};
  start.dataset.busy = '1';
  start.disabled = save.disabled = true;
  try {
    if (collabUI.detail?.remoteConflict) {
      const savedOk = await collabSaveBeforeAccept(collabUI.detail, {actionLabel: '开始处理', retryLabel: '开始处理'});
      if (!savedOk) return;
    } else {
      await collabSave(t);
    }
    if (collabUI.detail?.topic !== t) return;
    collabIndicators(t);
    if (collabDirty(docDrafts[t.id], t)) throw new Error('保存期间文档有新修改，请再次开始处理');
    if (collabUI.detail?.remoteConflict) throw new Error('文档已被其他协作者更新，请刷新核对后再启动');
    const detail = collabUI.detail;
    const availList = Array.isArray(detail.availableDevices) ? detail.availableDevices : [];
    const peerCands = (detail.takeoverCandidates || []).filter(u => u && u.hasOnlineDevice);
    if (!overrideDeviceId && !t.executorDeviceId && detail.canHandoff === true && availList.length === 0 && (peerCands.length > 0 || start.dataset?.peerTakeover === '1' || start.dataset?.noDevice === '1')) {
      detail.devicePrompt = {
        code: 'no_available_device',
        message: peerCands.length > 0
          ? '你当前无本机在线设备，请选择在线同事接手处理'
          : '当前暂无可用在线执行设备，可在本机启动并登录 Companion 或请同事接手',
        devices: [],
        tool,
        toolExplicit: !!collabUI.toolExplicit,
      };
      collabRenderProgress();
      const picker = typeof $ === 'function' ? $('#ctDevicePicker') : null;
      (picker?.querySelector?.('#ctTakeoverAssignee') || picker?.querySelector?.('#ctDeviceRefresh') || picker)?.focus?.();
      picker?.scrollIntoView?.({ block: 'nearest' });
      return;
    }
    const workspacePath = t.workspacePath || detail.workspacePath || detail.run?.workspacePath || state.workspacePath;
    const worktreeId = t.worktreeId || detail.worktreeId || detail.run?.worktreeId;
    const requestId = collabRequestId();
    // Freeze authoritative context snapshot + scoped approved rules on the shared server first.
    let dispatchRes = null;
    try {
      const dispatchBody = {
        requestId,
        tool,
        expectedUpdatedAt: t.updatedAt,
        expectedContextVersion: t.contextVersion || 0,
        expectedRound: Number(t.activeRound || detail.run?.round || 0),
        confirmToolSwitch,
      };
      if (overrideDeviceId) dispatchBody.deviceId = overrideDeviceId;
      try {
        dispatchRes = await collabPost(t.id, '/dispatch', dispatchBody);
      } catch (err) {
        if (err?.code === 'tool_switch_confirmation_required' && !confirmToolSwitch) {
          const want = err?.body?.requestedTool || openTR?.requestedTool || '指定工具';
          const sel = err?.body?.selectedTool || tool || '当前工具';
          if (typeof afConfirm === 'function' && !(await afConfirm(`发起人已明确指定使用 ${want}，确认改用 ${sel} 接手？`))) return;
          dispatchBody.confirmToolSwitch = true;
          dispatchRes = await collabPost(t.id, '/dispatch', dispatchBody);
        } else {
          throw err;
        }
      }
    } catch (err) {
      if (err?.status === 404 || String(err?.message || '').includes('HTTP 404')) {
        dispatchRes = null; // Legacy server without /dispatch endpoint.
      } else if (err?.code === 'no_available_device' || err?.code === 'device_required' || err?.code === 'tool_not_supported') {
        const rawDevices = Array.isArray(err?.body?.devices) ? err.body.devices : (err.code === 'tool_not_supported' ? [] : (detail.availableDevices || []));
        let promptCode = err.code;
        let devices = rawDevices;
        let promptMsg = err.message || '还没开始，请选择执行设备';
        if (promptCode === 'device_required' && rawDevices.length > 0 && tool) {
          const compat = rawDevices.filter(dev => collabDeviceSupportsTool(dev, tool));
          if (compat.length === 0) {
            promptCode = 'tool_not_supported';
            devices = [];
            promptMsg = `当前在线设备不支持 ${tool}，请切换工具或请同事接手`;
          } else {
            devices = compat;
            if (devices.length === 1 && String(promptMsg).includes('多台')) {
              promptMsg = '请确认要使用的执行设备';
            }
          }
        }
        detail.devicePrompt = {
          code: promptCode,
          message: promptMsg,
          devices,
          unassigned: !!err?.body?.unassigned,
          tool,
          toolExplicit: !!collabUI.toolExplicit || promptCode === 'tool_not_supported',
        };
        if (devices.length) detail.availableDevices = devices;
        collabRenderProgress();
        toast(detail.devicePrompt.message);
        return;
      } else {
        if (err?.code === 'topic_pending_acceptance' || err?.code === 'topic_already_resolved') {
          await collabRefreshCards(t.id);
          const resEl = typeof $ === 'function' ? $('#ctResult') : null;
          resEl?.focus?.();
          resEl?.scrollIntoView?.({ block: 'nearest' });
          toast(err.message || '该议题已有待验收结果，请先查看结果');
          return;
        }
        if (err?.code === 'topic_conflict' || err?.code === 'topic_waiting_human' || err?.code === 'round_conflict' || String(err?.message || '').includes('更新') || String(err?.message || '').includes('冲突')) {
          if (err?.body?.current && collabUI.detail?.topic?.id === t.id) {
            collabSyncServerTopic(collabUI.detail, err.body.current);
            collabRenderConflictPanel(collabUI.detail.topic);
          }
          await collabRefreshCards(t.id);
        }
        throw err;
      }
    }
    detail.devicePrompt = null;
    if (dispatchRes?.alreadyActive) {
      const off = collabOfflineSwitchState(detail, detail.run?.targetDevice || t.executorDeviceId);
      if (off.executorOffline && detail.canHandoff === true && off.altDevices.length > 0) {
        detail.devicePrompt = {
          code: 'executor_offline',
          message: dispatchRes.pendingReply
            ? '答复已保存，原电脑离线，可切换到其他在线设备继续'
            : `${collabFormatDeviceLabel(detail.run?.targetDeviceName || t.executorDeviceName)} 已离线，请选择其他在线设备继续`,
          devices: off.altDevices,
          handoff: true,
        };
        collabRenderProgress();
        toast(detail.devicePrompt.message);
        return;
      }
      if (dispatchRes.pendingReply) {
        toast(dispatchRes.deviceOnline ? '答复已保存，正在等待执行设备接收' : '答复已保存，原电脑离线，等待恢复或切换设备');
      } else {
        toast(dispatchRes.pendingAdoption ? '当前已有进行中的执行轮次；新决议将在下一安全阶段采纳' : '当前已有进行中的执行轮次');
      }
      await collabRefreshCards(t.id);
      return;
    }
    const promptMarkdown = dispatchRes?.promptMarkdown || collabPrompt(detail);
    const contextVersion = dispatchRes?.contextVersion || t.contextVersion || 1;
    const ruleRefs = dispatchRes?.ruleRefs || detail.rules || [];
    const commandId = dispatchRes?.command?.id || '';
    const round = dispatchRes?.run?.round || t.activeRound || 1;
    const linkedIssueId = dispatchRes?.linkedIssue?.id || t.linkedIssueId || '';
    if (dispatchRes?.targetDeviceId) {
      t.executorDeviceId = dispatchRes.targetDeviceId;
      if (dispatchRes.targetDeviceName) t.executorDeviceName = dispatchRes.targetDeviceName;
    }
    if (dispatchRes?.linkedIssue) {
      detail.linkedIssue = { ...dispatchRes.linkedIssue };
    }
    if (dispatchRes?.run) {
      detail.run = dispatchRes.run;
      detail.latestRun = dispatchRes.run;
      if (dispatchRes.run.round) t.activeRound = dispatchRes.run.round;
      if (dispatchRes?.topic?.status) {
        t.status = dispatchRes.topic.status;
      } else if (t.status === 'draft') {
        t.status = 'active';
      }
      const statusSel = typeof $ === 'function' ? $('#ctDoc')?.elements?.status : null;
      if (statusSel && !collabDirty(docDrafts[t.id], t)) {
        statusSel.value = t.status;
      }
      collabSyncTopicNavMeta(t);
      if (detail.linkedIssue?.status === 'cancelled') {
        detail.linkedIssue = { ...detail.linkedIssue, status: 'in_progress' };
      }
    }
    if (dispatchRes?.command) detail.commands = [...(detail.commands || []), dispatchRes.command];
    if (dispatchRes?.run) collabRenderProgress();
    const devLabel = collabFormatDeviceLabel(dispatchRes?.targetDeviceName || t.executorDeviceName);
    $('#ctManual').hidden = true;
    try {
      const response = await fetch('http://127.0.0.1:17390' + collabURL(t.id) + '/drop', {
        method:'POST', credentials:'omit', redirect:'error', signal:AbortSignal.timeout(8000),
        headers:{'Content-Type':'application/json'},
        body:JSON.stringify({
          topicId:t.id, tool, wake:true, promptMarkdown, workspacePath, worktreeId, requestId,
          targetDeviceId: dispatchRes?.targetDeviceId || '',
          basePromptMarkdown: dispatchRes?.basePromptMarkdown || '',
          rulesMarkdown: dispatchRes?.rulesMarkdown || '',
          hasRules: !!dispatchRes?.hasRules,
          expectedUpdatedAt:t.updatedAt, expectedContextVersion:t.contextVersion || 0,
          contextVersion, commandId, round, ruleRefs, linkedIssueId,
          verifyCmd:t.verifyCmd || '', maxAttempts:t.maxAttempts || 0, maxDurationSec:t.maxDurationSec || 0,
        }),
      });
      const result = response.status === 204 ? {} : await response.json();
      if (!response.ok) {
        if (dispatchRes?.targetDeviceId) {
          collabRenderProgress();
          toast(dispatchRes.deviceOnline ? collabWaitDeviceText('已保存，正在等', dispatchRes?.targetDeviceName || t.executorDeviceName, '接收') : collabWaitDeviceText('任务已保存，', dispatchRes?.targetDeviceName || t.executorDeviceName, '恢复后继续，无需再次提交'));
          return;
        }
        toast(result.error || '本机未接收处理请求');
        return;
      }
      if (!result.ok || !result.woke || !collabLoopActive(result.loop)) {
        if (dispatchRes?.targetDeviceId) {
          collabRenderProgress();
          toast(collabWaitDeviceText('已保存，正在等', dispatchRes?.targetDeviceName || t.executorDeviceName, '接收'));
          return;
        }
        toast(result.error || '材料已同步，后台未确认启动');
        return;
      }
      collabMarkRunning(t, result.loop);
    } catch (_) {
      if (dispatchRes?.targetDeviceId) {
        collabRenderProgress();
        toast(dispatchRes.deviceOnline ? collabWaitDeviceText('已保存，正在等', dispatchRes?.targetDeviceName || t.executorDeviceName, '接收') : collabWaitDeviceText('任务已保存，', dispatchRes?.targetDeviceName || t.executorDeviceName, '恢复后继续，无需再次提交'));
        return;
      }
      try {
        await navigator.clipboard.writeText(promptMarkdown);
        toast('本机未确认接收。Drop 指令已复制，请检查工具，未启动时粘贴运行');
      } catch (_) {
        if (collabUI.detail?.topic === t) {
          const manual = $('#ctManual');
          manual.hidden = false; manual.value = promptMarkdown; manual.select();
          toast('本机未确认接收，请手动复制指令并粘贴到处理工具');
        }
      }
      return;
    }
    toast('已启动后台持续处理');
  } finally {
    if (start.dataset) delete start.dataset.busy;
    save.disabled = false;
    start.disabled = start.dataset?.waitBlocked === '1' || start.dataset?.queuedBlocked === '1';
    if (collabUI.detail?.topic === t) collabRenderProgress();
  }
}

function collabSnapshot(d) {
  return JSON.stringify([d.run?.id, d.run?.round, d.run?.verdict, d.run?.status, d.sheet?.currentCandidate?.id,
    d.sheet?.currentCandidate?.verificationStatus, d.sheet?.currentCandidate?.latestStage,
    d.entries.findLast(e => e.kind === 'ai_session' || e.kind === 'fix_receipt')?.id,
    d.entries.findLast(e => ['question','disagree'].includes(e.stance))?.id,
    (d.commands || []).filter(c => c.status === 'queued' || c.status === 'claimed').map(c => c.id)]);
}
function collabVerifiedReceipt(entries) {
  for (let i = (entries || []).length - 1; i >= 0; i--) {
    const e = entries[i];
    if (e.kind !== 'fix_receipt') continue;
    const meta = collabSafeJSON(e.metaJson);
    if (meta && meta.source === 'loop' && (meta.status === 'review' || meta.status === 'done')) {
      return {...e, _meta: meta};
    }
  }
  return null;
}
function collabDeviceSupportsTool(dev, tool) {
  const want = String(tool || '').trim().toLowerCase();
  if (!want || !Array.isArray(dev?.tools) || !dev.tools.length) return true;
  return dev.tools.some(x => String(x || '').trim().toLowerCase() === want);
}
function collabOfflineSwitchState(d, targetDeviceId) {
  const id = String(targetDeviceId || '').trim();
  const executorOffline = !!id && d.executorDevice?.id === id && d.executorDevice?.status === 'offline';
  if (!executorOffline) return {executorOffline: false, altDevices: []};
  const wantTool = d.topic?.executorTool || d.run?.builderModel || '';
  const altDevices = (d.availableDevices || []).filter(dev =>
    dev && dev.id && dev.id !== id && dev.status === 'online' && collabDeviceSupportsTool(dev, wantTool)
  );
  return {executorOffline: true, altDevices};
}
function collabQuestionForMe(q, topic) {
  if (typeof q?.forMe === 'boolean') return q.forMe;
  const myUID = Number(state.currentUser?.id || 0);
  const assigneeUID = Number(q?.assigneeUserId || 0);
  if (myUID > 0 && assigneeUID > 0) return myUID === assigneeUID;
  const assigneeName = String(q?.assignee || topic?.updatedBy || topic?.createdBy || '').trim();
  const meLogin = String(state.currentUser?.loginName || '').trim();
  const meName = String(state.currentUser?.name || state.currentUser?.chineseName || '').trim();
  if (!(meLogin || meName)) return true;
  return assigneeName === meLogin || assigneeName === meName;
}
function collabProgress(d) {
  const {topic, entries, sheet} = d;
  const run = d.run || d.latestRun || null;
  const candidate = sheet?.currentCandidate;
  const ai = entries.findLast(e => e.kind === 'ai_session' && (e.summary || e.bodyMarkdown || e.sessionTranscript));
  const receipt = collabVerifiedReceipt(entries);
  const allQuestions = Array.isArray(d.questions) ? d.questions : collabExtractQuestions(entries);
  const openBlocking = allQuestions.filter(q => !q.status || q.status === 'open');
  const repliedBlocking = allQuestions.filter(q => q.status === 'replied');
  const allPendingCmds = (d.commands || []).filter(c => c.status === 'queued' || c.status === 'claimed');
  const pendingCmds = allPendingCmds.filter(c => c.kind !== 'cancel');
  const pendingReplyCmd = pendingCmds.findLast(c => c.kind === 'reply');
  const pendingContinueCmd = pendingCmds.findLast(c => c.kind === 'continue' || c.kind === 'start');
  const awaitingStopCmd = (d.commands || []).findLast(c => c.status === 'awaiting_stop');
  const waitingRuleFixCmd = (d.commands || []).findLast(c => c.status === 'waiting_rule_fix');
  const waitingCatalogCmd = (d.commands || []).findLast(c => c.status === 'waiting_catalog');
  const latestRejectedCmd = (d.commands || []).findLast(c => c.status === 'rejected' && c.kind !== 'cancel');
  const activeCancelCmd = allPendingCmds.findLast(c => c.kind === 'cancel');
  const questions = entries.slice(entries.findLastIndex(e => e.stance === 'decision') + 1)
    .filter(e => ['question','disagree'].includes(e.stance) && !e.resolved);
  const handoff = collabHandoffs.get(topic.id);
  const recent = handoff && Date.now() - handoff.at < 90000 && handoff.snapshot === collabSnapshot(d);
  const verdict = run?.status || run?.verdict;
  const receiptTime = Date.parse(receipt?.createdAt) || 0;
  const resultTime = Math.max(Date.parse(candidate?.createdAt) || 0, Date.parse(ai?.createdAt) || 0, receiptTime);
  const runTime = Math.max(Date.parse(run?.updatedAt) || 0, Date.parse(run?.createdAt) || 0);
  const receiptMatchesRun = (() => {
    if (!receipt || !run) return false;
    const meta = receipt._meta || {};
    const runRound = Number(run.round || 0);
    const rcptRound = Number(meta.round || 0);
    if (runRound > 0 && rcptRound > 0 && rcptRound !== runRound) return false;
    if (run.leaseId && meta.leaseId) return meta.leaseId === run.leaseId;
    if (runRound > 0 && rcptRound === runRound) {
      if (meta.runId && (meta.runId === run.instanceId || meta.runId === run.id)) return true;
      return !!(receiptTime && receiptTime >= runTime);
    }
    if (meta.runId && meta.runId === run.id) return true;
    return !!(receiptTime && runTime && receiptTime >= runTime);
  })();
  const isNewerActiveRound = run && ['queued','queued_for_device','waiting_catalog','stopping_old_device','stop_unconfirmed','running','verifying'].includes(verdict) && Number(run.round || 0) > Number(candidate?.round || 0);
  const stopUnconfirmed = verdict === 'stop_unconfirmed' || (verdict === 'stopping_old_device' && d.handoffStopState === 'stop_unconfirmed');
  const handoffInitiator = String(d.handoffInitiatedBy || '').trim();
  const meLogin = String(state.currentUser?.loginName || '').trim();
  const meName = String(state.currentUser?.name || '').trim();
  const isPeerHandoff = !!handoffInitiator && handoffInitiator !== meLogin && handoffInitiator !== meName;
  const peerHandoffMsg = isPeerHandoff ? `${handoffInitiator} 已发起转交，正在等原电脑停止，无需操作` : '';
  const hasPendingReply = !!pendingReplyCmd || repliedBlocking.length > 0;
  const takeoverRequest = d.takeoverRequest || null;
  const hasOpenTakeover = takeoverRequest?.status === 'open';
  const latestRun = run && (!runTime || runTime >= resultTime || isNewerActiveRound) && !(receiptMatchesRun && ['pending','running','queued','verifying'].includes(verdict));
  const accepted = candidate?.latestStage === 'business_accepted' || sheet?.deliveryStage === 'business_accepted';
  const hasNextStage = sheet?.deliveryStage === 'awaiting_target_env' || (accepted && candidate?.requiredTargetEnv && candidate.requiredTargetEnv !== (candidate.receipts?.at(-1)?.env || candidate.targetEnv));
  const targetDeviceId = run?.targetDevice || topic.executorDeviceId || '';
  const targetDeviceName = run?.targetDeviceName || topic.executorDeviceName || '';
  const devLabel = collabFormatDeviceLabel(targetDeviceName);
  const {executorOffline, altDevices} = collabOfflineSwitchState(d, targetDeviceId || pendingContinueCmd?.targetDeviceId || '');
  const isNewerCancelledRound = !!run && verdict === 'cancelled' && Number(run.round || 0) > Number(candidate?.round || 0);
  const runCancelled = verdict === 'cancelled' && (!!latestRun || isNewerCancelledRound) && !(accepted && topic.status === 'resolved') && !pendingContinueCmd && !hasOpenTakeover && !stopUnconfirmed && !(awaitingStopCmd && activeCancelCmd);
  const waitingRuleFix = !runCancelled && (verdict === 'waiting_rule_fix' || !!waitingRuleFixCmd);
  const waitingCatalog = !runCancelled && !waitingRuleFix && (verdict === 'waiting_catalog' || !!waitingCatalogCmd);
  const effOpenBlocking = runCancelled ? [] : openBlocking;
  const effRepliedBlocking = runCancelled ? [] : repliedBlocking;
  const effQuestions = runCancelled ? [] : questions;
  const effHasPendingReply = runCancelled ? false : hasPendingReply;
  const canRestart = d.canHandoff === true;
  const baseRound = Math.max(1, Number(run?.round || topic?.activeRound || 1), Number(pendingContinueCmd?.round || 0));
  const candRound = Number(candidate?.round || 0) || (parseInt(String(candidate?.versionLabel || '').replace(/^V/i, ''), 10) || 0);
  const cmdTargetRound = Number(pendingContinueCmd?.targetRound || 0);
  const queuedContinueNextRound = (pendingContinueCmd?.kind === 'continue' && (candidate?.latestStage === 'returned' || cmdTargetRound > 0))
    ? Math.max(candRound, cmdTargetRound, 1) + 1
    : 0;
  const roundNo = Math.max(baseRound, queuedContinueNextRound);
  let status = '', headline = '', primaryAction = '', offlineSwitch = false, isQueued = false;
  const candStale = !!candidate && (candidate.stale || candidate.needsReverify);
  const candArtifactsIncomplete = candidate?.sourceKind === 'loop_verified' && Number(candidate?.artifactsOmittedCount || 0) > 0 && candidate?.artifactsComplete === false;
  const candIncomplete = (candidate?.sourceKind === 'loop_verified' && !candidate?.evidenceComplete) || candArtifactsIncomplete;
  const pendingReverify = candStale && candidate.latestStage !== 'returned' && (pendingContinueCmd || (isNewerActiveRound && ['queued','queued_for_device','running','verifying'].includes(verdict)));
  const staleOldLabel = collabArtifactFormat(candidate) || candidate?.versionLabel || '旧版成果';
  if (recent && !executorOffline && !runCancelled) {
    status = '正在处理';
    headline = `${targetDeviceName || run?.builderModel || topic.executorTool || 'AI'} 正在处理第 ${run?.round || 1} 轮，可以关闭页面`;
    primaryAction = '查看进展';
  } else if (d.devicePrompt) {
    status = '等待执行设备';
    headline = d.devicePrompt.message || '还没开始，请选择执行设备';
    primaryAction = d.devicePrompt.handoff ? '切换设备' : '选择设备';
  } else if (stopUnconfirmed) {
    if (isPeerHandoff) {
      status = '等待确认停止';
      const rawStopReason = String(d.handoffStopReason || '').trim();
      const parenMatch = rawStopReason.match(/[（(]([^）)]+)[）)]/);
      const briefStopCause = parenMatch
        ? parenMatch[1].trim()
        : (rawStopReason.replace(/^暂时无法确认原电脑已停止[（(]?/, '').replace(/[）)]?[；;].*$/, '').trim() || '原设备超时未确认停止');
      headline = d.canHandoff === true
        ? `${handoffInitiator} 已发起转交，暂未确认原电脑停止（${briefStopCause}）；通常由发起人处理，你也可核对原设备产物后协助决定`
        : `${handoffInitiator} 已发起转交，暂未确认原电脑停止（${briefStopCause}）；请等待发起人或负责人确认`;
      primaryAction = '';
    } else {
      status = '需要你补充';
      headline = d.handoffStopReason || '暂时无法确认原电脑已停止，旧进程可能仍在运行；请核对后再决定是否强制接管';
      primaryAction = '确认接管';
    }
  } else if (verdict === 'stopping_old_device' || (awaitingStopCmd && activeCancelCmd)) {
    status = '等待执行设备';
    headline = peerHandoffMsg || '正在停止原设备，尚未接手（已请求停止，未确认前不会自动启动新设备）';
    primaryAction = '查看进展';
  } else if (runCancelled) {
    status = '已取消';
    const owner = topic.createdBy || topic.updatedBy || '项目负责人';
    const rawMsg = String(run?.summary || '').trim();
    const baseMsg = !rawMsg
      ? `第 ${roundNo} 轮已取消`
      : (/第\s*\d+\s*轮/.test(rawMsg) ? rawMsg : `第 ${roundNo} 轮已取消：${rawMsg}`);
    headline = canRestart
      ? (baseMsg.includes('重新开始') ? baseMsg : `${baseMsg}；如需继续请点击「重新开始」`)
      : `${baseMsg}；你暂无权重启，请联系 ${owner} 重新开始`;
    primaryAction = canRestart ? '重新开始' : '';
  } else if (effOpenBlocking.length > 0) {
    // Plain discussion decisions never override an open blocking question.
    const activeQ = effOpenBlocking.at(-1);
    const qAssignee = String(activeQ?.assignee || topic.updatedBy || topic.createdBy || '负责人').trim();
    const qForMe = collabQuestionForMe(activeQ, topic);
    status = qForMe ? '等你确认' : `等 ${qAssignee} 确认`;
    headline = activeQ?.prompt || '需要业务确认后继续当前任务';
    primaryAction = qForMe ? '答复并继续' : '代答并继续';
  } else if (waitingRuleFix) {
    status = '等待规则精简';
    const rawRuleMsg = String(waitingRuleFixCmd?.rejectReason || run?.lastError || '').trim();
    if (rawRuleMsg) {
      headline = rawRuleMsg;
    } else if (waitingRuleFixCmd?.kind === 'reply' || repliedBlocking.length > 0) {
      headline = '答复已保存，等待规则精简';
    } else if (waitingRuleFixCmd?.kind === 'continue') {
      headline = '修改要求已保存，等待规则精简';
    } else {
      headline = '任务已保存，等待规则精简';
    }
    primaryAction = '';
  } else if (waitingCatalog) {
    isQueued = true;
    status = '等待仓库目录恢复';
    const rawCatMsg = String(run?.lastError || waitingCatalogCmd?.rejectReason || '').trim();
    headline = rawCatMsg
      ? `${rawCatMsg}（任务已保存，目录恢复后将自动继续，无需重复点击开始）`
      : `第 ${roundNo} 轮已排队，正在等待仓库目录恢复后自动继续（无需重复点击开始）`;
    primaryAction = '查看进展';
  } else if (effHasPendingReply) {
    isQueued = true;
    if (executorOffline) {
      status = '等待执行设备';
      if (d.canHandoff === true && altDevices.length > 0) {
        headline = '答复已保存，原电脑离线，可转交其他在线设备继续';
        primaryAction = '';
        offlineSwitch = true;
      } else {
        headline = `答复已保存，原电脑离线，可以关页（等原电脑恢复，已保存：${devLabel}）`;
        primaryAction = '查看进展';
      }
    } else {
      status = '已答复，等待执行端接收';
      headline = `答复已保存，可以关页（等待 ${devLabel} 接收后继续）`;
      primaryAction = '查看进展';
    }
  } else if (latestRun && verdict === 'waiting_human') {
    const wAssignee = String(run?.assignee || topic.updatedBy || topic.createdBy || '负责人').trim();
    const wForMe = collabQuestionForMe({ assignee: wAssignee, assigneeUserId: run?.assigneeUserId, forMe: run?.forMe }, topic);
    status = wForMe ? '等你确认' : `等 ${wAssignee} 确认`;
    headline = run?.humanQuestion || '需要业务确认后继续当前任务';
    primaryAction = wForMe ? '答复并继续' : '代答并继续';
  } else if (pendingReverify) {
    const runningNow = verdict === 'running' || verdict === 'verifying';
    status = runningNow ? '正在处理' : '等待执行设备';
    headline = `已按旧要求生成 ${staleOldLabel}，正在按新要求验证`;
    primaryAction = '查看进展';
  } else if (pendingContinueCmd && (candidate?.latestStage === 'returned' || verdict === 'queued' || verdict === 'queued_for_device' || !collabLoopActive(run))) {
    status = '等待执行设备';
    if (!targetDeviceId && !pendingContinueCmd.targetDeviceId) {
      headline = '还没开始，请选择执行设备';
      primaryAction = '选择设备';
    } else if (executorOffline) {
      isQueued = true;
      if (d.canHandoff === true && altDevices.length > 0) {
        headline = `${devLabel} 已离线，可切换到其他在线设备继续`;
        primaryAction = '';
        offlineSwitch = true;
      } else {
        headline = `等原电脑恢复，已保存（${collabWaitDeviceText('', targetDeviceName, '已离线，恢复后继续')}）`;
        primaryAction = (pendingContinueCmd.kind === 'continue' || candidate?.latestStage === 'returned') ? '查看修改要求' : '查看进展';
      }
    } else if (pendingContinueCmd.kind === 'continue' || candidate?.latestStage === 'returned') {
      isQueued = true;
      const hasDirtyDoc = collabDirty(docDrafts[d.topic?.id], d.topic);
      const hasUnsavedFollowDraft = Boolean(String(followUps[d.topic?.id]?.text || '').trim());
      if (hasDirtyDoc || hasUnsavedFollowDraft) {
        const draftLabel = hasDirtyDoc ? '正文有未保存草稿，离开前请先保存' : '补充说明有未保存草稿，离开前请先提交或清空';
        headline = verdict === 'queued_for_device'
          ? collabWaitDeviceText(`返修要求已提交（${draftLabel}；`, targetDeviceName, '恢复后继续）')
          : collabWaitDeviceText(`返修要求已提交（${draftLabel}；正在等`, targetDeviceName, '接收）');
      } else {
        headline = verdict === 'queued_for_device'
          ? collabWaitDeviceText('修改已保存，可以关页（', targetDeviceName, '恢复后继续）')
          : collabWaitDeviceText('修改已保存，可以关页（正在等', targetDeviceName, '接收）');
      }
      primaryAction = '查看修改要求';
    } else {
      isQueued = true;
      const waitText = verdict === 'queued_for_device' ? collabWaitDeviceText('任务已保存，', targetDeviceName, '恢复后继续') : collabWaitDeviceText('已保存，正在等', targetDeviceName, '接收');
      headline = `第 ${roundNo} 轮已排队，可以关页（${waitText}）`;
      primaryAction = '查看进展';
    }
  } else if (latestRun && ['pending','running','queued','queued_for_device','verifying'].includes(verdict) &&
    !(questions.length && Date.parse(questions.at(-1).createdAt) > runTime)) {
    if (executorOffline && ['queued','queued_for_device','running','verifying'].includes(verdict)) {
      isQueued = true;
      status = '等待执行设备';
      if (d.canHandoff === true && altDevices.length > 0) {
        headline = `${devLabel} 已离线，可切换到其他在线设备继续`;
        primaryAction = '';
        offlineSwitch = true;
      } else {
        headline = `等原电脑恢复，已保存（${collabWaitDeviceText('', targetDeviceName, '已离线，恢复后继续')}）`;
        primaryAction = '查看进展';
      }
    } else if (verdict === 'queued' || verdict === 'queued_for_device') {
      status = '等待执行设备';
      if (!targetDeviceId) {
        headline = '还没开始，请选择执行设备';
        primaryAction = '选择设备';
      } else {
        isQueued = true;
        const waitText = verdict === 'queued_for_device'
          ? collabWaitDeviceText('任务已保存，', targetDeviceName, '恢复后继续')
          : collabWaitDeviceText('已保存，正在等', targetDeviceName, '接收');
        headline = `第 ${roundNo} 轮已排队，可以关页（${waitText}）`;
        primaryAction = '查看进展';
      }
      if (targetDeviceId && takeoverRequest?.status === 'accepted' && takeoverRequest.acceptedBy) {
        headline = `已由 ${takeoverRequest.acceptedBy} 接手，可关闭网页（${headline}）`;
      }
    } else {
      status = '正在处理';
      headline = `${targetDeviceName || run?.builderModel || topic.executorTool || 'AI'} 正在处理第 ${run?.round || 1} 轮，可以关闭页面`;
      primaryAction = '查看进展';
    }
  } else if (latestRun && ['failed','error','rework','rejected'].includes(verdict)) {
    status = '处理失败';
    headline = run?.lastError || run?.summary || latestRejectedCmd?.rejectReason || (verdict === 'rejected' ? '执行端已拒绝本次派发，请升级执行端或转交其他设备' : '执行未通过，请查看原因后重试');
    primaryAction = '重试';
  } else if (accepted && !hasNextStage && topic.status === 'resolved') {
    status = '已验收完成';
    headline = `${candidate?.versionLabel || '当前版本'} 已验收完成，无需再操作`;
    primaryAction = '查看交付记录';
  } else if (accepted && hasNextStage) {
    status = '结果已到';
    headline = `${candidate?.versionLabel || '当前版本'} 已通过当前环境验收，下一步由指定负责人处理目标环境验证`;
    primaryAction = '查看下一步';
  } else if (latestRun && (verdict === 'done' || verdict === 'passed')) {
    if (candStale && candidate?.verificationStatus === 'passed') {
      status = '需要你补充';
      headline = candidate.reverifyReason || `${candidate.versionLabel} 基于旧要求，需按新要求复验`;
      primaryAction = '查看结果';
    } else if (candArtifactsIncomplete) {
      status = '处理失败';
      headline = `${candidate.versionLabel} 交付文件不完整，暂不能复核或签收`;
      primaryAction = '查看结果';
    } else if (candIncomplete) {
      status = '处理失败';
      headline = `${candidate.versionLabel} 证据待补齐，暂不能验收`;
      primaryAction = '查看结果';
    } else if (candStale) {
      status = '需要你补充';
      headline = candidate.reverifyReason || `${candidate.versionLabel} 基于旧要求，需按新要求复验`;
      primaryAction = '查看结果';
    } else {
      status = '结果已到';
      headline = candidate ? `${candidate.versionLabel} 可验收，${candidate.evidenceSummary || '请查看结果与证据'}` : '已收到执行结果，等待同步交付候选';
      primaryAction = '查看结果';
    }
  } else if (candidate?.verificationStatus === 'failed') {
    status = '处理失败';
    headline = `${candidate.versionLabel} 验证失败，需修复并重验`;
    primaryAction = '重试';
  } else if (receiptMatchesRun || (receipt && !candidate)) {
    status = '结果已到';
    headline = `${receipt.summary || '修复回执已到达'}（等待生成待验收候选）`;
    primaryAction = '查看结果';
  } else if (effQuestions.some(e => e.summary !== '继续修改' || !(Date.parse(e.createdAt) < resultTime)) && topic.status !== 'resolved') {
    status = '需要你补充';
    headline = effQuestions.at(-1)?.summary || effQuestions.at(-1)?.bodyMarkdown || '存在待确认问题';
    primaryAction = '查看问题';
  } else if (accepted && hasNextStage) {
    status = '结果已到';
    headline = `${candidate?.versionLabel || '当前版本'} 已通过当前环境验收，下一步由指定负责人处理目标环境验证`;
    primaryAction = '查看下一步';
  } else if (accepted && topic.status === 'resolved') {
    status = '已验收完成';
    headline = `${candidate?.versionLabel || '当前版本'} 已验收完成，无需再操作`;
    primaryAction = '查看交付记录';
  } else if (candidate || ai) {
    if (candStale && candidate?.verificationStatus === 'passed') {
      status = '需要你补充';
      headline = candidate.reverifyReason || `${candidate.versionLabel} 基于旧要求，需按新要求复验`;
    } else if (candArtifactsIncomplete) {
      status = '处理失败';
      headline = `${candidate.versionLabel} 交付文件不完整，暂不能复核或签收`;
    } else if (candIncomplete) {
      status = '处理失败';
      headline = `${candidate.versionLabel} 证据待补齐，暂不能验收`;
    } else if (candStale) {
      status = '需要你补充';
      headline = candidate.reverifyReason || `${candidate.versionLabel} 基于旧要求，需按新要求复验`;
    } else {
      status = '结果已到';
      headline = candidate?.latestStage === 'returned'
        ? `${candidate.versionLabel} 已退回，等待新候选`
        : `${candidate?.versionLabel || 'AI 会话'} 可验收，请查看结果`;
    }
    primaryAction = '查看结果';
  } else if (hasOpenTakeover) {
    const myUID = Number(state.currentUser?.id || 0);
    const isRequester = myUID > 0 && Number(takeoverRequest.requestedByUserId || 0) === myUID;
    const canAccept = collabCanAcceptTakeover(d);
    const assigneeUID = Number(takeoverRequest.assigneeUserId || 0);
    const assigneeLabel = takeoverRequest.assigneeName || (assigneeUID === 0 ? '值班同事' : '同事');
    const summaryNote = takeoverRequest.taskRequirement || takeoverRequest.note || '';
    status = '等待接手';
    if (isRequester) {
      const tn = d.takeoverNotification || null;
      if (tn?.sentCount > 0) {
        const ch = Array.isArray(tn.channels) && tn.channels.length ? tn.channels.join('、') : '项目通知';
        headline = `等 ${assigneeLabel} 接手（已进入对方待办，已通过 ${ch} 通知，可关闭网页）`;
      } else if (tn?.queuedCount > 0) {
        headline = `等 ${assigneeLabel} 接手（已进入对方待办，已加入项目通知队列，可关闭网页）`;
      } else if (tn?.failedCount > 0) {
        headline = `等 ${assigneeLabel} 接手（已进入对方待办，外部通知发送失败，请按需手动提醒）`;
      } else {
        headline = `等 ${assigneeLabel} 接手（已进入对方待办，仅站内提醒，可关闭网页）`;
      }
      primaryAction = '查看进展';
    } else if (!canAccept) {
      headline = `等 ${assigneeLabel} 接手（已指定给 ${assigneeLabel}）`;
      primaryAction = '查看进展';
    } else {
      headline = `${takeoverRequest.requestedBy || '同事'} ${assigneeUID === 0 ? '请求团队接手处理' : '请你接手处理'}${summaryNote ? '：' + summaryNote : ''}`;
      primaryAction = '去接手';
    }
  } else {
    const availCount = Array.isArray(d.availableDevices) ? d.availableDevices.length : 0;
    const peerCands = (d.takeoverCandidates || []).filter(u => u && u.hasOnlineDevice);
    if (d.canHandoff === true && availCount === 0 && peerCands.length > 0) {
      headline = '你当前无本机在线设备，可直接请在线同事接手处理';
      primaryAction = '请同事接手';
    } else if (d.canHandoff === true && Array.isArray(d.availableDevices) && availCount === 0 && Array.isArray(d.takeoverCandidates)) {
      headline = '当前暂无可用在线执行设备，可在本机启动并登录 Companion 或请同事上线后接手';
      primaryAction = '查看恢复指引';
    } else {
      headline = '已整理需求，尚未交给 AI';
      primaryAction = '交给 AI 处理';
    }
  }
  const waitingForReply = !runCancelled && (effOpenBlocking.length > 0 || (!!latestRun && verdict === 'waiting_human') || ((status === '需要你补充' || status === '等你确认' || /^等 .+ 确认$/.test(status)) && (primaryAction === '答复并继续' || primaryAction === '代答并继续')));
  const pendingAcceptance = !runCancelled && status === '结果已到' && candidate?.latestStage !== 'returned' && candidate?.verificationStatus !== 'failed' && !candIncomplete && !candStale;
  const isQueuedOrActive = isQueued || status === '正在处理';
  return {status, headline, primaryAction, candidate, ai, receipt, questions: effQuestions, openBlocking: effOpenBlocking, repliedBlocking: effRepliedBlocking, pendingCmds, accepted, hasNextStage, executorOffline, offlineSwitch, altDevices, hasPendingReply: effHasPendingReply, stopUnconfirmed, verdict, takeoverRequest, isPeerHandoff, peerHandoffMsg, waitingForReply, waitingRuleFix, waitingCatalog, pendingAcceptance, isNewerActiveRound, runCancelled, canRestart, roundNo, isQueued, isQueuedOrActive};
}

function collabStartBlocked(progress) {
  if (!progress) return false;
  if (progress.runCancelled || progress.waitingRuleFix || progress.waitingCatalog) return true;
  if (progress.isQueued || progress.status === '正在处理') return true;
  const hasOpenTakeover = progress.takeoverRequest?.status === 'open';
  return progress.status === '已验收完成'
    || !!progress.pendingAcceptance
    || !!progress.hasPendingReply
    || !!progress.stopUnconfirmed
    || progress.verdict === 'stopping_old_device'
    || hasOpenTakeover;
}

function collabStartForbidden(progress) {
  if (!progress) return false;
  if (progress.runCancelled) return !progress.canRestart;
  if (progress.waitingCatalog) return true;
  if (progress.isQueued || progress.status === '正在处理') return true;
  return progress.status === '已验收完成'
    || !!progress.waitingForReply
    || !!progress.pendingAcceptance
    || !!progress.hasPendingReply
    || !!progress.stopUnconfirmed
    || progress.verdict === 'stopping_old_device';
}

function collabStatusPillText(topic, progress, statusLabels = {draft:'待开始',active:'进行中',resolved:'已解决'}) {
  if (progress?.runCancelled) return `第 ${progress.roundNo || 1} 轮已取消`;
  if (progress?.status === '处理失败') return '执行失败';
  if (progress?.isQueued) return `第 ${progress.roundNo || 1} 轮已排队`;
  return statusLabels[topic?.status] || topic?.status || '';
}

function collabRenderQuestions(d, progress) {
  const host = $('#ctQuestions');
  if (!host) return;
  const items = [...(progress.openBlocking || []), ...(progress.repliedBlocking || [])];
  if (!items.length && progress.runCancelled) {
    const typing = Array.from(host.querySelectorAll?.('[data-reply-form] textarea') || [])
      .map(el => String(el.value || '').trim())
      .find(Boolean);
    if (typing) {
      collabPreservedReplyDrafts.set(d.topic.id, {
        text: typing,
        reason: '任务在输入期间已被取消，已为你保留刚才输入的内容。',
      });
    }
  }
  const preserved = collabPreservedReplyDrafts.get(d.topic.id) || null;
  if (!items.length && !preserved) {
    if (host.innerHTML) { host.innerHTML = ''; host.renderKey = ''; }
    return;
  }
  const esc = escapeHTML;
  const draftHtml = preserved ? `<article class="ct-card ct-preserved-draft" data-preserved-reply-draft>
      <header><div class="ct-card-top"><strong>已保留刚才输入的答复</strong></div><span>任务状态已变化，未提交到已取消的执行</span></header>
      <p class="ct-muted">${esc(preserved.reason)}</p>
      <textarea readonly rows="2" aria-label="已保留的答复内容">${esc(preserved.text)}</textarea>
      <div class="ct-card-actions"><button type="button" data-copy-preserved>复制内容</button><button type="button" data-clear-preserved>清除暂存</button></div>
    </article>` : '';
  const existingDrafts = new Map();
  host.querySelectorAll?.('[data-reply-form]')?.forEach?.(form => {
    const qid = form?.dataset?.replyForm;
    const val = form?.elements?.reply?.value;
    if (qid && typeof val === 'string' && val.length > 0) existingDrafts.set(qid, val);
  });
  const questionById = new Map();
  const rejectedDraftByQid = new Map();
  const html = draftHtml + items.map(q => {
    questionById.set(q.questionId, q);
    const replied = q.status === 'replied';
    const assigneeName = String(q.assignee || d.topic.updatedBy || '议题负责人');
    const isAssignee = collabQuestionForMe(q, d.topic);
    const cardTitle = replied
      ? (progress.waitingRuleFix ? '答复已保存 · 等待规则精简' : '已答复 · 可以关页')
      : (isAssignee ? '需要你决定' : `等 ${assigneeName} 确认（你可代答）`);
    const roleLabel = replied
      ? (progress.waitingRuleFix
        ? `已由 ${q.repliedBy || assigneeName} 回答 · 等待规则精简后继续`
        : `已由 ${q.repliedBy || assigneeName} 回答 · 等待执行设备接收`)
      : (isAssignee ? `等你确认（${assigneeName}），其他成员也可协助` : `主责人：${assigneeName}（同项目成员可代答）`);
    const opts = (q.options || []).map(o => `<button type="button" class="ct-q-opt" data-q-opt="${esc(o)}" data-q-id="${esc(q.questionId)}">${esc(o)}</button>`).join('');
    const repliedNotice = progress.waitingRuleFix
      ? `已提交答复：${esc(q.reply || '')} · 强制规则超出单次完整传达上限，待精简规则后将自动继续，无需重复提交。`
      : `已提交答复：${esc(q.reply || '')} · 现在可以关页，无需停留等待（执行设备确认接收后将自动恢复为「正在处理」）。`;
    const confirmEval = replied ? {isAmbiguousReview: false, eligible: false, staleReason: '', snapshot: null} : collabEvaluateAmbiguousReviewConfirm(q, d);
    const rejectedConfirm = replied ? null : collabFindRejectedConfirmDraft(q, d);
    if (rejectedConfirm) rejectedDraftByQid.set(q.questionId, rejectedConfirm);
    const confirmErr = collabQuestionConfirmErrors.get(d.topic.id + ':' + q.questionId) || '';
    const rejectedNoticeHtml = !replied && rejectedConfirm && !confirmEval.isAmbiguousReview
      ? `<p class="ct-review-confirm-error" role="alert" data-review-confirm-error data-rejected-confirm-cmd="${esc(rejectedConfirm.commandId)}">旧审查确认已被执行端拒绝：${esc(rejectedConfirm.reason || '工作区或审查快照已发生变化')}。原快照已作废且未生成交付候选，已为你恢复刚才输入的说明，可修改后点击「答复并继续」重新执行审查。</p>`
      : '';
    const confirmSnapHtml = confirmEval.isAmbiguousReview ? (() => {
      const snap = confirmEval.snapshot;
      const metaHtml = snap ? `<div class="ct-review-confirm-meta">
        <span>轮次：第 ${snap.round} 轮</span>
        <span>上下文：v${snap.contextVersion}</span>
        <span>决议：R${snap.decisionRevision}</span>
        <span title="${esc(snap.workspaceDigest)}">工作区指纹：<code>${esc(snap.workspaceDigestShort)}</code></span>
        <span title="${esc(snap.businessTreeSha)}">不可变树：<code>${esc(snap.businessTreeShaShort)}</code></span>
      </div>
      <div class="ct-review-confirm-files">
        <p class="ct-muted">本次暂停捕获的变更范围（与上述指纹/树摘要一致）：</p>
        ${snap.changedFiles.length ? `<ul>${snap.changedFiles.map(f => `<li><code>${esc(f)}</code></li>`).join('')}</ul>` : '<p class="ct-muted">（无脏文件清单，仅按不可变树摘要绑定当前提交态）</p>'}
      </div>` : '';
      const staleHtml = !confirmEval.eligible && confirmEval.staleReason
        ? `<p class="ct-review-confirm-stale" role="alert" data-review-confirm-stale>${esc(confirmEval.staleReason)}</p>`
        : '';
      const errHtml = confirmErr
        ? `<p class="ct-review-confirm-error" role="alert" data-review-confirm-error>${esc(confirmErr)}</p>`
        : '';
      const actionHtml = confirmEval.eligible
        ? `<div class="ct-review-confirm-actions">
            <button type="button" class="ct-btn-confirm-review" data-confirm-review-delivery="${esc(q.questionId)}">确认当前快照并交付</button>
            <span class="ct-muted">仅在你已独立核对上方变更与摘要后显式点击；点击「答复并继续」将按普通答复重跑审查，不会直接放行。</span>
          </div>`
        : '';
      return `<div class="ct-review-confirm-box" data-review-confirm-snapshot="${esc(q.questionId)}">
        <div class="ct-review-confirm-head"><strong>待人工确认的自动审查快照</strong><button type="button" class="ct-q-opt" data-refresh-review-snapshot="${esc(q.questionId)}">刷新状态</button></div>
        ${metaHtml}${staleHtml}${errHtml}${actionHtml}
      </div>`;
    })() : '';
    const replyPlaceholder = confirmEval.isAmbiguousReview
      ? '输入普通答复（重跑审查），或填写人工核对说明后再显式点击下方「确认当前快照并交付」'
      : '输入决定后点击答复并继续';
    return `<article class="ct-card ct-question-card" data-question="${esc(q.questionId)}">
      <header><div class="ct-card-top"><strong>${cardTitle}</strong>${q.round ? `<span class="ct-pill">第 ${q.round} 轮</span>` : ''}</div><span>${esc(roleLabel)}</span></header>
      <p>${esc(q.prompt)}</p>
      ${q.impact ? `<p class="ct-muted">影响：${esc(q.impact)}</p>` : ''}
      ${replied ? `<p class="ct-muted">${repliedNotice}</p>` : `${opts ? `<div class="ct-card-actions">${opts}</div>` : ''}${rejectedNoticeHtml}<form data-reply-form="${esc(q.questionId)}"><label>答复（仅用于本次任务，不会自动升级为全员规则）<textarea name="reply" required rows="2" placeholder="${esc(replyPlaceholder)}"></textarea></label><button type="submit" class="ct-btn-primary">答复并继续</button></form>${confirmSnapHtml}`}
    </article>`;
  }).join('');
  const escAttr = v => (typeof CSS !== 'undefined' && typeof CSS.escape === 'function' ? CSS.escape(v) : String(v ?? '').replace(/["\\]/g, '\\$&'));
  const restoreRejectedDrafts = () => {
    for (const [qid, rej] of rejectedDraftByQid.entries()) {
      const form = host.querySelector(`[data-reply-form="${escAttr(qid)}"]`);
      const field = form?.elements?.reply;
      if (!field) continue;
      if (existingDrafts.has(qid)) {
        field.value = existingDrafts.get(qid);
        continue;
      }
      const hydKey = d.topic.id + ':' + rej.commandId;
      if (!collabHydratedRejectedCmds.has(hydKey) && rej.text) {
        collabHydratedRejectedCmds.add(hydKey);
        if (!String(field.value || '').trim()) field.value = rej.text;
      }
    }
    for (const [qid, val] of existingDrafts.entries()) {
      if (rejectedDraftByQid.has(qid)) continue;
      const form = host.querySelector(`[data-reply-form="${escAttr(qid)}"]`);
      if (form?.elements?.reply && !form.elements.reply.value) form.elements.reply.value = val;
    }
  };
  if (host.renderKey === html) {
    restoreRejectedDrafts();
    return;
  }
  host.renderKey = html;
  host.innerHTML = html;
  restoreRejectedDrafts();
  const copyBtn = host.querySelector('[data-copy-preserved]');
  if (copyBtn && preserved) copyBtn.onclick = async () => {
    try { await navigator?.clipboard?.writeText?.(preserved.text); toast('已复制保留内容'); } catch (_) { toast('请从文本框手动复制'); }
  };
  const clearBtn = host.querySelector('[data-clear-preserved]');
  if (clearBtn) clearBtn.onclick = () => {
    collabPreservedReplyDrafts.delete(d.topic.id);
    collabRenderQuestions(d, progress);
  };
  host.querySelectorAll('[data-q-opt]').forEach(btn => btn.onclick = () => {
    const form = host.querySelector(`[data-reply-form="${CSS.escape(btn.dataset.qId)}"]`);
    if (form?.elements?.reply) { form.elements.reply.value = btn.dataset.qOpt; form.elements.reply.focus(); }
  });
  host.querySelectorAll('[data-refresh-review-snapshot]').forEach(btn => btn.onclick = collabAction(async () => {
    const qid = btn.dataset.refreshReviewSnapshot;
    collabQuestionConfirmErrors.delete(d.topic.id + ':' + qid);
    await collabRefreshCards(d.topic.id);
    toast('已刷新最新审查状态');
  }));
  const setQuestionButtonsDisabled = (qid, disabled) => {
    const form = host.querySelector(`[data-reply-form="${escAttr(qid)}"]`);
    const submitBtn = form?.querySelector?.('button');
    if (submitBtn) submitBtn.disabled = disabled;
    const confirmBtn = host.querySelector(`[data-confirm-review-delivery="${escAttr(qid)}"]`);
    if (confirmBtn) confirmBtn.disabled = disabled;
  };
  host.querySelectorAll('[data-reply-form]').forEach(form => form.onsubmit = collabAction(async e => {
    e.preventDefault();
    const qid = form.dataset.replyForm;
    const payload = collabBuildNormalQuestionReplyPayload(form.elements.reply?.value, collabRequestId());
    if (!payload) return;
    const flightKey = d.topic.id + ':' + qid;
    if (collabQuestionInFlight.has(flightKey)) return;
    collabQuestionInFlight.add(flightKey);
    collabQuestionConfirmErrors.delete(flightKey);
    setQuestionButtonsDisabled(qid, true);
    try {
      const res = await collabPost(d.topic.id, '/questions/' + encodeURIComponent(qid) + '/reply', payload);
      collabPreservedReplyDrafts.delete(d.topic.id);
      if (res?.deliveryState === 'waiting_rule_fix') {
        toast(res.message || '答复已保存，等待规则精简');
      } else {
        toast(res?.deviceOnline ? '答复已保存，可以关页（等待执行端接收）' : '答复已保存，可以关页（执行设备恢复后将继续，无需重复提交）');
      }
      await collabRefreshCards(d.topic.id);
    } catch (err) {
      if (err?.status === 409 && ['run_cancelled', 'question_already_replied', 'question_closed', 'question_stale'].includes(err?.code)) {
        collabPreservedReplyDrafts.set(d.topic.id, {
          text: payload.reply,
          reason: err.message || '当前任务已取消或问题已关闭，已为你保留输入内容。',
        });
        toast(err.message || '当前任务已取消，已保留你输入的内容');
        await collabRefreshCards(d.topic.id);
        return;
      }
      throw err;
    } finally {
      collabQuestionInFlight.delete(flightKey);
      setQuestionButtonsDisabled(qid, false);
    }
  }));
  host.querySelectorAll('[data-confirm-review-delivery]').forEach(confirmBtn => confirmBtn.onclick = collabAction(async () => {
    const qid = confirmBtn.dataset.confirmReviewDelivery;
    const q = questionById.get(qid);
    const form = host.querySelector(`[data-reply-form="${escAttr(qid)}"]`);
    const reply = String(form?.elements?.reply?.value || '').trim();
    if (!reply) {
      toast('请先填写人工核对与确认说明，再点击确认当前快照并交付');
      form?.elements?.reply?.focus?.();
      return;
    }
    const flightKey = d.topic.id + ':' + qid;
    const payload = collabBuildConfirmReviewDeliveryPayload(q, d, reply, collabRequestId());
    if (!payload) {
      const check = collabEvaluateAmbiguousReviewConfirm(q, d);
      const staleMsg = check.staleReason || '当前审查快照已失效或缺少绑定信息，已阻止放行；请刷新核对最新状态。';
      collabQuestionConfirmErrors.set(flightKey, staleMsg);
      toast(staleMsg);
      await collabRefreshCards(d.topic.id);
      return;
    }
    if (collabQuestionInFlight.has(flightKey)) return;
    collabQuestionInFlight.add(flightKey);
    collabQuestionConfirmErrors.delete(flightKey);
    setQuestionButtonsDisabled(qid, true);
    try {
      const res = await collabPost(d.topic.id, '/questions/' + encodeURIComponent(qid) + '/reply', payload);
      collabPreservedReplyDrafts.delete(d.topic.id);
      toast(res?.deviceOnline ? '已提交人工审查确认，等待执行端核验快照并交付' : '已保存人工审查确认；执行设备恢复后将核验快照一致性再交付');
      await collabRefreshCards(d.topic.id);
    } catch (err) {
      if (collabIsReviewConfirmStaleError(err)) {
        const msg = (err?.message || '当前审查快照已变更或确认已失效') + '（已阻止放行，请刷新核对最新变更与审查状态）';
        collabQuestionConfirmErrors.set(flightKey, msg);
        collabPreservedReplyDrafts.set(d.topic.id, {
          text: reply,
          reason: msg,
        });
        toast(msg);
        await collabRefreshCards(d.topic.id);
        return;
      }
      const msg = err?.message || '人工确认提交失败，请刷新确认当前状态后再决定。';
      collabQuestionConfirmErrors.set(flightKey, msg);
      toast(msg);
      collabRenderQuestions(d, progress);
      const nextForm = host.querySelector(`[data-reply-form="${escAttr(qid)}"]`);
      if (nextForm?.elements?.reply) nextForm.elements.reply.value = reply;
    } finally {
      collabQuestionInFlight.delete(flightKey);
      setQuestionButtonsDisabled(qid, false);
    }
  }));
}

function collabResultHTML(d, {candidate:c, ai, receipt, questions, accepted, hasNextStage, isNewerActiveRound, verdict, pendingCmds}) {
  if (!c && !ai && !receipt) return '';
  const esc = escapeHTML;
  if (!c && !ai && receipt) {
    const meta = receipt._meta || {};
    const files = meta.files || [];
    const checks = meta.checks || [];
    return `<article class="ct-card ct-receipt" style="overflow-wrap:anywhere">
      <h2>修复回执已到达 · 等待生成待验收候选</h2>
      <p>${esc(receipt.summary || receipt.bodyMarkdown || '已收到本轮修复回执')}</p>
      ${receipt.commitSha ? `<p>版本 <code>${esc(receipt.commitSha)}</code></p>` : ''}
      ${files.map(f => `<p>产物 <code>${esc(f.path)}</code>（${esc(f.change || 'modified')}）</p>`).join('')}
      ${checks.map(ck => `<p>验证：${esc(ck.name)} · ${esc(ck.status)}</p>`).join('')}
      <p class="ct-muted">待平台生成结构化交付候选并核验完整证据后即可验收。</p>
      <div class="ct-card-actions"><button type="button" class="ct-btn-primary" data-accept disabled>等待生成候选</button><button type="button" data-follow>继续修改</button></div>
    </article>`;
  }
  const verified = ({passed:'验证通过',failed:'验证失败',accepted_with_exception:'带例外接受'})[c?.verificationStatus] || '未验证';
  const returned = c?.latestStage === 'returned' || d.sheet?.deliveryStage === 'returned';
  const notCurrent = !!c && c.isCurrent === false;
  const stale = !!c && (c.stale || c.needsReverify);
  const staleByRule = stale && /规则/.test(String(c?.reverifyReason || ''));
  const verifiedLabel = stale
    ? (c?.verificationStatus === 'passed'
      ? (staleByRule ? '旧版本曾通过 · 团队规则已变更' : '旧版本曾通过 · 要求已变更')
      : (staleByRule ? `${verified} · 团队规则已变更` : `${verified} · 要求已变更`))
    : verified;
  const artifactsIncomplete = c?.sourceKind === 'loop_verified' && Number(c?.artifactsOmittedCount || 0) > 0 && c?.artifactsComplete === false;
  const incomplete = (c?.sourceKind === 'loop_verified' && !c?.evidenceComplete) || artifactsIncomplete;
  const runActiveNewRound = !!isNewerActiveRound
    || (!!c && Number(c.round || 0) > 0 && Number(d.topic?.activeRound || 0) > Number(c.round))
    || (['queued','queued_for_device','stopping_old_device','stop_unconfirmed','running','verifying'].includes(verdict)
      && c?.sourceKind === 'loop_verified'
      && (pendingCmds || []).some(cm => cm.kind === 'start' || cm.kind === 'continue'));
  const reverifyInFlight = stale && (pendingCmds || []).some(cm => cm.kind === 'start' || cm.kind === 'continue');
  const ref = c?.commitOrRef || ai?.commitSha || d.topic.headCommitSha;
  const isLateFeedbackEntry = e => {
    const meta = e?._meta || collabSafeJSON(e?.metaJson);
    return meta?.lateFeedback === true;
  };
  const meaningfulQuestions = (accepted && !hasNextStage && d.topic.status === 'resolved')
    ? []
    : (questions || []).filter(e => String(e.summary || '').trim() !== '继续修改' && !isLateFeedbackEntry(e));
  const rawNextGap = String(d.sheet?.nextGap || '').trim();
  const topicOwner = String(d.topic?.signerName || d.sheet?.topic?.signerName || d.sheet?.nextOwner || d.topic?.createdBy || d.topic?.updatedBy || '').trim();
  const meLogin = String(state.currentUser?.loginName || '').trim();
  const meName = String(state.currentUser?.name || state.currentUser?.chineseName || '').trim();
  const showTeamCollabHint = !!(topicOwner && (meLogin || meName) && topicOwner !== meLogin && topicOwner !== meName && !returned && !notCurrent && !runActiveNewRound && !(accepted && !hasNextStage && d.topic.status === 'resolved'));
  const displayNextGap = showTeamCollabHint
    ? rawNextGap.replace(/\s*·\s*责任人：[^·\n]+$/, '').trim()
    : rawNextGap;
  const reverifyNote = (c?.reverifyReason && (!displayNextGap || !displayNextGap.includes(c.reverifyReason)))
    ? c.reverifyReason
    : '';
  const notes = [displayNextGap, reverifyNote, ...meaningfulQuestions.map(e => e.summary || e.bodyMarkdown)].filter(Boolean);
  const artifacts = [...(c?.artifacts || []), ...(ai?.artifacts || [])];
  const rulesUsed = c?.appliedRules || [];
  const nextRules = c?.nextRoundRules || [];
  const explicitSignerId = Number(d.topic?.signerUserId || 0);
  const currentUid = Number(state.currentUser?.id || 0);
  const notDesignatedSigner = explicitSignerId > 0 && currentUid > 0 && currentUid !== explicitSignerId;
  const acceptDisabled = !d.sheet || c?.verificationStatus === 'failed' || returned || notCurrent || stale || incomplete || runActiveNewRound || notDesignatedSigner || (accepted && !hasNextStage && d.topic.status === 'resolved');
  let acceptLabel = '确认完成';
  if (returned) acceptLabel = '已退回，等待新版本';
  else if (notCurrent) acceptLabel = '旧版本不可验收';
  else if (runActiveNewRound) acceptLabel = '新一轮执行中，请等待新版本';
  else if (stale) acceptLabel = staleByRule ? '按新规则复验' : '按新要求复验';
  else if (artifactsIncomplete) acceptLabel = '交付文件不完整，暂不能签收';
  else if (incomplete) acceptLabel = '证据待补齐';
  else if (notDesignatedSigner) acceptLabel = `待指定签收人（${d.topic?.signerName || topicOwner || '发起人'}）签收`;
  else if (accepted && hasNextStage) acceptLabel = '记录下一环境验收';
  else if (accepted) acceptLabel = d.topic.status === 'resolved' ? '已确认完成' : '标记已解决';
  const expectedRaw = d.sheet?.deliverableContract?.expectedFiles || c?.expectedFiles || d.run?.expectedFiles || [];
  const expectedSet = new Set((Array.isArray(expectedRaw) ? expectedRaw : []).map(x => String(x || '').trim().toLowerCase().split('/').pop()).filter(Boolean));
  const renderArtifact = a => {
    if (typeof a === 'string') return `<p>产物 <code>${esc(a)}</code></p>`;
    const label = a.path || a.name || a.url || '产物';
    const rawUrl = typeof a.url === 'string' && a.url.startsWith('/') && !a.url.startsWith('//') ? a.url : '';
    const viewUrl = rawUrl ? rawUrl + (rawUrl.includes('?') ? '&' : '?') + 'inline=1' : '';
    const metaTxt = [a.change, a.evidence].filter(Boolean).join(' · ');
    const preview = a.preview ? `<details class="ct-artifact-preview-box"><summary>预览内容 / 差异</summary><pre class="ct-artifact-preview">${esc(a.preview)}</pre></details>` : '';
    return `<div class="ct-artifact-row"><p>产物 ${viewUrl ? `<a href="${esc(viewUrl)}" target="_blank" rel="noopener"><code>${esc(label)}</code></a> <a href="${esc(rawUrl)}" download>下载</a>` : `<code>${esc(label)}</code>`}${metaTxt ? ` <span class="ct-muted">（${esc(metaTxt)}）</span>` : ''}</p>${preview}</div>`;
  };
  const rankedObjects = artifacts
    .map((a, idx) => ({a, idx}))
    .filter(x => typeof x.a === 'object' && x.a !== null)
    .sort((x, y) => {
      const nameOf = it => String(it.path || it.name || '').trim().toLowerCase().split('/').pop();
      const rank = it => (expectedSet.has(nameOf(it)) ? 0 : 1) * 2 + (typeof it.url === 'string' && it.url.startsWith('/') && !it.url.startsWith('//') ? 0 : 1);
      return rank(x.a) - rank(y.a) || x.idx - y.idx;
    });
  const primaryIdx = new Set(rankedObjects.slice(0, 3).map(x => x.idx));
  const primaryArtifacts = rankedObjects.slice(0, 3).map(x => x.a);
  const extraArtifacts = artifacts.filter((_, idx) => !primaryIdx.has(idx));
  const showStaleReverifyPrimary = stale && !returned && !notCurrent && !runActiveNewRound && !(accepted && !hasNextStage && d.topic.status === 'resolved');
  const reverifyLabel = reverifyInFlight
    ? (staleByRule ? '正在按新规则复验' : '正在按新要求复验')
    : (staleByRule ? '按新规则复验' : '按新要求复验');
  const lateCount = Number(d.workSummary?.lateFeedbackCount || 0);
  const lateItems = Array.isArray(d.workSummary?.pendingLateFeedback) ? d.workSummary.pendingLateFeedback : [];
  const hasPendingLate = lateCount > 0 && !(accepted && !hasNextStage && d.topic.status === 'resolved') && !returned && !runActiveNewRound;
  const lateNoticeDesc = showStaleReverifyPrimary
    ? `这些意见在上一轮修改已开始后提交，且需求已更新。点击下方「${esc(reverifyLabel)}」或提交修改要求后，将一并带入下一轮验证。`
    : '这些意见在上一轮修改已开始后提交，未被当前版本自动执行。你可以将它们纳入下一轮修改，或明确选择忽略后再签收。';
  const lateNoticeHTML = hasPendingLate
    ? `<div class="ct-late-feedback-notice" data-late-feedback-notice="true">
        <strong>有 ${lateCount} 条补充意见尚未纳入本轮交付</strong>
        <p class="ct-muted">${lateNoticeDesc}</p>
        ${lateItems.length ? `<ul>${lateItems.map(lf => `<li>${lf.authorName ? `<strong>${esc(lf.authorName)}</strong>：` : ''}${esc(lf.body || lf.summary || '')}</li>`).join('')}</ul>` : ''}
      </div>`
    : '';
  const candIdentityHTML = collabCandidateIdentityHTML(d, c);
  const previewBtnDisabled = !c?.id || returned || notCurrent || runActiveNewRound || incomplete;
  const previewBtnTitle = returned
    ? '该版本已退回，请等待下一版候选'
    : runActiveNewRound
      ? '新一轮执行中，请等待新版本'
      : incomplete
        ? '交付证据待补齐'
        : '启动当前冻结版本的隔离体验环境（独立测试数据，不影响生产）';
  const prState = c?.id ? (collabCandidatePRState.get(c.id) || null) : null;
  const prUrlSafe = prState?.prUrl && /^https:\/\/github\.com\//i.test(String(prState.prUrl)) ? String(prState.prUrl) : '';
  const prBtnHTML = c?.id && prUrlSafe
    ? `<a class="ct-btn-link" data-open-pr href="${esc(prUrlSafe)}" target="_blank" rel="noopener">查看 GitHub PR${prState?.prNumber ? ' #' + esc(String(prState.prNumber)) : ''} ↗</a>`
    : (c?.id && accepted && !returned && !notCurrent
      ? `<button type="button" data-create-github-pr ${prState?.busy ? 'disabled' : ''}>${prState?.busy ? '正在创建 GitHub PR…' : '一键创建 GitHub PR'}</button>`
      : '');
  const prNoticeHTML = prState?.error
    ? `<p class="ct-muted" style="color:var(--danger,#b91c1c)" role="alert">GitHub PR 操作未通过：${esc(prState.error)}</p>`
    : (prState?.message ? `<p class="ct-muted" role="status">✓ ${esc(prState.message)}</p>` : '');
  return `<article class="ct-card" style="overflow-wrap:anywhere">
    <h2>结果交付卡 · ${esc(c?.versionLabel || 'AI 会话')} · ${verifiedLabel}</h2>
    ${candIdentityHTML}
    <p>${esc(c?.evidenceSummary || ai?.summary || ai?.bodyMarkdown || '查看时间线中的完整记录')}</p>
    ${lateNoticeHTML}
    ${primaryArtifacts.length ? `<div class="ct-primary-artifacts">${primaryArtifacts.map(renderArtifact).join('')}</div>` : ''}
    ${rulesUsed.length ? `<details><summary>本轮已采用 ${rulesUsed.length} 条已批准规则（点击展开来源）</summary><ul>${rulesUsed.map(r => `<li><code>${esc(r.id)}@v${r.version || 1}</code> ${esc(r.title)}${r.approvedBy ? ' · 审批人：' + esc(r.approvedBy) : ''}</li>`).join('')}</ul></details>` : ''}
    ${nextRules.length ? `<details><summary>另有 ${nextRules.length} 条新增普通规则（生效于下次）</summary><ul>${nextRules.map(r => `<li><code>${esc(r.id)}@v${r.version || 1}</code> ${esc(r.title)}${r.approvedBy ? ' · 审批人：' + esc(r.approvedBy) : ''}</li>`).join('')}</ul></details>` : ''}
    <details><summary>查看产物与技术细节</summary>
      ${ref ? `<p>版本 <code>${esc(ref)}</code></p>` : ''}
      ${c?.frozenCommitSha ? `<p>冻结提交 <code>${esc(c.frozenCommitSha)}</code></p>` : ''}
      ${c?.frozenTreeSha ? `<p>不可变树 <code>${esc(c.frozenTreeSha)}</code></p>` : ''}
      ${d.topic.baseBranch ? `<p>基线分支 <code>${esc(d.topic.baseBranch)}</code></p>` : ''}
      ${extraArtifacts.map(renderArtifact).join('')}
      ${(c?.checks || []).map(ck => `<p>验证：${esc(ck.name)} · ${esc(ck.status)}</p>`).join('')}
    </details>
    ${ai ? '<button type="button" data-session>查看 AI 会话</button>' : ''}
    ${notes.length ? `<h3>${(accepted && !hasNextStage && d.topic.status === 'resolved') ? '验收记录' : '需要你看'}</h3><ul>${notes.map(note => `<li>${esc(note)}</li>`).join('')}</ul>` : ''}
    ${showTeamCollabHint ? `<p class="ct-muted">${notDesignatedSigner ? `主责人：${esc(topicOwner)} · 业务签收由指定签收人（${esc(d.topic?.signerName || topicOwner)}）完成，同项目成员可核对后退回修改` : `主责人：${esc(topicOwner)} · 同项目成员均可核对后退回修改或确认完成`}</p>` : ''}
    ${!d.sheet ? '<p>交付单暂不可用，请等待刷新后验收</p>' : !c ? '<p>确认时将此会话登记为未验证的本地样例</p>' : ''}
    ${prNoticeHTML}
    <div class="ct-card-actions">
      ${c?.id ? `<button type="button" data-launch-preview ${previewBtnDisabled ? 'disabled' : ''} title="${esc(previewBtnTitle)}">立即体验（隔离预览）</button>` : ''}
      ${prBtnHTML}
      ${showStaleReverifyPrimary
        ? `<button type="button" class="ct-btn-primary" data-reverify ${reverifyInFlight ? 'disabled' : ''}>${reverifyLabel}</button>`
        : hasPendingLate && !acceptDisabled
          ? `<button type="button" class="ct-btn-primary" data-adopt-late-feedback>纳入下一轮修改</button><button type="button" data-accept-ignore-late>忽略补充意见并签收</button><button type="button" data-follow>补充说明后修改</button>`
          : `<button type="button" class="ct-btn-primary" data-accept ${acceptDisabled ? 'disabled' : ''}>${acceptLabel}</button>`}
      ${!(returned || runActiveNewRound || (accepted && !hasNextStage && d.topic.status === 'resolved') || (hasPendingLate && !acceptDisabled && !showStaleReverifyPrimary)) ? '<button type="button" data-follow>继续修改</button>' : ''}
    </div></article>`;
}
const collabCandidatePRState = new Map();
async function collabRefreshCandidatePRStatus(t, c) {
  if (!t?.id || !c?.id) return;
  const prev = collabCandidatePRState.get(c.id) || {};
  if (prev.loaded || prev.loading) return;
  collabCandidatePRState.set(c.id, { ...prev, loading: true });
  try {
    const res = await api(`${collabURL(t.id)}/candidates/${encodeURIComponent(c.id)}/pr-status`, { silent: true });
    const st = res?.status || {};
    collabCandidatePRState.set(c.id, { ...st, loaded: true, loading: false, busy: false, error: '' });
  } catch (_) {
    collabCandidatePRState.set(c.id, { ...prev, loaded: true, loading: false, busy: false });
  }
  if (collabUI.detail?.topic?.id === t.id) {
    collabRenderProgress();
  }
}
async function collabCreateCandidateGitHubPR(t, c) {
  if (!t?.id || !c?.id) return;
  const prev = collabCandidatePRState.get(c.id) || {};
  collabCandidatePRState.set(c.id, { ...prev, busy: true, error: '', message: '' });
  if (collabUI.detail?.topic?.id === t.id) collabRenderProgress();
  try {
    const res = await api(`${collabURL(t.id)}/candidates/${encodeURIComponent(c.id)}/pr-verify`, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ createRemotePr: true, ...(t.baseBranch ? { targetBranch: t.baseBranch } : {}) }),
    });
    const st = res?.status || {};
    const prLabel = st.prNumber ? `PR #${st.prNumber}` : 'GitHub PR';
    const msg = st.duplicateBlocked
      ? `已关联现有 ${prLabel}`
      : `已创建 ${prLabel}`;
    collabCandidatePRState.set(c.id, { ...st, loaded: true, loading: false, busy: false, error: '', message: msg });
  } catch (err) {
    collabCandidatePRState.set(c.id, { ...prev, loaded: true, loading: false, busy: false, error: err?.message || String(err) });
  }
  if (collabUI.detail?.topic?.id === t.id) collabRenderProgress();
}
function collabShortSha(raw) {
  const s = String(raw || '').trim();
  return s ? s.slice(0, 8) : '';
}
function collabSafePreviewAuthUrl(raw) {
  const s = String(raw || '').trim();
  if (!/^\/app-preview\/_cand\/[^?#\s]+\/_auth\?code=[^#\s]+$/.test(s)) return '';
  if (/[\\\x00-\x1f\x7f-\x9f]/.test(s)) return '';
  return s;
}
function collabSafeExternalPreviewUrl(raw) {
  if (typeof raw !== 'string' || !/^https?:\/\/[^/?#]/i.test(raw) || /[\s\\\x00-\x1f\x7f-\x9f]/.test(raw)) return '';
  try {
    const parsed = new URL(raw);
    return parsed.protocol === 'http:' || parsed.protocol === 'https:' ? parsed.href : '';
  } catch (_) {
    return '';
  }
}
function collabSafePreviewQuickPath(raw) {
  const s = String(raw || '').trim();
  if (!/^\/(?!\/)[^\s?#]*$/.test(s)) return '';
  return s;
}
function collabCandidatePreviewKey(topicId, candidateId) {
  return `${String(topicId || '').trim()}:${String(candidateId || '').trim()}`;
}
function collabGetCandidatePreviewState(topicId, candidateId) {
  const key = collabCandidatePreviewKey(topicId, candidateId);
  if (!collabUI.previewByKey || typeof collabUI.previewByKey !== 'object') collabUI.previewByKey = {};
  return collabUI.previewByKey[key] || null;
}
function collabSetCandidatePreviewState(topicId, candidateId, patch) {
  const key = collabCandidatePreviewKey(topicId, candidateId);
  if (!collabUI.previewByKey || typeof collabUI.previewByKey !== 'object') collabUI.previewByKey = {};
  const prev = collabUI.previewByKey[key] || {
    open: false, busy: false, state: '', queuePosition: 0, activeCandidateId: '',
    authBootstrapUrl: '', externalLaunchUrl: '', originIsolated: false,
    previewBaseUrl: '', frozenCommitSha: '', frozenTreeSha: '',
    quickPaths: [], message: '', error: '', rev: 0,
  };
  const next = {...prev, ...patch};
  collabUI.previewByKey[key] = next;
  return next;
}
function collabCandidateStageLabel(cand, currentId) {
  const st = String(cand?.latestStage || '').trim();
  if (st === 'business_accepted') return '已签收';
  if (st === 'returned') return '已退回';
  if (cand?.id && cand.id === currentId) return '当前待验收';
  return '历史版本';
}
function collabCandidateIdentityHTML(d, c) {
  if (!c) return '';
  const esc = escapeHTML;
  const ver = c.versionLabel || (Number(c.round || 0) > 0 ? `V${c.round}` : '当前候选');
  const commitSha = collabShortSha(c.frozenCommitSha || c.headCommit || c.commitOrRef);
  const treeSha = collabShortSha(c.frozenTreeSha);
  const branch = String(c.branch || c.expectedBranch || d?.topic?.baseBranch || '').trim();
  const stageLbl = collabCandidateStageLabel(c, c.id);
  const pills = [
    `<span class="ct-pill ct-pill-status">版本 ${esc(ver)} · ${esc(stageLbl)}</span>`,
    commitSha ? `<span class="ct-pill ct-pill-mono" title="冻结提交 SHA">提交 ${esc(commitSha)}</span>` : '',
    treeSha ? `<span class="ct-pill ct-pill-mono" title="不可变内容树 SHA">树 ${esc(treeSha)}</span>` : '',
    branch ? `<span class="ct-pill ct-pill-mono" title="分支">${esc(branch)}</span>` : '',
  ].filter(Boolean).join('');
  const allCands = Array.isArray(d?.sheet?.candidates) ? d.sheet.candidates : [];
  let historyHTML = '';
  if (allCands.length > 1) {
    const items = allCands.map(it => {
      const lbl = it.versionLabel || (Number(it.round || 0) > 0 ? `V${it.round}` : '候选');
      const stLbl = collabCandidateStageLabel(it, c.id);
      const tSha = collabShortSha(it.frozenTreeSha || it.frozenCommitSha || it.commitOrRef);
      const isCur = it.id === c.id;
      return `<span class="ct-cand-step${isCur ? ' is-current' : ''}" data-candidate-step="${esc(it.id || lbl)}">${esc(lbl)} · ${esc(stLbl)}${tSha ? ` (${esc(tSha)})` : ''}</span>`;
    }).join('<span class="ct-cand-arrow" aria-hidden="true">→</span>');
    historyHTML = `<div class="ct-candidate-history" data-candidate-history="true"><span class="ct-muted">同单版本轨迹：</span>${items}</div>`;
  }
  return `<div class="ct-candidate-identity" data-candidate-identity="true"><div class="ct-candidate-pills">${pills}</div>${historyHTML}</div>`;
}
function collabCandidatePreviewPanelHTML(t, c, pst) {
  if (!c?.id || !pst || !pst.open) return '';
  const esc = escapeHTML;
  const ver = c.versionLabel || (Number(c.round || 0) > 0 ? `V${c.round}` : '当前候选');
  const commitSha = collabShortSha(pst.frozenCommitSha || c.frozenCommitSha || c.commitOrRef);
  const treeSha = collabShortSha(pst.frozenTreeSha || c.frozenTreeSha);
  const safeAuthUrl = collabSafePreviewAuthUrl(pst.authBootstrapUrl);
  const safeExternalUrl = pst.originIsolated === true ? collabSafeExternalPreviewUrl(pst.externalLaunchUrl) : '';
  // 平台 CSP 限制 frame-src 为 'self' blob:，内嵌预览始终走同源一次性入口；独立域 URL 仅用于新窗口打开。
  const frameUrl = safeAuthUrl;
  const canOpenExternal = Boolean(safeExternalUrl || safeAuthUrl);
  const verMeta = [ver, commitSha ? `提交 ${commitSha}` : '', treeSha ? `树 ${treeSha}` : ''].filter(Boolean).join(' · ');
  const quickPaths = frameUrl && Array.isArray(pst.quickPaths)
    ? pst.quickPaths.map(collabSafePreviewQuickPath).filter(Boolean)
    : [];
  const quickPathsHTML = quickPaths.length > 1
    ? `<div class="ct-preview-paths" data-preview-paths="true"><span class="ct-muted">快捷页面：</span>${quickPaths.map(p => `<button type="button" class="ct-preview-path-pill" data-preview-path="${esc(p)}" ${pst.busy ? 'disabled' : ''}>${esc(p === '/' ? '首页 (/)' : p)}</button>`).join('')}</div>`
    : '';
  let bodyHTML = '';
  if (pst.busy && !frameUrl && !safeExternalUrl && pst.state !== 'queued') {
    bodyHTML = `<p class="ct-muted">正在准备隔离体验环境，请稍候…</p>`;
  } else if (pst.error) {
    bodyHTML = `<div class="ct-preview-error" role="alert"><strong>隔离体验暂不可用</strong><p>${esc(pst.error)}</p></div>`;
  } else if (pst.state === 'queued') {
    bodyHTML = `<div class="ct-preview-queued" role="status"><strong>当前已有正在操作的预览，已排队第 ${esc(String(pst.queuePosition || 1))} 位</strong><p class="ct-muted">${esc(pst.message || '不会中断他人正在操作的预览，请稍后刷新排队状态。')}</p></div>`;
  } else if (frameUrl) {
    bodyHTML = `<iframe class="ct-preview-frame" data-preview-iframe="true" src="${esc(frameUrl)}" title="${esc(`隔离预览 ${ver}`)}" referrerpolicy="same-origin"></iframe>`;
  } else if (safeExternalUrl) {
    bodyHTML = `<p class="ct-muted">当前环境已启用独立域隔离，请点击「在新窗口打开体验 ↗」访问。</p>`;
  } else {
    bodyHTML = `<p class="ct-muted">${esc(pst.message || '点击「立即体验（隔离预览）」打开当前冻结版本。')}</p>`;
  }
  return `<section class="ct-card ct-preview-panel" data-candidate-preview-panel="${esc(c.id)}">
    <div class="ct-preview-head">
      <div>
        <strong>隔离体验环境 · ${esc(verMeta)}</strong>
        ${safeExternalUrl ? '<span class="hui-badge" data-tone="success" data-size="sm"><span class="hui-badge-label">独立域隔离</span></span>' : ''}
        <p class="ct-muted">独立测试数据，不影响生产；双方按同一冻结版本核对。</p>
      </div>
      <div class="ct-preview-actions">
        ${canOpenExternal ? `<button type="button" data-preview-new-tab ${pst.busy ? 'disabled' : ''}>在新窗口打开体验 ↗</button>` : ''}
        ${frameUrl ? `<button type="button" data-preview-reset ${pst.busy ? 'disabled' : ''}>重置我的体验数据</button>` : ''}
        ${pst.state === 'queued' || pst.error ? `<button type="button" data-preview-refresh ${pst.busy ? 'disabled' : ''}>重新检查</button>` : ''}
        <button type="button" data-preview-stop ${pst.busy ? 'disabled' : ''}>关闭预览</button>
      </div>
    </div>
    ${pst.message && (frameUrl || safeExternalUrl) ? `<p class="ct-muted ct-preview-notice">${esc(pst.message)}</p>` : ''}
    ${quickPathsHTML}
    ${bodyHTML}
  </section>`;
}
async function collabLaunchCandidatePreview(t, c, opts = {}) {
  if (!t?.id || !c?.id) return;
  const openNewTab = opts.openNewTab === true;
  const cur = collabGetCandidatePreviewState(t.id, c.id);
  if (cur?.busy) return;
  collabSetCandidatePreviewState(t.id, c.id, {open: true, busy: true, error: ''});
  try {
    if (collabUI.detail?.topic?.id === t.id) collabRenderCandidatePreview(collabUI.detail, collabProgress(collabUI.detail));
    const data = await api(`/api/v1/work-items/${encodeURIComponent(t.id)}/candidates/${encodeURIComponent(c.id)}/preview/launch`, {
      method: 'POST',
      body: JSON.stringify({
        projectId: t.projectId || '',
        topicId: t.id,
        entryPath: opts.entryPath || '/',
        frozenCommitSha: c.frozenCommitSha || '',
        frozenTreeSha: c.frozenTreeSha || '',
      }),
    });
    const safeAuthUrl = collabSafePreviewAuthUrl(data?.authBootstrapUrl);
    const rawExternal = data?.externalLaunchUrl;
    const hasExternal = typeof rawExternal === 'string' ? rawExternal.trim() !== '' : rawExternal != null;
    const safeExternalUrl = typeof rawExternal === 'string' ? collabSafeExternalPreviewUrl(rawExternal) : '';
    const originIsolated = data?.originIsolated === true;
    if (openNewTab) {
      if (data?.state === 'queued' || data?.queued) {
        toast(data.message || '预览正在排队，请稍后再试', 'warn');
        return;
      }
      const openUrl = hasExternal ? safeExternalUrl : safeAuthUrl;
      if (!openUrl) {
        toast('预览链接无效，无法打开新窗口', 'warn');
        return;
      }
      if (!hasExternal && typeof URL === 'function') {
        const base = (typeof window !== 'undefined' && window.location?.href) || 'http://localhost';
        const parsed = new URL(safeAuthUrl, base);
        if (parsed.protocol !== 'http:' && parsed.protocol !== 'https:') {
          toast('预览链接协议无效', 'warn');
          return;
        }
      }
      if (typeof window !== 'undefined' && typeof window.open === 'function') {
        window.open(openUrl, '_blank', 'noopener,noreferrer');
      }
      return;
    }
    const prev = collabGetCandidatePreviewState(t.id, c.id);
    collabSetCandidatePreviewState(t.id, c.id, {
      open: true,
      state: String(data?.state || ((safeExternalUrl || safeAuthUrl) ? 'running' : '')),
      queuePosition: Number(data?.queuePosition || 0),
      activeCandidateId: String(data?.activeCandidateId || ''),
      authBootstrapUrl: safeAuthUrl,
      externalLaunchUrl: safeExternalUrl,
      originIsolated: originIsolated && Boolean(safeExternalUrl),
      previewBaseUrl: String(data?.previewBaseUrl || ''),
      frozenCommitSha: String(data?.frozenCommitSha || c.frozenCommitSha || ''),
      frozenTreeSha: String(data?.frozenTreeSha || c.frozenTreeSha || ''),
      quickPaths: Array.isArray(data?.quickPaths) ? data.quickPaths : [],
      message: String(data?.message || ''),
      error: '',
      rev: Number(prev?.rev || 0) + 1,
    });
  } catch (err) {
    const error = err?.message || '启动隔离预览失败';
    if (openNewTab) toast(error, 'warn');
    else collabSetCandidatePreviewState(t.id, c.id, {open: true, error});
  } finally {
    collabSetCandidatePreviewState(t.id, c.id, {busy: false});
    if (collabUI.detail?.topic?.id === t.id) collabRenderCandidatePreview(collabUI.detail, collabProgress(collabUI.detail));
  }
}
async function collabResetCandidatePreview(t, c) {
  if (!t?.id || !c?.id) return;
  const cur = collabGetCandidatePreviewState(t.id, c.id);
  if (cur?.busy) return;
  collabSetCandidatePreviewState(t.id, c.id, {open: true, busy: true, error: ''});
  if (collabUI.detail?.topic?.id === t.id) collabRenderCandidatePreview(collabUI.detail, collabProgress(collabUI.detail));
  try {
    const res = await api(`/api/v1/work-items/${encodeURIComponent(t.id)}/candidates/${encodeURIComponent(c.id)}/preview/reset`, {
      method: 'POST',
      body: JSON.stringify({}),
    });
    collabSetCandidatePreviewState(t.id, c.id, {busy: false, message: String(res?.message || '已重置你在当前版本的体验数据')});
    await collabLaunchCandidatePreview(t, c, {openNewTab: false});
  } catch (err) {
    collabSetCandidatePreviewState(t.id, c.id, {open: true, busy: false, error: err?.message || '重置体验数据失败'});
    if (collabUI.detail?.topic?.id === t.id) collabRenderCandidatePreview(collabUI.detail, collabProgress(collabUI.detail));
  }
}
async function collabStopCandidatePreview(t, c) {
  if (!t?.id || !c?.id) return;
  collabSetCandidatePreviewState(t.id, c.id, {busy: true, error: ''});
  if (collabUI.detail?.topic?.id === t.id) collabRenderCandidatePreview(collabUI.detail, collabProgress(collabUI.detail));
  try {
    await api(`/api/v1/work-items/${encodeURIComponent(t.id)}/candidates/${encodeURIComponent(c.id)}/preview/stop`, {method: 'POST', body: JSON.stringify({})});
  } catch (_) {}
  collabSetCandidatePreviewState(t.id, c.id, {
    open: false, busy: false, state: 'stopped', authBootstrapUrl: '', externalLaunchUrl: '', originIsolated: false,
    message: '已关闭预览并释放体验名额（冻结快照已保留）', error: '',
  });
  if (collabUI.detail?.topic?.id === t.id) collabRenderCandidatePreview(collabUI.detail, collabProgress(collabUI.detail));
}
function collabRenderCandidatePreview(d, progress) {
  const host = typeof $ === 'function' ? $('#ctCandidatePreview') : null;
  if (!host) return;
  const t = d?.topic;
  const c = progress?.candidate;
  const pst = t?.id && c?.id ? collabGetCandidatePreviewState(t.id, c.id) : null;
  if (!t?.id || !c?.id || !pst || !pst.open) {
    host.hidden = true;
    if (host.renderKey !== '') {
      host.renderKey = '';
      host.innerHTML = '';
    }
    return;
  }
  // 切换忙碌状态时仅更新按钮，避免 iframe 重新加载已使用的一次性授权链接。
  const preparing = pst.busy && !pst.authBootstrapUrl && !(pst.originIsolated && pst.externalLaunchUrl);
  const key = JSON.stringify([
    t.id, c.id, pst.open, preparing, pst.state, pst.queuePosition,
    pst.authBootstrapUrl, pst.externalLaunchUrl, pst.originIsolated,
    pst.error, pst.message, Array.isArray(pst.quickPaths) ? pst.quickPaths : [], pst.rev,
  ]);
  host.hidden = false;
  if (host.renderKey === key) {
    for (const btn of host.querySelectorAll?.('button') || []) btn.disabled = pst.busy;
    return;
  }
  host.renderKey = key;
  host.innerHTML = collabCandidatePreviewPanelHTML(t, c, pst);
  const pathBtns = typeof host.querySelectorAll === 'function' ? host.querySelectorAll('[data-preview-path]') : [];
  for (const btn of pathBtns) {
    btn.onclick = collabAction(() => {
      const cleanPath = collabSafePreviewQuickPath(btn.dataset?.previewPath ?? btn.getAttribute?.('data-preview-path'));
      if (!cleanPath) return;
      const frame = host.querySelector('[data-preview-iframe]');
      let sessionBase = '';
      try {
        const pathname = String(frame?.contentWindow?.location?.pathname || '');
        const m = pathname.match(/^(\/app-preview\/_s\/[^/]+)/);
        if (m) sessionBase = m[1];
      } catch (_) {}
      if (sessionBase && typeof frame?.contentWindow?.location?.assign === 'function') {
        frame.contentWindow.location.assign(sessionBase + cleanPath);
        return;
      }
      return collabLaunchCandidatePreview(t, c, {openNewTab: false, entryPath: cleanPath});
    });
  }
  const newTabBtn = host.querySelector('[data-preview-new-tab]');
  if (newTabBtn) newTabBtn.onclick = collabAction(() => collabLaunchCandidatePreview(t, c, {openNewTab: true}));
  const resetBtn = host.querySelector('[data-preview-reset]');
  if (resetBtn) resetBtn.onclick = collabAction(() => collabResetCandidatePreview(t, c));
  const refreshBtn = host.querySelector('[data-preview-refresh]');
  if (refreshBtn) refreshBtn.onclick = collabAction(() => collabLaunchCandidatePreview(t, c, {openNewTab: false}));
  const stopBtn = host.querySelector('[data-preview-stop]');
  if (stopBtn) stopBtn.onclick = collabAction(() => collabStopCandidatePreview(t, c));
}
function collabCanAcceptTakeover(d) {
  const tr = d?.takeoverRequest;
  if (!tr || tr.status !== 'open' || d.canHandoff !== true) return false;
  const myUID = Number(state.currentUser?.id || 0);
  if (myUID > 0 && Number(tr.requestedByUserId || 0) === myUID) return false;
  const assigneeUID = Number(tr.assigneeUserId || 0);
  if (assigneeUID === 0 || (myUID > 0 && assigneeUID === myUID)) return true;
  if (state.currentUser?.isPlatformAdmin) return true;
  const proj = collabProjects().find(p => p.id === d.topic?.projectId);
  if (proj && myUID > 0 && Number(proj.ownerId || 0) === myUID) return true;
  return false;
}
function collabRenderDevicePicker(d, progress) {
  const host = $('#ctDevicePicker');
  if (!host) return;
  const esc = escapeHTML;
  const targetDevId = d.run?.targetDevice || d.topic.executorDeviceId || '';
  if (progress.stopUnconfirmed && d.canHandoff === true && targetDevId) {
    const canUndo = d.canUndoHandoff === true;
    const key = JSON.stringify(['stop_unconfirmed', progress.headline, targetDevId, canUndo, d.handoffId || '', d.handoffInitiatedBy || '']);
    host.hidden = false;
    if (host.renderKey === key) return;
    host.renderKey = key;
    host.innerHTML = `<div class="ct-card ct-device-card" id="ctStopUnconfirmedCard">
      <strong>暂时无法确认原电脑已停止</strong>
      <p class="ct-muted">${esc(progress.headline)}</p>
      <p class="ct-muted">系统正在等待原电脑恢复并确认停止；${progress.isPeerHandoff ? '如需协助推进，也可先核对原设备产物后再强制接管，或撤销本次转交。' : '你也可以先核对原设备产物后强制接管，或撤销本次转交。'}</p>
      <div class="ct-card-actions"><button type="button" class="ct-btn-primary" id="ctForceTakeover">核对后强制接管</button>${canUndo ? '<button type="button" id="ctUndoHandoff">撤销转交</button>' : ''}</div>
    </div>`;
    const forceBtn = host.querySelector('#ctForceTakeover');
    if (forceBtn) forceBtn.onclick = collabAction(async () => {
      if (typeof afConfirm === 'function' && !(await afConfirm('已确认核对原设备产物且可承担重复执行风险，仍要强制接管并启动新设备？'))) return;
      try {
        const res = await collabPost(d.topic.id, '/handoff', {
          targetDeviceId: targetDevId,
          forceImmediate: true,
          handoffId: d.handoffId || '',
          expectedRound: Number(d.topic.activeRound || d.run?.round || 0),
          reason: '负责人核对后确认强制接管',
        });
        toast(`已强行接管至 ${res?.device?.name || targetDevId}`);
        await collabRefreshCards(d.topic.id);
      } catch (err) {
        if (err?.code === 'handoff_in_progress' || err?.code === 'handoff_conflict' || err?.code === 'handoff_changed') {
          d.devicePrompt = null;
          await collabRefreshCards(d.topic.id);
          toast(err.message);
          return;
        }
        throw err;
      }
    });
    const undoBtn = host.querySelector('#ctUndoHandoff');
    if (undoBtn) undoBtn.onclick = collabAction(async () => {
      try {
        await collabPost(d.topic.id, '/cancel-handoff', {
          handoffId: d.handoffId || '',
          expectedRound: Number(d.topic.activeRound || d.run?.round || 0),
        });
        toast('已撤销本次转交，继续等待原电脑');
        await collabRefreshCards(d.topic.id);
      } catch (err) {
        if (err?.code === 'handoff_in_progress' || err?.code === 'handoff_conflict' || err?.code === 'handoff_changed') {
          await collabRefreshCards(d.topic.id);
          toast(err.message);
          return;
        }
        throw err;
      }
    });
    return;
  }
  if (collabCanAcceptTakeover(d) && !d.devicePrompt) {
    const tr = d.takeoverRequest;
    const taskReq = String(tr.taskRequirement || tr.note || '').trim();
    const privNote = String(tr.privateNote || '').trim();
    const reqTool = String(tr.requestedTool || '').trim().toLowerCase();
    const toolExplicit = tr.toolExplicit === true && (reqTool === 'codex' || reqTool === 'claude');
    const toolLabel = reqTool === 'codex' ? 'Codex' : (reqTool === 'claude' ? 'Claude Code' : '');
    const toolSel = $('#ctTool');
    if (toolExplicit && reqTool && !collabUI.toolExplicit && toolSel && toolSel.value !== reqTool) {
      toolSel.value = reqTool;
    }
    const key = JSON.stringify(['takeover_open', tr.id, tr.requestedBy, taskReq, privNote, reqTool, toolExplicit, d.topic.acceptanceCriteria]);
    host.hidden = false;
    if (host.renderKey === key) return;
    host.renderKey = key;
    host.innerHTML = `<div class="ct-card ct-device-card" id="ctTakeoverCard">
      <strong>${esc(tr.requestedBy || '同事')} ${Number(tr.assigneeUserId || 0) === 0 ? '请求团队接手此议题' : '请你接手此议题'}</strong>
      ${toolExplicit && toolLabel ? `<p><strong>发起人指定工具：</strong>${esc(toolLabel)}</p>` : ''}
      ${taskReq ? `<p><strong>补充任务要求（AI 执行与验收会带入）：</strong>${esc(taskReq)}</p>` : ''}
      ${privNote ? `<p class="ct-muted"><strong>仅给接手人的留言（不传给 AI）：</strong>${esc(privNote)}</p>` : ''}
      ${d.topic.acceptanceCriteria ? `<p class="ct-muted">验收条件：${esc(d.topic.acceptanceCriteria)}</p>` : ''}
      <p class="ct-muted">点击接手前不会调起你的私人设备；接手后将使用你本人的已授权设备开始执行。</p>
      <div class="ct-card-actions"><button type="button" class="ct-btn-primary" id="ctAcceptTakeover">接手并开始</button></div>
    </div>`;
    const accBtn = host.querySelector('#ctAcceptTakeover');
    if (accBtn) accBtn.onclick = collabAction(async () => {
      if (accBtn.disabled) return;
      const chosenTool = String($('#ctTool')?.value || d.topic.executorTool || '').trim().toLowerCase();
      let sendTool = chosenTool;
      let confirmToolSwitch = false;
      if (toolExplicit && reqTool) {
        if (chosenTool && chosenTool !== reqTool) {
          const toLbl = chosenTool === 'codex' ? 'Codex' : (chosenTool === 'claude' ? 'Claude Code' : chosenTool);
          if (typeof afConfirm === 'function' && !(await afConfirm(`发起人已明确指定使用 ${toolLabel}，确认改用 ${toLbl} 接手？`))) return;
          confirmToolSwitch = true;
          sendTool = chosenTool;
        } else {
          sendTool = reqTool;
        }
      } else if (!collabUI.toolExplicit) {
        sendTool = '';
      }
      accBtn.disabled = true;
      try {
        if (!(await collabSaveBeforeAccept(d))) return;
        const doAccept = async (confirmed) => collabPost(d.topic.id, '/accept-takeover', {
          requestId: collabRequestId(),
          tool: sendTool,
          toolExplicit: toolExplicit || !!collabUI.toolExplicit,
          confirmToolSwitch: confirmed,
          expectedUpdatedAt: d.topic.updatedAt || '',
          expectedContextVersion: Number(d.topic.contextVersion || 0),
        });
        let res;
        try {
          res = await doAccept(confirmToolSwitch);
        } catch (err) {
          if (err?.code === 'tool_switch_confirmation_required' && !confirmToolSwitch) {
            const want = err?.body?.requestedTool || reqTool || '指定工具';
            const sel = err?.body?.selectedTool || sendTool || '当前工具';
            if (typeof afConfirm === 'function' && !(await afConfirm(`发起人已明确指定使用 ${want}，确认改用 ${sel} 接手？`))) return;
            confirmToolSwitch = true;
            res = await doAccept(true);
          } else {
            throw err;
          }
        }
        d.devicePrompt = null;
        if (res?.takeoverRequest) d.takeoverRequest = res.takeoverRequest;
        if (res?.topic) collabSyncServerTopic(d, res.topic);
        toast(`已接手并交给 ${res?.targetDeviceName || '你的执行设备'}，可关闭网页`);
        await collabRefreshCards(d.topic.id);
      } catch (err) {
        if (err?.code === 'topic_conflict' || err?.status === 409 && String(err?.message || '').includes('更新')) {
          await collabRefreshCards(d.topic.id);
          toast('文档已被其他协作者更新，已保留你的本地草稿且未启动执行，请核对后重试');
          return;
        }
        if (err?.code === 'device_required' || err?.code === 'no_available_device' || err?.code === 'tool_not_supported') {
          d.devicePrompt = {code: err.code, message: err.message, devices: Array.isArray(err?.body?.devices) ? err.body.devices : [], takeover: true, tool: sendTool, toolExplicit: toolExplicit || !!collabUI.toolExplicit, confirmToolSwitch};
          collabRenderProgress();
          toast(err.message);
          return;
        }
        throw err;
      } finally {
        accBtn.disabled = false;
      }
    });
    return;
  }
  const unassigned = !d.topic.executorDeviceId && !(d.run?.targetDevice) && progress.primaryAction === '选择设备';
  const wasRunningOffline = d.run?.status === 'running' || d.run?.status === 'verifying';
  const offlinePrompt = !unassigned && progress.offlineSwitch
    ? {
      code: 'executor_offline',
      message: progress.hasPendingReply
        ? '答复已保存，原电脑离线，可切换到其他在线设备继续'
        : (wasRunningOffline
          ? `${collabFormatDeviceLabel(d.run?.targetDeviceName || d.topic.executorDeviceName)} 已离线且上一轮仍在运行中，转交后需等待停止确认或核对后强制接管`
          : `${collabFormatDeviceLabel(d.run?.targetDeviceName || d.topic.executorDeviceName)} 已离线，可切换到其他在线设备继续`),
      devices: progress.altDevices || [],
      handoff: true,
    }
    : null;
  const prompt = d.devicePrompt || (unassigned ? {code: 'no_available_device', message: '还没开始，请选择执行设备', devices: d.availableDevices || [], unassigned: true} : offlinePrompt);
  if (!prompt) {
    const tr = d.takeoverRequest;
    const sentPriv = (tr?.status === 'open' || tr?.status === 'accepted') ? String(tr.privateNote || '').trim() : '';
    if (sentPriv) {
      const isTeamOpen = Number(tr.assigneeUserId || 0) === 0 && tr.status === 'open';
      const myUID = Number(state.currentUser?.id || 0);
      const isRequester = myUID > 0 && Number(tr.requestedByUserId || 0) === myUID;
      const targetName = tr.assigneeName || (Number(tr.assigneeUserId || 0) === 0 ? '值班同事' : '同事');
      const label = isTeamOpen
        ? '你给最终接手人的私密留言（待认领期间其他同事不可见，仅你和实际接手人可见，不传给 AI）：'
        : (tr.status === 'accepted' && !isRequester
          ? `${esc(tr.requestedBy || '发起人')}给你的私密留言（仅你和对方可见，不传给 AI）：`
          : `你给 ${esc(tr.status === 'accepted' ? (tr.acceptedBy || targetName) : targetName)} 的私密留言（仅你和对方可见，不传给 AI）：`);
      const sentKey = JSON.stringify(['takeover_sent_note', tr.id, tr.status, label, sentPriv]);
      host.hidden = false;
      if (host.renderKey === sentKey) return;
      host.renderKey = sentKey;
      host.innerHTML = `<div class="ct-card ct-device-card" id="ctTakeoverSentNote"><p class="ct-muted"><strong>${label}</strong>${esc(sentPriv)}</p></div>`;
      return;
    }
    host.hidden = true;
    host.innerHTML = '';
    host.renderKey = '';
    return;
  }
  const devices = (prompt.code === 'tool_not_supported' || prompt.code === 'executor_offline' || prompt.takeover)
    ? (Array.isArray(prompt.devices) ? prompt.devices : [])
    : (prompt.devices?.length ? prompt.devices : (d.availableDevices || []));
  const candidates = Array.isArray(d.takeoverCandidates) ? d.takeoverCandidates : [];
  const canRequestTakeover = (prompt.code === 'no_available_device' || prompt.code === 'tool_not_supported') && devices.length === 0 && d.canHandoff === true && !prompt.takeover;
  const key = JSON.stringify([prompt.code, prompt.message, !!prompt.handoff, !!prompt.takeover, devices.map(x => [x.id, x.name, x.status, x.tools]), canRequestTakeover, candidates.map(x => [x.userId, x.name, x.isOwner, x.hasOnlineDevice])]);
  host.hidden = false;
  if (host.renderKey === key) return;
  host.renderKey = key;
  const confirmLabel = prompt.takeover ? '使用此设备接手' : (prompt.handoff ? '转交并继续' : (prompt.unassigned ? '绑定并继续' : '确认并启动'));
  const emptyDeviceHint = prompt.code === 'tool_not_supported'
    ? '当前没有在线的已授权设备支持所选执行工具。你可以切换上方处理工具、直接请同事接手，或在目标电脑启用对应工具后重试。'
    : '当前没有检测到在线的已授权 Companion 执行设备。你可以直接请有权限的同事接手，或在本机启动并登录 Companion 后刷新重试。';
  const takeoverHTML = canRequestTakeover ? `<div class="ct-card-actions" style="flex-wrap:wrap">
    <select id="ctTakeoverAssignee" aria-label="选择接手同事">${candidates.map(u => `<option value="${esc(String(u.userId))}">${esc(u.name)}${u.isOwner ? '（项目负责人）' : ''}${u.hasOnlineDevice ? ' · 在线可接单' : ''}</option>`).join('')}<option value="0">项目值班人（任意有权限同事）</option></select>
    <input type="text" id="ctTakeoverNote" aria-label="补充任务要求" placeholder="补充任务要求（AI 执行与验收会带入，可选）">
    <input type="text" id="ctTakeoverPrivateNote" aria-label="仅给接手人的留言" placeholder="仅给接手人的留言（仅你和接手人可见，不传给 AI，可选）">
    <span id="ctTakeoverPrivateHint" class="ct-muted" style="font-size:12px;width:100%"></span>
    <button type="button" class="ct-btn-primary" id="ctRequestTakeover">请同事接手</button>
    <button type="button" id="ctDeviceRefresh">刷新设备并重试</button>
  </div>` : `<div class="ct-card-actions"><button type="button" id="ctDeviceRefresh">刷新设备并重试</button></div>`;
  host.innerHTML = `<div class="ct-card ct-device-card">
    <strong>${esc(prompt.message || '还没开始，请选择执行设备')}</strong>
    ${devices.length
      ? `<div class="ct-card-actions"><select id="ctDeviceSelect" aria-label="选择执行设备">${devices.map(dev => `<option value="${esc(dev.id)}">${esc(dev.name || dev.id)}${dev.ownerName ? '（' + esc(dev.ownerName) + '）' : ''}${dev.tools?.length ? ' · ' + esc(dev.tools.join('/')) : ''}</option>`).join('')}</select><button type="button" class="ct-btn-primary" id="ctDeviceConfirm">${confirmLabel}</button><button type="button" id="ctDeviceRefresh">刷新设备</button></div>`
      : `<p class="ct-muted">${emptyDeviceHint}</p>${takeoverHTML}`}
  </div>`;
  const assigneeSel = host.querySelector('#ctTakeoverAssignee');
  const privInput = host.querySelector('#ctTakeoverPrivateNote');
  const privHint = host.querySelector('#ctTakeoverPrivateHint');
  const syncPrivateHint = () => {
    if (!assigneeSel || !privHint) return;
    const isPool = Number(assigneeSel.value || 0) === 0;
    if (isPool) {
      if (privInput) privInput.placeholder = '仅给最终接手人的留言（未认领前其他同事不可见，不传给 AI，可选）';
      privHint.textContent = '提示：值班人模式下，此留言在未认领前其他同事不可见，仅你与最终接手人可见（不传给 AI）；如需所有值班同事先看到，请写在上方「补充任务要求」。';
    } else {
      if (privInput) privInput.placeholder = '仅给接手人的留言（仅你和指定接手人可见，不传给 AI，可选）';
      privHint.textContent = '提示：此留言仅你与所选接手人可见，不会传给 AI 或写入项目通知。';
    }
  };
  if (assigneeSel) {
    assigneeSel.onchange = syncPrivateHint;
    syncPrivateHint();
  }
  const reqBtn = host.querySelector('#ctRequestTakeover');
  if (reqBtn) reqBtn.onclick = collabAction(async () => {
    collabFlushDocMarkdown(d.topic);
    if (collabDirty(docDrafts[d.topic.id], d.topic) || d.remoteConflict) {
      const savedOk = await collabSaveBeforeAccept(d, {actionLabel: '请同事接手', retryLabel: '请同事接手'});
      if (!savedOk) return;
    }
    const assigneeUserId = Number(host.querySelector('#ctTakeoverAssignee')?.value || 0);
    const taskRequirement = String(host.querySelector('#ctTakeoverNote')?.value || '').trim();
    const privateNote = String(host.querySelector('#ctTakeoverPrivateNote')?.value || '').trim();
    const isExplicitTool = Boolean(prompt.toolExplicit || collabUI.toolExplicit || prompt.code === 'tool_not_supported');
    const reqTool = isExplicitTool ? String($('#ctTool')?.value || prompt.tool || '').trim().toLowerCase() : '';
    const res = await collabPost(d.topic.id, '/request-takeover', {
      requestId: collabRequestId(),
      assigneeUserId,
      openToTeam: assigneeUserId === 0,
      taskRequirement,
      privateNote,
      note: taskRequirement,
      requestedTool: reqTool,
      toolExplicit: isExplicitTool && (reqTool === 'codex' || reqTool === 'claude'),
    });
    d.devicePrompt = null;
    if (res?.takeoverRequest) d.takeoverRequest = res.takeoverRequest;
    if (res?.takeoverNotification !== undefined) d.takeoverNotification = res.takeoverNotification;
    const targetLabel = res?.takeoverRequest?.assigneeName || '同事';
    toast(res?.notificationsQueued > 0
      ? `已请 ${targetLabel} 接手（已进入对方待办并加入项目通知队列）`
      : `已请 ${targetLabel} 接手（已进入对方待办，仅站内提醒）`);
    await collabRefreshCards(d.topic.id);
  });
  const confirmBtn = host.querySelector('#ctDeviceConfirm');
  if (confirmBtn) confirmBtn.onclick = collabAction(async () => {
    const devId = host.querySelector('#ctDeviceSelect')?.value || '';
    if (!devId) return;
    if (prompt.takeover) {
      const tr = d.takeoverRequest;
      const reqTool = String(tr?.requestedTool || '').trim().toLowerCase();
      const trExplicit = tr?.toolExplicit === true && (reqTool === 'codex' || reqTool === 'claude');
      const chosenTool = String($('#ctTool')?.value || prompt.tool || d.topic.executorTool || '').trim().toLowerCase();
      let sendTool = chosenTool;
      let confirmToolSwitch = !!prompt.confirmToolSwitch;
      if (trExplicit && reqTool) {
        if (chosenTool && chosenTool !== reqTool) {
          if (!confirmToolSwitch && typeof afConfirm === 'function' && !(await afConfirm(`发起人已明确指定使用 ${reqTool}，确认改用 ${chosenTool} 接手？`))) return;
          confirmToolSwitch = true;
          sendTool = chosenTool;
        } else {
          sendTool = reqTool;
        }
      } else if (!collabUI.toolExplicit && !prompt.toolExplicit) {
        sendTool = '';
      }
      if (!(await collabSaveBeforeAccept(d))) return;
      let res;
      try {
        res = await collabPost(d.topic.id, '/accept-takeover', {
          requestId: collabRequestId(),
          tool: sendTool,
          toolExplicit: trExplicit || !!collabUI.toolExplicit || !!prompt.toolExplicit,
          confirmToolSwitch,
          deviceId: devId,
          expectedUpdatedAt: d.topic.updatedAt || '',
          expectedContextVersion: Number(d.topic.contextVersion || 0),
        });
      } catch (err) {
        if (err?.code === 'topic_conflict' || (err?.status === 409 && String(err?.message || '').includes('更新'))) {
          await collabRefreshCards(d.topic.id);
          toast('文档已被其他协作者更新，已保留你的本地草稿且未启动执行，请核对后重试');
          return;
        }
        throw err;
      }
      d.devicePrompt = null;
      if (res?.takeoverRequest) d.takeoverRequest = res.takeoverRequest;
      toast(`已接手并交给 ${res?.targetDeviceName || devId}`);
      await collabRefreshCards(d.topic.id);
      return;
    }
    if (prompt.handoff) {
      try {
        const res = await collabPost(d.topic.id, '/handoff', {
          targetDeviceId: devId,
          expectedRound: Number(d.topic.activeRound || d.run?.round || 0),
          reason: '原执行设备已离线，从网页切换至在线设备',
        });
        d.devicePrompt = null;
        toast(res?.handoffState === 'stop_unconfirmed'
          ? '暂时无法确认原电脑已停止，已暂停自动放行'
          : (res?.awaitingStop ? '正在停止原设备，待确认后由新设备接手' : `已转交至 ${res?.device?.name || devId}`));
        await collabRefreshCards(d.topic.id);
      } catch (err) {
        if (err?.code === 'handoff_in_progress' || err?.code === 'handoff_conflict' || err?.code === 'handoff_changed') {
          d.devicePrompt = null;
          await collabRefreshCards(d.topic.id);
          toast(err.message);
          return;
        }
        throw err;
      }
      return;
    }
    await collabStart(d.topic, devId);
  });
  const refreshBtn = host.querySelector('#ctDeviceRefresh');
  if (refreshBtn) refreshBtn.onclick = collabAction(async () => {
    d.devicePrompt = null;
    await collabRefreshCards(d.topic.id);
    if ((d.availableDevices || []).length === 0) {
      d.devicePrompt = {code: 'no_available_device', message: '还没开始，请选择执行设备', devices: []};
      collabRenderProgress();
    } else if (!devices.length) {
      await collabStart(d.topic);
    }
  });
}
function collabRenderProgress() {
  const d = collabUI.detail, t = d.topic;
  const progress = collabProgress(d);
  const {status, headline, primaryAction, candidate, ai, receipt} = progress;
  const tone = ({正在处理:'info',需要你补充:'warn',等你确认:'warn',等待确认停止:'warn',等待仓库目录恢复:'warn',处理失败:'error',结果已到:'success',已验收完成:'success',已取消:'neutral','已答复，等待执行端接收':'warn',等待执行设备:'warn',等待接手:'warn',等待规则精简:'warn'})[status] || ((/^等 .+ 确认$/.test(status)) ? 'warn' : 'neutral');
  const bar = $('#ctProgress'), result = $('#ctResult');
  const metaParts = [];
  if (t.executorDeviceName) metaParts.push('执行端：' + t.executorDeviceName);
  const displayIssueStatus = (d.linkedIssue?.status === 'cancelled' && (progress.isQueued || status === '正在处理'))
    ? 'in_progress'
    : (status === '处理失败' && d.linkedIssue?.status === 'in_progress')
      ? 'blocked'
      : d.linkedIssue?.status;
  if (d.linkedIssue?.key) metaParts.push(`需求 <a href="${escapeHTML(d.linkedIssue.url)}">${escapeHTML(d.linkedIssue.key)}</a>（${escapeHTML(displayIssueStatus)}）`);
  if ((d.rules || []).length) metaParts.push(`已生效规则 ${d.rules.length} 条`);
  if (d.run?.pendingSyncCount > 0) metaParts.push(`待同步回执 ${d.run.pendingSyncCount} 条`);
  if (d.notificationConfigured === false) metaParts.push('未配置通知通道');
  const barKey = JSON.stringify([status, headline, primaryAction, metaParts, t.contextVersion, d.pendingDecisionAdoption?.revisionNumber, d.executorDevice?.status, progress.offlineSwitch, progress.altDevices?.length, progress.stopUnconfirmed, progress.hasPendingReply, progress.waitingForReply, progress.pendingAcceptance, progress.isNewerActiveRound, progress.runCancelled, progress.canRestart, progress.roundNo, progress.isQueued, d.run?.round, d.run?.status, t.activeRound, d.linkedIssue?.status, d.handoffStopState, d.handoffId, d.handoffInitiatedBy, d.takeoverRequest?.status, d.takeoverRequest?.assigneeName, d.takeoverRequest?.requestedTool, d.takeoverRequest?.toolExplicit, d.takeoverNotification?.mode, d.takeoverNotification?.sentCount, d.takeoverNotification?.queuedCount, candidate?.contextVersion, candidate?.evidenceComplete, candidate?.reverifyReason]);
  if (bar.dataset.status !== status || bar.renderKey !== barKey) {
    bar.dataset.status = status;
    bar.renderKey = barKey;
    const actionEl = status === '处理失败'
      ? '<button type="button" data-primary-action="retry">重试</button>'
      : (status === '已取消' && primaryAction === '重新开始')
        ? '<button type="button" class="ct-btn-primary" data-primary-action="retry">重新开始</button>'
        : (status === '结果已到' || status === '已验收完成')
          ? `<a href="#ctResult" data-primary-action="result">${escapeHTML(primaryAction || '查看结果')}</a>`
          : (primaryAction === '答复并继续' || primaryAction === '代答并继续')
            ? `<a href="#ctQuestions" data-primary-action="reply">${escapeHTML(primaryAction)}</a>`
            : primaryAction === '切换设备'
              ? '<button type="button" data-primary-action="switch-device">切换设备</button>'
              : primaryAction === '查看修改要求'
                ? '<a href="#ctEntries" data-primary-action="follow">查看修改要求</a>'
                : (primaryAction === '确认接管' || primaryAction === '去接手')
                  ? `<button type="button" data-primary-action="switch-device">${escapeHTML(primaryAction)}</button>`
                  : '';
    bar.innerHTML = `${status ? `<span class="hui-badge" data-tone="${tone}">${escapeHTML(status)}</span>` : ''}
      <span class="ct-summary-line">${escapeHTML(headline)}</span>
      ${metaParts.length ? `<span class="ct-muted ct-summary-meta">${metaParts.join(' · ')}</span>` : ''}
      ${d.pendingDecisionAdoption ? `<span class="ct-pill">运行中有新决议（R${d.pendingDecisionAdoption.revisionNumber}），将在下一安全阶段采纳</span>` : ''}
      ${actionEl}`;
    const btn = bar.querySelector('button[data-primary-action="retry"]');
    if (btn) btn.onclick = collabAction(async () => {
      if (btn.disabled) return;
      btn.disabled = true;
      try { await collabStart(t); }
      finally { if (btn.isConnected) btn.disabled = false; }
    });
    const swBtn = bar.querySelector('button[data-primary-action="switch-device"]');
    if (swBtn) swBtn.onclick = () => {
      const picker = $('#ctDevicePicker');
      (picker?.querySelector('#ctDeviceSelect') || picker)?.focus?.();
      picker?.scrollIntoView?.();
    };
    const link = bar.querySelector('a[href="#ctResult"]');
    if (link) link.onclick = e => { e.preventDefault(); result.focus(); result.scrollIntoView(); };
    const replyLink = bar.querySelector('a[data-primary-action="reply"]');
    if (replyLink) replyLink.onclick = e => { e.preventDefault(); const q = $('#ctQuestions'); q?.querySelector('textarea')?.focus(); q?.scrollIntoView?.(); };
    const followLink = bar.querySelector('a[data-primary-action="follow"]');
    if (followLink) followLink.onclick = e => { e.preventDefault(); $('#ctEntries')?.scrollIntoView?.(); };
  }
  const statusPill = $('.ct-pill-status');
  if (statusPill) statusPill.textContent = collabStatusPillText(t, progress);
  collabSyncTopicNavMeta(t);
  const startBtn = $('#ctStart');
  const waitBlocked = !!progress.waitingForReply;
  const queuedBlocked = !!progress.isQueued || status === '正在处理';
  if (startBtn) {
    if (!startBtn.dataset) startBtn.dataset = {};
    startBtn.hidden = collabStartBlocked(progress);
    startBtn.dataset.waitBlocked = waitBlocked ? '1' : '';
    startBtn.dataset.queuedBlocked = queuedBlocked ? '1' : '';
    const hasOwnAvail = (d.availableDevices || []).length > 0;
    const peerOnlineList = (d.takeoverCandidates || []).filter(u => u && u.hasOnlineDevice);
    const hasBoundDev = !!String(t.executorDeviceId || '').trim();
    const peerOnlyMode = !hasOwnAvail && !hasBoundDev && d.canHandoff === true && peerOnlineList.length > 0;
    const noDeviceMode = !hasOwnAvail && !hasBoundDev && d.canHandoff === true && Array.isArray(d.availableDevices) && Array.isArray(d.takeoverCandidates) && peerOnlineList.length === 0;
    if (waitBlocked) {
      startBtn.disabled = true;
      startBtn.textContent = '等待答复后继续';
      startBtn.title = '当前轮次存在待答复的阻塞问题，请先在右侧点击「答复并继续」';
      startBtn.setAttribute?.('aria-disabled', 'true');
      startBtn.classList?.remove?.('ct-btn-primary');
      delete startBtn.dataset.peerTakeover;
      delete startBtn.dataset.noDevice;
    } else if (queuedBlocked) {
      startBtn.disabled = true;
      startBtn.textContent = '开始处理';
      startBtn.title = '';
      startBtn.setAttribute?.('aria-disabled', 'true');
      startBtn.classList?.remove?.('ct-btn-primary');
      delete startBtn.dataset.peerTakeover;
      delete startBtn.dataset.noDevice;
    } else if (peerOnlyMode) {
      if (startBtn.dataset.busy !== '1') startBtn.disabled = false;
      startBtn.textContent = '请同事接手';
      startBtn.title = '你当前无本机在线设备，点击直接请在线同事接手';
      startBtn.setAttribute?.('aria-disabled', 'false');
      startBtn.classList?.add?.('ct-btn-primary');
      startBtn.dataset.peerTakeover = '1';
      delete startBtn.dataset.noDevice;
    } else if (noDeviceMode) {
      if (startBtn.dataset.busy !== '1') startBtn.disabled = false;
      startBtn.textContent = '无可用设备 · 查看恢复指引';
      startBtn.title = '当前暂无可用在线执行设备，点击查看本机恢复与同事接手方式';
      startBtn.setAttribute?.('aria-disabled', 'false');
      startBtn.classList?.add?.('ct-btn-primary');
      startBtn.dataset.noDevice = '1';
      delete startBtn.dataset.peerTakeover;
    } else {
      if (startBtn.dataset.busy !== '1') startBtn.disabled = false;
      startBtn.textContent = '开始处理';
      startBtn.title = '';
      startBtn.setAttribute?.('aria-disabled', 'false');
      startBtn.classList?.add?.('ct-btn-primary');
      delete startBtn.dataset.peerTakeover;
      delete startBtn.dataset.noDevice;
    }
  }
  collabRenderDevicePicker(d, progress);
  if (startBtn && !$('#ctDevicePicker')?.hidden && d?.devicePrompt?.code === 'no_available_device') {
    startBtn.hidden = true;
  }
  collabRenderQuestions(d, progress);
  collabSyncFollowUpForm(t, progress);
  collabRenderCandidatePreview(d, progress);
  const html = collabResultHTML(d, progress);
  const key = JSON.stringify([candidate?.id, candidate?.latestStage, candidate?.stale, ai?.id, receipt?.id, html]);
  if (result.renderKey === key) return;
  result.renderKey = key;
  result.innerHTML = html;
  if (!html) return;
  const previewLaunchBtn = result.querySelector('[data-launch-preview]');
  if (previewLaunchBtn && candidate?.id) {
    previewLaunchBtn.onclick = collabAction(() => collabLaunchCandidatePreview(t, candidate, {openNewTab: false}));
  }
  const createPRBtn = result.querySelector('[data-create-github-pr]');
  if (createPRBtn && candidate?.id) {
    createPRBtn.onclick = collabAction(() => collabCreateCandidateGitHubPR(t, candidate));
  }
  if (candidate?.id) {
    collabRefreshCandidatePRStatus(t, candidate);
  }
  if (ai) {
    const sessBtn = result.querySelector('[data-session]');
    if (sessBtn) sessBtn.onclick = () => {
      $('#ctEntries').querySelector(`[data-entry="${CSS.escape(ai.id)}"]`)?.scrollIntoView();
    };
  }
  const reverifyBtn = result.querySelector('[data-reverify]');
  if (reverifyBtn) reverifyBtn.onclick = collabAction(async e => {
    const button = e.currentTarget;
    if (button.disabled || collabFollowInFlight[t.id]) return;
    const followSnap = collabSnapshotFollowDraft(t.id, candidate);
    collabFollowInFlight[t.id] = true;
    button.disabled = true;
    collabSetFollowEditorLocked(true);
    try {
      let curDetail = collabUI.detail?.topic?.id === t.id ? collabUI.detail : d;
      let curTopic = curDetail.topic || t;
      const byRule = /规则/.test(String(candidate?.reverifyReason || ''));
      const actionText = byRule ? '按新规则复验' : '按新要求复验';
      collabFlushDocMarkdown(curTopic);
      if (collabDirty(docDrafts[t.id], curTopic) || (collabUI.detail?.topic?.id === t.id && collabUI.detail?.remoteConflict)) {
        const savedOk = await collabSaveBeforeAccept(
          collabUI.detail?.topic?.id === t.id ? collabUI.detail : {topic: curTopic},
          {actionLabel: actionText, retryLabel: actionText},
        );
        if (!savedOk) return;
        curDetail = collabUI.detail?.topic?.id === t.id ? collabUI.detail : curDetail;
        curTopic = curDetail.topic || curTopic;
      }
      const extraText = followSnap.extraText;
      const baseFeedback = byRule
        ? '请按最新团队规则重新验证并更新交付。'
        : '请按最新要求重新验证并更新交付。';
      const feedback = extraText ? `${baseFeedback}\n${extraText}` : baseFeedback;
      const payload = {
        feedback,
        candidateId: candidate?.id || '',
        requestId: collabRequestId(),
        parentEntryId: candidate?.id || '',
      };
      if (curTopic?.updatedAt) payload.expectedUpdatedAt = curTopic.updatedAt;
      if (Number(curTopic?.contextVersion || 0) > 0) payload.expectedContextVersion = Number(curTopic.contextVersion);
      const expRound = Number(candidate?.round || curTopic?.activeRound || 0);
      if (expRound > 0) payload.expectedRound = expRound;
      const res = await collabPost(t.id, '/follow-up', payload);
      const preservedNewInput = collabClearSubmittedFollowDraft(followSnap);
      collabIndicators(curTopic);
      if (res?.deliveryState === 'waiting_rule_fix' && res?.message) {
        toast(res.message, 'warn');
      } else if (!preservedNewInput) {
        toast(byRule ? '已提交按新规则复验' : '已提交按新要求复验');
      }
      await collabRefreshCards(t.id);
      if (collabUI.detail?.topic?.id === t.id) collabRender();
    } catch (err) {
      if (err?.status === 409 && collabUI.detail?.topic?.id === t.id) {
        if (err?.body?.current) {
          collabSyncServerTopic(collabUI.detail, err.body.current);
          collabRenderConflictPanel(collabUI.detail.topic);
        }
        toast(err.message || '协作议题已被更新，请核对最新内容后再重新复验', 'warn');
        return;
      }
      throw err;
    } finally {
      delete collabFollowInFlight[t.id];
      collabSetFollowEditorLocked(false);
      if (button.isConnected) button.disabled = false;
    }
  });
  const acceptBtn = result.querySelector('[data-accept]');
  if (acceptBtn) acceptBtn.onclick = collabAction(async e => {
    const button = e.currentTarget;
    if (button.disabled) return;
    button.disabled = true;
    try { await collabAccept(t, candidate, ai); }
    finally { if (button.isConnected) button.disabled = false; }
  });
  const acceptIgnoreLateBtn = result.querySelector('[data-accept-ignore-late]');
  if (acceptIgnoreLateBtn) acceptIgnoreLateBtn.onclick = collabAction(async e => {
    const button = e.currentTarget;
    if (button.disabled) return;
    button.disabled = true;
    try { await collabAccept(t, candidate, ai, {ignorePendingLateFeedback: true}); }
    finally { if (button.isConnected) button.disabled = false; }
  });
  const adoptLateBtn = result.querySelector('[data-adopt-late-feedback]');
  if (adoptLateBtn) adoptLateBtn.onclick = collabAction(async e => {
    const button = e.currentTarget;
    if (button.disabled || collabFollowInFlight[t.id]) return;
    const followSnap = collabSnapshotFollowDraft(t.id, candidate);
    collabFollowInFlight[t.id] = true;
    button.disabled = true;
    collabSetFollowEditorLocked(true);
    try {
      let curDetail = collabUI.detail?.topic?.id === t.id ? collabUI.detail : d;
      let curTopic = curDetail.topic || t;
      // P1-3 (late78 doc / doc-note): Reuse the exact same dirty-doc flush, save, and conflict
      // handling as #ctFollow submit so unsaved doc edits are persisted into V3 and "有未保存草稿"
      // never conflicts with "修改已保存，可以关页". Abort if save fails or hits conflict!
      collabFlushDocMarkdown(curTopic);
      if (collabDirty(docDrafts[t.id], curTopic) || (collabUI.detail?.topic?.id === t.id && collabUI.detail?.remoteConflict)) {
        const savedOk = await collabSaveBeforeAccept(
          collabUI.detail?.topic?.id === t.id ? collabUI.detail : {topic: curTopic},
          {actionLabel: '纳入下一轮修改', retryLabel: '纳入下一轮修改'},
        );
        if (!savedOk) return;
        curDetail = collabUI.detail?.topic?.id === t.id ? collabUI.detail : curDetail;
        curTopic = curDetail.topic || curTopic;
      }
      const extraText = followSnap.extraText;
      const feedback = extraText || '请将待处理补充意见一并纳入下一轮修改';
      const payload = {
        feedback,
        candidateId: candidate?.id || '',
        requestId: collabRequestId(),
        parentEntryId: candidate?.id || '',
      };
      if (curTopic?.updatedAt) payload.expectedUpdatedAt = curTopic.updatedAt;
      if (Number(curTopic?.contextVersion || 0) > 0) payload.expectedContextVersion = Number(curTopic.contextVersion);
      const expRound = Number(candidate?.round || curTopic?.activeRound || 0);
      if (expRound > 0) payload.expectedRound = expRound;
      const res = await collabPost(t.id, '/follow-up', payload);
      const preservedNewInput = collabClearSubmittedFollowDraft(followSnap);
      collabIndicators(curTopic);
      const targetName = res?.targetDeviceName || curTopic.executorDeviceName || '执行设备';
      if (res?.deliveryState === 'waiting_rule_fix' && res?.message) {
        toast(res.message, 'warn');
      } else if (!preservedNewInput) {
        if (res?.deviceOnline) {
          toast(`已将待处理补充意见纳入下一轮修改（正在送达 ${targetName}）`);
        } else {
          toast(`已将待处理补充意见纳入下一轮修改（${targetName}恢复后继续）`);
        }
      }
      await collabRefreshCards(t.id);
      if (collabUI.detail?.topic?.id === t.id) collabRender();
    } catch (err) {
      if (err?.status === 409 && collabUI.detail?.topic?.id === t.id) {
        if (err?.body?.current) {
          collabSyncServerTopic(collabUI.detail, err.body.current);
          collabRenderConflictPanel(collabUI.detail.topic);
        }
        toast(err.message || '协作议题已被更新，请核对最新内容后再纳入下一轮修改', 'warn');
        return;
      }
      throw err;
    } finally {
      delete collabFollowInFlight[t.id];
      collabSetFollowEditorLocked(false);
      if (button.isConnected) button.disabled = false;
    }
  });
  const followBtn = result.querySelector('[data-follow]');
  if (followBtn) followBtn.onclick = () => {
    const curDetail = collabUI.detail?.topic?.id === t.id ? collabUI.detail : d;
    const curProgress = collabProgress(curDetail);
    if (collabIsFinallyResolved(curDetail.topic, curProgress)) {
      collabSyncFollowUpForm(curDetail.topic, curProgress);
      return;
    }
    const form = $('#ctFollow');
    if (!followUps[t.id]) {
      followUps[t.id] = collabNewFollowDraft(curDetail, curProgress, '');
      collabPersist();
    } else if (collabIsFollowDraftStale(followUps[t.id], curProgress?.candidate)) {
      const prev = followUps[t.id];
      const oldLbl = collabFollowDraftVersionLabel(prev, curDetail);
      const nextStack = [];
      if (String(prev.text || '').trim()) {
        nextStack.push({
          text: prev.text,
          label: oldLbl,
          candidateId: prev.candidateId || '',
          expectedRound: Number(prev.expectedRound || 0),
        });
      }
      nextStack.push(...collabGetPreviousDrafts(prev));
      followUps[t.id] = collabNewFollowDraft(curDetail, curProgress, '', nextStack);
      if (form?.elements?.text) form.elements.text.value = '';
      collabPersist();
    }
    collabSyncFollowUpForm(curDetail.topic, curProgress);
    if (form) {
      form.hidden = false;
      form.elements?.text?.focus?.();
    }
  };
}
async function collabSetStatus(t, status) {
  if (t.status === status) return;
  const body = {status, expectedUpdatedAt:t.updatedAt};
  if (Number(t.contextVersion || 0) > 0) body.expectedContextVersion = Number(t.contextVersion);
  const saved = await api(collabURL(t.id), {method:'PATCH', body:JSON.stringify(body)});
  collabApplyStatus(t, saved, status);
}
function collabApplyStatus(t, saved, status) {
  const draft = docDrafts[t.id];
  if (draft && draft.expectedUpdatedAt === t.updatedAt) {
    if (draft.status === t.status) draft.status = status;
    draft.expectedUpdatedAt = saved.updatedAt;
    collabPersist();
  }
  collabApplyTopicSnapshot(t, saved);
  const row = collabUI.topics.find(x => x.id === t.id);
  if (row) row.status = status;
  if (collabUI.detail?.topic === t) {
    const statusInput = $('#ctDoc').elements.status;
    statusInput.value = draft?.status || status;
    $('.ct-pill-status').textContent = status === 'resolved' ? '已解决' : '进行中';
  }
}
async function collabAccept(t, candidate, ai, opts = {}) {
  // The receipt API requires an actual candidate, even for a session-only delivery.
  const c = candidate || await collabPost(t.id, '/candidates', {
    requestId:'session-' + ai.id, commitOrRef:ai.commitSha || 'ai_session:' + ai.id,
    targetEnv:'local_sample', verificationStatus:'unverified', supersedePrevious:false,
    evidenceSummary:ai.summary || ai.bodyMarkdown,
  });
  const lastEnv = c.receipts?.at(-1)?.env || c.targetEnv || '';
  const needsNextEnv = !!c.requiredTargetEnv && c.requiredTargetEnv !== lastEnv;
  let acceptedEnv = lastEnv;
  const expectedCtxVer = t.contextVersion || 0;
  const expectedDecRev = collabUI.detail?.sheet?.decisionRevision?.revisionNumber || 0;
  const expectedRound = Number(c.round || t.activeRound || collabUI.detail?.run?.round || 0);
  const ignoreLate = opts?.ignorePendingLateFeedback === true;
  try {
    if (c.latestStage !== 'business_accepted') {
      const payload = {candidateId:c.id, stage:'business_accepted', requestId:collabRequestId(), expectedContextVersion:expectedCtxVer, expectedDecisionRevision:expectedDecRev, expectedRound};
      if (ignoreLate) payload.ignorePendingLateFeedback = true;
      const receipt = await collabPost(t.id, '/accept', payload);
      c.latestStage = 'business_accepted';
      acceptedEnv = receipt?.env || c.targetEnv || '';
    } else if (needsNextEnv) {
      const payload = {candidateId:c.id, stage:'business_accepted', env:c.requiredTargetEnv, requestId:collabRequestId(), expectedContextVersion:expectedCtxVer, expectedDecisionRevision:expectedDecRev, expectedRound};
      if (ignoreLate) payload.ignorePendingLateFeedback = true;
      const receipt = await collabPost(t.id, '/accept', payload);
      acceptedEnv = receipt?.env || c.requiredTargetEnv;
    }
  } catch (err) {
    if (err?.status === 409 || err?.status === 422) await collabRefreshCards(t.id);
    throw err;
  }
  const hasRemainingEnv = !!c.requiredTargetEnv && c.requiredTargetEnv !== acceptedEnv;
  try {
    if (!hasRemainingEnv) {
      // Backend /accept atomically resolves the topic & linked issue; read back
      // authoritative server state instead of calling a separate PUT resolved bypass.
      await collabRefreshCards(t.id);
      if (collabUI.detail?.topic?.id === t.id && collabUI.detail?.topic?.status !== 'resolved') {
        try { await collabSetStatus(t, 'resolved'); }
        catch (statusErr) {
          if (statusErr?.status !== 409) throw statusErr;
        }
      }
      if (collabUI.detail?.topic === t) collabRender();
    } else {
      toast(`已记录当前环境业务验收，待 ${c.requiredTargetEnv} 最终验证`);
    }
  }
  finally { await collabRefreshCards(t.id); }
}
function collabIsFinallyResolved(t, progress) {
  if (!t) return false;
  if (t.status === 'resolved') return true;
  return !!(progress?.accepted && !progress?.hasNextStage && !progress?.isNewerActiveRound);
}
function collabAcceptedActor(d, progress) {
  const recs = progress?.candidate?.receipts;
  if (Array.isArray(recs)) {
    for (let i = recs.length - 1; i >= 0; i--) {
      if (recs[i]?.stage === 'business_accepted') {
        const who = String(recs[i].actorName || recs[i].recordedBy || '').trim();
        if (who) return who;
      }
    }
  }
  const candId = progress?.candidate?.id || '';
  const entries = d?.entries;
  if (Array.isArray(entries)) {
    for (let i = entries.length - 1; i >= 0; i--) {
      const e = entries[i];
      if (e?.kind !== 'acceptance_receipt') continue;
      const meta = e._meta || collabSafeJSON(e.metaJson);
      if (meta?.stage !== 'business_accepted') continue;
      if (candId && meta?.candidateId && meta.candidateId !== candId) continue;
      const who = String(meta.actorName || meta.recordedBy || e.authorName || '').trim();
      if (who) return who;
    }
  }
  return String(d?.lastFollowResolved?.acceptedBy || '').trim();
}
function collabIsFollowDraftStale(draft, candidate) {
  if (!draft || !candidate?.id) return false;
  if (draft.candidateId && draft.candidateId !== candidate.id) return true;
  const dr = Number(draft.expectedRound || 0);
  const cr = Number(candidate.round || 0);
  return dr > 0 && cr > 0 && dr < cr;
}
let collabFollowDraftRevSeq = 0;
const collabFollowDraftRevByTopic = {};
const collabFollowInFlight = {};
function collabBumpFollowDraftRev(topicId) {
  collabFollowDraftRevSeq += 1;
  collabFollowDraftRevByTopic[topicId] = collabFollowDraftRevSeq;
  if (followUps[topicId]) followUps[topicId].draftRev = collabFollowDraftRevSeq;
  return collabFollowDraftRevSeq;
}
function collabGetFollowDraftRev(topicId) {
  return Number(collabFollowDraftRevByTopic[topicId] || followUps[topicId]?.draftRev || 0);
}
function collabCurrentFollowDraftText(topicId, candidate) {
  const draft = followUps[topicId];
  if (collabIsFollowDraftStale(draft, candidate)) return '';
  const form = $('#ctFollow');
  if (form?.dataset?.staleDraft === '1') return '';
  return String(form?.elements?.text?.value || draft?.text || '').trim();
}
function collabSnapshotFollowDraft(topicId, candidate) {
  const draft = followUps[topicId];
  const stale = collabIsFollowDraftStale(draft, candidate);
  const form = $('#ctFollow');
  const formStale = form?.dataset?.staleDraft === '1';
  const extraText = (stale || formStale)
    ? ''
    : String(form?.elements?.text?.value || draft?.text || '').trim();
  const rawValue = (stale || formStale)
    ? ''
    : String(form?.elements?.text?.value ?? draft?.text ?? '');
  return {
    topicId,
    candidate,
    extraText,
    rawValue,
    draftRev: collabGetFollowDraftRev(topicId),
    hadActiveDraft: !stale && !formStale && (Boolean(draft) || extraText !== ''),
  };
}
function collabSetFollowEditorLocked(locked) {
  const form = $('#ctFollow');
  if (form?.elements?.text) form.elements.text.readOnly = Boolean(locked);
  const submitBtn = form?.querySelector?.('button');
  if (submitBtn) submitBtn.disabled = Boolean(locked);
  const notice = $('#ctFollowNotice');
  for (const sel of ['#ctFollowCarryOver', '#ctFollowRewrite', '#ctFollowReplacePrev', '#ctFollowDiscardPrev', '#ctFollowUndoCarryOver', '#ctFollowDismissUndo']) {
    const el = notice?.querySelector?.(sel);
    if (el) el.disabled = Boolean(locked);
  }
  const resEl = $('#ctResult');
  for (const sel of ['[data-reverify]', '[data-adopt-late-feedback]']) {
    const el = resEl?.querySelector?.(sel);
    if (el) el.disabled = Boolean(locked);
  }
}
function collabNormalizePreviousDraftEntry(entry) {
  if (!entry || !String(entry.text || '').trim()) return null;
  return {
    text: String(entry.text),
    label: String(entry.label || '旧版本'),
    candidateId: entry.candidateId || '',
    expectedRound: Number(entry.expectedRound || 0),
  };
}
function collabGetPreviousDrafts(draft) {
  if (!draft) return [];
  const raw = Array.isArray(draft.previousDrafts) && draft.previousDrafts.length
    ? draft.previousDrafts
    : (draft.previousDraft ? [draft.previousDraft] : []);
  const seen = new Set();
  const out = [];
  for (const item of raw) {
    const norm = collabNormalizePreviousDraftEntry(item);
    if (!norm) continue;
    const key = `${norm.candidateId}|${norm.label}|${norm.text}`;
    if (seen.has(key)) continue;
    seen.add(key);
    out.push(norm);
  }
  return out;
}
function collabSetPreviousDrafts(draft, list) {
  if (!draft) return;
  const items = Array.isArray(list) ? list : (list ? [list] : []);
  const seen = new Set();
  const clean = [];
  for (const item of items) {
    const norm = collabNormalizePreviousDraftEntry(item);
    if (!norm) continue;
    const key = `${norm.candidateId}|${norm.label}|${norm.text}`;
    if (seen.has(key)) continue;
    seen.add(key);
    clean.push(norm);
  }
  if (clean.length) {
    draft.previousDrafts = clean;
    draft.previousDraft = clean[0];
  } else {
    delete draft.previousDrafts;
    delete draft.previousDraft;
  }
}
function collabRestorePreviousDrafts(topicId, list) {
  const items = Array.isArray(list) ? list : (list ? [list] : []);
  const clean = [];
  const seen = new Set();
  for (const item of items) {
    const norm = collabNormalizePreviousDraftEntry(item);
    if (!norm) continue;
    const key = `${norm.candidateId}|${norm.label}|${norm.text}`;
    if (seen.has(key)) continue;
    seen.add(key);
    clean.push(norm);
  }
  if (!clean.length) return false;
  const [first, ...rest] = clean;
  followUps[topicId] = {
    candidateId: first.candidateId || 'prev-version',
    candidateLabel: first.label || '旧版本',
    expectedRound: Number(first.expectedRound || 1),
    text: String(first.text),
    requestId: collabRequestId(),
  };
  if (rest.length) collabSetPreviousDrafts(followUps[topicId], rest);
  collabPersist();
  return true;
}
function collabRestorePreviousDraft(topicId, prevDraft) {
  return collabRestorePreviousDrafts(topicId, prevDraft);
}
function collabClearSubmittedFollowDraft(snap) {
  if (!snap) return false;
  const {topicId, candidate, extraText, rawValue, draftRev, hadActiveDraft} = snap;
  const draft = followUps[topicId];
  const isCurrentTopic = !collabUI.detail?.topic?.id || collabUI.detail.topic.id === topicId;
  const form = isCurrentTopic ? $('#ctFollow') : null;
  if (collabIsFollowDraftStale(draft, candidate)) return false;
  if (form?.dataset?.staleDraft === '1') return false;
  const untouchedStack = collabGetPreviousDrafts(draft);
  const curRev = collabGetFollowDraftRev(topicId);
  const curDraftText = String(draft?.text ?? '');
  const curFormVal = form?.elements?.text ? String(form.elements.text.value ?? '') : null;
  const textChanged = (curRev !== draftRev)
    || (curDraftText.trim() !== '' && curDraftText.trim() !== extraText)
    || (curFormVal !== null && curFormVal !== rawValue && curFormVal.trim() !== '' && curFormVal.trim() !== extraText);
  if (textChanged) {
    const preserved = (curFormVal !== null && curFormVal.trim() !== '') ? curFormVal : curDraftText;
    if (preserved.trim()) {
      if (followUps[topicId]) {
        followUps[topicId].text = preserved;
      } else {
        followUps[topicId] = {
          candidateId: candidate?.id || '',
          candidateLabel: candidate?.versionLabel || '',
          expectedRound: Number(candidate?.round || 0),
          text: preserved,
          requestId: collabRequestId(),
          draftRev: curRev,
        };
      }
      if (untouchedStack.length) {
        collabSetPreviousDrafts(followUps[topicId], [...collabGetPreviousDrafts(followUps[topicId]), ...untouchedStack]);
      }
      collabPersist();
      if (form?.elements?.text && form.elements.text.value !== preserved) {
        form.elements.text.value = preserved;
      }
    }
    toast('刚才新增的内容还没有发送，已为你保留在输入框中。', 'warn');
    return true;
  }
  if (!hadActiveDraft) return false;
  if (untouchedStack.length) {
    collabRestorePreviousDrafts(topicId, untouchedStack);
    if (form?.elements?.text) form.elements.text.value = '';
    return true;
  }
  if (followUps[topicId]) {
    delete followUps[topicId];
    collabPersist();
  }
  if (form?.elements?.text) form.elements.text.value = '';
  return false;
}
function collabClearCurrentFollowDraft(topicId, candidate) {
  const draft = followUps[topicId];
  if (collabIsFollowDraftStale(draft, candidate)) return;
  const form = $('#ctFollow');
  if (form?.dataset?.staleDraft === '1') return;
  if (followUps[topicId]) {
    delete followUps[topicId];
    collabPersist();
  }
  if (form?.elements?.text) form.elements.text.value = '';
}
function collabFollowDraftVersionLabel(draft, detail) {
  if (draft?.candidateLabel) return draft.candidateLabel;
  if (draft?.candidateId && Array.isArray(detail?.sheet?.candidates)) {
    const hit = detail.sheet.candidates.find(x => x.id === draft.candidateId);
    if (hit?.versionLabel) return hit.versionLabel;
  }
  return '旧版本';
}
function collabNewFollowDraft(detail, progress, text = '', previousDraft = null) {
  const cand = progress?.candidate || null;
  const ai = progress?.ai || null;
  const receipt = progress?.receipt || null;
  const out = {
    candidateId: cand?.id,
    candidateLabel: cand?.versionLabel || '',
    parentEntryId: cand?.id || ai?.id || receipt?.id || '',
    expectedRound: Number(cand?.round || detail?.topic?.activeRound || 0),
    text,
    requestId: collabRequestId(),
  };
  if (previousDraft) {
    collabSetPreviousDrafts(out, previousDraft);
  }
  return out;
}
function collabNextVersionLabel(verLabel) {
  const m = String(verLabel || '').match(/^V(\d+)$/i);
  return m ? `V${Number(m[1]) + 1}` : '下一版';
}
function collabComputeUndoCarryOver(liveText, snap) {
  const live = String(liveText ?? '');
  const prevText = String(snap?.prevText ?? '');
  const prevDraftText = String(snap?.previousDraft?.text ?? '');
  const mode = snap?.mode === 'replace' ? 'replace' : 'append';
  const sep = typeof snap?.separator === 'string' && snap.separator ? snap.separator : '\n\n';
  const expectedResult = typeof snap?.resultText === 'string'
    ? snap.resultText
    : (mode === 'replace' ? prevDraftText : `${prevText.trimEnd()}${sep}${prevDraftText}`);
  if (live === expectedResult) {
    return {ok: true, nextText: prevText, partial: false};
  }
  if (mode === 'append' && prevDraftText) {
    const block = sep + prevDraftText;
    if (live.endsWith(block)) {
      const stripped = live.slice(0, -block.length);
      return {ok: true, nextText: stripped === prevText.trimEnd() ? prevText : stripped, partial: true};
    }
    const trimmedEnd = live.replace(/\s+$/, '');
    if (trimmedEnd !== live && trimmedEnd.endsWith(block)) {
      const stripped = trimmedEnd.slice(0, -block.length);
      return {ok: true, nextText: stripped === prevText.trimEnd() ? prevText : stripped, partial: true};
    }
    const firstIdx = live.indexOf(block);
    if (firstIdx >= 0 && firstIdx === live.lastIndexOf(block)) {
      const after = live.slice(firstIdx + block.length);
      if (after.startsWith('\n\n') || after.startsWith('\r\n\r\n')) {
        const stripped = live.slice(0, firstIdx) + after;
        return {ok: true, nextText: stripped === prevText.trimEnd() ? prevText : stripped, partial: true};
      }
    }
  }
  return {ok: false, nextText: prevText, mode};
}
function collabSyncFollowUpForm(t, progress) {
  const id = t?.id;
  if (!id) return;
  const form = typeof $ === 'function' ? $('#ctFollow') : null;
  const notice = typeof $ === 'function' ? $('#ctFollowNotice') : null;
  const detail = collabUI.detail?.topic?.id === id ? collabUI.detail : null;
  const prog = progress || (detail ? collabProgress(detail) : null);
  const resolved = collabIsFinallyResolved(t, prog);
  let draft = followUps[id];
  const esc = escapeHTML;
  if (resolved) {
    if (form) form.hidden = true;
    let text = String(draft?.text || '');
    const resolvedPrevStack = collabGetPreviousDrafts(draft);
    if (!text.trim() && resolvedPrevStack.length) {
      collabRestorePreviousDrafts(id, resolvedPrevStack);
      draft = followUps[id];
      text = String(draft?.text || '');
    }
    if (!notice) return;
    if (!text.trim()) {
      if (!notice.hidden || notice.innerHTML) { notice.hidden = true; notice.innerHTML = ''; notice.renderKey = ''; }
      return;
    }
    const verLabel = prog?.candidate?.versionLabel || detail?.lastFollowResolved?.versionLabel || '当前版本';
    const actor = collabAcceptedActor(detail, prog);
    const title = actor ? `${verLabel} 已由 ${actor} 签收完成` : `${verLabel} 已验收完成`;
    const blockMsg = String(detail?.reopenBlockNotice || '').trim();
    const syncPending = !!detail?.reopenSyncPending;
    const syncInFlight = !!detail?.reopenSyncInFlight;
    const key = JSON.stringify(['resolved', id, title, text, blockMsg, syncPending, syncInFlight]);
    notice.hidden = false;
    if (notice.renderKey === key) return;
    notice.renderKey = key;
    notice.innerHTML = `<div class="ct-card ct-device-card" role="status">
      <strong>${esc(title)}</strong>
      <p class="ct-muted">原返修草稿已保留，不会自动重开或覆盖已签收结果；如需继续修改，请明确选择「新开一轮」。</p>
      ${blockMsg ? `<p id="ctFollowReopenBlockNote" style="margin:6px 0;font-weight:500">${esc(blockMsg)}</p>` : ''}
      <pre style="white-space:pre-wrap;margin:6px 0;padding:8px;border:1px solid var(--border,rgba(128,128,128,.25));border-radius:6px;max-height:140px;overflow:auto">${esc(text)}</pre>
      <div class="ct-card-actions">
        <button type="button" class="ct-btn-primary" id="ctFollowReopen"${syncInFlight ? ' disabled' : ''}>${syncInFlight ? '正在同步最新内容…' : '带上草稿新开一轮'}</button>
        ${syncPending && !syncInFlight ? '<button type="button" id="ctFollowRetrySync">重新同步</button>' : ''}
        <button type="button" id="ctFollowDiscard">丢弃草稿</button>
      </div>
    </div>`;
    const runRetrySync = async () => {
      const d = collabUI.detail?.topic?.id === id ? collabUI.detail : null;
      if (!d || d.reopenSyncInFlight) return false;
      d.reopenSyncInFlight = true;
      collabSyncFollowUpForm(d.topic);
      let refreshRes = false;
      try { refreshRes = await collabRefreshCards(id); } catch (_) { refreshRes = false; }
      if (collabUI.detail?.topic?.id !== id) return false;
      collabUI.detail.reopenSyncInFlight = false;
      if (refreshRes === true) {
        collabUI.detail.reopenSyncPending = false;
        const okMsg = '已同步同事的最新修改，请核对标题与验收条件后再点击「带上草稿新开一轮」';
        collabUI.detail.reopenBlockNotice = okMsg;
        collabSyncFollowUpForm(collabUI.detail.topic);
        toast(okMsg, 'info', 5000);
        return true;
      }
      if (refreshRes !== 'superseded') {
        collabUI.detail.reopenSyncPending = true;
        const failMsg = '仍未能同步同事的最新修改，已保留你的意见，暂不能在旧界面直接重开，请稍后重试或刷新页面';
        collabUI.detail.reopenBlockNotice = failMsg;
        collabSyncFollowUpForm(collabUI.detail.topic);
        toast(failMsg, 'warn', 6000);
      }
      return false;
    };
    const retrySyncBtn = notice.querySelector?.('#ctFollowRetrySync');
    if (retrySyncBtn) retrySyncBtn.onclick = collabAction(runRetrySync);
    const reopenBtn = notice.querySelector?.('#ctFollowReopen');
    if (reopenBtn) reopenBtn.onclick = collabAction(async () => {
      if (reopenBtn.disabled || collabUI.detail?.reopenSyncInFlight) return;
      const curDraft = followUps[id];
      const reason = String(curDraft?.text || '').trim();
      if (!reason) return;
      if (collabUI.detail?.topic?.id === id && collabUI.detail.reopenSyncPending) {
        await runRetrySync();
        return;
      }
      let curTopic = collabUI.detail?.topic?.id === id ? collabUI.detail.topic : t;
      collabFlushDocMarkdown(curTopic);
      const curRemote = collabUI.detail?.topic?.id === id ? collabUI.detail.remoteConflict : null;
      if (curRemote && docDrafts[id] && collabDirty(docDrafts[id], curRemote)) {
        if (!collabHasSubstantiveRemoteChange(docDrafts[id], curRemote)) {
          collabRebaseStatusOnlyDraft(docDrafts[id], curRemote, typeof $ === 'function' ? $('#ctDoc') : null);
          collabApplyTopicSnapshot(curTopic, curRemote);
          if (collabUI.detail?.topic?.id === id) collabUI.detail.remoteConflict = null;
          collabPersist();
        } else {
          const check = collabResolveConflictForSave(id, curTopic, curRemote, {autoMergeDoc: false, requireDocEditedAfterConflict: true, dryRun: true});
          if (!check.ok) {
            collabRenderConflictPanel(curTopic);
            collabFocusConflictPanel(check.missing);
            toast(collabConflictBlockMessage(check, '新开一轮'));
            return;
          }
        }
      }
      const hasDocEdits = collabDirty(docDrafts[id], curTopic) || !!(collabUI.detail?.topic?.id === id && collabUI.detail.remoteConflict);
      const nextVer = collabNextVersionLabel(verLabel);
      const confirmMsg = hasDocEdits
        ? `将保留已签收的 ${verLabel}，带上你的本地文档修改与返修草稿开启 ${nextVer}，确认继续？`
        : `将保留已签收的 ${verLabel}，基于已保留的返修草稿为「${curTopic.title || '当前议题'}」新开一轮（${nextVer}），确认继续？`;
      const initDetail = collabUI.detail?.topic?.id === id ? collabUI.detail : null;
      const initProg = initDetail ? collabProgress(initDetail) : null;
      const initRemote = initDetail?.remoteConflict ? collabNormalizeTopicSnapshot(initDetail.remoteConflict) : null;
      const snapshot = {
        topicId: id,
        updatedAt: curTopic.updatedAt || '',
        contextVersion: Number(curTopic.contextVersion || 0),
        round: Number(curTopic.activeRound || initProg?.candidate?.round || curDraft.expectedRound || 0),
        candidateId: initProg?.candidate?.id || curDraft.candidateId || '',
        versionLabel: verLabel,
        refContextVersion: Number(initRemote?.contextVersion || curTopic.contextVersion || 0),
        refFields: collabSnapshotBaseFields(initRemote || curTopic),
        hadDocEdits: hasDocEdits,
      };
      if (typeof afConfirm === 'function' && !(await afConfirm(confirmMsg))) return;
      const liveDetail = collabUI.detail?.topic?.id === id ? collabUI.detail : null;
      if (!liveDetail || followUps[id] !== curDraft || !String(curDraft.text || '').trim()) {
        if (!liveDetail && followUps[id] === curDraft) toast('当前已切换议题，已保留原返修草稿，未开启新一轮');
        return;
      }
      const liveTopic = liveDetail.topic;
      const liveRemote = liveDetail.remoteConflict ? collabNormalizeTopicSnapshot(liveDetail.remoteConflict) : null;
      const liveProg = collabProgress(liveDetail);
      const liveRound = Math.max(
        Number(liveTopic.activeRound || liveProg?.candidate?.round || 0),
        Number(liveRemote?.activeRound || 0),
      );
      const peerStarted = !collabIsFinallyResolved(liveTopic, liveProg) ||
        (liveRemote && liveRemote.status && liveRemote.status !== 'resolved') ||
        (snapshot.round > 0 && liveRound > snapshot.round) ||
        (snapshot.candidateId && liveProg?.candidate?.id && liveProg.candidate.id !== snapshot.candidateId) ||
        !!liveProg?.isNewerActiveRound;
      if (peerStarted) {
        const liveVer = liveProg?.candidate?.versionLabel && liveProg.candidate.id !== snapshot.candidateId
          ? liveProg.candidate.versionLabel
          : (liveRound > 0 ? `V${liveRound}` : collabNextVersionLabel(snapshot.versionLabel));
        const msg = `同事已启动 ${liveVer}，你的意见已保留，尚未加入本轮`;
        liveDetail.reopenBlockNotice = msg;
        collabSyncFollowUpForm(liveTopic, liveProg);
        toast(msg, 'warn', 6000);
        return;
      }
      const effServer = collabNormalizeTopicSnapshot(liveRemote || liveTopic);
      const effCV = Number(effServer.contextVersion || 0);
      const changedFields = collabDocFields.filter(f => f !== 'status' && collabFormatFieldValue(f, effServer[f]) !== snapshot.refFields[f]);
      const cvChanged = snapshot.refContextVersion > 0 && effCV > 0 && effCV !== snapshot.refContextVersion;
      if (changedFields.length > 0 || cvChanged) {
        let msg;
        if (changedFields.includes('title')) {
          const oldTitle = snapshot.refFields.title || '未命名';
          const newTitle = collabFormatFieldValue('title', effServer.title) || '未命名';
          const others = changedFields.filter(f => f !== 'title').map(f => collabFieldLabels[f] || f);
          const suffix = others.length ? `并更新了${others.slice(0, 2).join('、')}` : '';
          msg = `同事刚把「${oldTitle}」改为「${newTitle}」${suffix}，你的意见已保留，请核对后继续`;
        } else if (changedFields.length > 0) {
          const labels = changedFields.slice(0, 3).map(f => collabFieldLabels[f] || f).join('、');
          msg = `确认期间同事更新了「${labels}」，你的意见已保留，请核对后继续`;
        } else {
          msg = '确认期间议题内容版本已更新，你的意见已保留，请核对后继续';
        }
        liveDetail.reopenBlockNotice = msg;
        collabSyncFollowUpForm(liveTopic, liveProg);
        toast(msg, 'warn', 6000);
        return;
      }
      reopenBtn.disabled = true;
      try {
        curTopic = liveDetail.topic;
        let expectedUpdatedAt = snapshot.updatedAt;
        let expectedContextVersion = snapshot.contextVersion;
        const expectedRound = snapshot.round;
        if (snapshot.hadDocEdits) {
          collabFlushDocMarkdown(curTopic);
          if (collabDirty(docDrafts[id], curTopic) || liveDetail.remoteConflict) {
            liveDetail._lastSavedTopic = null;
            const ok = await collabSaveBeforeAccept(liveDetail, {actionLabel: '新开一轮', retryLabel: '带上草稿新开一轮'});
            if (!ok) return;
            const savedSnap = liveDetail._lastSavedTopic;
            if (!savedSnap) {
              toast('未能确认本次正文保存版本，已保留草稿，请核对后重试');
              return;
            }
            expectedUpdatedAt = savedSnap.updatedAt || expectedUpdatedAt;
            expectedContextVersion = Number(savedSnap.contextVersion || expectedContextVersion);
            curTopic = liveDetail.topic;
          }
        }
        const tool = curTopic.executorTool || (typeof $ === 'function' ? $('#ctTool')?.value : '') || 'claude';
        const body = {
          requestId: curDraft.reopenRequestId || (curDraft.reopenRequestId = collabRequestId()),
          tool,
          intent: 'new_round',
          reopenReason: reason,
          expectedUpdatedAt,
          expectedContextVersion,
        };
        if (expectedRound > 0) body.expectedRound = expectedRound;
        if (curTopic.executorDeviceId) body.deviceId = curTopic.executorDeviceId;
        collabPersist();
        let res;
        try {
          res = await collabPost(id, '/dispatch', body);
        } catch (err) {
          if (err?.status === 409 && collabUI.detail?.topic?.id === id) {
            const curDetail = collabUI.detail;
            const code = err?.code || err?.body?.code || '';
            const curSnap = err?.body?.current ? collabNormalizeTopicSnapshot(err.body.current) : null;
            const syncState = curSnap ? collabSyncServerTopic(curDetail, curSnap) : 'none';
            if (syncState === 'conflict') {
              const syncEl = typeof $ === 'function' ? $('#ctSync') : null;
              if (syncEl) syncEl.textContent = `文档已被 ${curDetail.remoteConflict?.updatedBy || '其他协作者'} 更新，请先核对后再保存或启动`;
              collabRenderConflictPanel(curDetail.topic);
            }
            const isHandledConflict = code === 'run_already_active' || code === 'round_conflict' || code === 'topic_conflict';
            let msg = '';
            if (code === 'run_already_active' || code === 'round_conflict') {
              const rNum = Number(err?.body?.run?.round || curSnap?.activeRound || curDetail.topic.activeRound || 0);
              msg = `同事已启动 ${rNum > 0 ? `V${rNum}` : '新一轮'}，你的意见已保留，尚未加入本轮`;
            } else if (code === 'topic_conflict') {
              msg = '确认期间议题内容已被同事更新，你的意见已保留，请核对后继续';
            }
            if (msg) {
              curDetail.reopenBlockNotice = msg;
              curDetail.reopenSyncPending = true;
              curDetail.reopenSyncInFlight = true;
              collabSyncFollowUpForm(curDetail.topic);
              toast(msg, 'warn', 6000);
            } else {
              collabSyncFollowUpForm(curDetail.topic);
            }
            let refreshRes = false;
            try { refreshRes = await collabRefreshCards(id); } catch (_) { refreshRes = false; }
            if (collabUI.detail?.topic?.id === id) {
              collabUI.detail.reopenSyncInFlight = false;
              if (refreshRes === true) {
                collabUI.detail.reopenSyncPending = false;
              } else if (isHandledConflict && refreshRes !== 'superseded') {
                collabUI.detail.reopenSyncPending = true;
                const failMsg = '未能同步同事的最新修改，已保留你的意见，暂不能在旧界面直接重开，请点击「重新同步」或刷新页面核对';
                collabUI.detail.reopenBlockNotice = failMsg;
                toast(failMsg, 'warn', 6000);
              }
              collabSyncFollowUpForm(collabUI.detail.topic);
            }
            if (isHandledConflict) return;
          }
          throw err;
        }
        if (!res || res.alreadyActive || (!res.replay && !res.run?.id && !res.command?.id && !res.run?.round)) {
          const rNum = Number(res?.run?.round || collabUI.detail?.topic?.activeRound || 0);
          const msg = res?.alreadyActive
            ? `同事已启动 ${rNum > 0 ? `V${rNum}` : '新一轮'}，你的意见已保留，尚未加入本轮`
            : '未能确认新一轮已创建，你的意见已保留，请刷新核对后重试';
          if (collabUI.detail?.topic?.id === id) {
            try { await collabRefreshCards(id); } catch (_) {}
            collabUI.detail.reopenBlockNotice = msg;
            collabSyncFollowUpForm(collabUI.detail.topic);
          }
          toast(msg, 'warn', 6000);
          return;
        }
        if (followUps[id] === curDraft) delete followUps[id];
        if (collabUI.detail?.topic?.id === id) {
          collabUI.detail.lastFollowResolved = null;
          collabUI.detail.reopenBlockNotice = '';
          collabUI.detail.reopenSyncPending = false;
          collabUI.detail.reopenSyncInFlight = false;
        }
        collabPersist();
        if (collabUI.detail?.topic?.id === id) {
          await collabRefreshCards(id);
          collabRender();
        }
        toast(res.replay ? '该请求已生效，沿用已开启的新一轮' : '已带上原草稿新开一轮执行');
      } finally {
        reopenBtn.disabled = false;
        const curBtn = typeof $ === 'function' ? $('#ctFollowNotice')?.querySelector?.('#ctFollowReopen') : null;
        if (curBtn && !collabUI.detail?.reopenSyncInFlight) curBtn.disabled = false;
      }
    });
    const discardBtn = notice.querySelector?.('#ctFollowDiscard');
    if (discardBtn) discardBtn.onclick = () => {
      delete followUps[id];
      if (collabUI.detail?.topic?.id === id) {
        collabUI.detail.reopenBlockNotice = '';
        collabUI.detail.reopenSyncPending = false;
        collabUI.detail.reopenSyncInFlight = false;
      }
      collabPersist();
      if (form?.elements?.text) form.elements.text.value = '';
      collabSyncFollowUpForm(collabUI.detail?.topic?.id === id ? collabUI.detail.topic : t);
      collabIndicators(collabUI.detail?.topic?.id === id ? collabUI.detail.topic : t);
      toast('已丢弃返修草稿');
    };
    return;
  }
  if (detail) {
    detail.lastFollowResolved = null;
    detail.reopenBlockNotice = '';
    detail.reopenSyncPending = false;
    detail.reopenSyncInFlight = false;
  }
  const curCand = prog?.candidate || null;
  const curVerLabel = curCand?.versionLabel || '当前版本';
  if (prog?.accepted && !prog?.hasNextStage && prog?.isNewerActiveRound && !collabIsFollowDraftStale(draft, curCand) && draft && String(draft.text || '').trim()) {
    const oldText = String(draft.text);
    if (form) {
      form.hidden = true;
      if (form.dataset) form.dataset.staleDraft = '1';
      if (form.elements?.text && form.elements.text.value !== oldText) form.elements.text.value = oldText;
    }
    if (!notice) return;
    const nextRound = Number(t.activeRound || detail?.run?.round || 0);
    const runningLbl = nextRound > 0 ? `V${nextRound}` : collabNextVersionLabel(curVerLabel);
    const oldVerLabel = collabFollowDraftVersionLabel(draft, detail);
    const key = JSON.stringify(['running-newer', id, runningLbl, oldVerLabel, oldText]);
    notice.hidden = false;
    if (notice.renderKey !== key) {
      notice.renderKey = key;
      notice.innerHTML = `<div class="ct-card ct-device-card" role="status">
        <strong>同事已启动 ${esc(runningLbl)}，你针对 ${esc(oldVerLabel)} 的意见已保留</strong>
        <p class="ct-muted">当前新一轮正在执行，该草稿尚未加入本轮；待 ${esc(runningLbl)} 完成后可选择带入新版修改或重新编写。</p>
        <pre style="white-space:pre-wrap;margin:6px 0;padding:8px;border:1px solid var(--border,rgba(128,128,128,.25));border-radius:6px;max-height:140px;overflow:auto">${esc(oldText)}</pre>
        <div class="ct-card-actions">
          <button type="button" id="ctFollowDiscard">丢弃草稿</button>
        </div>
      </div>`;
      const discardBtn = notice.querySelector?.('#ctFollowDiscard');
      if (discardBtn) discardBtn.onclick = () => {
        delete followUps[id];
        collabPersist();
        if (form?.elements?.text) form.elements.text.value = '';
        const curT = collabUI.detail?.topic?.id === id ? collabUI.detail.topic : t;
        collabSyncFollowUpForm(curT);
        collabIndicators(curT);
        toast('已丢弃返修草稿');
      };
    }
    return;
  }
  if (collabIsFollowDraftStale(draft, curCand)) {
    const oldText = String(draft.text || '');
    if (!oldText.trim()) {
      const olderEmpty = collabGetPreviousDrafts(draft);
      if (olderEmpty.length) {
        collabRestorePreviousDrafts(id, olderEmpty);
        draft = followUps[id];
      } else {
        delete followUps[id];
        collabPersist();
        if (form) form.hidden = true;
        if (notice && (!notice.hidden || notice.innerHTML)) { notice.hidden = true; notice.innerHTML = ''; notice.renderKey = ''; }
        return;
      }
    }
    const staleOldText = String(draft.text || '');
    const olderStack = collabGetPreviousDrafts(draft);
    if (form) {
      form.hidden = true;
      if (form.dataset) form.dataset.staleDraft = '1';
      if (form.elements?.text && form.elements.text.value !== staleOldText) form.elements.text.value = staleOldText;
    }
    if (!notice) return;
    const oldVerLabel = collabFollowDraftVersionLabel(draft, detail);
    const key = JSON.stringify(['stale', id, oldVerLabel, curVerLabel, staleOldText, olderStack]);
    notice.hidden = false;
    if (notice.renderKey === key) return;
    notice.renderKey = key;
    const olderSummary = olderStack.length
      ? `<p class="ct-muted">另保留 ${olderStack.length} 份更早版本未发送意见（${esc(olderStack.map(x => x.label || '旧版本').join('、'))}），带入或重新编写时均不会丢失。</p>`
      : '';
    notice.innerHTML = `<div class="ct-card ct-device-card" role="status">
      <strong>你有一份针对 ${esc(oldVerLabel)} 的未发送意见${olderStack.length ? `（另保留 ${olderStack.length} 份更早未发意见）` : ''}</strong>
      <p class="ct-muted">当前最新交付已更新为 ${esc(curVerLabel)}，原草稿已保留且不会自动发送。请选择将其带到 ${esc(curVerLabel)} 修改，或针对 ${esc(curVerLabel)} 重新编写。</p>
      ${olderSummary}
      <pre style="white-space:pre-wrap;margin:6px 0;padding:8px;border:1px solid var(--border,rgba(128,128,128,.25));border-radius:6px;max-height:140px;overflow:auto">${esc(staleOldText)}</pre>
      <div class="ct-card-actions">
        <button type="button" class="ct-btn-primary" id="ctFollowCarryOver">带到 ${esc(curVerLabel)} 修改</button>
        <button type="button" id="ctFollowRewrite">重新写</button>
      </div>
    </div>`;
    const carryBtn = notice.querySelector?.('#ctFollowCarryOver');
    if (carryBtn) carryBtn.onclick = () => {
      if (carryBtn.disabled) return;
      const curD = collabUI.detail?.topic?.id === id ? collabUI.detail : detail;
      const curP = curD ? collabProgress(curD) : prog;
      const txt = String(followUps[id]?.text ?? staleOldText);
      const preservedOlder = collabGetPreviousDrafts(followUps[id]);
      followUps[id] = collabNewFollowDraft(curD, curP, txt, preservedOlder);
      collabBumpFollowDraftRev(id);
      collabPersist();
      if (form?.elements?.text) form.elements.text.value = txt;
      collabSyncFollowUpForm(curD?.topic || t, curP);
      collabIndicators(curD?.topic || t);
      form?.elements?.text?.focus?.();
    };
    const rewriteBtn = notice.querySelector?.('#ctFollowRewrite');
    if (rewriteBtn) rewriteBtn.onclick = () => {
      if (rewriteBtn.disabled) return;
      const curD = collabUI.detail?.topic?.id === id ? collabUI.detail : detail;
      const curP = curD ? collabProgress(curD) : prog;
      const preservedOlder = collabGetPreviousDrafts(followUps[id]);
      followUps[id] = collabNewFollowDraft(curD, curP, '', preservedOlder);
      collabBumpFollowDraftRev(id);
      collabPersist();
      if (form?.elements?.text) form.elements.text.value = '';
      collabSyncFollowUpForm(curD?.topic || t, curP);
      collabIndicators(curD?.topic || t);
      form?.elements?.text?.focus?.();
    };
    return;
  }
  if (form?.dataset) delete form.dataset.staleDraft;
  const curText = String(draft?.text ?? form?.elements?.text?.value ?? '');
  const hasCurText = curText.trim() !== '';
  const prevStack = collabGetPreviousDrafts(draft);
  if (prevStack.length > 0 && notice) {
    const topPrev = prevStack[0];
    const restPrev = prevStack.slice(1);
    const prevLbl = topPrev.label || '旧版本';
    const prevTxt = String(topPrev.text);
    const key = JSON.stringify(['prev', id, curVerLabel, prevStack, hasCurText]);
    notice.hidden = false;
    if (notice.renderKey !== key) {
      notice.renderKey = key;
      const stackHint = restPrev.length
        ? `<p class="ct-muted">共保留 ${prevStack.length} 份历史未发送草稿（${esc(prevStack.map(x => x.label || '旧版本').join('、'))}），带入或丢弃当前这条后仍会保留其余旧草稿。</p>`
        : '';
      notice.innerHTML = `<div class="ct-card ct-device-card" role="status">
        <strong>已针对 ${esc(curVerLabel)} 新建返修（${prevStack.length > 1 ? `保留 ${prevStack.length} 份未发送草稿，当前展示 ${esc(prevLbl)}` : `保留 ${esc(prevLbl)} 未发送草稿`}）</strong>
        ${stackHint}
        ${hasCurText ? '<p class="ct-muted">当前输入框已有内容，点击下方按钮将默认分段追加，不会覆盖已输入的新意见，且可撤销。</p>' : ''}
        <pre style="white-space:pre-wrap;margin:6px 0;padding:8px;border:1px solid var(--border,rgba(128,128,128,.25));border-radius:6px;max-height:100px;overflow:auto">${esc(prevTxt)}</pre>
        <div class="ct-card-actions">
          <button type="button" id="ctFollowCarryOver">${hasCurText ? `追加 ${esc(prevLbl)} 草稿` : `带入 ${esc(prevLbl)} 草稿`}</button>
          ${hasCurText ? '<button type="button" id="ctFollowReplacePrev">替换当前意见</button>' : ''}
          <button type="button" id="ctFollowDiscardPrev">丢弃旧草稿</button>
        </div>
      </div>`;
      const carryBtn = notice.querySelector?.('#ctFollowCarryOver');
      if (carryBtn) carryBtn.onclick = () => {
        if (!followUps[id]) return;
        const curStack = collabGetPreviousDrafts(followUps[id]);
        if (!curStack.length) return;
        const picked = curStack[0];
        const remaining = curStack.slice(1);
        const liveText = String(form?.elements?.text?.value ?? followUps[id].text ?? '');
        const hasLive = liveText.trim() !== '';
        const nextText = hasLive ? `${liveText.trimEnd()}\n\n${picked.text}` : picked.text;
        if (hasLive) {
          followUps[id].undoCarryOver = {
            mode: 'append', prevText: liveText, separator: '\n\n', resultText: nextText,
            previousDraft: {
              text: picked.text,
              label: picked.label || '旧版本',
              candidateId: picked.candidateId || '',
              expectedRound: Number(picked.expectedRound || 0),
            },
          };
        } else {
          delete followUps[id].undoCarryOver;
        }
        followUps[id].text = nextText;
        collabSetPreviousDrafts(followUps[id], remaining);
        collabPersist();
        if (form?.elements?.text) form.elements.text.value = nextText;
        const curT = collabUI.detail?.topic?.id === id ? collabUI.detail.topic : t;
        collabSyncFollowUpForm(curT);
        collabIndicators(curT);
        if (hasLive) toast(`已将 ${picked.label || '旧版本'} 草稿追加到当前意见下方，可随时撤销`);
        form?.elements?.text?.focus?.();
      };
      const replaceBtn = notice.querySelector?.('#ctFollowReplacePrev');
      if (replaceBtn) replaceBtn.onclick = collabAction(async () => {
        if (!followUps[id]) return;
        const liveText = String(form?.elements?.text?.value ?? followUps[id].text ?? '');
        if (typeof afConfirm === 'function' && !(await afConfirm(`确认用 ${prevLbl} 草稿替换当前已输入的意见？替换后仍可撤销，不会自动提交。`))) return;
        const curStack = collabGetPreviousDrafts(followUps[id]);
        if (!followUps[id] || !curStack.length) return;
        const picked = curStack[0];
        const remaining = curStack.slice(1);
        followUps[id].undoCarryOver = {
          mode: 'replace', prevText: liveText, resultText: picked.text,
          previousDraft: {
            text: picked.text,
            label: picked.label || '旧版本',
            candidateId: picked.candidateId || '',
            expectedRound: Number(picked.expectedRound || 0),
          },
        };
        followUps[id].text = picked.text;
        collabSetPreviousDrafts(followUps[id], remaining);
        collabPersist();
        if (form?.elements?.text) form.elements.text.value = picked.text;
        const curT = collabUI.detail?.topic?.id === id ? collabUI.detail.topic : t;
        collabSyncFollowUpForm(curT);
        collabIndicators(curT);
        toast(`已替换为 ${picked.label || '旧版本'} 草稿，可点击撤销恢复原意见`);
        form?.elements?.text?.focus?.();
      });
      const discBtn = notice.querySelector?.('#ctFollowDiscardPrev');
      if (discBtn) discBtn.onclick = () => {
        if (!followUps[id]) return;
        const curStack = collabGetPreviousDrafts(followUps[id]);
        collabSetPreviousDrafts(followUps[id], curStack.slice(1));
        collabPersist();
        collabSyncFollowUpForm(collabUI.detail?.topic?.id === id ? collabUI.detail.topic : t);
      };
    }
  } else if (draft?.undoCarryOver?.previousDraft?.text && notice) {
    const undo = draft.undoCarryOver;
    const prevLbl = undo.previousDraft.label || '旧版本';
    const actionWord = undo.mode === 'replace' ? '替换' : '追加';
    const key = JSON.stringify(['undo-prev', id, curVerLabel, prevLbl, actionWord, undo.prevText]);
    notice.hidden = false;
    if (notice.renderKey !== key) {
      notice.renderKey = key;
      notice.innerHTML = `<div class="ct-card ct-device-card" role="status">
        <strong>已${esc(actionWord)} ${esc(prevLbl)} 草稿（尚未提交）</strong>
        <p class="ct-muted">原已输入的 ${esc(curVerLabel)} 意见可随时恢复。</p>
        <div class="ct-card-actions">
          <button type="button" id="ctFollowUndoCarryOver">撤销${esc(actionWord)}</button>
          <button type="button" id="ctFollowDismissUndo">知道了</button>
        </div>
      </div>`;
      const undoBtn = notice.querySelector?.('#ctFollowUndoCarryOver');
      if (undoBtn) undoBtn.onclick = collabAction(async () => {
        const snap = followUps[id]?.undoCarryOver;
        if (!snap?.previousDraft?.text) return;
        const liveText = String(form?.elements?.text?.value ?? followUps[id].text ?? '');
        const plan = collabComputeUndoCarryOver(liveText, snap);
        let targetText = plan.nextText;
        let partial = !!plan.partial;
        if (!plan.ok) {
          const confirmText = plan.mode === 'replace'
            ? `你已修改替换后的内容。点击「确定」将恢复为替换前的 ${curVerLabel} 原文（会丢弃替换后的新增修改）；点击「取消」将保留当前全部输入。`
            : `追加后的 ${prevLbl} 段落已被修改或边界不再明确，无法仅自动拆出旧稿。点击「确定」将恢复为追加前的 ${curVerLabel} 原文（会丢弃追加后的新增修改）；点击「取消」将保留当前全部输入。`;
          if (typeof afConfirm !== 'function' || !(await afConfirm(confirmText))) return;
          if (!followUps[id]?.undoCarryOver) return;
          targetText = String(snap.prevText ?? '');
          partial = false;
        }
        followUps[id].text = targetText;
        collabSetPreviousDrafts(followUps[id], [
          {
            text: String(snap.previousDraft.text),
            label: String(snap.previousDraft.label || '旧版本'),
            candidateId: snap.previousDraft.candidateId || '',
            expectedRound: Number(snap.previousDraft.expectedRound || 0),
          },
          ...collabGetPreviousDrafts(followUps[id]),
        ]);
        delete followUps[id].undoCarryOver;
        collabPersist();
        if (form?.elements?.text) form.elements.text.value = followUps[id].text;
        const curT = collabUI.detail?.topic?.id === id ? collabUI.detail.topic : t;
        collabSyncFollowUpForm(curT);
        collabIndicators(curT);
        toast(partial ? `已仅移除追加的 ${prevLbl} 草稿，保留了之后的新增修改` : `已撤销，恢复原 ${curVerLabel} 意见`);
        form?.elements?.text?.focus?.();
      });
      const dismissBtn = notice.querySelector?.('#ctFollowDismissUndo');
      if (dismissBtn) dismissBtn.onclick = () => {
        if (!followUps[id]) return;
        delete followUps[id].undoCarryOver;
        collabPersist();
        collabSyncFollowUpForm(collabUI.detail?.topic?.id === id ? collabUI.detail.topic : t);
      };
    }
  } else if (notice && (!notice.hidden || notice.innerHTML)) {
    notice.hidden = true; notice.innerHTML = ''; notice.renderKey = '';
  }
  if (form) {
    form.hidden = !draft;
    const curDetailForReq = collabUI.detail?.topic?.id === id ? collabUI.detail : null;
    const hasPendingLate = Number(curDetailForReq?.workSummary?.lateFeedbackCount || 0) > 0;
    if (form.elements?.text) {
      form.elements.text.required = !hasPendingLate;
      form.elements.text.placeholder = hasPendingLate
        ? '选填补充说明（留空直接提交将一并纳入待处理补充意见）'
        : '';
    }
  }
  collabUpdateFollowButton(t);
}
function collabBindFollowUp(t) {
  const form = $('#ctFollow'), id = t.id;
  if (!form) return;
  form.elements.text.value = followUps[id]?.text || '';
  collabSyncFollowUpForm(t);
  form.oninput = form.onchange = () => {
    if (!followUps[id]) return;
    const hadText = String(followUps[id].text || '').trim() !== '';
    followUps[id].text = form.elements.text.value;
    collabBumpFollowDraftRev(id);
    const nowText = String(followUps[id].text || '').trim() !== '';
    collabPersist(); collabIndicators(t);
    if (collabGetPreviousDrafts(followUps[id]).length > 0 && hadText !== nowText) {
      collabSyncFollowUpForm(collabUI.detail?.topic?.id === id ? collabUI.detail.topic : t);
    }
  };
  form.onsubmit = collabAction(async e => {
    e.preventDefault();
    const follow = followUps[id], button = form.querySelector?.('button');
    const curDetail = collabUI.detail?.topic?.id === id ? collabUI.detail : null;
    const curProgAtClick = curDetail ? collabProgress(curDetail) : null;
    const hasPendingLate = Number(curDetail?.workSummary?.lateFeedbackCount || 0) > 0;
    const resolvedText = String(follow?.text || form.elements.text?.value || '').trim()
      || (hasPendingLate ? '请将待处理补充意见一并纳入下一轮修改' : '');
    if (button?.disabled || collabFollowInFlight[id] || !resolvedText) return;
    if (follow && !follow.text?.trim()) follow.text = resolvedText;
    const followSnap = collabSnapshotFollowDraft(id, curProgAtClick?.candidate);
    const snapFeedback = follow ? String(follow.text || resolvedText) : resolvedText;
    collabFollowInFlight[id] = true;
    if (button) button.disabled = true;
    form.elements.text.readOnly = true;
    collabSetFollowEditorLocked(true);
    try {
      let curTopic = collabUI.detail?.topic?.id === id ? collabUI.detail.topic : t;
      const curProg = collabUI.detail?.topic?.id === id ? collabProgress(collabUI.detail) : null;
      if (collabIsFollowDraftStale(follow, curProg?.candidate)) {
        collabSyncFollowUpForm(curTopic, curProg);
        toast('当前已更新为新版本交付，请先选择将旧草稿带到新版修改或重新编写');
        return;
      }
      collabFlushDocMarkdown(curTopic);
      if (collabDirty(docDrafts[id], curTopic) || (collabUI.detail?.topic?.id === id && collabUI.detail?.remoteConflict)) {
        const savedOk = await collabSaveBeforeAccept(
          collabUI.detail?.topic?.id === id ? collabUI.detail : {topic: curTopic},
          {actionLabel: '提交返修', retryLabel: '提交修改要求'},
        );
        if (!savedOk) return;
        curTopic = collabUI.detail?.topic?.id === id ? collabUI.detail.topic : curTopic;
      }
      const payload = {
        feedback: snapFeedback,
        candidateId: follow.candidateId,
        requestId: follow.requestId,
        parentEntryId: follow.parentEntryId,
      };
      if (curTopic?.updatedAt) payload.expectedUpdatedAt = curTopic.updatedAt;
      if (Number(curTopic?.contextVersion || 0) > 0) payload.expectedContextVersion = Number(curTopic.contextVersion);
      const expRound = Number(follow.expectedRound || curTopic?.activeRound || 0);
      if (expRound > 0) payload.expectedRound = expRound;
      // Always record return + feedback + queued command on the shared server first
      // so reviewers on browser-only devices never need a local Companion or repository.
      const res = await collabPost(id, '/follow-up', payload);
      if (!collabClearSubmittedFollowDraft(followSnap) && followUps[id] === follow) {
        delete followUps[id];
        collabPersist();
      }
      if (collabUI.detail?.topic.id === id) {
        await collabRefreshCards(id);
        collabRender();
      }
      const targetName = res?.targetDeviceName || curTopic.executorDeviceName || '执行设备';
      if (res?.deliveryState === 'pending_next_round' || res?.pendingNextRound) {
        toast(res.message || '这条意见已保存。当前一轮已开始，签收人可将它加入下一轮或选择忽略。');
      } else if (res?.deliveryState === 'waiting_rule_fix') {
        toast(res.message || '修改要求已保存，等待规则精简');
      } else if (res?.deliveryState === 'unassigned') {
        toast('修改已保存，可以关页（已加入待处理队列，待任意执行设备领取或手动启动）');
      } else if (res?.deviceOnline) {
        toast(`修改已保存，可以关页（正在送达 ${targetName}，等待接收）`);
      } else {
        toast(`修改已保存，可以关页（${targetName}恢复后继续，无需再次提交）`);
      }
    } catch (err) {
      if (err?.status === 409 && collabUI.detail?.topic?.id === id) {
        if (err?.body?.current) {
          collabSyncServerTopic(collabUI.detail, err.body.current);
          collabRenderConflictPanel(collabUI.detail.topic);
        }
        if (err?.code === 'topic_already_resolved') {
          if (!err?.body?.current) collabUI.detail.topic.status = 'resolved';
          collabUI.detail.lastFollowResolved = {
            acceptedBy: err?.body?.acceptedBy || '',
            versionLabel: err?.body?.versionLabel || '',
          };
        }
        try { await collabRefreshCards(id); } catch (_) {}
        collabSyncFollowUpForm(collabUI.detail.topic);
      }
      throw err;
    } finally {
      delete collabFollowInFlight[id];
      collabSetFollowEditorLocked(false);
      if (button) button.disabled = false;
      form.elements.text.readOnly = false;
    }
  });
}
