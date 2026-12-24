import type { ContextRevisedItem, ContextSnippet, ContextStaleStatus } from './types.ts';

export function isKBSnippetExecutable(sn?: ContextSnippet | null): boolean {
  if (!sn) return false;
  if (sn.executable === false) return false;
  const st = (sn.approvalStatus || '').trim().toLowerCase();
  return st !== 'draft' && st !== 'pending' && st !== 'rejected' && st !== 'revoked';
}

export interface KBWriteRecord {
  snippetCount: number;
  requestedCount: number;
  omittedCount: number;
  writtenKeys: string[];
  at: string;
  cleared?: boolean;
}

export interface KBPendingChange {
  key: string;
  previous: ContextSnippet;
  latest: ContextSnippet;
  removedExcerpt: string;
  addedExcerpt: string;
  /** Version currently written in the workspace file on disk when it differs from `previous` (e.g. disk v1, adopted v2 unwritten, remote v3). */
  diskVersion?: number;
}

export interface KBScopeState {
  initialized: boolean;
  selectedKeys: string[];
  catalogByKey: Record<string, ContextSnippet>;
  selectedByKey: Record<string, ContextSnippet>;
  pendingChangedByKey: Record<string, KBPendingChange>;
  adoptedDigestByKey?: Record<string, string>;
  missingKeys: string[];
  missingLabels: Record<string, string>;
  unavailableKeys: string[];
  warnings: string[];
  lastWritten: KBWriteRecord | null;
}

export interface KBSelectionSummary {
  total: number;
  valid: number;
  visible: number;
  hidden: number;
  missing: number;
  unavailable: number;
  pendingChanged: number;
  estTok: number;
  savedTok: number;
  dirtySinceWrite: boolean;
  missingItems: Array<{ key: string; title: string }>;
  pendingChangedItems: KBPendingChange[];
}

export function kbScopeKey(projectId: string | undefined, worktreeId: string | undefined): string {
  return `${projectId || ''}\x00${worktreeId || ''}`;
}

export function kbSnippetKey(sn: Pick<ContextSnippet, 'source' | 'id'>): string {
  return `${sn.source}:${sn.id}`;
}

export function emptyKBScope(): KBScopeState {
  return {
    initialized: false,
    selectedKeys: [],
    catalogByKey: {},
    selectedByKey: {},
    pendingChangedByKey: {},
    adoptedDigestByKey: {},
    missingKeys: [],
    missingLabels: {},
    unavailableKeys: [],
    warnings: [],
    lastWritten: null,
  };
}

export function parseWarnedKBSources(warnings?: string[]): Set<string> {
  const out = new Set<string>();
  for (const raw of warnings || []) {
    const w = raw.trim();
    if (w.startsWith('shared_kb:')) out.add('shared_kb');
    else if (w.startsWith('project_kb:')) out.add('project_kb');
    else if (w.startsWith('rules:')) out.add('rule');
    else if (w.startsWith('git_kb:')) out.add('git_kb');
  }
  return out;
}

function keySource(key: string): string {
  const idx = key.indexOf(':');
  return idx >= 0 ? key.slice(0, idx) : '';
}

function safeMissingLabel(key: string, prev?: ContextSnippet): string {
  return keySource(key) === 'taste' ? (prev?.title || key) : key;
}

export interface ExpectedSnippetRef {
  key: string;
  version?: number;
  contentSha256?: string;
}

export function hasSnippetChanged(prev: ContextSnippet, next: ContextSnippet): boolean {
  if (prev.contentSha256 && next.contentSha256 && prev.contentSha256 !== next.contentSha256) return true;
  if ((prev.version ?? 0) > 0 && (next.version ?? 0) > 0 && prev.version !== next.version) return true;
  const prevText = (prev.content || prev.summary || '').trim();
  const nextText = (next.content || next.summary || '').trim();
  return prev.title !== next.title || prevText !== nextText;
}

export function computeSnippetChangeDiff(
  prev: ContextSnippet,
  next: ContextSnippet,
): { removedExcerpt: string; addedExcerpt: string } {
  const titleChanged = prev.title !== next.title;
  const a = (prev.content || prev.summary || '').trim();
  const b = (next.content || next.summary || '').trim();
  if (a === b) {
    return titleChanged
      ? { removedExcerpt: `标题：${prev.title}`, addedExcerpt: `标题：${next.title}` }
      : { removedExcerpt: '', addedExcerpt: '' };
  }
  if (!a) {
    return {
      removedExcerpt: '(上次写入版本)',
      addedExcerpt: b || '(空)',
    };
  }
  let p = 0;
  const minLen = Math.min(a.length, b.length);
  while (p < minLen && a[p] === b[p]) p++;
  let s = 0;
  while (s < minLen - p && a[a.length - 1 - s] === b[b.length - 1 - s]) s++;

  const expandSentence = (str: string, start: number, end: number) => {
    const boundaries = new Set(['\n', '。', '；', ';', '！', '!', '？', '?']);
    let lo = start;
    while (lo > 0 && !boundaries.has(str[lo - 1]) && start - lo < 48) {
      lo--;
    }
    let hi = end;
    while (hi < str.length && !boundaries.has(str[hi])) {
      hi++;
    }
    if (hi < str.length && boundaries.has(str[hi])) hi++;
    let out = str.slice(lo, hi).trim();
    if (!out) out = str.slice(Math.max(0, start - 20), Math.min(str.length, end + 20)).trim();
    if (lo > 0) out = '…' + out;
    if (hi < str.length) out = out + '…';
    return out;
  };

  let removedExcerpt = a ? expandSentence(a, p, Math.max(p, a.length - s)) : '(空)';
  let addedExcerpt = b ? expandSentence(b, p, Math.max(p, b.length - s)) : '(空)';
  if (titleChanged) {
    removedExcerpt = `[${prev.title}] ${removedExcerpt}`;
    addedExcerpt = `[${next.title}] ${addedExcerpt}`;
  }
  return { removedExcerpt, addedExcerpt };
}

