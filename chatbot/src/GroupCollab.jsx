import React, { useEffect, useState } from "react";
import { api, sessionPath, visibleText, write } from "./api";
import { authorFor } from "./Participants";

export function hasAIMention(text, users = [], references = []) {
  if (Array.isArray(references) && references.length > 0) return true;
  const raw = String(text || "");
  if (/(?:^|\s)@(?:webuddy|ai|助手|bot)(?=$|\s|[，。！？,.:;])/i.test(raw)) {
    return true;
  }
  const humanNames = new Set();
  for (const u of users || []) {
    if (u?.loginName) humanNames.add(String(u.loginName).trim().toLowerCase());
    if (u?.name) humanNames.add(String(u.name).trim().toLowerCase());
  }
  const re = /(?:^|\s)@([^\s@，。！？,.:;]+)/g;
  let match;
  while ((match = re.exec(raw)) !== null) {
    const token = String(match[1] || "").trim().toLowerCase();
    if (!token) continue;
    // Any @mention that is not a human teammate (e.g. @需求定型, @独立评审, @Codex)
    // is an AI role/skill invocation and should trigger the AI immediately.
    if (!humanNames.has(token)) return true;
  }
  return false;
}

export function GroupCollabModal({
  open,
  session,
  projectId,
  users = [],
  onClose,
  onUpdated,
}) {
  const [groupMode, setGroupMode] = useState(!!session?.groupMode);
  const [mentionOnly, setMentionOnly] = useState(!!session?.mentionOnly);
  const [invited, setInvited] = useState(() => new Set(session?.invitedUserIds || []));
  const [saving, setSaving] = useState(false);
  const [copied, setCopied] = useState(false);
  const [error, setError] = useState("");

  useEffect(() => {
    if (!open) return;
    setGroupMode(!!session?.groupMode);
    setMentionOnly(!!session?.mentionOnly);
    setInvited(new Set(session?.invitedUserIds || []));
    setCopied(false);
    setError("");
  }, [open, session?.id, session?.groupMode, session?.mentionOnly, session?.shareToken]);

  useEffect(() => {
    if (!open) return;
    const onKey = (e) => {
      if (e.key === "Escape") onClose?.();
    };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, [open, onClose]);

  if (!open || !session?.id) return null;

  const shareURL = session.shareToken
    ? `${window.location.origin}/chatbot/?shareToken=${encodeURIComponent(session.shareToken)}`
    : "";

  async function save(extra = {}) {
    setSaving(true);
    setError("");
    try {
      const next = await write(
        `${sessionPath(session.id)}/group`,
        {
          groupMode,
          mentionOnly: groupMode ? mentionOnly : false,
          projectId: session.projectId || projectId || "",
          invitedUserIds: Array.from(invited),
          updateInvited: true,
          ...extra,
        },
        "PUT",
      );
      onUpdated?.(next);
      if (!extra.shareLinkAction) onClose?.();
    } catch (err) {
      setError(err?.message || "保存失败");
    } finally {
      setSaving(false);
    }
  }

  function toggleMember(id) {
    setInvited((prev) => {
      const next = new Set(prev);
      if (next.has(id)) next.delete(id);
      else next.add(id);
      return next;
    });
  }

  async function copyShareURL() {
    if (!shareURL) return;
    try {
      await navigator.clipboard.writeText(shareURL);
      setCopied(true);
      setTimeout(() => setCopied(false), 1800);
    } catch {
      setError("复制失败，请手动选中链接复制");
    }
  }

  return (
    <div
      className="wb-collab-backdrop"
      role="dialog"
      aria-modal="true"
      aria-label="群组协作与分享设置"
      onClick={(e) => e.target === e.currentTarget && onClose?.()}
      style={{
        position: "fixed",
        inset: 0,
        zIndex: 1200,
        background: "rgba(15, 23, 42, 0.42)",
        display: "flex",
        alignItems: "center",
        justifyContent: "center",
        padding: 16,
      }}
    >
      <div
        style={{
          width: "min(520px, 96vw)",
          maxHeight: "88vh",
          overflow: "auto",
          borderRadius: 14,
          background: "var(--panel, #fff)",
          color: "var(--text, #191c1f)",
          border: "1px solid var(--line, #e2e8f0)",
          boxShadow: "0 20px 50px rgba(15, 23, 42, 0.22)",
          padding: "18px 20px",
          display: "flex",
          flexDirection: "column",
          gap: 14,
        }}
      >
        <div style={{ display: "flex", alignItems: "center", justifyContent: "space-between", gap: 8 }}>
          <div>
            <h3 style={{ margin: 0, fontSize: 16 }}>协作群组与只读分享</h3>
            <p style={{ margin: "3px 0 0", fontSize: 12.5, color: "var(--muted, #64748b)" }}>
              多人 + AI 在同一窗口协作，并可随时生成只读链接发给干系人审阅。
            </p>
          </div>
          <button
            type="button"
            onClick={onClose}
            aria-label="关闭"
            style={{
              border: "none",
              background: "transparent",
              color: "var(--muted, #64748b)",
              fontSize: 18,
              cursor: "pointer",
              padding: "4px 8px",
            }}
          >
            ×
          </button>
        </div>

        {error ? (
          <div style={{ padding: "8px 10px", borderRadius: 8, background: "rgba(239,68,68,0.1)", color: "#dc2626", fontSize: 12.5 }}>
            {error}
          </div>
        ) : null}

        <label
          style={{
            display: "flex",
            alignItems: "flex-start",
            gap: 10,
            padding: "10px 12px",
            borderRadius: 10,
            border: "1px solid var(--line, #e2e8f0)",
            cursor: "pointer",
          }}
        >
          <input
            type="checkbox"
            checked={groupMode}
            onChange={(e) => setGroupMode(e.target.checked)}
            style={{ marginTop: 3 }}
          />
          <div>
            <div style={{ fontSize: 13.5, fontWeight: 600 }}>开启项目协作群组</div>
            <div style={{ fontSize: 12, color: "var(--muted, #64748b)", marginTop: 2 }}>
              项目成员可在左侧看到并加入本群，每条消息标注发言人，共享上下文与改动记录。
            </div>
          </div>
        </label>

        {groupMode ? (
          <label
            style={{
              display: "flex",
              alignItems: "flex-start",
              gap: 10,
              padding: "10px 12px",
              borderRadius: 10,
              border: "1px solid var(--line, #e2e8f0)",
              cursor: "pointer",
            }}
          >
            <input
              type="checkbox"
              checked={mentionOnly}
              onChange={(e) => setMentionOnly(e.target.checked)}
              style={{ marginTop: 3 }}
            />
            <div>
              <div style={{ fontSize: 13.5, fontWeight: 600 }}>仅 @Webuddy 时唤醒 AI（推荐）</div>
              <div style={{ fontSize: 12, color: "var(--muted, #64748b)", marginTop: 2 }}>
                群内直接发消息仅作为团队讨论，避免误触发 AI 改代码；输入 @Webuddy 或点「@AI 执行」才驱动执行。
              </div>
            </div>
          </label>
        ) : null}

        {groupMode && users.length > 0 ? (
          <div>
            <div style={{ fontSize: 12.5, fontWeight: 600, marginBottom: 6 }}>邀请项目成员（{invited.size} 人）</div>
            <div style={{ display: "flex", gap: 6, flexWrap: "wrap", maxHeight: 120, overflow: "auto" }}>
              {users.map((u) => {
                const on = invited.has(u.id);
                return (
                  <button
                    key={u.id}
                    type="button"
                    onClick={() => toggleMember(u.id)}
                    style={{
                      padding: "4px 10px",
                      borderRadius: 999,
                      fontSize: 12,
                      cursor: "pointer",
                      border: `1px solid ${on ? "var(--accent, #684ce9)" : "var(--line, #cbd5e1)"}`,
                      background: on ? "color-mix(in srgb, var(--accent, #684ce9) 12%, transparent)" : "transparent",
                      color: on ? "var(--accent, #684ce9)" : "var(--text, #191c1f)",
                    }}
                  >
                    {on ? "✓ " : "+ "}
                    {u.name || u.loginName || `用户 ${u.id}`}
                  </button>
                );
              })}
            </div>
          </div>
        ) : null}

        <div style={{ padding: "10px 12px", borderRadius: 10, border: "1px solid var(--line, #e2e8f0)", background: "var(--bg-subtle, rgba(148,163,184,0.06))" }}>
          <div style={{ display: "flex", alignItems: "center", justifyContent: "space-between", gap: 8 }}>
            <span style={{ fontSize: 12.5, fontWeight: 600 }}>只读分享链接</span>
            {shareURL ? (
              <div style={{ display: "flex", gap: 6 }}>
                <button
                  type="button"
                  disabled={saving}
                  onClick={copyShareURL}
                  style={{
                    padding: "4px 10px",
                    borderRadius: 7,
                    fontSize: 12,
                    border: "1px solid var(--accent, #684ce9)",
                    background: "var(--accent, #684ce9)",
                    color: "#fff",
                    cursor: "pointer",
                  }}
                >
                  {copied ? "已复制" : "复制链接"}
                </button>
                <button
                  type="button"
                  disabled={saving}
                  onClick={() => save({ shareLinkAction: "revoke" })}
                  style={{
                    padding: "4px 10px",
                    borderRadius: 7,
                    fontSize: 12,
                    border: "1px solid var(--line, #cbd5e1)",
                    background: "transparent",
                    color: "#dc2626",
                    cursor: "pointer",
                  }}
                >
                  撤销
                </button>
              </div>
            ) : (
              <button
                type="button"
                disabled={saving}
                onClick={() => save({ shareLinkAction: "create" })}
                style={{
                  padding: "4px 10px",
                  borderRadius: 7,
                  fontSize: 12,
                  border: "1px solid var(--line, #cbd5e1)",
                  background: "var(--panel, #fff)",
                  color: "var(--text, #191c1f)",
                  cursor: "pointer",
                }}
              >
                生成只读链接
              </button>
            )}
          </div>
          {shareURL ? (
            <input
              type="text"
              readOnly
              value={shareURL}
              onFocus={(e) => e.target.select()}
              style={{
                width: "100%",
                marginTop: 8,
                padding: "6px 8px",
                borderRadius: 6,
                border: "1px solid var(--line, #cbd5e1)",
                background: "var(--panel, #fff)",
                color: "var(--muted, #475569)",
                fontSize: 11.5,
                fontFamily: "ui-monospace, SFMono-Regular, Menlo, monospace",
              }}
            />
          ) : (
            <div style={{ fontSize: 11.5, color: "var(--muted, #64748b)", marginTop: 4 }}>
              拿到链接的成员可只读查看对话过程，无法改动代码或发送消息；随时可撤销。
            </div>
          )}
        </div>

        <div style={{ display: "flex", justifyContent: "flex-end", gap: 8, marginTop: 2 }}>
          <button
            type="button"
            onClick={onClose}
            style={{
              padding: "7px 14px",
              borderRadius: 8,
              border: "1px solid var(--line, #cbd5e1)",
              background: "transparent",
              color: "var(--text, #191c1f)",
              fontSize: 13,
              cursor: "pointer",
            }}
          >
            取消
          </button>
          <button
            type="button"
            disabled={saving}
            onClick={() => save()}
            style={{
              padding: "7px 16px",
              borderRadius: 8,
              border: "none",
              background: "var(--accent, #684ce9)",
              color: "#fff",
              fontSize: 13,
              fontWeight: 600,
              cursor: "pointer",
            }}
          >
            {saving ? "保存中…" : "保存设置"}
          </button>
        </div>
      </div>
    </div>
  );
}

export function SplitTopicModal({ open, session, messageIndex, snippet, onClose, onCreated }) {
  const [title, setTitle] = useState("");
  const [asGroup, setAsGroup] = useState(true);
  const [mentionOnly, setMentionOnly] = useState(true);
  const [submitting, setSubmitting] = useState(false);
  const [error, setError] = useState("");

  useEffect(() => {
    if (!open) return;
    const clean = String(snippet || "").replace(/\s+/g, " ").trim().slice(0, 24);
    setTitle(clean ? `子话题 · ${clean}` : "子话题讨论");
    setAsGroup(!!session?.projectId);
    setMentionOnly(true);
    setError("");
  }, [open, messageIndex, snippet, session?.projectId]);

  if (!open || !session?.id) return null;

  async function confirmSplit() {
    setSubmitting(true);
    setError("");
    try {
      const res = await write(`${sessionPath(session.id)}/split`, {
        messageIndex,
        title: title.trim(),
        asGroup: asGroup && !!session.projectId,
        mentionOnly: asGroup && mentionOnly,
      });
      onCreated?.(res);
      onClose?.();
    } catch (err) {
      setError(err?.message || "拆出子话题失败");
    } finally {
      setSubmitting(false);
    }
  }

  return (
    <div
      role="dialog"
      aria-modal="true"
      aria-label="拆出子话题"
      onClick={(e) => e.target === e.currentTarget && onClose?.()}
      style={{
        position: "fixed",
        inset: 0,
        zIndex: 1200,
        background: "rgba(15, 23, 42, 0.42)",
        display: "flex",
        alignItems: "center",
        justifyContent: "center",
        padding: 16,
      }}
    >
      <div
        style={{
          width: "min(460px, 95vw)",
          borderRadius: 14,
          background: "var(--panel, #fff)",
          color: "var(--text, #191c1f)",
          border: "1px solid var(--line, #e2e8f0)",
          boxShadow: "0 20px 50px rgba(15, 23, 42, 0.22)",
          padding: "18px 20px",
          display: "flex",
          flexDirection: "column",
          gap: 12,
        }}
      >
        <div>
          <h3 style={{ margin: 0, fontSize: 16 }}>从此消息拆出子话题</h3>
          <p style={{ margin: "4px 0 0", fontSize: 12.5, color: "var(--muted, #64748b)" }}>
            将携带截至第 {messageIndex + 1} 条消息的上下文开启新对话，并在原群此处留下跳转卡片。
          </p>
        </div>

        {error ? (
          <div style={{ padding: "8px 10px", borderRadius: 8, background: "rgba(239,68,68,0.1)", color: "#dc2626", fontSize: 12.5 }}>
            {error}
          </div>
        ) : null}

        <div>
          <label style={{ display: "block", fontSize: 12.5, fontWeight: 600, marginBottom: 4 }}>子话题名称</label>
          <input
            type="text"
            value={title}
            onChange={(e) => setTitle(e.target.value)}
            placeholder="例如：导出精度专项排查"
            style={{
              width: "100%",
              padding: "8px 10px",
              borderRadius: 8,
              border: "1px solid var(--line, #cbd5e1)",
              background: "var(--panel, #fff)",
              color: "var(--text, #191c1f)",
              fontSize: 13.5,
            }}
          />
        </div>

        <div style={{ display: "flex", gap: 8 }}>
          <button
            type="button"
            disabled={!session.projectId}
            onClick={() => setAsGroup(true)}
            style={{
              flex: 1,
              padding: "8px 10px",
              borderRadius: 8,
              cursor: session.projectId ? "pointer" : "not-allowed",
              border: `1.5px solid ${asGroup ? "var(--accent, #684ce9)" : "var(--line, #cbd5e1)"}`,
              background: asGroup ? "color-mix(in srgb, var(--accent, #684ce9) 10%, transparent)" : "transparent",
              color: "var(--text, #191c1f)",
              fontSize: 12.5,
              fontWeight: asGroup ? 600 : 400,
            }}
          >
            拆为新的专项协作群
          </button>
          <button
            type="button"
            onClick={() => setAsGroup(false)}
            style={{
              flex: 1,
              padding: "8px 10px",
              borderRadius: 8,
              cursor: "pointer",
              border: `1.5px solid ${!asGroup ? "var(--accent, #684ce9)" : "var(--line, #cbd5e1)"}`,
              background: !asGroup ? "color-mix(in srgb, var(--accent, #684ce9) 10%, transparent)" : "transparent",
              color: "var(--text, #191c1f)",
              fontSize: 12.5,
              fontWeight: !asGroup ? 600 : 400,
            }}
          >
            拆为个人私聊深挖
          </button>
        </div>

        {asGroup && session.projectId ? (
          <label style={{ display: "flex", alignItems: "center", gap: 8, fontSize: 12.5, color: "var(--muted, #475569)" }}>
            <input type="checkbox" checked={mentionOnly} onChange={(e) => setMentionOnly(e.target.checked)} />
            新群默认开启「仅 @Webuddy 时唤醒 AI」
          </label>
        ) : null}

        <div style={{ display: "flex", justifyContent: "flex-end", gap: 8, marginTop: 4 }}>
          <button
            type="button"
            onClick={onClose}
            style={{
              padding: "7px 14px",
              borderRadius: 8,
              border: "1px solid var(--line, #cbd5e1)",
              background: "transparent",
              color: "var(--text, #191c1f)",
              fontSize: 13,
              cursor: "pointer",
            }}
          >
            取消
          </button>
          <button
            type="button"
            disabled={submitting || !title.trim()}
            onClick={confirmSplit}
            style={{
              padding: "7px 16px",
              borderRadius: 8,
              border: "none",
              background: "var(--accent, #684ce9)",
              color: "#fff",
              fontSize: 13,
              fontWeight: 600,
              cursor: "pointer",
            }}
          >
            {submitting ? "创建中…" : "确认拆出"}
          </button>
        </div>
      </div>
    </div>
  );
}

export function ChildBranchesStrip({ branches = [], onOpenBranch }) {
  if (!branches.length) return null;
  return (
    <div style={{ display: "flex", flexWrap: "wrap", gap: 6, marginTop: 8 }}>
      {branches.map((b) => (
        <button
          key={b.sessionId}
          type="button"
          onClick={() => onOpenBranch?.(b.sessionId)}
          style={{
            display: "inline-flex",
            alignItems: "center",
            gap: 6,
            padding: "5px 10px",
            borderRadius: 8,
            border: "1px solid var(--line, #cbd5e1)",
            background: "var(--bg-subtle, rgba(148,163,184,0.08))",
            color: "var(--text, #191c1f)",
            fontSize: 12,
            cursor: "pointer",
          }}
        >
          <span style={{ color: "var(--accent, #684ce9)", fontWeight: 600 }}>子话题</span>
          <span>{b.title}</span>
          <span style={{ fontSize: 11, color: "var(--muted, #64748b)" }}>
            {b.groupMode ? "协作群" : "私聊"} →
          </span>
        </button>
      ))}
    </div>
  );
}

export function CreateGroupModal({
  open,
  projects = [],
  defaultProjectId = "",
  users = [],
  onClose,
  onCreated,
}) {
  const [title, setTitle] = useState("");
  const [projectId, setProjectId] = useState("");
  const [mentionOnly, setMentionOnly] = useState(true);
  const [invited, setInvited] = useState(() => new Set());
  const [creating, setCreating] = useState(false);
  const [error, setError] = useState("");

  useEffect(() => {
    if (!open) return;
    const pid = defaultProjectId || projects[0]?.id || "";
    setProjectId(pid);
    setTitle("");
    setMentionOnly(true);
    setInvited(new Set());
    setError("");
  }, [open, defaultProjectId, projects]);

  if (!open) return null;

  function toggleMember(id) {
    setInvited((prev) => {
      const next = new Set(prev);
      if (next.has(id)) next.delete(id);
      else next.add(id);
      return next;
    });
  }

  async function handleCreate() {
    if (!projectId) {
      setError("请先选择一个项目");
      return;
    }
    setCreating(true);
    setError("");
    try {
      const created = await write("/api/assistant/groups", {
        projectId,
        title: title.trim(),
        mentionOnly,
        invitedUserIds: Array.from(invited),
      });
      onCreated?.(created);
      onClose?.();
    } catch (err) {
      setError(err?.message || "创建协作群失败");
    } finally {
      setCreating(false);
    }
  }

  return (
    <div
      role="dialog"
      aria-modal="true"
      aria-label="新建项目协作群"
      onClick={(e) => e.target === e.currentTarget && onClose?.()}
      style={{
        position: "fixed",
        inset: 0,
        zIndex: 1200,
        background: "rgba(15, 23, 42, 0.42)",
        display: "flex",
        alignItems: "center",
        justifyContent: "center",
        padding: 16,
      }}
    >
      <div
        style={{
          width: "min(460px, 95vw)",
          borderRadius: 14,
          background: "var(--panel, #fff)",
          color: "var(--text, #191c1f)",
          border: "1px solid var(--line, #e2e8f0)",
          boxShadow: "0 20px 50px rgba(15, 23, 42, 0.22)",
          padding: "18px 20px",
          display: "flex",
          flexDirection: "column",
          gap: 12,
        }}
      >
        <div style={{ display: "flex", alignItems: "center", justifyContent: "space-between", gap: 8 }}>
          <div>
            <h3 style={{ margin: 0, fontSize: 16 }}>新建项目协作群</h3>
            <p style={{ margin: "3px 0 0", fontSize: 12.5, color: "var(--muted, #64748b)" }}>
              多人 + Webuddy AI 在同一窗口协作，项目成员可在左侧「协作群」直接进入。
            </p>
          </div>
          <button
            type="button"
            onClick={onClose}
            aria-label="关闭"
            style={{ border: "none", background: "transparent", color: "var(--muted, #64748b)", fontSize: 18, cursor: "pointer", padding: "4px 8px" }}
          >
            ×
          </button>
        </div>

        {error ? (
          <div style={{ padding: "8px 10px", borderRadius: 8, background: "rgba(239,68,68,0.1)", color: "#dc2626", fontSize: 12.5 }}>
            {error}
          </div>
        ) : null}

        <div>
          <label style={{ display: "block", fontSize: 12.5, fontWeight: 600, marginBottom: 4 }}>所属项目</label>
          <select
            value={projectId}
            onChange={(e) => setProjectId(e.target.value)}
            style={{
              width: "100%",
              padding: "8px 10px",
              borderRadius: 8,
              border: "1px solid var(--line, #cbd5e1)",
              background: "var(--panel, #fff)",
              color: "var(--text, #191c1f)",
              fontSize: 13.5,
            }}
          >
            {projects.length === 0 ? <option value="">暂无可用项目</option> : null}
            {projects.map((p) => (
              <option key={p.id} value={p.id}>
                {p.name || p.id}
              </option>
            ))}
          </select>
        </div>

        <div>
          <label style={{ display: "block", fontSize: 12.5, fontWeight: 600, marginBottom: 4 }}>群名称（留空自动按项目命名）</label>
          <input
            type="text"
            value={title}
            onChange={(e) => setTitle(e.target.value)}
            placeholder="例如：报销联调群 / 线上值守群"
            onKeyDown={(e) => e.key === "Enter" && handleCreate()}
            style={{
              width: "100%",
              padding: "8px 10px",
              borderRadius: 8,
              border: "1px solid var(--line, #cbd5e1)",
              background: "var(--panel, #fff)",
              color: "var(--text, #191c1f)",
              fontSize: 13.5,
            }}
          />
        </div>

        <label style={{ display: "flex", alignItems: "center", gap: 8, fontSize: 12.5, color: "var(--text, #191c1f)", cursor: "pointer" }}>
          <input type="checkbox" checked={mentionOnly} onChange={(e) => setMentionOnly(e.target.checked)} />
          仅 @Webuddy 时唤醒 AI（平时直接发消息只做团队讨论）
        </label>

        {users.length > 0 ? (
          <div>
            <div style={{ fontSize: 12.5, fontWeight: 600, marginBottom: 6 }}>邀请成员（可选）</div>
            <div style={{ display: "flex", gap: 6, flexWrap: "wrap", maxHeight: 96, overflow: "auto" }}>
              {users.map((u) => {
                const on = invited.has(u.id);
                return (
                  <button
                    key={u.id}
                    type="button"
                    onClick={() => toggleMember(u.id)}
                    style={{
                      padding: "4px 10px",
                      borderRadius: 999,
                      fontSize: 12,
                      cursor: "pointer",
                      border: `1px solid ${on ? "var(--accent, #684ce9)" : "var(--line, #cbd5e1)"}`,
                      background: on ? "color-mix(in srgb, var(--accent, #684ce9) 12%, transparent)" : "transparent",
                      color: on ? "var(--accent, #684ce9)" : "var(--text, #191c1f)",
                    }}
                  >
                    {on ? "✓ " : "+ "}
                    {u.name || u.loginName || `用户 ${u.id}`}
                  </button>
                );
              })}
            </div>
          </div>
        ) : null}

        <div style={{ display: "flex", justifyContent: "flex-end", gap: 8, marginTop: 4 }}>
          <button
            type="button"
            onClick={onClose}
            style={{ padding: "7px 14px", borderRadius: 8, border: "1px solid var(--line, #cbd5e1)", background: "transparent", color: "var(--text, #191c1f)", fontSize: 13, cursor: "pointer" }}
          >
            取消
          </button>
          <button
            type="button"
            disabled={creating || !projectId}
            onClick={handleCreate}
            style={{ padding: "7px 16px", borderRadius: 8, border: "none", background: "var(--accent, #684ce9)", color: "#fff", fontSize: 13, fontWeight: 600, cursor: "pointer" }}
          >
            {creating ? "创建中…" : "创建并进入群"}
          </button>
        </div>
      </div>
    </div>
  );
}

export function SharedReadOnlyView({ token }) {
  const [data, setData] = useState(null);
  const [error, setError] = useState("");
  const [loading, setLoading] = useState(true);

  useEffect(() => {
    let active = true;
    setLoading(true);
    api(`/api/assistant/shared/${encodeURIComponent(token)}`)
      .then((res) => {
        if (active) setData(res);
      })
      .catch((err) => {
        if (active) setError(err?.message || "分享链接无效或已被撤销");
      })
      .finally(() => {
        if (active) setLoading(false);
      });
    return () => {
      active = false;
    };
  }, [token]);

  if (loading) {
    return (
      <div style={{ padding: 40, textAlign: "center", color: "var(--muted, #64748b)" }}>
        正在载入只读分享会话…
      </div>
    );
  }
  if (error || !data) {
    return (
      <div style={{ padding: 40, textAlign: "center", color: "#dc2626" }}>
        {error || "分享链接不可用"}
      </div>
    );
  }
  const messages = data.messages || [];
  return (
    <div style={{ maxWidth: 860, margin: "0 auto", padding: "20px 20px 60px" }}>
      <header
        style={{
          padding: "14px 18px",
          borderRadius: 12,
          border: "1px solid var(--line, #e2e8f0)",
          background: "var(--panel, #fff)",
          marginBottom: 16,
          display: "flex",
          alignItems: "center",
          justifyContent: "space-between",
          gap: 12,
          flexWrap: "wrap",
        }}
      >
        <div>
          <div style={{ display: "flex", alignItems: "center", gap: 8 }}>
            <h2 style={{ margin: 0, fontSize: 17 }}>{data.title || "共享会话"}</h2>
            <span
              style={{
                padding: "2px 8px",
                borderRadius: 999,
                fontSize: 11.5,
                background: "rgba(99,102,241,0.1)",
                color: "var(--accent, #4f46e5)",
              }}
            >
              只读分享视图
            </span>
          </div>
          {data.projectName ? (
            <div style={{ fontSize: 12.5, color: "var(--muted, #64748b)", marginTop: 4 }}>
              所属项目：{data.projectName} · 共 {messages.length} 条记录
            </div>
          ) : null}
        </div>
      </header>
      <div style={{ display: "flex", flexDirection: "column", gap: 12 }}>
        {messages.map((m, idx) => {
          const isUser = m.role === "user";
          const who = isUser
            ? m.authorName || authorFor(m, data, [])?.name || "成员"
            : m.speakerName || "Webuddy AI";
          const body = isUser ? m.content : visibleText(m);
          return (
            <div
              key={idx}
              style={{
                padding: "12px 16px",
                borderRadius: 12,
                border: "1px solid var(--line, #e2e8f0)",
                background: isUser ? "var(--bg-subtle, rgba(148,163,184,0.06))" : "var(--panel, #fff)",
              }}
            >
              <div style={{ fontSize: 12, fontWeight: 600, color: "var(--muted, #64748b)", marginBottom: 6 }}>
                {who}
              </div>
              <div style={{ fontSize: 13.5, lineHeight: 1.65, whiteSpace: "pre-wrap", wordBreak: "break-word" }}>
                {body}
              </div>
            </div>
          );
        })}
      </div>
    </div>
  );
}
