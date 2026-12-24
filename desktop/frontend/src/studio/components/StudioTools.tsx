import { useEffect, useState } from 'react';
import {
  BookOpenIcon,
  ChevronDownIcon,
  InboxIcon,
  LaptopIcon,
  ServerIcon,
  XIcon,
} from 'lucide-react';
import { webuddyCompanionApi as api, type CollabKBSearchItem } from '../client';
import { PANEL, displayName, groupByName } from '../state/canvas';
import type { Studio } from '../state/useStudioCanvas';

function Vault({
  s,
  search,
  onOpenFullKB,
}: {
  s: Studio;
  search: () => void;
  onOpenFullKB?: () => void;
}) {
  const [result, setResult] = useState<{
    items: CollabKBSearchItem[];
    totalIndexed: number;
  } | null>(null);
  const [error, setError] = useState('');
  const query =
    s.topics.find((t) => t.id === s.detailId)?.title ||
    s.topics[0]?.title ||
    s.current?.name ||
    '团队规则';

  useEffect(() => {
    let stopped = false;
    void api
      .searchCollabKB(s.base, {
        query,
        ...(s.projectId ? { projectId: s.projectId } : {}),
        limit: 12,
      })
      .then((r) => {
        if (!stopped) setResult(r);
      })
      .catch((e) => {
        if (!stopped) setError(String(e));
      });
    return () => {
      stopped = true;
    };
  }, [s.base, s.projectId, query]);

  const names: Record<string, string> = {
    team_rule: '团队规则',
    human_doc: '文档',
    topic_doc: '事项',
    topic_draft: '草稿',
    code_ref: '代码',
  };

  return (
    <>
      {error ||
        (!result ? (
          '正在检索…'
        ) : (
          <>
            <strong>已索引 {result.totalIndexed} 篇</strong>
            <div data-wb="tool-row">
              {Array.from(
                groupByName(result.items, (i) => i.kind),
                ([kind, list]) => (
                  <span key={kind}>
                    {names[kind] ?? kind} · {list.length}
                  </span>
                ),
              )}
            </div>
            <small>按需命中预览 · {query}</small>
            {result.items.map((i) => (
              <details key={i.id}>
                <summary>{i.title}</summary>
                {i.snippet}
                <small>{i.reason}</small>
              </details>
            ))}
            {!result.items.length && '暂无命中'}
          </>
        ))}
      <button type="button" data-wb="ink" onClick={search}>
        ⌘K 搜索团队资料
      </button>
      {onOpenFullKB && (
        <button
          type="button"
          data-wb="tool-item"
          onClick={() => {
            s.setPanel('');
            onOpenFullKB();
          }}
        >
          打开完整团队知识库
          <small>全文阅读 · 规则写入工作区</small>
        </button>
      )}
    </>
  );
}

