import { useState } from 'react';
import { Check, CloudUpload, Plus, RefreshCw } from 'lucide-react';
import type { DistillationReport, TasteAtom } from '../lib/types';

interface TasteGraphViewProps {
  report: DistillationReport | null;
  loading: boolean;
  onScan: () => void;
  onAddManual: () => void;
  onAction: (
    action: 'approve' | 'publish' | 'dismiss',
    atom: TasteAtom,
    opts?: { promoteAsRule?: boolean },
  ) => void;
  onDistillWorkItem?: (workItemId: string) => void | Promise<void>;
}

const colorFor = (status: string) =>
  status === 'distilled' || status === 'published'
    ? '#34d399'
    : status === 'approved'
      ? '#4f7cff'
      : status === 'partial' || status === 'candidate'
        ? '#fbbf24'
        : '#f87171';

export function TasteGraphView(props: TasteGraphViewProps) {
  const { report, loading } = props;
  const [selectedDim, setSelectedDim] = useState<string>('all');
  const [statusFilter, setStatusFilter] = useState<string>('all');
  const [highlightAtomId, setHighlightAtomId] = useState<string>('');
  const [promoteAsRule, setPromoteAsRule] = useState<boolean>(true);
  const [distillWorkItemId, setDistillWorkItemId] = useState<string>('');

  const dims = report?.dimensions || [];
  let atoms = report?.atoms || [];
  if (selectedDim !== 'all') atoms = atoms.filter(a => a.dimension === selectedDim);
  if (statusFilter !== 'all') atoms = atoms.filter(a => a.status === statusFilter);

  const cx = 380;
  const cy = 235;
  const rDim = 146;
  const rAtom = 220;
  const counts = report?.sessionCounts || {};

  return (
    <div className="flex min-h-0 flex-1 flex-col">
      {/* Header Bar */}
      <div className="flex flex-wrap items-center justify-between gap-3 border-b border-[var(--border)] px-4 py-2.5">
        <div className="flex flex-wrap items-center gap-2.5">
          <span className="text-[13.5px] font-semibold tracking-tight text-[var(--foreground)]">AI 推荐经验与项目规范</span>
          <span
            className="rounded-md border border-[var(--border)] bg-[var(--muted)] px-2 py-0.5 font-mono text-[11px] font-semibold"
            style={{ color: report ? colorFor(report.overallScore >= 60 ? 'distilled' : report.overallScore >= 25 ? 'partial' : 'blindspot') : 'var(--muted-foreground)' }}
          >
            覆盖 {report ? `${report.overallScore}%` : '--'}
          </span>
          <span className="text-[12px] text-[var(--muted-foreground)]">
            {report
              ? `Claude ${counts.claude || 0} · Codex ${counts.codex || 0} · Cursor ${counts.cursor || 0} · WorkBuddy ${counts.workbuddy || 0} · Companion ${counts.companion || 0}（${report.totalMessages} 条消息）`
              : '扫描本机 AI 会话，自动整理可复用的项目经验'}
          </span>
        </div>

        <div className="flex flex-wrap items-center gap-2">
          {props.onDistillWorkItem && (
            <form
              className="flex items-center gap-1"
              onSubmit={e => {
                e.preventDefault();
                const id = distillWorkItemId.trim();
                if (!id) return;
                void Promise.resolve(props.onDistillWorkItem?.(id)).then(() => setDistillWorkItemId(''));
              }}
            >
              <input
                type="text"
                value={distillWorkItemId}
                onChange={e => setDistillWorkItemId(e.target.value)}
                placeholder="WorkItem ID 提炼…"
                className="h-7 w-36 rounded-md border border-[var(--border)] bg-[var(--card)] px-2 text-[11.5px] outline-none"
              />
              <button
                type="submit"
                disabled={loading || !distillWorkItemId.trim()}
                className="flex h-7 items-center rounded-md border border-[var(--border)] bg-[var(--card)] px-2 text-[11.5px] font-medium hover:bg-[var(--accent)] disabled:opacity-50"
              >
                提炼
              </button>
            </form>
          )}
          <button
            onClick={props.onAddManual}
            className="flex h-7 items-center gap-1 rounded-md border border-[var(--border)] bg-[var(--card)] px-2.5 text-[12px] font-medium hover:bg-[var(--accent)]"
          >
            <Plus className="h-3.5 w-3.5" />
            <span>手工补充</span>
          </button>
          <button
            onClick={props.onScan}
            disabled={loading}
            className="flex h-7 items-center gap-1.5 rounded-md border border-[var(--primary)] bg-[var(--primary)] px-3 text-[12px] font-medium text-[var(--primary-foreground)] hover:brightness-110 disabled:opacity-50"
          >
            <RefreshCw className={`h-3.5 w-3.5 ${loading ? 'animate-spin' : ''}`} />
            <span>{loading ? '扫描中…' : '扫描桌面会话'}</span>
          </button>
        </div>
      </div>

      {/* Split Graph + Atom Cards */}
      <div className="grid min-h-0 flex-1 grid-cols-1 lg:grid-cols-[1.15fr_1fr]">
        {/* Left: SVG Radial Graph + 6-Dimension Summary */}
        <div className="flex min-h-0 flex-col border-b border-[var(--border)] bg-[var(--background)] lg:border-b-0 lg:border-r">
          <svg viewBox="0 0 760 470" preserveAspectRatio="xMidYMid meet" className="min-h-0 w-full flex-1">
            <circle cx={cx} cy={cy} r={rDim} fill="none" stroke="currentColor" strokeOpacity="0.07" strokeDasharray="3 4" />
            <circle cx={cx} cy={cy} r={rAtom} fill="none" stroke="currentColor" strokeOpacity="0.045" />

            {dims.map((d, idx) => {
              const angle = -Math.PI / 2 + (idx * 2 * Math.PI) / Math.max(1, dims.length);
              const dx = cx + rDim * Math.cos(angle);
              const dy = cy + rDim * Math.sin(angle);
              const col = colorFor(d.status);
              const dimAtoms = (report?.atoms || []).filter(a => a.dimension === d.id).slice(0, 3);

              return (
                <g key={d.id}>
                  <line x1={cx} y1={cy} x2={dx} y2={dy} stroke={col} strokeOpacity="0.36" strokeWidth="1.5" />
                  {dimAtoms.map((a, aIdx) => {
                    const spread = (aIdx - (dimAtoms.length - 1) / 2) * 0.27;
                    const aa = angle + spread;
                    const ax = cx + rAtom * Math.cos(aa);
                    const ay = cy + rAtom * Math.sin(aa);
                    const acol = colorFor(a.status);
                    return (
                      <g
                        key={a.id}
                        style={{ cursor: 'pointer' }}
                        onClick={() => {
                          setHighlightAtomId(a.id);
                          setSelectedDim('all');
                        }}
                      >
                        <line x1={dx} y1={dy} x2={ax} y2={ay} stroke={acol} strokeOpacity="0.3" strokeDasharray="2 3" />
                        <circle cx={ax} cy={ay} r={13} fill="var(--card)" stroke={acol} strokeWidth="1.4" />
                        <text x={ax} y={ay + 3} textAnchor="middle" fill="var(--muted-foreground)" fontSize="9">
                          {a.sourceTool.slice(0, 10)}
                        </text>
                        <title>{`${a.title} — ${a.rule}`}</title>
                      </g>
                    );
                  })}

                  <g
                    style={{ cursor: 'pointer' }}
                    onClick={() => setSelectedDim(cur => (cur === d.id ? 'all' : d.id))}
                  >
                    <circle
                      cx={dx}
                      cy={dy}
                      r={34}
                      fill="var(--card)"
                      stroke={col}
                      strokeWidth={selectedDim === d.id ? 2.6 : 1.6}
                    />
                    <text x={dx} y={dy - 3} textAnchor="middle" fill="var(--foreground)" fontSize="10.5" fontWeight="600">
                      {d.label.slice(0, 10)}
                    </text>
                    <text x={dx} y={dy + 13} textAnchor="middle" fill={col} fontSize="10.5" fontWeight="600">
                      {d.saturation}%
                    </text>
                  </g>
                </g>
              );
            })}

            {report && (
              <g style={{ cursor: 'pointer' }} onClick={() => setSelectedDim('all')}>
                <circle
                  cx={cx}
                  cy={cy}
                  r={44}
                  fill="var(--popover)"
                  stroke={colorFor(report.overallScore >= 60 ? 'distilled' : report.overallScore >= 25 ? 'partial' : 'blindspot')}
                  strokeWidth="2.2"
                />
                <text x={cx} y={cy - 3} textAnchor="middle" fill="var(--foreground)" fontSize="12" fontWeight="600">
                  项目经验图谱
                </text>
                <text
                  x={cx}
                  y={cy + 14}
                  textAnchor="middle"
                  fill={colorFor(report.overallScore >= 60 ? 'distilled' : report.overallScore >= 25 ? 'partial' : 'blindspot')}
                  fontSize="11.5"
                  fontWeight="600"
                >
                  {report.overallScore}% 覆盖
                </text>
              </g>
            )}
          </svg>

          <div className="grid grid-cols-2 gap-1.5 border-t border-[var(--border)] bg-[var(--sidebar)] p-2.5 sm:grid-cols-3">
            {dims.map(d => (
              <button
                key={d.id}
                onClick={() => setSelectedDim(cur => (cur === d.id ? 'all' : d.id))}
                className={`rounded-md border bg-[var(--card)] px-2.5 py-1.5 text-left transition ${
                  selectedDim === d.id ? 'border-[var(--primary)]' : 'border-[var(--border)] hover:border-[var(--input)]'
                }`}
              >
                <div className="flex items-center justify-between text-[11.5px] font-semibold">
                  <span className="truncate">{d.label}</span>
                  <span style={{ color: colorFor(d.status) }}>{d.saturation}%</span>
                </div>
                <div className="mt-0.5 text-[10.5px] text-[var(--muted-foreground)]">
                  已采纳 {d.distilledCount} · 待采纳 {d.candidateCount} · 团队共享 {d.remoteKbCount}
                </div>
              </button>
            ))}
          </div>
        </div>

        {/* Right: Blind-spot advice + Taste Atom Cards */}
        <div className="flex min-h-0 flex-col bg-[var(--sidebar)]">
          <div className="flex items-center justify-between border-b border-[var(--border)] px-3 py-2">
            <span className="text-[11.5px] font-semibold text-[var(--muted-foreground)]">
              项目经验列表 ({atoms.length})
            </span>
            <div className="flex items-center gap-2">
              <label className="flex cursor-pointer items-center gap-1 text-[11px] text-[var(--muted-foreground)]">
                <input
                  type="checkbox"
                  checked={promoteAsRule}
                  onChange={e => setPromoteAsRule(e.target.checked)}
                />
                同步为项目规则
              </label>
              <select
                value={statusFilter}
                onChange={e => setStatusFilter(e.target.value)}
                className="rounded border border-[var(--border)] bg-[var(--card)] px-2 py-1 text-[11.5px] outline-none"
              >
              <option value="all">全部</option>
              <option value="candidate">待采纳</option>
              <option value="approved">已采纳</option>
              <option value="published">已共享（自动生效）</option>
            </select>
            </div>
          </div>

          {report && report.blindSpotAdvice.length > 0 && (
            <div className="border-b border-[var(--border)] bg-[var(--warning-soft)] px-3 py-2 text-[11.5px] text-[var(--warning)]">
              <strong>缺口诊断：</strong>
              {report.blindSpotAdvice[0]}
            </div>
          )}

          <div className="flex-1 overflow-y-auto p-2.5">
            {atoms.length === 0 ? (
              <div className="p-4 text-[12px] text-[var(--muted-foreground)]">
                当前条件下暂无条目，可点击右上角「手工补充」补充常见项目经验。
              </div>
            ) : (
              atoms.map(a => (
                <div
                  key={a.id}
                  className={`mb-2 rounded-lg border bg-[var(--card)] p-2.5 ${
                    a.id === highlightAtomId ? 'border-[var(--purple)]' : 'border-[var(--border)]'
                  }`}
                >
                  <div className="flex flex-wrap items-center justify-between gap-1.5">
                    <div className="flex flex-wrap items-center gap-1.5">
                      <span className="rounded bg-[var(--purple-soft)] px-1.5 py-0.5 text-[10px] font-medium text-[var(--purple)]">
                        {a.sourceTool}
                      </span>
                      <span className="rounded border border-[var(--border)] bg-[var(--muted)] px-1.5 py-0.5 text-[10px] text-[var(--muted-foreground)]">
                        {a.dimension}
                      </span>
                      <span className="rounded border border-[var(--border)] bg-[var(--muted)] px-1.5 py-0.5 text-[10px] text-[var(--muted-foreground)]">
                        {a.status === 'published' ? '已自动生效' : a.status === 'approved' ? '已采纳' : '待采纳'}
                      </span>
                    </div>
                    <span className="text-[11px] text-[var(--muted-foreground)]">频次 {a.frequency}</span>
                  </div>

                  <div className="mt-1.5 text-[12.5px] font-semibold text-[var(--foreground)]">{a.title}</div>
                  <div className="mt-1 text-[12px] leading-relaxed text-[var(--muted-foreground)]">{a.rule}</div>

                  {a.evidenceQuote && (
                    <div className="mt-1.5 max-h-16 overflow-y-auto border-l-2 border-[var(--border)] pl-2 text-[11px] text-[var(--muted-foreground)]">
                      {a.evidenceQuote}
                    </div>
                  )}

                  <div className="mt-2 flex flex-wrap gap-1.5">
                    {a.status === 'candidate' && (
                      <button
                        onClick={() => props.onAction('approve', a)}
                        className="flex h-6 items-center gap-1 rounded border border-[var(--border)] bg-[var(--card)] px-2 text-[11px] font-medium hover:bg-[var(--accent)]"
                      >
                        <Check className="h-3 w-3 text-[var(--success)]" />
                        <span>采纳为项目经验</span>
                      </button>
                    )}
                    {a.status !== 'published' && (
                      <button
                        onClick={() => props.onAction('publish', a, { promoteAsRule })}
                        className="flex h-6 items-center gap-1 rounded border border-[var(--primary)] bg-[var(--primary)] px-2 text-[11px] font-medium text-[var(--primary-foreground)] hover:brightness-110"
                      >
                        <CloudUpload className="h-3 w-3" />
                        <span>分享给团队（自动生效）</span>
                      </button>
                    )}
                    <button
                      onClick={() => props.onAction('dismiss', a)}
                      className="flex h-6 items-center rounded px-2 text-[11px] text-[var(--muted-foreground)] hover:bg-[var(--accent)] hover:text-[var(--destructive)]"
                    >
                      忽略
                    </button>
                  </div>
                </div>
              ))
            )}
          </div>
        </div>
      </div>
    </div>
  );
}