export function buildExpectedSnippets(snippets: ContextSnippet[]): ExpectedSnippetRef[] {
  return snippets.map(sn => ({
    key: kbSnippetKey(sn),
    version: sn.version,
    contentSha256: sn.contentSha256,
  }));
}

export function hasKBSelectionDrifted(
  expected: ExpectedSnippetRef[] | undefined,
  prevByKey: Record<string, ContextSnippet>,
  nextSnippets: ContextSnippet[],
): { drifted: boolean; changedKeys: string[] } {
  if (!expected || expected.length === 0) return { drifted: false, changedKeys: [] };
  const nextByKey: Record<string, ContextSnippet> = {};
  for (const sn of nextSnippets) {
    nextByKey[kbSnippetKey(sn)] = sn;
  }
  const changedKeys: string[] = [];
  for (const ref of expected) {
    const cur = nextByKey[ref.key];
    const prev = prevByKey[ref.key];
    if (!cur) {
      changedKeys.push(ref.key);
      continue;
    }
    if (ref.contentSha256 && cur.contentSha256 && ref.contentSha256 !== cur.contentSha256) {
      changedKeys.push(ref.key);
      continue;
    }
    if ((ref.version ?? 0) > 0 && (cur.version ?? 0) > 0 && ref.version !== cur.version) {
      changedKeys.push(ref.key);
      continue;
    }
    if (prev && (prev.title !== cur.title || prev.content !== cur.content)) {
      changedKeys.push(ref.key);
    }
  }
  return { drifted: changedKeys.length > 0, changedKeys };
}

function buildWrittenBaselineFromRevised(
  rev: ContextRevisedItem | undefined,
  latest: ContextSnippet,
): ContextSnippet {
  if (!rev) {
    return {
      ...latest,
      version: 0,
      content: '',
      summary: '',
      contentSha256: '',
    };
  }
  return {
    id: rev.id || latest.id,
    source: (rev.source as ContextSnippet['source']) || latest.source,
    category: latest.category,
    title: rev.previousTitle || rev.title || latest.title,
    summary: rev.previousSummary || '',
    content: rev.previousContent || rev.previousSummary || '',
    tags: latest.tags,
    version: rev.previousVersion || 0,
    contentSha256: rev.previousSha256 || '',
    executable: true,
  };
}

function hydratePendingFromStale(
  selectedKeys: string[],
  selectedByKey: Record<string, ContextSnippet>,
  pendingChangedByKey: Record<string, KBPendingChange>,
  adoptedDigestByKey: Record<string, string>,
  catalogByKey: Record<string, ContextSnippet>,
  contextStale?: ContextStaleStatus | null,
): void {
  if (!contextStale) return;
  const revByKey: Record<string, ContextRevisedItem> = {};
  for (const rev of contextStale.revisedItems || []) {
    const k = (rev.key || '').trim();
    if (k) revByKey[k] = rev;
  }
  const revKeys = new Set<string>([
    ...(contextStale.revisedKeys || []).map(k => k.trim()).filter(Boolean),
    ...Object.keys(revByKey),
  ]);
  if (revKeys.size === 0) return;

  for (const k of selectedKeys) {
    if (!revKeys.has(k)) continue;
    const latest = catalogByKey[k];
    if (!latest || !isKBSnippetExecutable(latest)) continue;
    const latestDigest = latest.contentSha256 || '';
    if (latestDigest && adoptedDigestByKey[k] === latestDigest) {
      selectedByKey[k] = latest;
      delete pendingChangedByKey[k];
      continue;
    }
    const baseline =
      pendingChangedByKey[k]?.previous ??
      buildWrittenBaselineFromRevised(revByKey[k], latest);
    if (hasSnippetChanged(baseline, latest) || !baseline.contentSha256) {
      selectedByKey[k] = baseline;
      const { removedExcerpt, addedExcerpt } = computeSnippetChangeDiff(baseline, latest);
      const rev = revByKey[k];
      let diskVersion: number | undefined;
      if (rev && (rev.previousVersion || 0) > 0) {
        const prevDiffersFromDisk =
          ((baseline.version || 0) > 0 && baseline.version !== rev.previousVersion) ||
          (!!rev.previousSha256 && !!baseline.contentSha256 && rev.previousSha256 !== baseline.contentSha256);
        if (prevDiffersFromDisk) {
          diskVersion = rev.previousVersion;
        }
      }
      pendingChangedByKey[k] = {
        key: k,
        previous: baseline,
        latest,
        removedExcerpt,
        addedExcerpt,
        ...(diskVersion ? { diskVersion } : {}),
      };
    }
  }
}

