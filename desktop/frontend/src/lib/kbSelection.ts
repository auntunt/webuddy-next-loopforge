import type { ContextSnippet } from './types.ts';

export interface KBWriteRecord {
  snippetCount: number;
  requestedCount: number;
  omittedCount: number;
  writtenKeys: string[];
  at: string;
  cleared?: boolean;
}

export interface KBScopeState {
  initialized: boolean;
  selectedKeys: string[];
  catalogByKey: Record<string, ContextSnippet>;
  selectedByKey: Record<string, ContextSnippet>;
  missingKeys: string[];
  warnings: string[];
  lastWritten: KBWriteRecord | null;
}

export interface KBSelectionSummary {
  total: number;
  visible: number;
  hidden: number;
  missing: number;
  estTok: number;
  savedTok: number;
  dirtySinceWrite: boolean;
  missingItems: Array<{ key: string; title: string }>;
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
    missingKeys: [],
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

export function applyUnfilteredKBLoad(
  prev: KBScopeState,
  snippets: ContextSnippet[],
  warnings: string[] = [],
): KBScopeState {
  const catalogByKey: Record<string, ContextSnippet> = {};
  for (const sn of snippets) {
    catalogByKey[kbSnippetKey(sn)] = sn;
  }
  const warnedSources = parseWarnedKBSources(warnings);

  if (!prev.initialized) {
    const initial = snippets.slice(0, 6);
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
      missingKeys: [],
      warnings: [...warnings],
    };
  }

  const nextSelectedByKey: Record<string, ContextSnippet> = {};
  const nextMissing: string[] = [];
  for (const k of prev.selectedKeys) {
    if (catalogByKey[k]) {
      nextSelectedByKey[k] = catalogByKey[k];
    } else {
      if (prev.selectedByKey[k]) {
        nextSelectedByKey[k] = prev.selectedByKey[k];
      }
      const src = keySource(k);
      if (!warnedSources.has(src)) {
        nextMissing.push(k);
      }
    }
  }

  return {
    ...prev,
    catalogByKey,
    selectedByKey: nextSelectedByKey,
    missingKeys: nextMissing,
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
  const nextMissing = prev.missingKeys.filter(k => !matchedByKey[k]);
  for (const k of prev.selectedKeys) {
    if (matchedByKey[k]) {
      nextSelectedByKey[k] = matchedByKey[k];
    }
  }
  return {
    ...prev,
    selectedByKey: nextSelectedByKey,
    missingKeys: nextMissing,
    warnings: [...warnings],
  };
}

export function toggleKBKey(prev: KBScopeState, snippet: ContextSnippet): KBScopeState {
  const key = kbSnippetKey(snippet);
  const exists = prev.selectedKeys.includes(key);
  const nextSelectedKeys = exists
    ? prev.selectedKeys.filter(k => k !== key)
    : [...prev.selectedKeys, key];
  const nextSelectedByKey = { ...prev.selectedByKey };
  if (exists) {
    delete nextSelectedByKey[key];
  } else {
    nextSelectedByKey[key] = snippet;
  }
  return {
    ...prev,
    initialized: true,
    selectedKeys: nextSelectedKeys,
    selectedByKey: nextSelectedByKey,
    missingKeys: prev.missingKeys.filter(k => k !== key),
  };
}

export function removeKBKeys(prev: KBScopeState, keys: string[]): KBScopeState {
  if (keys.length === 0) return prev;
  const drop = new Set(keys);
  const nextSelectedByKey = { ...prev.selectedByKey };
  for (const k of keys) {
    delete nextSelectedByKey[k];
  }
  return {
    ...prev,
    selectedKeys: prev.selectedKeys.filter(k => !drop.has(k)),
    selectedByKey: nextSelectedByKey,
    missingKeys: prev.missingKeys.filter(k => !drop.has(k)),
  };
}

export function markKBMissingKeys(prev: KBScopeState, keys: string[]): KBScopeState {
  const selectedSet = new Set(prev.selectedKeys);
  const next = new Set(prev.missingKeys.filter(k => selectedSet.has(k)));
  for (const k of keys) {
    if (selectedSet.has(k)) next.add(k);
  }
  return {
    ...prev,
    missingKeys: [...next],
  };
}

export function recordKBWritten(prev: KBScopeState, info: KBWriteRecord): KBScopeState {
  return {
    ...prev,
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

  const missingItems = scope.missingKeys.map(key => ({
    key,
    title: scope.selectedByKey[key]?.title || scope.catalogByKey[key]?.title || key,
  }));

  return {
    total,
    visible,
    hidden,
    missing: scope.missingKeys.length,
    estTok,
    savedTok,
    dirtySinceWrite,
    missingItems,
  };
}

export type MaterializeValidation =
  | { ok: true; selectedKeys: string[]; snippets: ContextSnippet[] }
  | {
      ok: false;
      reason: 'no_worktree' | 'loading' | 'writing' | 'empty' | 'missing' | 'unresolved';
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
