import type { CompanionToolInfo } from '../client';

const EXECUTABLE_AI_CLI_IDS: ReadonlySet<string> = new Set([
  'claude',
  'codex',
  'kimi',
  'gemini',
  'cursor-agent',
  'opencode',
]);

const AI_IDE_IDS: ReadonlySet<string> = new Set(['cursor', 'antigravity', 'crommacode']);

export function isExecutableCliAgent(tool: CompanionToolInfo): boolean {
  const id = tool.id.toLowerCase();
  return (
    tool.available &&
    (tool.kind === undefined || tool.kind === 'tui') &&
    id !== 'shell' &&
    EXECUTABLE_AI_CLI_IDS.has(id)
  );
}

export function filterLocalAiTools(
  tools: ReadonlyArray<CompanionToolInfo>,
): ReadonlyArray<CompanionToolInfo> {
  const hasAvailableCursorCli = tools.some(
    (t) => t.id.toLowerCase() === 'cursor-agent' && t.available,
  );
  const filtered: CompanionToolInfo[] = [];
  for (const tool of tools) {
    const id = tool.id.toLowerCase();
    if (EXECUTABLE_AI_CLI_IDS.has(id)) {
      filtered.push(tool);
      continue;
    }
    if (AI_IDE_IDS.has(id)) {
      if (id === 'cursor' && hasAvailableCursorCli) continue;
      if (tool.available) filtered.push(tool);
    }
  }
  return filtered;
}