function applyKeysFromCatalog(
  prev: KBScopeState,
  keys: string[],
  catalogByKey: Record<string, ContextSnippet>,
  warnings: string[],
  contextStale?: ContextStaleStatus | null,
): KBScopeState {
  const warnedSources = parseWarnedKBSources(warnings);
  const nextSelectedKeys: string[] = [];
  const seen = new Set<string>();
  const nextSelectedByKey: Record<string, ContextSnippet> = {};
  const nextMissing: string[] = [];
  const nextMissingLabels: Record<string, string> = {};
  const nextUnavailable: string[] = [];

  const nextPendingChanged: Record<string, KBPendingChange> = { ...(prev.pendingChangedByKey || {}) };
  const adoptedDigestByKey: Record<string, string> = { ...(prev.adoptedDigestByKey || {}) };

  for (const raw of keys) {
    const k = raw.trim();
    if (!k || seen.has(k)) continue;
    seen.add(k);
    nextSelectedKeys.push(k);
    const latest = catalogByKey[k];
    if (latest && isKBSnippetExecutable(latest)) {
      const latestDigest = latest.contentSha256 || '';
      if (latestDigest && adoptedDigestByKey[k] === latestDigest) {
        nextSelectedByKey[k] = latest;
        delete nextPendingChanged[k];
      } else {
        const baseline = nextPendingChanged[k]?.previous ?? prev.selectedByKey[k];
        if (baseline && hasSnippetChanged(baseline, latest)) {
          nextSelectedByKey[k] = baseline;
          const { removedExcerpt, addedExcerpt } = computeSnippetChangeDiff(baseline, latest);
          nextPendingChanged[k] = {
            key: k,
            previous: baseline,
            latest,
            removedExcerpt,
            addedExcerpt,
          };
        } else {
          nextSelectedByKey[k] = latest;
          delete nextPendingChanged[k];
        }
      }
    } else {
      const src = keySource(k);
      if (!latest && warnedSources.has(src)) {
        if (prev.selectedByKey[k]) {
          nextSelectedByKey[k] = prev.selectedByKey[k];
        }
        nextUnavailable.push(k);
      } else {
        nextMissing.push(k);
        nextMissingLabels[k] = prev.missingLabels[k] || safeMissingLabel(k, prev.selectedByKey[k]);
        delete nextPendingChanged[k];
      }
    }
  }
  hydratePendingFromStale(nextSelectedKeys, nextSelectedByKey, nextPendingChanged, adoptedDigestByKey, catalogByKey, contextStale);
  return {
    ...prev,
    initialized: true,
    selectedKeys: nextSelectedKeys,
    catalogByKey,
    selectedByKey: nextSelectedByKey,
    pendingChangedByKey: nextPendingChanged,
    adoptedDigestByKey,
    missingKeys: nextMissing,
    missingLabels: nextMissingLabels,
    unavailableKeys: nextUnavailable,
    warnings: [...warnings],
  };
}

export interface ApplyKBLoadOptions {
  localOnly?: boolean;
}

export function restoreKBScopeFromWritten(
  prev: KBScopeState,
  snippets: ContextSnippet[],
  warnings: string[] = [],
  contextStale?: ContextStaleStatus | null,
  opts?: ApplyKBLoadOptions,
): KBScopeState {
  const catalogByKey: Record<string, ContextSnippet> = {};
  for (const sn of snippets) {
    catalogByKey[kbSnippetKey(sn)] = sn;
  }
  if (contextStale?.hasWrittenHistory) {
    return applyKeysFromCatalog(prev, contextStale.writtenKeys || [], catalogByKey, warnings, contextStale);
  }
  if (contextStale?.hasManagedFile) {
    return applyKeysFromCatalog(prev, [], catalogByKey, warnings, contextStale);
  }
  return applyUnfilteredKBLoad(prev, snippets, warnings, contextStale, opts);
}

