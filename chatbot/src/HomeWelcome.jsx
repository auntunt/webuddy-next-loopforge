import React, { useId } from "react";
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
  ready_for_acceptance: "待验收",
  takeover_requested: "待接手",
  stop_unconfirmed: "待确认停止",
  executor_offline: "可换机",
  failed: "处理失败",
  needs_reverify: "待复验",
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

export default function HomeWelcome({ onOpenView, onStartTask, hasProjects = true, onCreateProject, collabInbox }) {
  const needs = Array.isArray(collabInbox?.needsAction) ? collabInbox.needsAction : [];
  const summary = collabInbox?.summary || {};
  const countOf = (k, cat) => Number(summary[k] ?? needs.filter((x) => x.category === cat).length);
  const inboxPills = [
    ["needs_reply", "待答复", countOf("needsReply", "needs_reply")],
    ["ready_for_acceptance", "待验收", countOf("readyForAcceptance", "ready_for_acceptance")],
    ["takeover_requested", "待接手", countOf("takeoverRequested", "takeover_requested")],
    ["stop_unconfirmed", "待确认停止", countOf("stopUnconfirmed", "stop_unconfirmed")],
    ["executor_offline", "可换机", countOf("executorOffline", "executor_offline")],
    ["needs_reverify", "待复验", countOf("needsReverify", "needs_reverify")],
    ["failed", "处理失败", countOf("failed", "failed")],
  ].filter(([, , n]) => n > 0);
  const mineNeeds = needs.filter((x) => x.forMe);
  const teamNeeds = needs.filter((x) => !x.forMe);
  const openInboxItem = (item) => {
    if (typeof onOpenView !== "function") return;
    onOpenView("collab", {
      topicId: item.topicId,
      projectId: item.projectId || "",
      focus: item.focus || "",
    });
  };
  return (
    <div className="welcome home-welcome">
      <div className="home-welcome-lockup">
        <HomeLogo />
        <div className="home-welcome-copy">
          <h1 className="home-welcome-title">
            <span className="home-welcome-title-ink">Webuddy</span>
            <span className="home-welcome-title-light" aria-hidden="true">Webuddy</span>
            <TitleSweep />
          </h1>
          <p className="home-welcome-subtitle">
            <span className="sr-only">{subtitle}</span>
            <span className="home-welcome-typewriter" aria-hidden="true">
              <span className="home-welcome-subtitle-text">{subtitle}</span>
              <span className="home-welcome-caret" />
            </span>
          </p>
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
      {needs.length > 0 && typeof onOpenView === "function" ? (
        <section
          className="home-collab-inbox"
          aria-label="协作待办"
          style={{
            marginTop: 18,
            padding: "12px 14px",
            borderRadius: 12,
            border: "1px solid var(--line, var(--hui-border, #e2e8f0))",
            background: "var(--surface, var(--hui-surface, #fff))",
            color: "var(--text, var(--hui-text, #191c1f))",
            width: "100%",
            maxWidth: 720,
            boxSizing: "border-box",
          }}
        >
          <div style={{ display: "flex", alignItems: "center", justifyContent: "space-between", gap: 8, flexWrap: "wrap", marginBottom: 8 }}>
            <div style={{ display: "flex", alignItems: "center", gap: 6, flexWrap: "wrap" }}>
              <strong style={{ fontSize: 13.5 }}>协作待办</strong>
              {inboxPills.map(([cat, label, n]) => (
                <span
                  key={cat}
                  data-inbox-pill={cat}
                  style={{
                    fontSize: 11.5,
                    fontWeight: 600,
                    padding: "2px 8px",
                    borderRadius: 999,
                    border: "1px solid var(--line, #cbd5e1)",
                    background:
                      cat === "ready_for_acceptance"
                        ? "rgba(53, 156, 100, 0.12)"
                        : cat === "needs_reply" || cat === "stop_unconfirmed" || cat === "executor_offline"
                          ? "rgba(217, 155, 38, 0.14)"
                          : "color-mix(in srgb, var(--accent, #684ce9) 12%, transparent)",
                    color: "var(--text, #191c1f)",
                  }}
                >
                  {label} {n}
                </span>
              ))}
            </div>
            <button
              type="button"
              onClick={() => onOpenView("collab")}
              style={{ border: "none", background: "transparent", color: "var(--accent, #684ce9)", fontSize: 12, fontWeight: 600, cursor: "pointer", padding: 0 }}
            >
              查看全部 →
            </button>
          </div>
          {mineNeeds.length > 0 ? (
            <div style={{ marginBottom: teamNeeds.length > 0 ? 8 : 0 }}>
              <div style={{ fontSize: 11.5, fontWeight: 600, color: "var(--muted, #5f6368)", marginBottom: 4 }}>等我处理（{mineNeeds.length}）</div>
              <div style={{ display: "flex", flexDirection: "column", gap: 6 }}>
                {mineNeeds.slice(0, 5).map((item) => (
                  <button
                    key={item.topicId}
                    type="button"
                    onClick={() => openInboxItem(item)}
                    style={{
                      textAlign: "left",
                      padding: "8px 10px",
                      borderRadius: 8,
                      border: "1px solid var(--line, #e2e8f0)",
                      background: "var(--bg-subtle, rgba(148,163,184,0.06))",
                      color: "var(--text, #191c1f)",
                      cursor: "pointer",
                    }}
                  >
                    <div style={{ fontSize: 12.5, fontWeight: 600 }}>
                      {inboxCatLabels[item.category] || "待处理"} · {item.title}
                    </div>
                    <div style={{ fontSize: 12, color: "var(--text, #191c1f)", opacity: 0.88, marginTop: 2 }}>
                      {formatInboxHeadline(item)}
                    </div>
                    <div style={{ fontSize: 11, color: "var(--muted, #5f6368)", marginTop: 2 }}>
                      {[
                        item.projectName,
                        item.versionLabel,
                        item.acceptedBy ? `签收人：${item.acceptedBy}` : item.assigneeName ? `责任人：${item.assigneeName}` : "",
                      ].filter(Boolean).join(" · ")}
                    </div>
                  </button>
                ))}
              </div>
            </div>
          ) : null}
          {teamNeeds.length > 0 ? (
            <div>
              <div style={{ fontSize: 11.5, fontWeight: 600, color: "var(--muted, #5f6368)", marginBottom: 4 }}>团队可见（{teamNeeds.length}）· 同项目成员可协助</div>
              <div style={{ display: "flex", flexDirection: "column", gap: 6 }}>
                {teamNeeds.slice(0, 5).map((item) => (
                  <button
                    key={item.topicId}
                    type="button"
                    onClick={() => openInboxItem(item)}
                    style={{
                      textAlign: "left",
                      padding: "8px 10px",
                      borderRadius: 8,
                      border: "1px solid var(--line, #e2e8f0)",
                      background: "transparent",
                      color: "var(--text, #191c1f)",
                      cursor: "pointer",
                    }}
                  >
                    <div style={{ fontSize: 12.5, fontWeight: 600 }}>
                      {inboxCatLabels[item.category] || "待处理"} · {item.title}
                    </div>
                    <div style={{ fontSize: 12, color: "var(--text, #191c1f)", opacity: 0.88, marginTop: 2 }}>
                      {formatInboxHeadline(item)}
                    </div>
                    <div style={{ fontSize: 11, color: "var(--muted, #5f6368)", marginTop: 2 }}>
                      {[
                        item.projectName,
                        item.versionLabel,
                        item.acceptedBy ? `签收人：${item.acceptedBy}` : item.assigneeName ? `责任人：${item.assigneeName}` : "",
                      ].filter(Boolean).join(" · ")}
                    </div>
                  </button>
                ))}
              </div>
            </div>
          ) : null}
        </section>
      ) : null}
      {typeof onOpenView === "function" ? (
        <div
          className="home-quick-grid"
          style={{
            display: "grid",
            gridTemplateColumns: "repeat(auto-fit, minmax(min(280px, 100%), 1fr))",
            gap: 12,
            width: "100%",
            maxWidth: 720,
            marginTop: 18,
          }}
        >
          {quickEntries.map((item) => (
            <button
              key={item.view}
              type="button"
              data-home-entry={item.view}
              onClick={() => {
                if (!hasProjects && typeof onCreateProject === "function") {
                  onCreateProject(item.view);
                  return;
                }
                if (item.view === "start-task" && typeof onStartTask === "function") {
                  onStartTask();
                  return;
                }
                onOpenView(item.view);
              }}
              style={{
                textAlign: "left",
                padding: "14px 16px",
                borderRadius: 12,
                border: item.primary
                  ? "1.5px solid var(--accent, #684ce9)"
                  : "1px solid var(--line, var(--hui-border, #e2e8f0))",
                background: item.primary
                  ? "color-mix(in srgb, var(--accent, #684ce9) 6%, var(--surface, #fff))"
                  : "var(--surface, var(--hui-surface, #fff))",
                color: "var(--text, var(--hui-text, #191c1f))",
                cursor: "pointer",
                display: "flex",
                flexDirection: "column",
                gap: 6,
                transition: "border-color .15s ease, transform .15s ease",
              }}
            >
              <div style={{ fontSize: 15, fontWeight: 600, display: "flex", alignItems: "center", gap: 8 }}>
                <EntryIcon name={item.icon} />
                <span>{item.title}</span>
              </div>
              <div style={{ fontSize: 12.5, color: "var(--muted, #5f6368)", lineHeight: 1.5 }}>
                {item.desc}
              </div>
              <div style={{ fontSize: 12, fontWeight: 600, color: "var(--accent, #684ce9)", marginTop: "auto", paddingTop: 4 }}>
                {!hasProjects ? "先导入项目 →" : item.cta}
              </div>
            </button>
          ))}
        </div>
      ) : null}
    </div>
  );
}