export function StudioTools({
  s,
  search,
  onOpenFullKB,
}: {
  s: Studio;
  search: () => void;
  onOpenFullKB?: () => void;
}) {
  const [query, setQuery] = useState('');
  const toggle = (name: string) => {
    s.setPanel(s.panel === name ? '' : name);
    setQuery('');
  };
  const tools = [
    { name: PANEL.kb, label: '团队资料', Icon: BookOpenIcon },
    {
      name: PANEL.agent,
      label: s.device.label,
      Icon: s.device.role === 'local' ? LaptopIcon : ServerIcon,
    },
    { name: PANEL.inbox, label: String(s.inbox.length), Icon: InboxIcon },
  ];
  const picker = s.panel === PANEL.space;
  return (
    <>
      <div data-wb="space-chooser">
        <button type="button" data-wb="scope-trigger" onClick={() => toggle(PANEL.space)}>
          <span>{s.current?.name ?? '全部' + s.dimension}</span>
          <ChevronDownIcon size={14} />
        </button>
        {s.space && (
          <button type="button" onClick={() => s.select('')}>
            ← 所有项目
          </button>
        )}
      </div>
      <div data-wb="tool-row">
        {tools.map(({ name, label, Icon }) => (
          <button
            type="button"
            key={name}
            aria-label={name}
            aria-expanded={s.panel === name}
            onClick={() => toggle(name)}
          >
            <Icon size={15} />
            <span>{label}</span>
          </button>
        ))}
      </div>
      {s.panel && (
        <>
          <button
            type="button"
            data-wb="veil"
            aria-label="关闭面板"
            onClick={() => toggle(s.panel)}
          />
          <section data-wb="tool-panel" data-picker={picker}>
            <header>
              <strong>{s.panel}</strong>
              <button type="button" aria-label="关闭" onClick={() => s.setPanel('')}>
                <XIcon size={17} />
              </button>
            </header>
            {picker && (
              <>
                <input
                  data-wb="field"
                  placeholder="搜索项目"
                  value={query}
                  onChange={(e) => setQuery(e.target.value)}
                />
                <button type="button" data-wb="tool-item" onClick={() => s.select('')}>
                  全部项目 · {s.spaces.length}
                </button>
                {s.spaces
                  .filter((p) => p.name.toLowerCase().includes(query.trim().toLowerCase()))
                  .map((p) => (
                    <button
                      type="button"
                      data-wb="tool-item"
                      key={p.id}
                      onClick={() => s.select(p.id)}
                    >
                      {p.name}
                      <small>{p.topics.length} 张</small>
                    </button>
                  ))}
              </>
            )}
            {s.panel === PANEL.kb && <Vault s={s} search={search} onOpenFullKB={onOpenFullKB} />}
            {s.panel === PANEL.inbox && (
              <>
                {s.inbox.map((t) => (
                  <button
                    type="button"
                    data-wb="tool-item"
                    key={t.id}
                    onClick={() => {
                      s.switchMode('canvas');
                      s.setDetailId(t.id);
                    }}
                  >
                    {t.title}
                    <small>{displayName(t.updatedBy || '')}</small>
                  </button>
                ))}
                {!s.inbox.length ? (
                  '暂无稍后再看的动态'
                ) : (
                  <button type="button" data-wb="ink" onClick={() => s.setInbox([])}>
                    全部已阅
                  </button>
                )}
              </>
            )}
            {s.panel === PANEL.agent && (
              <>
                <strong>
                  本机 AI（{s.localAgents.filter((d) => d.status !== 'offline').length} 个可用）
                </strong>
                {s.localAgents.map((d) => (
                  <button
                    type="button"
                    key={d.id}
                    data-wb="tool-item"
                    disabled={d.status === 'offline'}
                    aria-pressed={s.device.id === d.id}
                    onClick={() => s.setDeviceId(d.id)}
                  >
                    {d.label}
                    <small>{d.os}</small>
                  </button>
                ))}
                {s.openSettings && (
                  <button
                    type="button"
                    data-wb="tool-item"
                    onClick={() => {
                      s.setPanel('');
                      s.openSettings?.();
                    }}
                  >
                    连接设置与本机工具
                    <small>Codex · Claude · Gemini · 仓库绑定</small>
                  </button>
                )}
                {s.remoteDevices.length > 0 && (
                  <>
                    <strong>远程协作设备</strong>
                    {s.remoteDevices.map((d) => (
                      <button
                        type="button"
                        key={d.id}
                        data-wb="tool-item"
                        disabled={d.status === 'offline'}
                        aria-pressed={s.device.id === d.id}
                        onClick={() => s.setDeviceId(d.id)}
                      >
                        {d.label}
                        <small>
                          {d.os +
                            ' · ' +
                            { online: '在线', busy: '忙碌', offline: '离线' }[d.status]}
                        </small>
                      </button>
                    ))}
                  </>
                )}
                <label>
                  {s.device.label} 在哪个项目里执行
                  <select
                    data-wb="field"
                    value={s.bindings[s.device.id] ?? ''}
                    onChange={(e) =>
                      s.setBindings({ ...s.bindings, [s.device.id]: e.target.value })
                    }
                  >
                    <option value="">
                      {s.device.role === 'local' ? '自动匹配卡片项目' : '只留交接说明，不自动执行'}
                    </option>
                    {s.projects
                      .filter((p) => !p.localOnly)
                      .map((p) => {
                        const id = p.environmentId + ':' + p.id;
                        return (
                          <option key={id} value={id}>
                            {p.title}
                          </option>
                        );
                      })}
                  </select>
                </label>
                {s.projectId && (
                  <button
                    type="button"
                    data-wb="tool-item"
                    onClick={() => void s.perform(async () => { await s.pickLocalFolderForProject(s.projectId); })}
                  >
                    为当前项目绑定本地目录
                    <small>选择本机 Git 仓库</small>
                  </button>
                )}
                <button
                  type="button"
                  data-wb="tool-item"
                  aria-pressed={s.polish}
                  onClick={() => s.setPolish(!s.polish)}
                >
                  发送前 AI 润色指令 <b>{s.polish ? 'ON' : 'OFF'}</b>
                </button>
                <button
                  type="button"
                  data-wb="ink"
                  disabled={s.busy || s.offline}
                  onClick={() =>
                    void s.perform(async () => {
                      const { result } = await api.syncGitKB(s.base);
                      s.notify(`已从共享 Git 同步 ${result.snippetCount} 条，其他设备按同步周期拉取`);
                    })
                  }
                >
                  拉取团队知识库
                </button>
              </>
            )}
          </section>
        </>
      )}
    </>
  );
}