export function applyUnfilteredKBLoad(
  prev: KBScopeState,
  snippets: ContextSnippet[],
  warnings: string[] = [],
  contextStale?: ContextStaleStatus | null,
  opts?: ApplyKBLoadOptions,
): KBScopeState {
  const catalogByKey: Record<string, ContextSnippet> = {};
  for (const sn of snippets) {
    catalogByKey[kbSnippetKey(sn)] = sn;
  }
  const warnedSources = parseWarnedKBSources(warnings);

  if (!prev.initialized) {
    if (contextStale?.hasWrittenHistory) {
      return applyKeysFromCatalog(prev, contextStale.writtenKeys || [], catalogByKey, warnings, contextStale);
    }
    if (contextStale?.hasManagedFile) {
      return applyKeysFromCatalog(prev, [], catalogByKey, warnings, contextStale);
    }
    const eligible = opts?.localOnly
      ? snippets.filter(sn => sn.source === 'taste' && isKBSnippetExecutable(sn))
      : snippets.filter(isKBSnippetExecutable);
    const initial = eligible.slice(0, 6);
    const selectedKeys = initial.map(kbSnippetKey);
    const selectedByKey: Record<string, ContextSnippet> = {};
    for (const sn of initial) {
      selectedByKey[kbSnippetKey(sn)] = sn;
    }
    return {
      ...prev,
      initialized: snippets.length > 0 || warnings.length === 0,
      selectedKeys,
      catalogByKey,
      selectedByKey,
      pendingChangedByKey: {},
      adoptedDigestByKey: {},
      missingKeys: [],
      missingLabels: {},
      unavailableKeys: [],
      warnings: [...warnings],
    };
  }

  const nextSelectedByKey: Record<string, ContextSnippet> = {};
  const nextPendingChanged: Record<string, KBPendingChange> = { ...(prev.pendingChangedByKey || {}) };
  const adoptedDigestByKey: Record<string, string> = { ...(prev.adoptedDigestByKey || {}) };
  const nextMissing: string[] = [];
  const nextMissingLabels: Record<string, string> = {};
  const nextUnavailable: string[] = [];
  for (const k of prev.selectedKeys) {
    const latest = catalogByKey[k];
    if (latest && isKBSnippetExecutable(latest)) {
      const latestDigest = latest.contentSha256 || '';
      if (latestDigest && adoptedDigestByKey[k] === latestDigest) {
        nextSelectedByKey[k] = latest;
        delete nextPendingChanged[k];
      } else {
        const baseline = nextPendingChanged[k]?.previous ?? prev.selectedByKey[k];
        if (baseline && hasSnippetChanged(baseline, latest)) {
          nextSelectedByKey[k] = baseline;
          const { removedExcerpt, addedExcerpt } = computeSnippetChangeDiff(baseline, latest);
          nextPendingChanged[k] = {
            key: k,
            previous: baseline,
            latest,
            removedExcerpt,
            addedExcerpt,
          };
        } else {
          nextSelectedByKey[k] = latest;
          delete nextPendingChanged[k];
        }
      }
    } else {
      const src = keySource(k);
      if (!latest && warnedSources.has(src)) {
        if (prev.selectedByKey[k]) {
          nextSelectedByKey[k] = prev.selectedByKey[k];
        }
        nextUnavailable.push(k);
      } else {
        nextMissing.push(k);
        nextMissingLabels[k] = prev.missingLabels[k] || safeMissingLabel(k, prev.selectedByKey[k]);
        delete nextPendingChanged[k];
      }
    }
  }
  hydratePendingFromStale(prev.selectedKeys, nextSelectedByKey, nextPendingChanged, adoptedDigestByKey, catalogByKey, contextStale);

  return {
    ...prev,
    catalogByKey,
    selectedByKey: nextSelectedByKey,
    pendingChangedByKey: nextPendingChanged,
    adoptedDigestByKey,
    missingKeys: nextMissing,
    missingLabels: nextMissingLabels,
    unavailableKeys: nextUnavailable,
    warnings: [...warnings],
  };
}

export function applyFilteredKBLoad(
  prev: KBScopeState,
  snippets: ContextSnippet[],
  warnings: string[] = [],
): KBScopeState {
  const matchedByKey: Record<string, ContextSnippet> = {};
  for (const sn of snippets) {
    matchedByKey[kbSnippetKey(sn)] = sn;
  }
  const nextSelectedByKey = { ...prev.selectedByKey };
  const nextPendingChanged: Record<string, KBPendingChange> = { ...(prev.pendingChangedByKey || {}) };
  const adoptedDigestByKey: Record<string, string> = { ...(prev.adoptedDigestByKey || {}) };
  const nextMissing = prev.missingKeys.filter(k => !(matchedByKey[k] && isKBSnippetExecutable(matchedByKey[k])));
  const nextUnavailable = prev.unavailableKeys.filter(k => !(matchedByKey[k] && isKBSnippetExecutable(matchedByKey[k])));
  const nextMissingLabels = { ...prev.missingLabels };
  for (const k of prev.selectedKeys) {
    const latest = matchedByKey[k];
    if (latest && isKBSnippetExecutable(latest)) {
      const latestDigest = latest.contentSha256 || '';
      if (latestDigest && adoptedDigestByKey[k] === latestDigest) {
        nextSelectedByKey[k] = latest;
        delete nextPendingChanged[k];
      } else {
        const baseline = nextPendingChanged[k]?.previous ?? prev.selectedByKey[k];
        if (baseline && hasSnippetChanged(baseline, latest)) {
          nextSelectedByKey[k] = baseline;
          const { removedExcerpt, addedExcerpt } = computeSnippetChangeDiff(baseline, latest);
          nextPendingChanged[k] = {
            key: k,
            previous: baseline,
            latest,
            removedExcerpt,
            addedExcerpt,
          };
        } else {
          nextSelectedByKey[k] = latest;
          delete nextPendingChanged[k];
        }
      }
      delete nextMissingLabels[k];
    }
  }
  return {
    ...prev,
    catalogByKey: { ...prev.catalogByKey, ...matchedByKey },
    selectedByKey: nextSelectedByKey,
    pendingChangedByKey: nextPendingChanged,
    adoptedDigestByKey,
    missingKeys: nextMissing,
    missingLabels: nextMissingLabels,
    unavailableKeys: nextUnavailable,
    warnings: [...warnings],
  };
}

