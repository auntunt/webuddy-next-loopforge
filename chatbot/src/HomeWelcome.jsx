import React, { useId, useState } from "react";
import HomeLogo from "./HomeLogo";
import "./home-welcome.css";

const subtitle = "AI 开发者的认知驾驶舱与安全防线——不替代你写代码，先帮你读懂祖传代码、守住红线、看清每次改动的影响与收益。";

function TitleSweep() {
  const identity = useId().replaceAll(":", "");
  return (
    <span className="home-welcome-sweep" aria-hidden="true">
      {[3, 2, 1, 0].map((trail) => {
        const gradient = `home-title-ring-${identity}-${trail}`;
        const light = `home-title-light-${identity}-${trail}`;
        return (
          <span
            key={trail}
            className={`home-welcome-orbit${trail ? " home-welcome-orbit-trail" : ""}`}
            style={{ "--sweep-lag": `${trail * 65}ms` }}
          >
            <svg viewBox="0 0 48 48" fill="none" focusable="false">
              <defs>
                <linearGradient id={gradient} x1="7" y1="5" x2="38" y2="45" gradientUnits="userSpaceOnUse">
                  <stop stopColor="var(--home-logo-cyan)" />
                  <stop offset=".5" stopColor="var(--home-logo-blue)" />
                  <stop offset="1" stopColor="var(--home-logo-violet)" />
                </linearGradient>
                {!trail ? <radialGradient id={light}>
                  <stop stopColor="var(--home-logo-highlight)" stopOpacity=".04" />
                  <stop offset=".56" stopColor="var(--home-logo-cyan)" stopOpacity=".14" />
                  <stop offset="1" stopColor="var(--home-logo-cyan)" stopOpacity=".025" />
                </radialGradient> : null}
              </defs>
              <circle cx="24" cy="24" r="21.5" stroke={`url(#${gradient})`}
                strokeWidth={trail ? ".7" : "1.5"} fill={trail ? "none" : `url(#${light})`} />
              {!trail ? <g className="home-welcome-orbit-satellite">
                <circle cx="40" cy="10" r="2.1" fill="var(--surface)" stroke="var(--home-logo-violet)" strokeWidth="1.2" />
              </g> : null}
            </svg>
          </span>
        );
      })}
    </span>
  );
}

function EntryIcon({ name }) {
  const props = { width: 16, height: 16, viewBox: "0 0 24 24", fill: "none", stroke: "currentColor", strokeWidth: 1.85, strokeLinecap: "round", strokeLinejoin: "round", "aria-hidden": true };
  if (name === "zap") {
    return <svg {...props}><polygon points="13 2 3 14 12 14 11 22 21 10 12 10 13 2" /></svg>;
  }
  if (name === "book") {
    return <svg {...props}><path d="M4 19.5A2.5 2.5 0 0 1 6.5 17H20" /><path d="M6.5 2H20v20H6.5A2.5 2.5 0 0 1 4 19.5v-15A2.5 2.5 0 0 1 6.5 2z" /></svg>;
  }
  if (name === "shield") {
    return <svg {...props}><path d="M12 22s8-4 8-10V5l-8-3-8 3v7c0 6 8 10 8 10z" /><path d="m9 12 2 2 4-4" /></svg>;
  }
  return <svg {...props}><path d="M9 3h6" /><path d="M10 3v5l-4.5 7.5A2 2 0 0 0 7.2 19h9.6a2 2 0 0 0 1.7-3.5L14 8V3" /></svg>;
}

const quickEntries = [
  {
    view: "knowledgebase",
    icon: "book",
    title: "项目知识空间与祖传防线",
    desc: "只读沉淀架构、业务状态流、团队规范与避坑经验，先摸清依赖影响再动代码。",
    cta: "打开项目知识空间 →",
  },
  {
    view: "codereview",
    icon: "shield",
    title: "寄生式安全熔断与逻辑审查",
    desc: "基于业务基线审阅每次 AI Diff，红线硬阻断、建议项不干扰，拒绝无依据放行。",
    cta: "进入审查中心 →",
  },
  {
    view: "autotest",
    icon: "flask",
    title: "端到端自动验证与 ROI 账本",
    desc: "真实浏览器自动回归关键路径、前后轨迹对比并核算耗时与成本收益。",
    cta: "查看验证与账本 →",
  },
  {
    view: "start-task",
    primary: true,
    icon: "zap",
    title: "自然语言发起研发需求",
    desc: "用大白话说明要做什么，自动继承项目规则与基线上下文并实时追踪执行。",
    cta: "立即开始 →",
  },
];

const inboxCatLabels = {
  needs_reply: "待答复",
  waiting_review: "待复核",
  ready_for_acceptance: "待签收",
  takeover_requested: "待接手",
  stop_unconfirmed: "待确认停止",
  executor_offline: "可换机",
  failed: "处理失败",
  needs_reverify: "待复验",
  waiting_takeover: "等接手",
  queued_for_device: "执行中",
  running: "执行中",
  returned: "正在重做",
  completed: "已完成",
};

function formatInboxHeadline(item) {
  let text = String(item?.headline || "");
  if (item?.assigneeName) {
    text = text.replace(/\s*·\s*责任人：[^·\n]+$/, "").trim();
  }
  if (item?.category === "executor_offline") {
    text = text.replace(/\s*·\s*可换机(?=（|$)/, "").trim();
  }
  return text;
}

