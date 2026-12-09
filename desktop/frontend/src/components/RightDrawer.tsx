import { ShieldCheck } from 'lucide-react';
import type { ContextSnippet, RiskCheckResult } from '../lib/types';

interface RightDrawerProps {
  open: boolean;
  tab: 'kb' | 'inspect';
  onChangeTab: (t: 'kb' | 'inspect') => void;
  snippets: ContextSnippet[];
  selectedKbIds: Set<string>;
  kbQuery: string;
  onChangeKbQuery: (q: string) => void;
  onReloadKB: () => void;
  onToggleKbId: (id: string) => void;
  onWriteContext: () => void;
  onInjectActive: () => void;
  riskResult: RiskCheckResult | null;
  riskLoading: boolean;
  onRunRiskCheck: () => void;
  diffText: string;
  handoffText: string;
}

const sourceBadgeClass = (s: ContextSnippet['source']) => {
  if (s === 'taste') return 'bg-[var(--purple-soft)] text-[var(--purple)]';
  if (s === 'shared_kb') return 'bg-[var(--success-soft)] text-[var(--success)]';
  if (s === 'project_kb') return 'bg-[var(--primary-soft)] text-[var(--primary)]';
  return 'bg-[var(--warning-soft)] text-[var(--warning)]';
};

export function RightDrawer(props: RightDrawerProps) {
  const { open, tab, snippets, selectedKbIds, kbQuery, riskResult, riskLoading, diffText, handoffText } = props;

  const selected = snippets.filter(s => selectedKbIds.has(s.id));
  const charSum = selected.reduce((acc, s) => acc + s.title.length + s.content.length + 40, 0);
  const estTok = selected.length ? Math.max(30, Math.round(charSum * 0.55)) : 0;
  const savedTok = selected.length * 900 + 4500;

  return (
    <aside
      className="flex shrink-0 flex-col overflow-hidden border-l border-[var(--border)] bg-[var(--sidebar)] transition-[width,opacity] duration-200 ease-[var(--ease-drawer)]"
      style={{
        width: open ? 320 : 0,
        opacity: open ? 1 : 0,
        borderLeftWidth: open ? 1 : 0,
        pointerEvents: open ? 'auto' : 'none',
      }}
    >
      <div className="border-b border-[var(--border)] p-2">
        <div className="flex rounded-md border border-[var(--border)] bg-[var(--muted)] p-0.5">
          <button
            onClick={() => props.onChangeTab('kb')}
            className={`h-6 flex-1 rounded text-[11.5px] font-medium transition ${
              tab === 'kb' ? 'bg-[var(--card)] text-[var(--foreground)] shadow-sm' : 'text-[var(--muted-foreground)]'
            }`}
          >
            知识嵌入 (零 MCP)
          </button>
          <button
            onClick={() => props.onChangeTab('inspect')}
            className={`h-6 flex-1 rounded text-[11.5px] font-medium transition ${
              tab === 'inspect' ? 'bg-[var(--card)] text-[var(--foreground)] shadow-sm' : 'text-[var(--muted-foreground)]'
            }`}
          >
            预检 & Diff
          </button>
        </div>
      </div>

      {tab === 'kb' ? (
        <div className="flex min-h-0 flex-1 flex-col">
          <div className="flex gap-1.5 border-b border-[var(--border)] p-2.5">
            <input
              value={kbQuery}
              onChange={e => props.onChangeKbQuery(e.target.value)}
              onKeyDown={e => e.key === 'Enter' && props.onReloadKB()}
              placeholder="过滤团队知识 / 规则 / 品味…"
              className="h-7 min-w-0 flex-1 rounded-md border border-[var(--border)] bg-[var(--card)] px-2.5 text-[12px] outline-none focus:border-[var(--primary)]"
            />
            <button
              onClick={props.onReloadKB}
              className="h-7 rounded-md border border-[var(--border)] bg-[var(--card)] px-2.5 text-[11.5px] font-medium hover:bg-[var(--accent)]"
            >
              刷新
            </button>
          </div>

          <div className="flex-1 overflow-y-auto p-2.5">
            {snippets.length === 0 ? (
              <div className="px-1 py-4 text-[12px] leading-relaxed text-[var(--muted-foreground)]">
                暂无已确认知识或规则。可前往左侧「自我蒸馏图谱」确认几条个人品味，或在设置中绑定 Webuddy API Token。
              </div>
            ) : (
              snippets.map(s => (
                <label
                  key={s.id}
                  className="mb-1.5 flex cursor-pointer items-start gap-2 rounded-md border border-[var(--border)] bg-[var(--card)] p-2 hover:border-[var(--input)]"
                >
                  <input
                    type="checkbox"
                    checked={selectedKbIds.has(s.id)}
                    onChange={() => props.onToggleKbId(s.id)}
                    className="mt-0.5"
                  />
                  <div className="min-w-0 flex-1">
                    <div className="flex flex-wrap items-center gap-1.5">
                      <span className={`rounded px-1.5 py-0.5 text-[10px] font-medium ${sourceBadgeClass(s.source)}`}>
                        {s.source}
                      </span>
                      <span className="text-[12px] font-semibold text-[var(--foreground)]">{s.title}</span>
                    </div>
                    <div className="mt-1 line-clamp-2 text-[11px] leading-relaxed text-[var(--muted-foreground)]">
                      {s.content || s.summary}
                    </div>
                  </div>
                </label>
              ))
            )}
          </div>

          <div className="flex flex-col gap-2 border-t border-[var(--border)] bg-[var(--card)] p-2.5">
            <div className="text-[11px] text-[var(--muted-foreground)]">
              已选 {selected.length} 条 · ~{estTok} tokens（省去 MCP ~{savedTok} tokens）
            </div>
            <div className="flex gap-1.5">
              <button
                onClick={props.onWriteContext}
                className="h-7 flex-1 rounded-md border border-[var(--border)] bg-[var(--card)] text-[11.5px] font-medium hover:bg-[var(--accent)]"
              >
                写入 context.md
              </button>
              <button
                onClick={props.onInjectActive}
                className="h-7 flex-1 rounded-md border border-[var(--primary)] bg-[var(--primary)] text-[11.5px] font-medium text-[var(--primary-foreground)] hover:brightness-110"
              >
                写入并注入 TUI
              </button>
            </div>
          </div>
        </div>
      ) : (
        <div className="flex min-h-0 flex-1 flex-col">
          <div className="flex items-center justify-between border-b border-[var(--border)] px-3 py-2">
            <span className="text-[11.5px] text-[var(--muted-foreground)]">TMH 0-Token 安全线检查</span>
            <button
              onClick={props.onRunRiskCheck}
              disabled={riskLoading}
              className="flex h-7 items-center gap-1 rounded-md border border-[var(--primary)] bg-[var(--primary)] px-2.5 text-[11.5px] font-medium text-[var(--primary-foreground)] hover:brightness-110 disabled:opacity-50"
            >
              <ShieldCheck className="h-3.5 w-3.5" />
              <span>{riskLoading ? '检查中…' : '运行预检'}</span>
            </button>
          </div>
          <div className="flex-1 overflow-y-auto p-2.5">
            <div className="mb-2 rounded-md border border-[var(--border)] bg-[var(--card)] p-2.5">
              <div className="mb-1 text-[11px] font-semibold text-[var(--muted-foreground)]">风险分级</div>
              {riskResult ? (
                <div className="text-[12px]">
                  <span className="font-semibold text-[var(--foreground)]">
                    [{riskResult.engine}] {riskResult.tier}
                  </span>
                  <div className="mt-1 text-[var(--muted-foreground)]">{riskResult.summary}</div>
                </div>
              ) : (
                <div className="text-[12px] text-[var(--muted-foreground)]">尚未检查</div>
              )}
            </div>

            <div className="mb-2 rounded-md border border-[var(--border)] bg-[var(--card)] p-2.5">
              <div className="mb-1 text-[11px] font-semibold text-[var(--muted-foreground)]">Git 改动摘要</div>
              <pre className="max-h-[190px] overflow-y-auto whitespace-pre-wrap break-words font-mono text-[11px] text-[var(--foreground)]">
                {diffText || '工作区干净'}
              </pre>
            </div>

            <div className="rounded-md border border-[var(--border)] bg-[var(--card)] p-2.5">
              <div className="mb-1 text-[11px] font-semibold text-[var(--muted-foreground)]">
                交接上下文 (.webuddy-handoff.md)
              </div>
              <pre className="max-h-[190px] overflow-y-auto whitespace-pre-wrap break-words font-mono text-[11px] text-[var(--foreground)]">
                {handoffText || '无交接记录'}
              </pre>
            </div>
          </div>
        </div>
      )}
    </aside>
  );
}
