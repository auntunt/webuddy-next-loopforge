import React, { useId } from "react";
import HomeLogo from "./HomeLogo";
import "./home-welcome.css";

const subtitle = "让 AI 真正看懂存量系统，守住代码审查底线。";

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

const quickEntries = [
  {
    view: "start-task",
    primary: true,
    title: "⚡ 提需求 / 修 Bug",
    desc: "一句话描述需求或报错，AI 自动改代码、跑验证并交付 PR",
    cta: "立即开始 →",
  },
  {
    view: "knowledgebase",
    title: "了解项目",
    desc: "看业务架构、模块说明与源码定位（只读，不会改代码）",
    cta: "打开知识库 →",
  },
  {
    view: "codereview",
    title: "检查代码",
    desc: "一键查改动风险、人工签收通过或打回返工",
    cta: "进入代码审查 →",
  },
  {
    view: "autotest",
    title: "验证功能",
    desc: "用真机浏览器自动点一遍核心流程并核验截图",
    cta: "进入自动化测试 →",
  },
];

export default function HomeWelcome({ onOpenView, onStartTask, hasProjects = true, onCreateProject }) {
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
      {typeof onOpenView === "function" ? (
        <div
          className="home-quick-grid"
          style={{
            display: "grid",
            gridTemplateColumns: "repeat(auto-fit, minmax(280px, 1fr))",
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
              <div style={{ fontSize: 15, fontWeight: 600 }}>
                {item.title}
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