export function adoptKBKeyUpdate(prev: KBScopeState, key: string): KBScopeState {
  const pending = prev.pendingChangedByKey?.[key];
  if (!pending) return prev;
  const nextPendingChanged = { ...prev.pendingChangedByKey };
  delete nextPendingChanged[key];
  const nextAdopted = { ...(prev.adoptedDigestByKey || {}) };
  if (pending.latest.contentSha256) {
    nextAdopted[key] = pending.latest.contentSha256;
  }
  return {
    ...prev,
    catalogByKey: { ...prev.catalogByKey, [key]: pending.latest },
    selectedByKey: { ...prev.selectedByKey, [key]: pending.latest },
    pendingChangedByKey: nextPendingChanged,
    adoptedDigestByKey: nextAdopted,
  };
}

export function toggleKBKey(prev: KBScopeState, snippet: ContextSnippet): KBScopeState {
  const key = kbSnippetKey(snippet);
  const exists = prev.selectedKeys.includes(key);
  if (!exists && !isKBSnippetExecutable(snippet)) {
    return prev;
  }
  const nextSelectedKeys = exists
    ? prev.selectedKeys.filter(k => k !== key)
    : [...prev.selectedKeys, key];
  const nextSelectedByKey = { ...prev.selectedByKey };
  const nextPendingChanged = { ...(prev.pendingChangedByKey || {}) };
  const nextAdopted = { ...(prev.adoptedDigestByKey || {}) };
  const nextMissingLabels = { ...prev.missingLabels };
  delete nextMissingLabels[key];
  delete nextPendingChanged[key];
  if (exists) {
    delete nextSelectedByKey[key];
    delete nextAdopted[key];
  } else {
    nextSelectedByKey[key] = snippet;
    if (snippet.contentSha256) nextAdopted[key] = snippet.contentSha256;
  }
  return {
    ...prev,
    initialized: true,
    selectedKeys: nextSelectedKeys,
    selectedByKey: nextSelectedByKey,
    pendingChangedByKey: nextPendingChanged,
    adoptedDigestByKey: nextAdopted,
    missingKeys: prev.missingKeys.filter(k => k !== key),
    missingLabels: nextMissingLabels,
    unavailableKeys: prev.unavailableKeys.filter(k => k !== key),
  };
}

export function removeKBKeys(prev: KBScopeState, keys: string[]): KBScopeState {
  if (keys.length === 0) return prev;
  const drop = new Set(keys);
  const nextSelectedByKey = { ...prev.selectedByKey };
  const nextPendingChanged = { ...(prev.pendingChangedByKey || {}) };
  const nextMissingLabels = { ...prev.missingLabels };
  for (const k of keys) {
    delete nextSelectedByKey[k];
    delete nextPendingChanged[k];
    delete nextMissingLabels[k];
  }
  return {
    ...prev,
    selectedKeys: prev.selectedKeys.filter(k => !drop.has(k)),
    selectedByKey: nextSelectedByKey,
    pendingChangedByKey: nextPendingChanged,
    missingKeys: prev.missingKeys.filter(k => !drop.has(k)),
    missingLabels: nextMissingLabels,
    unavailableKeys: prev.unavailableKeys.filter(k => !drop.has(k)),
  };
}

export function markKBMissingKeys(prev: KBScopeState, keys: string[]): KBScopeState {
  return applyMaterializeMissingError(prev, { confirmedMissingKeys: keys });
}

export function applyMaterializeMissingError(
  prev: KBScopeState,
  err: {
    confirmedMissingKeys?: string[];
    transientUnavailableKeys?: string[];
    missingKeys?: string[];
    warnings?: string[];
  },
): KBScopeState {
  const selectedSet = new Set(prev.selectedKeys);
  const warnedSources = parseWarnedKBSources(err.warnings);
  let confirmed = Array.isArray(err.confirmedMissingKeys) ? err.confirmedMissingKeys : null;
  let transient = Array.isArray(err.transientUnavailableKeys) ? err.transientUnavailableKeys : null;
  if (!confirmed && !transient) {
    confirmed = [];
    transient = [];
    for (const k of err.missingKeys || []) {
      if (warnedSources.has(keySource(k))) transient.push(k);
      else confirmed.push(k);
    }
  }
  const confirmedList = confirmed ?? [];
  const transientList = transient ?? [];
  const nextMissing = new Set(prev.missingKeys.filter(k => selectedSet.has(k)));
  const nextUnavailable = new Set(prev.unavailableKeys.filter(k => selectedSet.has(k)));
  const nextSelectedByKey = { ...prev.selectedByKey };
  const nextCatalogByKey = { ...prev.catalogByKey };
  const nextMissingLabels = { ...prev.missingLabels };

  for (const k of confirmedList) {
    if (!selectedSet.has(k)) continue;
    nextMissing.add(k);
    nextUnavailable.delete(k);
    nextMissingLabels[k] = nextMissingLabels[k] || safeMissingLabel(k, nextSelectedByKey[k] || nextCatalogByKey[k]);
    delete nextSelectedByKey[k];
    delete nextCatalogByKey[k];
  }
  for (const k of transientList) {
    if (!selectedSet.has(k) || nextMissing.has(k)) continue;
    nextUnavailable.add(k);
  }
  return {
    ...prev,
    catalogByKey: nextCatalogByKey,
    selectedByKey: nextSelectedByKey,
    missingKeys: [...nextMissing],
    missingLabels: nextMissingLabels,
    unavailableKeys: [...nextUnavailable],
    warnings: err.warnings ? [...err.warnings] : prev.warnings,
  };
}