function formatExecutionTargetLine(item) {
  const et = item?.executionTarget;
  if (!et) return "";
  return [et.deviceName, et.repoName, et.branch].filter(Boolean).join(" · ");
}

function artifactBaseName(a) {
  const name = String(a?.fileName || "").trim();
  if (name) return name;
  const raw = String(a?.path || "").replace(/\\/g, "/").trim();
  if (!raw) return "";
  const parts = raw.split("/").filter(Boolean);
  return parts[parts.length - 1] || raw;
}

export function disambiguateArtifactLabels(artifacts) {
  const list = Array.isArray(artifacts) ? artifacts : [];
  const counts = new Map();
  for (const a of list) {
    const base = artifactBaseName(a).toLowerCase();
    if (!base) continue;
    counts.set(base, (counts.get(base) || 0) + 1);
  }
  const splitParts = list.map((a) =>
    String(a?.path || a?.fileName || "")
      .replace(/\\/g, "/")
      .split("/")
      .filter(Boolean),
  );
  return list.map((a, idx) => {
    const base = artifactBaseName(a);
    const key = base.toLowerCase();
    if (!base || (counts.get(key) || 0) <= 1) {
      return {
        displayLabel: base || String(a?.path || "").trim(),
        downloadName: base || "",
      };
    }
    const parts = splitParts[idx];
    let suffix = base;
    for (let depth = 2; depth <= parts.length; depth++) {
      const candidate = parts.slice(-depth).join("/");
      const clashes = splitParts.some(
        (other, j) =>
          j !== idx &&
          other.length >= depth &&
          other.slice(-depth).join("/").toLowerCase() === candidate.toLowerCase(),
      );
      suffix = candidate;
      if (!clashes) break;
    }
    return {
      displayLabel: suffix,
      downloadName: suffix.replace(/\//g, "-"),
    };
  });
}

function compactSummaryText(raw, maxLen = 140) {
  const cleaned = String(raw || "")
    .replace(/^#+\s*/gm, "")
    .replace(/\s+/g, " ")
    .trim();
  if (!cleaned) return "";
  if (cleaned.length <= maxLen) return cleaned;
  return `${cleaned.slice(0, maxLen).trim()}…`;
}

function splitTakeoverDescription(rawDescription, rawTitle) {
  const titleNorm = String(rawTitle || "").trim().replace(/[。！!？?]+$/, "");
  const titlePrefix = String(rawTitle || "").trim().replace(/(?:\.{3}|…)+$/, "").replace(/[。！!？?]+$/, "");
  const sourceLines = [];
  const bodyLines = [];
  for (const rawLine of String(rawDescription || "").split(/\r?\n/)) {
    const ln = rawLine.trim();
    if (!ln) continue;
    if (/^>\s*来自飞书会话/.test(ln)) {
      sourceLines.push(ln.replace(/^>\s*/, "").trim());
      continue;
    }
    const stripped = ln.replace(/^#+\s*/, "").trim();
    const lnNorm = stripped.replace(/[。！!？?]+$/, "");
    const lnNoEllipsis = stripped.replace(/(?:\.{3}|…)+$/, "").replace(/[。！!？?]+$/, "");
    if ((titleNorm && lnNorm === titleNorm) || (titlePrefix && lnNoEllipsis === titlePrefix)) continue;
    bodyLines.push(stripped);
  }
  let body = bodyLines.join("\n").trim();
  const matchPrefix = titlePrefix && body.startsWith(titlePrefix)
    ? titlePrefix
    : titleNorm && body.startsWith(titleNorm)
      ? titleNorm
      : "";
  if (matchPrefix) {
    const rest = body.slice(matchPrefix.length).replace(/^[。，,：:；;\s]+/, "").trim();
    if (rest) body = rest;
  }
  return {
    body,
    sourceNote: sourceLines.join(" · "),
  };
}

function extractCleanVerifyHint(rawDescription, rawTitle) {
  const titleNorm = String(rawTitle || "").trim().replace(/[。！!？?]+$/, "");
  const lines = String(rawDescription || "")
    .split(/\r?\n/)
    .map((ln) => ln.trim())
    .filter(Boolean)
    .filter((ln) => !/^>\s*来自飞书会话/.test(ln))
    .filter((ln) => !/^(?:执行人?|负责人|开发人?|指派给?|复核人?|审核人?|审查人?|评审人?|签收人?|验收人?)\s*[:：]/.test(ln))
    .filter((ln) => !/^(?:请|由|让|交给|麻烦).*(?:执行|开发|处理).*(?:复核|评审|审核|签收)/.test(ln))
    .map((ln) => ln.replace(/^#+\s*/, "").trim())
    .filter((ln) => {
      if (!ln) return false;
      const lnNorm = ln.replace(/[。！!？?]+$/, "");
      return !titleNorm || lnNorm !== titleNorm;
    });

  let joined = lines.join(" ").replace(/\s+/g, " ").trim();
  if (titleNorm && joined.startsWith(titleNorm)) {
    const rest = joined.slice(titleNorm.length).replace(/^[。，,：:；;\s]+/, "").trim();
    if (rest) joined = rest;
  }
  if (!joined) return "";
  // Prefer concrete actionable verification steps over generic feature summary sentences.
  const sentences = joined
    .split(/(?<=[。！？!?；;])\s*/)
    .map((s) => s.trim())
    .filter(Boolean);
  const actionableMatch = sentences.find((s) =>
    /(?:答完|退出|再进|重新进入|再次进入|点击|输入|提交|刷新|重启|步骤|预期|应.*(?:继续|保留|返回|显示|解锁|拦截)|不重复|保留.*(?:进度|错题|状态|数据)|验收标准|验收条件|验收要求)/.test(s),
  );
  const generalVerifyMatch = sentences.find((s) =>
    /(?:验收|验证|校验|检查|确认)/.test(s),
  );
  return compactSummaryText(actionableMatch || generalVerifyMatch || joined, 140);
}

function buildBusinessDigest(item) {
  const currentArts = Array.isArray(item?.artifacts) ? item.artifacts : [];
  const labels = disambiguateArtifactLabels(currentArts).map((x) => x.displayLabel).filter(Boolean);
  let whatDone = compactSummaryText(item?.evidenceSummary || item?.artifact?.diff?.summary || "", 150);
  if (item?.artifactsIncomplete) {
    const missingPaths = Array.isArray(item?.unretrievableArtifacts)
      ? item.unretrievableArtifacts.filter(Boolean)
      : [];
    if (
      !whatDone ||
      /可按精确提交通过 Git 获取|验证证据齐全/.test(whatDone)
    ) {
      if (missingPaths.length > 0) {
        const preview = missingPaths.slice(0, 4).join("、");
        whatDone = `共享分支或文件不可用，缺少 ${missingPaths.length} 份文件（${preview}${missingPaths.length > 4 ? " 等" : ""}），请重新上传或推送后交付`;
      } else {
        whatDone = "交付文件不完整或共享分支已不可用，暂不能复核或签收，请先补齐文件后重新交付";
      }
    }
  }
  if (!whatDone && labels.length > 0) {
    const previewNames = labels.slice(0, 3).join("、");
    whatDone = `已生成 ${labels.length} 份交付文件（${previewNames}${labels.length > 3 ? " 等" : ""}）`;
  }
  let howToVerify = compactSummaryText(item?.acceptanceCriteria || "", 150);
  if (!howToVerify && item?.description) {
    howToVerify = extractCleanVerifyHint(item.description, item.title);
  }
  return { whatDone, howToVerify };
}

function ArtifactPreviewBlock({ item }) {
  const art = item?.artifact;
  const versions = Array.isArray(item?.versions) ? item.versions : [];
  const downloadableVersions = versions.filter((v) =>
    Array.isArray(v.artifacts) && v.artifacts.some((a) => a && a.downloadUrl),
  );
  if (!art && downloadableVersions.length === 0) return null;

  const currentArts = Array.isArray(item?.artifacts) ? item.artifacts : [];
  const currentLabels = disambiguateArtifactLabels(currentArts);
  const primaryLabel =
    (currentLabels[0]?.displayLabel && currentArts[0]?.path === art?.path ? currentLabels[0].displayLabel : "") ||
    art?.fileName ||
    art?.path ||
    "技术预览";

  return (
    <div className="home-work-artifact" data-artifact-version={item.versionLabel || ""}>
      {art?.diff?.summary ? (
        <div className="home-work-diff" data-artifact-diff="true">
          <strong>变化：</strong>
          <span>{art.diff.summary}</span>
        </div>
      ) : null}
      {art?.isTable && art.table ? (
        <div className="home-work-table-wrap">
          <div className="home-work-table-head">
            <span>{art.fileName || art.path}</span>
            <span>
              {item.versionLabel ? `${item.versionLabel} · ` : ""}
              共 {art.table.totalRows} 笔
              {art.table.truncated ? "（仅展示前部分，请下载原件核对全部）" : ""}
            </span>
          </div>
          <table className="home-work-table" aria-label={`${art.fileName || "结果"}预览`}>
            <thead>
              <tr>
                {(art.table.headers || []).map((h, idx) => (
                  <th key={idx}>{h}</th>
                ))}
              </tr>
            </thead>
            <tbody>
              {(art.table.rows || []).map((row, rIdx) => (
                <tr key={rIdx}>
                  {row.map((cell, cIdx) => (
                    <td key={cIdx}>{cell}</td>
                  ))}
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      ) : art?.previewText ? (
        <details className="home-work-code-details" data-code-preview="collapsed">
          <summary>查看代码与技术预览（{primaryLabel}）</summary>
          <pre className="home-work-preview-text">{art.previewText}</pre>
        </details>
      ) : null}
      {downloadableVersions.length > 0 ? (() => {
        const currentVers = downloadableVersions.filter((v) => v.isCurrent);
        const primaryVers = currentVers.length > 0 ? currentVers : [downloadableVersions[downloadableVersions.length - 1]];
        const primarySet = new Set(primaryVers);
        const historyVers = downloadableVersions.filter((v) => !primarySet.has(v));
        const renderVersionLinks = (ver) => {
          const dlArts = (ver.artifacts || []).filter((a) => a && a.downloadUrl);
          const resolved = disambiguateArtifactLabels(dlArts);
          return dlArts.map((a, idx) => {
            const label = resolved[idx]?.displayLabel || a.fileName || a.path || "";
            const dlName = resolved[idx]?.downloadName || a.fileName || `${ver.versionLabel}-${idx}`;
            return (
              <a
                key={`${ver.candidateId}-${idx}`}
                href={a.downloadUrl}
                download={dlName}
                className={`home-work-download-link${ver.returned ? " is-returned" : ""}${ver.isCurrent ? " is-current" : ""}`}
                data-download-version={ver.versionLabel}
                data-download-file={label}
              >
                下载 {ver.versionLabel} {label ? `(${label})` : ""}
                {ver.returned ? " · 已退回" : ver.accepted ? " · 已签收" : ""}
              </a>
            );
          });
        };
        const historyFileCount = historyVers.reduce(
          (sum, v) => sum + (v.artifacts || []).filter((a) => a && a.downloadUrl).length,
          0,
        );
        return (
          <div className="home-work-downloads" aria-label="下载版本原件">
            {primaryVers.map(renderVersionLinks)}
            {historyVers.length > 0 ? (
              <details className="home-work-history-downloads">
                <summary>
                  查看历史版本附件（{historyVers.map((v) => v.versionLabel).join("、")}，共 {historyFileCount} 份）
                </summary>
                <div className="home-work-downloads is-history">
                  {historyVers.map(renderVersionLinks)}
                </div>
              </details>
            ) : null}
          </div>
        );
      })() : null}
    </div>
  );
}

function HomeWorkCard({
  item,
  expanded,
  busyKey,
  errorMsg,
  noteValue,
  onNoteChange,
  deviceChoice,
  onDeviceChoiceChange,
  onOpenView,
  onAcceptTakeover,
  onApproveReview,
  onReturnRework,
  onAcceptDelivery,
}) {
  const actions = Array.isArray(item.allowedActions) ? item.allowedActions : [];
  const canTakeover = item.forMe && actions.includes("accept_takeover");
  const canReview = item.forMe && actions.includes("approve_review");
  const canReturn = item.forMe && actions.includes("return_rework");
  const canAccept = item.forMe && actions.includes("accept_delivery");
  const trimmedNote = String(noteValue || "").trim();
  const isBusy = busyKey === item.topicId;

  const execLine = formatExecutionTargetLine(item);
  let formattedHeadline = formatInboxHeadline(item);
  const rawTitle = String(item.title || "").trim();
  if (canTakeover && rawTitle && formattedHeadline && formattedHeadline.includes(rawTitle)) {
    formattedHeadline = `${item.requestedBy || "同事"}请你接手`;
  }
  // Line 1 always anchors the concrete task title so signoff/review/bystander cards never blur together.
  const line1 = rawTitle || formattedHeadline || `${inboxCatLabels[item.category] || "协作"}`;
  const showHeadlineInLine2 = Boolean(formattedHeadline && rawTitle && formattedHeadline !== rawTitle);
  const metaParts = [
    showHeadlineInLine2 ? formattedHeadline : "",
    item.projectName,
    item.issueKey,
    execLine,
    item.versionLabel,
  ].filter(Boolean);
  const eligibleDevices = Array.isArray(item.executionTarget?.eligibleDevices)
    ? item.executionTarget.eligibleDevices
    : [];
  const showDevicePicker = canTakeover && eligibleDevices.length > 1;
  const selectedDeviceId = deviceChoice || (eligibleDevices.length === 1 ? eligibleDevices[0].id : "");

  // Line 2: concise action/status headline + project, issueKey, device/repo/branch or version.
  const line2 = metaParts.join(" · ");
  const isArtifactsIncomplete = Boolean(item.artifactsIncomplete);
  const isDeliveryCard = canReview || canAccept || isArtifactsIncomplete || item.state === "completed";
  const digest = isDeliveryCard ? buildBusinessDigest(item) : { whatDone: "", howToVerify: "" };
  const takeoverDesc = canTakeover && item.description ? splitTakeoverDescription(item.description, item.title) : null;
  const pendingLate = Array.isArray(item.pendingLateFeedback) ? item.pendingLateFeedback : [];
  const hasPendingLate = Number(item.lateFeedbackCount || 0) > 0 && item.state !== "completed";

  const openDetail = () => {
    if (typeof onOpenView !== "function") return;
    onOpenView("collab", {
      topicId: item.topicId,
      projectId: item.projectId || "",
      focus: item.focus || "",
    });
  };

  return (
    <article
      className={`home-work-card${item.forMe ? " is-for-me" : ""}${item.state === "completed" ? " is-completed" : ""}`}
      data-topic-id={item.topicId}
      data-issue-key={item.issueKey || ""}
      data-work-state={item.state || item.category || ""}
      data-for-me={item.forMe ? "true" : "false"}
    >
      <div className="home-work-card-head">
        <div className="home-work-card-lines">
          <div className="home-work-line1">
            <span className={`home-work-badge state-${item.state || item.category || "default"}`}>
              {item.stateLabel || inboxCatLabels[item.category] || "协作"}
            </span>
            <strong className="home-work-title">{line1}</strong>
          </div>
          {line2 ? <div className="home-work-line2">{line2}</div> : null}
        </div>
        {typeof onOpenView === "function" ? (
          <button
            type="button"
            className="home-work-link-btn"
            onClick={openDetail}
          >
            详情
          </button>
        ) : null}
      </div>

      {canTakeover && takeoverDesc && (takeoverDesc.body || takeoverDesc.sourceNote) ? (
        <>
          {takeoverDesc.body ? <div className="home-work-desc">{takeoverDesc.body}</div> : null}
          {takeoverDesc.sourceNote ? (
            <details className="home-work-source-details">
              <summary>查看消息来源</summary>
              <div className="home-work-source-note">{takeoverDesc.sourceNote}</div>
            </details>
          ) : null}
        </>
      ) : null}

      {canTakeover && item.executionTarget?.authBoundaryNote ? (
        <div className="home-work-boundary">{item.executionTarget.authBoundaryNote}</div>
      ) : null}

      {isDeliveryCard && (digest.whatDone || digest.howToVerify) ? (
        <div className="home-work-digest" data-business-digest="true">
          {digest.whatDone ? (
            <div className="home-work-digest-row">
              <span className="home-work-digest-label">做了什么</span>
              <span className="home-work-digest-text">{digest.whatDone}</span>
            </div>
          ) : null}
          {digest.howToVerify ? (
            <div className="home-work-digest-row">
              <span className="home-work-digest-label">如何验证</span>
              <span className="home-work-digest-text">{digest.howToVerify}</span>
            </div>
          ) : null}
        </div>
      ) : null}

      {hasPendingLate ? (
        <div className="home-work-late-notice" data-late-feedback-notice="true">
          <strong>
            有 {item.lateFeedbackCount} 条新一轮开始后的补充意见尚未纳入本轮交付
          </strong>
          {pendingLate.length > 0 ? (
            <ul className="home-work-late-list">
              {pendingLate.map((lf, idx) => (
                <li key={lf.entryId || idx}>
                  {lf.authorName ? <strong>{lf.authorName}：</strong> : null}
                  {lf.body || lf.summary}
                </li>
              ))}
            </ul>
          ) : (
            <div>请确认是否纳入下一轮修改，或明确选择忽略后再签收。</div>
          )}
        </div>
      ) : null}

      {showDevicePicker ? (
        <div className="home-work-device-row">
          <label htmlFor={`home-dev-${item.topicId}`}>执行电脑</label>
          <select
            id={`home-dev-${item.topicId}`}
            value={selectedDeviceId}
            onChange={(e) => onDeviceChoiceChange(item.topicId, e.target.value)}
            disabled={isBusy}
          >
            <option value="">请选择执行电脑…</option>
            {eligibleDevices.map((d) => (
              <option key={d.id} value={d.id}>
                {d.name || d.id}
                {d.tools?.length ? ` · ${d.tools.join("/")}` : ""}
              </option>
            ))}
          </select>
        </div>
      ) : null}

      {(canReview || canReturn) ? (
        <div className="home-work-comment-box">
          <input
            type="text"
            className="home-work-comment-input"
            aria-label={`修改或复核意见 · ${item.title}`}
            placeholder={
              canReview
                ? "如有修改要求请直接写在这里（留空可直接点「复核通过」）"
                : "如需继续修改请直接写在这里"
            }
            value={noteValue || ""}
            disabled={isBusy}
            onChange={(e) => onNoteChange(item.topicId, e.target.value)}
          />
        </div>
      ) : null}

      {errorMsg ? (
        <div className="home-work-error" role="alert">
          {errorMsg}
        </div>
      ) : null}

      <div className="home-work-actions">
        {canTakeover && typeof onAcceptTakeover === "function" ? (
          <button
            type="button"
            className="home-work-btn-primary"
            data-home-action="accept_takeover"
            disabled={isBusy || (showDevicePicker && !selectedDeviceId)}
            onClick={() => onAcceptTakeover(item, selectedDeviceId)}
          >
            {isBusy ? "正在接手…" : "接手并开始"}
          </button>
        ) : null}

        {isArtifactsIncomplete && canReturn && !canReview && !canAccept && typeof onReturnRework === "function" ? (
          <button
            type="button"
            className="home-work-btn-primary"
            data-home-action="return_rework"
            disabled={isBusy}
            onClick={() => {
              const missingPaths = Array.isArray(item.unretrievableArtifacts)
                ? item.unretrievableArtifacts.filter(Boolean)
                : [];
              const verPrefix = item.versionLabel ? `${item.versionLabel} ` : "";
              const defaultNote = missingPaths.length > 0
                ? `${verPrefix}交付文件不完整（缺失：${missingPaths.slice(0, 6).join("、")}${missingPaths.length > 6 ? ` 等 ${missingPaths.length} 项` : ""}），请先推送完整提交或补齐缺失文件后重新交付`
                : `${verPrefix}交付文件不完整，请先推送完整提交或补齐缺失文件后重新交付`;
              onReturnRework(item, trimmedNote || defaultNote);
            }}
          >
            {isBusy ? "正在退回…" : "退回补齐"}
          </button>
        ) : null}

        {canReview && typeof onApproveReview === "function" && typeof onReturnRework === "function" ? (
          <>
            <button
              key="approve_review"
              type="button"
              className={trimmedNote ? "home-work-btn-secondary" : "home-work-btn-primary"}
              data-home-action="approve_review"
              disabled={isBusy}
              onClick={() => onApproveReview(item, trimmedNote)}
            >
              {isBusy && !trimmedNote ? "正在提交…" : "复核通过"}
            </button>
            <button
              key="return_rework"
              type="button"
              className={trimmedNote ? "home-work-btn-primary" : "home-work-btn-secondary"}
              data-home-action="return_rework"
              disabled={isBusy || !trimmedNote}
              onClick={() => onReturnRework(item, trimmedNote)}
            >
              {isBusy && trimmedNote ? "正在退回…" : "退回重做"}
            </button>
          </>
        ) : null}

        {canAccept && typeof onAcceptDelivery === "function" ? (
          hasPendingLate ? (
            <>
              {canReturn && typeof onReturnRework === "function" ? (
                <button
                  type="button"
                  className="home-work-btn-primary"
                  data-home-action="return_rework"
                  disabled={isBusy}
                  onClick={() =>
                    onReturnRework(item, trimmedNote || "请将待处理补充意见一并纳入下一轮修改")
                  }
                >
                  {isBusy ? "正在提交…" : "纳入下一轮修改"}
                </button>
              ) : null}
              <button
                type="button"
                className="home-work-btn-secondary"
                data-home-action="accept_delivery"
                data-ignore-late="true"
                disabled={isBusy}
                onClick={() => onAcceptDelivery(item, { ignorePendingLateFeedback: true })}
              >
                {isBusy ? "正在签收…" : "忽略补充意见并签收"}
              </button>
            </>
          ) : (
            <>
              <button
                type="button"
                className="home-work-btn-primary"
                data-home-action="accept_delivery"
                disabled={isBusy}
                onClick={() => onAcceptDelivery(item)}
              >
                {isBusy ? "正在签收…" : (item.primaryAction || `签收 ${item.versionLabel || ""}`.trim())}
              </button>
              {canReturn && typeof onReturnRework === "function" ? (
                <button
                  type="button"
                  className="home-work-btn-secondary"
                  data-home-action="return_rework"
                  disabled={isBusy || !trimmedNote}
                  onClick={() => onReturnRework(item, trimmedNote)}
                >
                  退回重做
                </button>
              ) : null}
            </>
          )
        ) : null}

        {!canTakeover && !canReview && !canAccept && !(isArtifactsIncomplete && canReturn && typeof onReturnRework === "function") && item.forMe && typeof onOpenView === "function" ? (
          <button
            type="button"
            className="home-work-btn-primary"
            onClick={openDetail}
          >
            {item.primaryAction || "去处理"}
          </button>
        ) : null}
      </div>

      {expanded || canReview || canAccept || item.state === "completed" || item.versions?.length > 0 ? (
        <ArtifactPreviewBlock item={item} />
      ) : null}
    </article>
  );
}

export default function HomeWelcome({
  onOpenView,
  onStartTask,
  hasProjects = true,
  onCreateProject,
  collabInbox,
  workspaceSessions = [],
  onNotifyWorkspaceSession,
  collabActionBusy = "",
  collabActionErrors = {},
  onAcceptTakeover,
  onApproveReview,
  onReturnRework,
  onAcceptDelivery,
}) {
  const [notesByTopic, setNotesByTopic] = useState({});
  const [deviceByTopic, setDeviceByTopic] = useState({});

  const needs = Array.isArray(collabInbox?.needsAction) ? collabInbox.needsAction : [];
  const running = Array.isArray(collabInbox?.running) ? collabInbox.running : [];
  const completed = Array.isArray(collabInbox?.completed) ? collabInbox.completed : [];
  const summary = collabInbox?.summary || {};
  const countOf = (k, cat) => Number(summary[k] ?? needs.filter((x) => x.category === cat).length);
  const inboxPills = [
    ["takeover_requested", "待接手", countOf("takeoverRequested", "takeover_requested")],
    ["waiting_review", "待复核", countOf("waitingReview", "waiting_review")],
    ["ready_for_acceptance", "待签收", countOf("readyForAcceptance", "ready_for_acceptance")],
    ["needs_reply", "待答复", countOf("needsReply", "needs_reply")],
    ["stop_unconfirmed", "待确认停止", countOf("stopUnconfirmed", "stop_unconfirmed")],
    ["executor_offline", "可换机", countOf("executorOffline", "executor_offline")],
    ["needs_reverify", "待复验", countOf("needsReverify", "needs_reverify")],
    ["failed", "处理失败", countOf("failed", "failed")],
  ].filter(([, , n]) => n > 0);
  const mineNeeds = needs.filter((x) => x.forMe);
  const teamNeeds = needs.filter((x) => !x.forMe);
  const hasAnyWork = needs.length > 0 || running.length > 0 || completed.length > 0;

  const setNote = (topicId, val) =>
    setNotesByTopic((prev) => ({ ...prev, [topicId]: val }));
  const setDevice = (topicId, val) =>
    setDeviceByTopic((prev) => ({ ...prev, [topicId]: val }));

  const handleReturn = async (item, note) => {
    if (typeof onReturnRework !== "function") return;
    const ok = await onReturnRework(item, note);
    if (ok !== false) {
      setNotesByTopic((prev) => ({ ...prev, [item.topicId]: "" }));
    }
  };
  const handleApprove = async (item, note) => {
    if (typeof onApproveReview !== "function") return;
    const ok = await onApproveReview(item, note);
    if (ok !== false) {
      setNotesByTopic((prev) => ({ ...prev, [item.topicId]: "" }));
    }
  };

  return (
    <div className="welcome home-welcome">
      <div className={`home-welcome-lockup${hasAnyWork ? " is-compact" : ""}`}>
        <HomeLogo />
        <div className="home-welcome-copy">
          <h1 className="home-welcome-title">
            <span className="home-welcome-title-ink">Webuddy</span>
            <span className="home-welcome-title-light" aria-hidden="true">Webuddy</span>
            <TitleSweep />
          </h1>
          {!hasAnyWork ? (
            <p className="home-welcome-subtitle">
              <span className="sr-only">{subtitle}</span>
              <span className="home-welcome-typewriter" aria-hidden="true">
                <span className="home-welcome-subtitle-text">{subtitle}</span>
                <span className="home-welcome-caret" />
              </span>
            </p>
          ) : null}
        </div>
      </div>

      {!hasProjects && typeof onCreateProject === "function" ? (
        <div
          className="home-zero-project-banner"
          role="status"
          style={{
            marginTop: 18,
            padding: "12px 16px",
            borderRadius: 12,
            border: "1px solid var(--accent, #684ce9)",
            background: "var(--surface, #fff)",
            color: "var(--text, #191c1f)",
            display: "flex",
            alignItems: "center",
            justifyContent: "space-between",
            gap: 12,
            flexWrap: "wrap",
            width: "100%",
            maxWidth: 720,
          }}
        >
          <div style={{ fontSize: 13, lineHeight: 1.5 }}>
            <strong>还没有接入项目</strong>
            <div style={{ color: "var(--muted, #5f6368)", fontSize: 12.5 }}>
              先新建项目并连接 GitHub 仓库或上传代码包，即可马上使用知识库、代码审查与功能验证。
            </div>
          </div>
          <button
            type="button"
            onClick={onCreateProject}
            style={{
              padding: "7px 14px",
              borderRadius: 8,
              border: "none",
              background: "var(--accent, #684ce9)",
              color: "var(--on-accent, #fff)",
              fontSize: 12.5,
              fontWeight: 600,
              cursor: "pointer",
            }}
          >
            ⚡ 新建 / 导入项目 →
          </button>
        </div>
      ) : null}

      {hasAnyWork ? (
        <section className="home-collab-inbox" aria-label="需要我处理">
          <div className="home-collab-inbox-header">
            <div className="home-collab-inbox-title-row">
              <strong>{mineNeeds.length > 0 ? "需要我处理" : "团队协作进展"}</strong>
              {inboxPills.map(([cat, label, n]) => (
                <span key={cat} data-inbox-pill={cat} className={`home-inbox-pill cat-${cat}`}>
                  {label} {n}
                </span>
              ))}
            </div>
            {typeof onOpenView === "function" ? (
              <button
                type="button"
                className="home-collab-view-all"
                onClick={() => onOpenView("collab")}
              >
                查看全部 →
              </button>
            ) : null}
          </div>

          {mineNeeds.length > 0 ? (
            <div className="home-collab-group" data-inbox-group="mine">
              {mineNeeds.length > 1 ? (
                <div className="home-collab-group-label">等我处理（{mineNeeds.length}）</div>
              ) : null}
              <div className="home-collab-card-list">
                {mineNeeds.slice(0, 6).map((item) => (
                  <HomeWorkCard
                    key={item.topicId}
                    item={item}
                    expanded={mineNeeds.length === 1 || item.state === "waiting_review" || item.state === "waiting_signoff"}
                    busyKey={collabActionBusy}
                    errorMsg={collabActionErrors[item.topicId] || ""}
                    noteValue={notesByTopic[item.topicId] || ""}
                    onNoteChange={setNote}
                    deviceChoice={deviceByTopic[item.topicId] || ""}
                    onDeviceChoiceChange={setDevice}
                    onOpenView={onOpenView}
                    onAcceptTakeover={onAcceptTakeover}
                    onApproveReview={handleApprove}
                    onReturnRework={handleReturn}
                    onAcceptDelivery={onAcceptDelivery}
                  />
                ))}
              </div>
            </div>
          ) : null}

          {running.length > 0 ? (
            <div className="home-collab-group" data-inbox-group="running">
              <div className="home-collab-group-label">进行中（{running.length}）</div>
              <div className="home-collab-card-list">
                {running.slice(0, 5).map((item) => (
                  <HomeWorkCard
                    key={item.topicId}
                    item={item}
                    expanded={false}
                    busyKey={collabActionBusy}
                    errorMsg={collabActionErrors[item.topicId] || ""}
                    noteValue={notesByTopic[item.topicId] || ""}
                    onNoteChange={setNote}
                    deviceChoice={deviceByTopic[item.topicId] || ""}
                    onDeviceChoiceChange={setDevice}
                    onOpenView={onOpenView}
                    onAcceptTakeover={onAcceptTakeover}
                    onApproveReview={handleApprove}
                    onReturnRework={handleReturn}
                    onAcceptDelivery={onAcceptDelivery}
                  />
                ))}
              </div>
            </div>
          ) : null}

          {teamNeeds.length > 0 ? (
            <div className="home-collab-group" data-inbox-group="team">
              <div className="home-collab-group-label">等待同事处理（{teamNeeds.length}）</div>
              <div className="home-collab-card-list">
                {teamNeeds.slice(0, 5).map((item) => (
                  <HomeWorkCard
                    key={item.topicId}
                    item={item}
                    expanded={false}
                    busyKey={collabActionBusy}
                    errorMsg={collabActionErrors[item.topicId] || ""}
                    noteValue={notesByTopic[item.topicId] || ""}
                    onNoteChange={setNote}
                    deviceChoice={deviceByTopic[item.topicId] || ""}
                    onDeviceChoiceChange={setDevice}
                    onOpenView={onOpenView}
                    onAcceptTakeover={onAcceptTakeover}
                    onApproveReview={handleApprove}
                    onReturnRework={handleReturn}
                    onAcceptDelivery={onAcceptDelivery}
                  />
                ))}
              </div>
            </div>
          ) : null}

          {completed.length > 0 ? (
            <div className="home-collab-group" data-inbox-group="completed">
              <div className="home-collab-group-label">近期已完成（{completed.length}）</div>
              <div className="home-collab-card-list">
                {completed.slice(0, 5).map((item) => (
                  <HomeWorkCard
                    key={item.topicId}
                    item={item}
                    expanded={completed.length === 1 && mineNeeds.length === 0}
                    busyKey={collabActionBusy}
                    errorMsg={collabActionErrors[item.topicId] || ""}
                    noteValue={notesByTopic[item.topicId] || ""}
                    onNoteChange={setNote}
                    deviceChoice={deviceByTopic[item.topicId] || ""}
                    onDeviceChoiceChange={setDevice}
                    onOpenView={onOpenView}
                    onAcceptTakeover={onAcceptTakeover}
                    onApproveReview={handleApprove}
                    onReturnRework={handleReturn}
                    onAcceptDelivery={onAcceptDelivery}
                  />
                ))}
              </div>
            </div>
          ) : null}
        </section>
      ) : null}

      {Array.isArray(workspaceSessions) && workspaceSessions.length > 0 ? (
        <section className="home-collab-inbox" aria-label="跨设备会话与工作区" data-workspace-sync-section="true">
          <div className="home-collab-inbox-header">
            <div className="home-collab-inbox-title-row">
              <strong>跨设备会话与工作区</strong>
              <span className="home-inbox-pill">{workspaceSessions.length}</span>
            </div>
          </div>
          <div className="home-collab-card-list">
            {workspaceSessions.slice(0, 4).map((ws) => {
              const osLabel =
                ws.deviceOs === "darwin" ? "macOS" : ws.deviceOs === "windows" ? "Windows" : ws.deviceOs || "";
              const shaShort = ws.headSha ? String(ws.headSha).slice(0, 8) : "";
              const meta = [
                ws.deviceName ? `${ws.deviceName}${osLabel ? ` (${osLabel})` : ""}` : osLabel,
                ws.projectName,
                ws.repoName,
                ws.branch,
                shaShort,
                ws.dirtySummary,
              ]
                .filter(Boolean)
                .join(" · ");
              const notifyBusy = collabActionBusy === `ws:${ws.id}`;
              const notifyErr = collabActionErrors[`ws:${ws.id}`] || "";
              return (
                <article key={ws.id} className="home-work-card" data-workspace-sync-id={ws.id}>
                  <div className="home-work-card-head">
                    <div className="home-work-card-lines">
                      <div className="home-work-line1">
                        <span className="home-work-badge state-running">
                          {ws.keyWork ? "关键工作" : "已同步"}
                        </span>
                        <strong className="home-work-title">{ws.title || ws.repoName || "工作区会话"}</strong>
                      </div>
                      {meta ? <div className="home-work-line2">{meta}</div> : null}
                    </div>
                    {ws.projectId && typeof onNotifyWorkspaceSession === "function" ? (
                      <button
                        type="button"
                        className="home-work-link-btn"
                        disabled={notifyBusy}
                        onClick={() => onNotifyWorkspaceSession(ws)}
                      >
                        {notifyBusy ? "发送中…" : "同步到飞书"}
                      </button>
                    ) : null}
                  </div>
                  {ws.summary ? <div className="home-work-desc">{ws.summary}</div> : null}
                  {notifyErr ? (
                    <div className="home-work-error" role="alert">
                      {notifyErr}
                    </div>
                  ) : null}
                </article>
              );
            })}
          </div>
        </section>
      ) : null}

      {typeof onOpenView === "function" ? (
        <div
          className={`home-quick-entries${hasAnyWork ? " is-secondary" : ""}`}
          role="region"
          aria-label="核心工作入口"
        >
          {quickEntries.map((item) => {
            const handleClick = () => {
              if (item.view === "start-task") {
                if (typeof onStartTask === "function") onStartTask();
                return;
              }
              onOpenView(item.view);
            };
            return (
              <button
                key={item.view}
                type="button"
                className={`home-quick-card${item.primary ? " is-primary" : ""}`}
                onClick={handleClick}
              >
                <div className="home-quick-card-head">
                  <span className="home-quick-card-icon">
                    <EntryIcon name={item.icon} />
                  </span>
                  <span className="home-quick-card-title">{item.title}</span>
                </div>
                {!hasAnyWork ? <p className="home-quick-card-desc">{item.desc}</p> : null}
                <span className="home-quick-card-cta">{item.cta}</span>
              </button>
            );
          })}
        </div>
      ) : null}
    </div>
  );
}
