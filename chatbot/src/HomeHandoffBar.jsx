import React, { useEffect, useMemo, useRef, useState } from "react";
import { write } from "./api";
import {
  getProjectMemberUsers,
  getProjectWriterUsers,
  parseCollabHandoff,
} from "./collab-handoff-parser";

function displayName(u) {
  if (!u) return "";
  return String(u.chineseName || u.name || u.loginName || "").trim();
}

function stableRequestKey(payload) {
  return JSON.stringify([
    payload.projectId,
    payload.assigneeUserId,
    payload.reviewerUserId,
    payload.signerUserId,
    payload.title,
    payload.description,
  ]);
}

export default function HomeHandoffBar({
  text,
  projects = [],
  users = [],
  currentUser = null,
  activeProjectId = "",
  sourceIssue = null,
  forceOpen = false,
  onDismiss,
  onSubmitted,
}) {
  const [overrides, setOverrides] = useState({});
  const [submitting, setSubmitting] = useState(false);
  const [errMsg, setErrMsg] = useState("");
  const reqIdCache = useRef({ key: "", id: "" });

  // Reset manual overrides when text is cleared completely.
  useEffect(() => {
    if (!String(text || "").trim()) {
      setOverrides({});
      setErrMsg("");
      reqIdCache.current = { key: "", id: "" };
    }
  }, [text]);

  const activeProjects = useMemo(
    () => (projects || []).filter((p) => p && !p.archivedAt),
    [projects],
  );

  const parsed = useMemo(
    () =>
      parseCollabHandoff({
        text,
        projects: activeProjects,
        users,
        currentUser,
        activeProjectId,
        forceMode: forceOpen,
      }),
    [text, activeProjects, users, currentUser, activeProjectId, forceOpen],
  );

  if (!parsed.isHandoff) return null;

  const projectId =
    overrides.projectId !== undefined ? overrides.projectId : parsed.projectId;
  const selectedProject =
    activeProjects.find((p) => p.id === projectId) || null;

  const memberUsers = getProjectMemberUsers(selectedProject, users);
  const writerUsers = getProjectWriterUsers(selectedProject, users);

  const assigneeUserId =
    overrides.assigneeUserId !== undefined
      ? Number(overrides.assigneeUserId)
      : Number(parsed.assigneeUserId || 0);
  const reviewerUserId =
    overrides.reviewerUserId !== undefined
      ? Number(overrides.reviewerUserId)
      : Number(parsed.reviewerUserId || 0);
  const signerUserId =
    overrides.signerUserId !== undefined
      ? Number(overrides.signerUserId)
      : Number(parsed.signerUserId || currentUser?.id || 0);

  const assigneeUser = writerUsers.find((u) => Number(u.id) === assigneeUserId);
  const assigneeName = displayName(assigneeUser) || parsed.assigneeName || "";

  // Collect unresolved ambiguities (ignoring any role the user already picked via override).
  const openAmbiguities = [];
  if (parsed.projectAmbiguous?.length > 1 && overrides.projectId === undefined) {
    openAmbiguities.push({
      role: "project",
      prompt: `匹配到多个项目，请选择目标项目：`,
      options: parsed.projectAmbiguous.map((p) => ({
        id: p.id,
        label: p.name,
      })),
    });
  }
  for (const role of ["assignee", "reviewer", "signer"]) {
    const amb = parsed.ambiguities?.[role];
    const overrideKey = `${role}UserId`;
    if (amb && overrides[overrideKey] === undefined) {
      openAmbiguities.push({
        role,
        prompt: amb.prompt,
        options: (amb.candidates || []).map((c) => ({
          id: c.id,
          label: `${c.name}${c.loginName && c.loginName !== c.name ? ` (${c.loginName})` : ""}`,
        })),
      });
    }
  }

  const missingProject = !projectId;
  const missingAssignee = !assigneeUserId && !overrides.openToTeam;
  const canSubmit =
    !submitting &&
    Boolean(String(text || "").trim()) &&
    !missingProject &&
    openAmbiguities.length === 0;

  const buttonLabel = submitting
    ? "正在发送…"
    : assigneeName
      ? `发给${assigneeName}`
      : "发给同事";

  async function handleSend() {
    if (!canSubmit) return;
    setSubmitting(true);
    setErrMsg("");
    try {
      const payload = {
        projectId,
        repositoryId: selectedProject?.defaultRepositoryId || "",
        title: parsed.title || String(text || "").trim().slice(0, 48),
        description: String(text || "").trim(),
        assigneeUserId: assigneeUserId > 0 ? assigneeUserId : 0,
        reviewerUserId: reviewerUserId > 0 ? reviewerUserId : 0,
        signerUserId: signerUserId > 0 ? signerUserId : Number(currentUser?.id || 0),
        openToTeam: assigneeUserId === 0,
      };
      if (sourceIssue?.id) {
        payload.sourceIssueId = sourceIssue.id;
        if (sourceIssue.version) payload.sourceVersion = sourceIssue.version;
      }
      const key = stableRequestKey(payload);
      if (reqIdCache.current.key !== key || !reqIdCache.current.id) {
        reqIdCache.current = {
          key,
          id: `wr_${Date.now().toString(36)}_${Math.random().toString(36).slice(2, 8)}`,
        };
      }
      payload.requestId = reqIdCache.current.id;
      const result = await write("/api/collab/work-requests", payload);
      reqIdCache.current = { key: "", id: "" };
      setOverrides({});
      onSubmitted?.(result);
    } catch (err) {
      setErrMsg(err?.message || "提交工作交办失败，已保留输入内容，请重试");
    } finally {
      setSubmitting(false);
    }
  }

  return (
    <div
      className="home-handoff-bar"
      role="region"
      aria-label="交给同事"
      data-handoff-bar="true"
    >
      <div className="home-handoff-bar-head">
        <div className="home-handoff-bar-title">
          <span className="home-handoff-pill">交给同事</span>
          <strong className="home-handoff-task-title" title={parsed.title}>
            {parsed.title || "新建协作任务"}
          </strong>
        </div>
        {typeof onDismiss === "function" ? (
          <button
            type="button"
            className="home-handoff-dismiss"
            onClick={onDismiss}
            disabled={submitting}
          >
            改为普通对话
          </button>
        ) : null}
      </div>

      {openAmbiguities.length > 0 ? (
        <div className="home-handoff-clarify" role="status">
          {openAmbiguities.map((amb) => (
            <div key={amb.role} className="home-handoff-clarify-row">
              <span>{amb.prompt}</span>
              <div className="home-handoff-clarify-options">
                {amb.options.map((opt) => (
                  <button
                    key={opt.id}
                    type="button"
                    className="home-handoff-choice-btn"
                    onClick={() => {
                      if (amb.role === "project") {
                        setOverrides((prev) => ({ ...prev, projectId: String(opt.id) }));
                      } else {
                        setOverrides((prev) => ({
                          ...prev,
                          [`${amb.role}UserId`]: Number(opt.id),
                        }));
                      }
                    }}
                  >
                    {opt.label}
                  </button>
                ))}
              </div>
            </div>
          ))}
        </div>
      ) : null}

      <div className="home-handoff-fields">
        <label className="home-handoff-field">
          <span>项目</span>
          <select
            aria-label="交办项目"
            value={projectId}
            disabled={submitting}
            onChange={(e) =>
              setOverrides((prev) => ({ ...prev, projectId: e.target.value }))
            }
          >
            <option value="">请选择项目…</option>
            {activeProjects.map((p) => (
              <option key={p.id} value={p.id}>
                {p.name}
              </option>
            ))}
          </select>
        </label>

        <label className="home-handoff-field">
          <span>执行人</span>
          <select
            aria-label="执行人"
            value={assigneeUserId > 0 ? String(assigneeUserId) : ""}
            disabled={submitting}
            onChange={(e) => {
              const val = Number(e.target.value || 0);
              setOverrides((prev) => ({
                ...prev,
                assigneeUserId: val,
                openToTeam: val === 0,
              }));
            }}
          >
            <option value="">项目值班同事</option>
            {writerUsers
              .filter((u) => Number(u.id) !== Number(currentUser?.id || 0))
              .map((u) => (
                <option key={u.id} value={String(u.id)}>
                  {displayName(u)}
                </option>
              ))}
          </select>
        </label>

        <label className="home-handoff-field">
          <span>复核人</span>
          <select
            aria-label="复核人"
            value={reviewerUserId > 0 ? String(reviewerUserId) : ""}
            disabled={submitting}
            onChange={(e) =>
              setOverrides((prev) => ({
                ...prev,
                reviewerUserId: Number(e.target.value || 0),
              }))
            }
          >
            <option value="">无需指定</option>
            {memberUsers.map((u) => (
              <option key={u.id} value={String(u.id)}>
                {displayName(u)}
              </option>
            ))}
          </select>
        </label>

        <label className="home-handoff-field">
          <span>签收人</span>
          <select
            aria-label="签收人"
            value={signerUserId > 0 ? String(signerUserId) : ""}
            disabled={submitting}
            onChange={(e) =>
              setOverrides((prev) => ({
                ...prev,
                signerUserId: Number(e.target.value || 0),
              }))
            }
          >
            {writerUsers.map((u) => (
              <option key={u.id} value={String(u.id)}>
                {displayName(u)}
                {Number(u.id) === Number(currentUser?.id || 0) ? "（我）" : ""}
              </option>
            ))}
          </select>
        </label>

        <button
          type="button"
          className="home-handoff-submit"
          data-handoff-submit="true"
          disabled={!canSubmit || missingAssignee}
          onClick={handleSend}
        >
          {buttonLabel}
        </button>
      </div>

      {errMsg ? (
        <div className="home-handoff-error" role="alert">
          {errMsg}
        </div>
      ) : null}
    </div>
  );
}