export function recordKBWritten(prev: KBScopeState, info: KBWriteRecord): KBScopeState {
  return {
    ...prev,
    pendingChangedByKey: {},
    adoptedDigestByKey: {},
    lastWritten: {
      ...info,
      writtenKeys: [...info.writtenKeys],
    },
  };
}

export function summarizeKBSelection(scope: KBScopeState, visibleSnippets: ContextSnippet[]): KBSelectionSummary {
  const selectedSet = new Set(scope.selectedKeys);
  let visible = 0;
  for (const sn of visibleSnippets) {
    if (selectedSet.has(kbSnippetKey(sn))) {
      visible++;
    }
  }
  const total = scope.selectedKeys.length;
  const hidden = Math.max(0, total - visible);

  let charSum = 0;
  for (const k of scope.selectedKeys) {
    const sn = scope.selectedByKey[k] || scope.catalogByKey[k];
    if (sn) {
      charSum += (sn.title || '').length + (sn.content || sn.summary || '').length + 40;
    }
  }
  const estTok = total > 0 ? Math.max(30, Math.round(charSum * 0.55)) : 0;
  const savedTok = total * 900 + 4500;

  let dirtySinceWrite = false;
  if (scope.lastWritten) {
    if (scope.lastWritten.cleared) {
      dirtySinceWrite = total > 0;
    } else {
      const prevKeys = scope.lastWritten.writtenKeys;
      dirtySinceWrite =
        prevKeys.length !== scope.selectedKeys.length ||
        prevKeys.some((k, idx) => k !== scope.selectedKeys[idx]);
    }
  }

  const missingSet = new Set(scope.missingKeys);
  const missingItems = scope.missingKeys.map(key => ({
    key,
    title:
      scope.missingLabels[key] ||
      (keySource(key) === 'taste' ? scope.selectedByKey[key]?.title || scope.catalogByKey[key]?.title || key : key),
  }));
  const valid = scope.selectedKeys.filter(k => !missingSet.has(k)).length;
  const pendingChangedItems = scope.selectedKeys
    .map(k => scope.pendingChangedByKey?.[k])
    .filter((v): v is KBPendingChange => Boolean(v));

  return {
    total,
    valid,
    visible,
    hidden,
    missing: scope.missingKeys.length,
    unavailable: scope.unavailableKeys.length,
    pendingChanged: pendingChangedItems.length,
    estTok,
    savedTok,
    dirtySinceWrite,
    missingItems,
    pendingChangedItems,
  };
}

export type MaterializeValidation =
  | { ok: true; selectedKeys: string[]; snippets: ContextSnippet[] }
  | {
      ok: false;
      reason: 'no_worktree' | 'loading' | 'writing' | 'empty' | 'missing' | 'unavailable' | 'pending_changes' | 'unresolved';
      message: string;
      missingKeys?: string[];
    };

export function buildMaterializePayload(
  scope: KBScopeState,
  opts: { loading: boolean; writing: boolean; worktreeId: string },
): MaterializeValidation {
  if (!opts.worktreeId) {
    return { ok: false, reason: 'no_worktree', message: '请先选择一个 Worktree' };
  }
  if (opts.loading) {
    return { ok: false, reason: 'loading', message: '知识列表正在加载，请稍候再写入' };
  }
  if (opts.writing) {
    return { ok: false, reason: 'writing', message: '正在写入 .webuddy/context.md，请稍候' };
  }
  if (scope.selectedKeys.length === 0) {
    return {
      ok: false,
      reason: 'empty',
      message: '当前未勾选任何知识或规则，未修改 .webuddy/context.md；如需清空请点击「清空生成区」',
    };
  }
  if (scope.missingKeys.length > 0) {
    return {
      ok: false,
      reason: 'missing',
      message: `有 ${scope.missingKeys.length} 条已选知识已失效或无访问权限，已阻止写入以防漏写`,
      missingKeys: [...scope.missingKeys],
    };
  }
  if (scope.unavailableKeys.length > 0) {
    return {
      ok: false,
      reason: 'unavailable',
      message: `有 ${scope.unavailableKeys.length} 条已选知识来源暂时不可达，请重试刷新后再写入`,
      missingKeys: [...scope.unavailableKeys],
    };
  }
  const pendingChangedKeys = scope.selectedKeys.filter(k => Boolean(scope.pendingChangedByKey?.[k]));
  if (pendingChangedKeys.length > 0) {
    return {
      ok: false,
      reason: 'pending_changes',
      message: `有 ${pendingChangedKeys.length} 条已选知识在团队侧已更新，请先核对变化内容并点击「采用新版」确认后再写入`,
      missingKeys: pendingChangedKeys,
    };
  }
  const snippets: ContextSnippet[] = [];
  const unresolved: string[] = [];
  for (const k of scope.selectedKeys) {
    const sn = scope.selectedByKey[k] || scope.catalogByKey[k];
    if (sn) snippets.push(sn);
    else unresolved.push(k);
  }
  if (unresolved.length > 0) {
    return {
      ok: false,
      reason: 'unresolved',
      message: '部分已选知识尚未完成同步，请点击刷新后再写入',
      missingKeys: unresolved,
    };
  }
  return {
    ok: true,
    selectedKeys: [...scope.selectedKeys],
    snippets,
  };
}

export interface InferredProjectResult {
  projectId: string;
  ambiguous: boolean;
  reason: string;
}

/**
 * Safely infers a team project for manual worktree creation ONLY when the user is
 * authenticated, the exact normalized repo path matches cfg.repoPaths, and that path
 * maps uniquely to one authorized project. Never guesses from directory basename.
 */
export function inferUniqueAuthorizedProject(
  repoPath: string,
  repoPaths: Record<string, string> | undefined,
  remote: {
    authOk?: boolean;
    reachable?: boolean;
    user?: { isGuest?: boolean };
    projects?: Array<{ id: string; key?: string; name?: string }>;
    repositories?: Array<{ id: string; projectId?: string }>;
  } | null | undefined,
): InferredProjectResult {
  const norm = (p: string) => p.trim().replace(/\/+$/, '');
  const target = norm(repoPath || '');
  if (!target || !repoPaths || !remote || !remote.reachable || !remote.authOk || remote.user?.isGuest) {
    return { projectId: '', ambiguous: false, reason: '' };
  }
  const projects = remote.projects || [];
  if (projects.length === 0) {
    return { projectId: '', ambiguous: false, reason: '' };
  }
  const authIds = new Set(projects.map(p => (p.id || '').trim()).filter(Boolean));
  const repoToProject = new Map<string, string>();
  for (const rp of remote.repositories || []) {
    const rid = (rp.id || '').trim();
    const pid = (rp.projectId || '').trim();
    if (rid && pid && authIds.has(pid)) {
      repoToProject.set(rid, pid);
    }
  }
  const matched = new Set<string>();
  for (const [k, mapped] of Object.entries(repoPaths)) {
    if (norm(mapped || '') !== target) continue;
    const key = k.trim();
    if (authIds.has(key)) matched.add(key);
    else if (repoToProject.has(key)) matched.add(repoToProject.get(key)!);
  }
  if (matched.size === 1) {
    const pid = Array.from(matched)[0];
    const proj = projects.find(p => p.id === pid);
    return {
      projectId: pid,
      ambiguous: false,
      reason: `已按唯一本地映射自动关联项目「${proj?.name || proj?.key || pid}」`,
    };
  }
  if (matched.size > 1) {
    return {
      projectId: '',
      ambiguous: true,
      reason: '该路径命中多个项目映射，请手动选择目标项目或保留纯本地',
    };
  }
  return {
    projectId: '',
    ambiguous: false,
    reason: '未匹配到唯一项目映射，请手动选择团队项目或保留纯本地',
  };
}

/**
 * WB-03: Derive default project filter when entering KnowledgeBaseView.
 * Pure-local (`localOnly: true`) or unbound worktrees default to `""` (全部项目 / 只读浏览模式)
 * instead of silently landing on an unrelated Canvas project such as `intel-system`.
 * Team worktrees bound to a real `projectId` (`!localOnly`) align to `worktree.projectId`.
 */
export function resolveDefaultKBProjectScope(
  worktree: { projectId?: string; localOnly?: boolean } | null | undefined,
): string {
  if (!worktree || worktree.localOnly) return '';
  return (worktree.projectId || '').trim();
}

/**
 * WB-03: Format `<option>` label for the target local worktree selector in KnowledgeBaseView.
 */
export function formatWorktreeScopeOptionLabel(
  wt: { title?: string; branch: string; projectId?: string; localOnly?: boolean },
): string {
  const base = `${wt.title || wt.branch} (${wt.branch})`;
  if (wt.localOnly) return `${base} · 纯本地`;
  const pid = (wt.projectId || '').trim();
  if (pid) return `${base} · 项目 ${pid}`;
  return base;
}

export interface KBScopeMismatchInfo {
  mismatch: boolean;
  reason: 'none' | 'local_only' | 'cross_project' | 'unbound_worktree';
  bannerTitle: string;
  bannerDetail: string;
}

/**
 * WB-03: Detect scope mismatch between left-pane KB browsing project and right-pane mount target worktree.
 */
export function detectKBScopeMismatch(
  kbProjectId: string | undefined,
  targetWorktree: { id?: string; title?: string; projectId?: string; localOnly?: boolean } | null | undefined,
): KBScopeMismatchInfo {
  if (!targetWorktree) {
    return { mismatch: false, reason: 'none', bannerTitle: '', bannerDetail: '' };
  }
  const leftPid = (kbProjectId || '').trim();
  const wtPid = (targetWorktree.projectId || '').trim();
  if (targetWorktree.localOnly) {
    return {
      mismatch: true,
      reason: 'local_only',
      bannerTitle: '纯本地工作区隔离保护',
      bannerDetail: leftPid
        ? `左侧仅只读浏览项目「${leftPid}」的知识库；右侧实际挂载目标为纯本地工作区，不会自动加载团队项目规则。`
        : '左侧为团队知识只读浏览区；右侧实际挂载目标为纯本地工作区，不会自动加载团队项目规则。',
    };
  }
  if (leftPid && !wtPid) {
    return {
      mismatch: true,
      reason: 'unbound_worktree',
      bannerTitle: '浏览范围与目标工作区作用域不同',
      bannerDetail: `左侧正在只读浏览项目「${leftPid}」，右侧实际挂载目标工作区尚未绑定团队项目；右侧挂载仅影响目标工作区。`,
    };
  }
  if (leftPid && wtPid && leftPid !== wtPid) {
    return {
      mismatch: true,
      reason: 'cross_project',
      bannerTitle: '跨项目浏览提示',
      bannerDetail: `左侧正在只读浏览项目「${leftPid}」，右侧实际挂载目标属于项目「${wtPid}」；请核对作用域后再挂载。`,
    };
  }
  return { mismatch: false, reason: 'none', bannerTitle: '', bannerDetail: '' };
}

export interface KBMountGuardResult {
  allowed: boolean;
  action: 'allow' | 'block' | 'confirm';
  reason?: 'cross_project_rules' | 'local_only_team_rules';
  message?: string;
  mismatchedSnippets?: ContextSnippet[];
}

/**
 * WB-03: Guard manual mount/inject when target worktree is `localOnly` or selected snippets
 * belong to a different project than the target worktree.
 */
export function validateKBMountTarget(
  snippets: ReadonlyArray<ContextSnippet>,
  targetWorktree: { id?: string; projectId?: string; localOnly?: boolean } | null | undefined,
): KBMountGuardResult {
  if (!targetWorktree) return { allowed: true, action: 'allow' };
  const wtPid = (targetWorktree.projectId || '').trim();
  const projectScopedMismatches = snippets.filter(sn => {
    const srcPid = (sn.sourceProjectId || '').trim();
    const scope = (sn.scope || '').trim().toLowerCase();
    if (!srcPid) return false;
    if (targetWorktree.localOnly) return true;
    if (scope === 'org') return false;
    return !wtPid || srcPid.toLowerCase() !== wtPid.toLowerCase();
  });

  if (projectScopedMismatches.length > 0) {
    const titles = projectScopedMismatches
      .map(s => s.title)
      .slice(0, 3)
      .join('、');
    return {
      allowed: false,
      action: 'block',
      reason: 'cross_project_rules',
      mismatchedSnippets: projectScopedMismatches,
      message: targetWorktree.localOnly
        ? `已阻止挂载：所选规则包含团队项目专属规则（${titles}），纯本地工作区不能挂载其他项目的专属规则。`
        : `已阻止挂载：所选规则包含其他项目的专属规则（${titles}），与目标工作区项目「${wtPid || '未绑定'}」不匹配。`,
    };
  }

  const teamSnippets = snippets.filter(sn => sn.source !== 'taste');
  if (targetWorktree.localOnly && teamSnippets.length > 0) {
    return {
      allowed: false,
      action: 'block',
      reason: 'local_only_team_rules',
      mismatchedSnippets: teamSnippets,
      message: `已阻止挂载：当前目标工作区为纯本地工作区，仅允许挂载个人本地规则，已阻止将 ${teamSnippets.length} 条团队知识规则写入 .webuddy/context.md。`,
    };
  }

  return { allowed: true, action: 'allow' };
}

/**
 * WB-04: Build scoped payload for `POST /api/kb/git/publish`.
 * Defaults to `scope: "project"` when a projectId is present and `scope` isn't explicitly `"org"`;
 * uses `scope: "org"` (without projectId) when browsing all projects or explicitly chosen.
 */
export function buildGitKBPublishPayload(input: {
  title: string;
  content: string;
  category?: string;
  projectId?: string;
  scope?: 'project' | 'org';
  commit?: boolean;
  push?: boolean;
}): {
  title: string;
  content: string;
  category: string;
  scope: 'project' | 'org';
  projectId?: string;
  commit: boolean;
  push: boolean;
} {
  const cleanProjectId = (input.projectId || '').trim();
  const effectiveScope: 'project' | 'org' =
    input.scope === 'org' || !cleanProjectId ? 'org' : 'project';
  return {
    title: input.title.trim(),
    content: input.content.trim(),
    category: input.category || 'rules',
    scope: effectiveScope,
    ...(effectiveScope === 'project' && cleanProjectId ? { projectId: cleanProjectId } : {}),
    commit: input.commit ?? true,
    push: input.push ?? true,
  };
}
