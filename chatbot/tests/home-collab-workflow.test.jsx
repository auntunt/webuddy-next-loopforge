import React from "react";
import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { beforeEach, describe, expect, test, vi } from "vitest";

const { writeMock } = vi.hoisted(() => ({
  writeMock: vi.fn(),
}));

vi.mock("../src/api", async (original) => ({
  ...(await original()),
  write: writeMock,
}));

import { parseCollabHandoff } from "../src/collab-handoff-parser";
import HomeHandoffBar from "../src/HomeHandoffBar";
import HomeWelcome from "../src/HomeWelcome";

const sampleProjects = [
  {
    id: "proj-a",
    key: "EXP",
    name: "零售运营",
    defaultRepositoryId: "repo-exp",
    ownerId: 2,
    members: [
      { userId: 1, role: "member" },
      { userId: 2, role: "owner" },
      { userId: 3, role: "member" },
    ],
  },
  {
    id: "proj-b",
    key: "CHN",
    name: "渠道分析",
    defaultRepositoryId: "repo-chn",
    ownerId: 2,
    members: [{ userId: 2, role: "owner" }],
  },
];

const sampleUsers = [
  { id: 1, loginName: "ops_b", chineseName: "周悦" },
  { id: 2, loginName: "tech_a", chineseName: "林溪" },
  { id: 3, loginName: "fin_c", chineseName: "苏宁" },
];

describe("collab handoff parser (zero hardcoding)", () => {
  test("parses natural language request with arbitrary names, projects, and filenames", () => {
    const altProjects = [
      {
        id: "p-settle",
        key: "STL",
        name: "结算中心",
        defaultRepositoryId: "r-stl",
        ownerId: 20,
        members: [
          { userId: 10, role: "member" },
          { userId: 20, role: "owner" },
          { userId: 30, role: "member" },
        ],
      },
    ];
    const altUsers = [
      { id: 10, loginName: "wu", chineseName: "吴宁" },
      { id: 20, loginName: "chen", chineseName: "陈航" },
      { id: 30, loginName: "shen", chineseName: "沈青" },
    ];
    const fullText =
      "结算中心的月度清分表请陈航导出 settlement.csv，只保留已核验条目且维持原顺序，单列 id，沈青复核后由我签收，这里追加一段较长的业务背景说明以验证全文不会被截断为八十个字符。";
    const res = parseCollabHandoff({
      text: fullText,
      projects: altProjects,
      users: altUsers,
      currentUser: altUsers[0],
    });
    expect(res.isHandoff).toBe(true);
    expect(res.projectId).toBe("p-settle");
    expect(res.assigneeUserId).toBe(20);
    expect(res.reviewerUserId).toBe(30);
    expect(res.signerUserId).toBe(10);
    expect(res.description).toBe(fullText);
    expect(res.description.length).toBeGreaterThan(80);
  });

  test("does NOT turn ordinary chat mentioning a colleague into a work request", () => {
    const res1 = parseCollabHandoff({
      text: "林溪在吗？",
      projects: sampleProjects,
      users: sampleUsers,
      currentUser: sampleUsers[0],
    });
    expect(res1.isHandoff).toBe(false);

    const res2 = parseCollabHandoff({
      text: "帮我解释一下林溪上次发的那段 SQL 什么意思",
      projects: sampleProjects,
      users: sampleUsers,
      currentUser: sampleUsers[0],
    });
    expect(res2.isHandoff).toBe(false);
  });

  test("surfaces inline disambiguation when duplicate colleague names exist", () => {
    const dupUsers = [
      { id: 1, loginName: "ops_b", chineseName: "周悦" },
      { id: 2, loginName: "linxi_be", chineseName: "林溪" },
      { id: 4, loginName: "linxi_fe", chineseName: "林溪" },
      { id: 3, loginName: "fin_c", chineseName: "苏宁" },
    ];
    const dupProjects = [
      {
        ...sampleProjects[0],
        members: [
          { userId: 1, role: "member" },
          { userId: 2, role: "owner" },
          { userId: 4, role: "member" },
          { userId: 3, role: "member" },
        ],
      },
    ];
    const text = "零售运营的对账表请林溪处理，导出 result.csv，苏宁复核，我签收。";
    const res = parseCollabHandoff({
      text,
      projects: dupProjects,
      users: dupUsers,
      currentUser: dupUsers[0],
    });
    expect(res.isHandoff).toBe(true);
    expect(res.assigneeUserId).toBe(0);
    expect(res.ambiguities.assignee?.candidates).toHaveLength(2);
    expect(res.ambiguities.assignee?.prompt).toContain("林溪");
    expect(res.description).toBe(text);
  });

  test("parses natural phrasing with role titles and adverbial clauses without hardcoding", () => {
    const text1 =
      "在「零售运营」项目里让技术同事林溪按最新数据导出已核验订单，按原顺序输出 result.csv（单列 id），完成后由财务同事苏宁复核，最后由我签收。";
    const r1 = parseCollabHandoff({
      text: text1,
      projects: sampleProjects,
      users: sampleUsers,
      currentUser: sampleUsers[0],
    });
    expect(r1.isHandoff).toBe(true);
    expect(r1.projectId).toBe("proj-a");
    expect(r1.assigneeUserId).toBe(2);
    expect(r1.reviewerUserId).toBe(3);
    expect(r1.signerUserId).toBe(1);

    const altProjects = [
      {
        id: "p-pay",
        key: "PAY",
        name: "财务结算",
        defaultRepositoryId: "r-pay",
        ownerId: 12,
        members: [
          { userId: 11, role: "member" },
          { userId: 12, role: "owner" },
          { userId: 13, role: "member" },
        ],
      },
    ];
    const altUsers = [
      { id: 11, loginName: "zm", chineseName: "赵明" },
      { id: 12, loginName: "xy", chineseName: "许洋" },
      { id: 13, loginName: "gq", chineseName: "顾晴" },
    ];
    const text2 =
      "麻烦开发同学许洋把财务结算的 payout.csv 整理一下，只保留已核验订单，顾晴先帮我核对，最后我来签收";
    const r2 = parseCollabHandoff({
      text: text2,
      projects: altProjects,
      users: altUsers,
      currentUser: altUsers[0],
    });
    expect(r2.isHandoff).toBe(true);
    expect(r2.projectId).toBe("p-pay");
    expect(r2.assigneeUserId).toBe(12);
    expect(r2.reviewerUserId).toBe(13);
    expect(r2.signerUserId).toBe(11);

    // Exact natural phrasing from Blind Group 1 ("交给苏宁做一次复核", "最后由我来确认签收", locative intro)
    const text3 =
      "在零售运营项目里，麻烦林溪把已经核验过的订单按照原本的顺序导出到 result.csv，文件里只要保留 id 这一列就行；导完之后交给苏宁做一次复核，最后由我来确认签收。";
    const r3 = parseCollabHandoff({
      text: text3,
      projects: sampleProjects,
      users: sampleUsers,
      currentUser: sampleUsers[0],
    });
    expect(r3.isHandoff).toBe(true);
    expect(r3.projectId).toBe("proj-a");
    expect(r3.assigneeUserId).toBe(2);
    expect(r3.reviewerUserId).toBe(3);
    expect(r3.signerUserId).toBe(1);
    expect(r3.title).not.toContain("在零售运营项目里");
  });
});

describe("HomeHandoffBar inline submission", () => {
  beforeEach(() => {
    writeMock.mockReset();
  });

  test("submits directly in 1 click without second modal and preserves full body", async () => {
    writeMock.mockResolvedValueOnce({
      ok: true,
      issueId: "iss_1",
      issueKey: "EXP-1",
      topicId: "ct_1",
      takeoverRequestId: "to_1",
    });
    const onSubmitted = vi.fn();
    const text =
      "零售运营的对账表请林溪处理，只要已核验订单，按原顺序导出 result.csv，单列 id，苏宁复核，我签收。";
    render(
      <HomeHandoffBar
        text={text}
        projects={sampleProjects}
        users={sampleUsers}
        currentUser={sampleUsers[0]}
        onSubmitted={onSubmitted}
      />,
    );

    const submitBtn = screen.getByRole("button", { name: "发给林溪" });
    expect(submitBtn).not.toBeDisabled();
    await userEvent.click(submitBtn);

    await waitFor(() => expect(writeMock).toHaveBeenCalledTimes(1));
    const [url, body] = writeMock.mock.calls[0];
    expect(url).toBe("/api/collab/work-requests");
    expect(body.projectId).toBe("proj-a");
    expect(body.assigneeUserId).toBe(2);
    expect(body.reviewerUserId).toBe(3);
    expect(body.signerUserId).toBe(1);
    expect(body.description).toBe(text);
    expect(body.requestId).toMatch(/^wr_/);
    expect(onSubmitted).toHaveBeenCalledTimes(1);
  });

  test("resolves duplicate name inline without losing typed text", async () => {
    writeMock.mockResolvedValueOnce({ ok: true, issueId: "iss_2", topicId: "ct_2" });
    const dupUsers = [
      { id: 1, loginName: "ops_b", chineseName: "周悦" },
      { id: 2, loginName: "linxi_be", chineseName: "林溪" },
      { id: 4, loginName: "linxi_fe", chineseName: "林溪" },
      { id: 3, loginName: "fin_c", chineseName: "苏宁" },
    ];
    const dupProjects = [
      {
        ...sampleProjects[0],
        members: [
          { userId: 1, role: "member" },
          { userId: 2, role: "owner" },
          { userId: 4, role: "member" },
          { userId: 3, role: "member" },
        ],
      },
    ];
    render(
      <HomeHandoffBar
        text="零售运营的对账表请林溪处理，苏宁复核，我签收。"
        projects={dupProjects}
        users={dupUsers}
        currentUser={dupUsers[0]}
      />,
    );

    expect(screen.getByText(/有 2 位「林溪」/)).toBeInTheDocument();
    const sendBtn = screen.getByRole("button", { name: "发给同事" });
    expect(sendBtn).toBeDisabled();

    await userEvent.click(screen.getByRole("button", { name: /linxi_be/ }));
    const readyBtn = screen.getByRole("button", { name: "发给林溪" });
    expect(readyBtn).not.toBeDisabled();
    await userEvent.click(readyBtn);
    await waitFor(() => expect(writeMock).toHaveBeenCalledTimes(1));
    expect(writeMock.mock.calls[0][1].assigneeUserId).toBe(2);
  });
});

describe("HomeWelcome inline cards", () => {
  test("places 需要我处理 above dev-tool cards and enables 1-click 接手并开始", async () => {
    const onAcceptTakeover = vi.fn();
    const { container } = render(
      <HomeWelcome
        onOpenView={vi.fn()}
        onAcceptTakeover={onAcceptTakeover}
        collabInbox={{
          needsAction: [
            {
              topicId: "ct_1",
              projectId: "proj-a",
              projectName: "零售运营",
              issueKey: "EXP-1",
              title: "导出对账表",
              description: "只要已核验订单，导出 result.csv",
              category: "takeover_requested",
              state: "waiting_takeover",
              stateLabel: "等接手",
              headline: "周悦请你导出对账表",
              primaryAction: "接手并开始",
              forMe: true,
              allowedActions: ["accept_takeover"],
              executionTarget: {
                deviceId: "dev-a",
                deviceName: "林溪的电脑",
                repoName: "export-sample",
                branch: "main",
                deviceOnline: true,
                authBoundaryNote: "本任务退回后沿用本机，可暂停",
              },
            },
          ],
          running: [],
          completed: [],
          summary: { takeoverRequested: 1, totalNeedsAction: 1, mineCount: 1 },
        }}
      />,
    );

    const inboxEl = container.querySelector(".home-collab-inbox");
    const quickEl = container.querySelector(".home-quick-entries");
    expect(inboxEl).toBeTruthy();
    expect(quickEl).toBeTruthy();
    expect(inboxEl.compareDocumentPosition(quickEl) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();

    expect(screen.getByText(/林溪的电脑 · export-sample · main/)).toBeInTheDocument();
    expect(screen.getByText("本任务退回后沿用本机，可暂停")).toBeInTheDocument();

    await userEvent.click(screen.getByRole("button", { name: "接手并开始" }));
    expect(onAcceptTakeover).toHaveBeenCalledTimes(1);
    expect(onAcceptTakeover.mock.calls[0][0].topicId).toBe("ct_1");
  });

  test("renders full inline V1/V2 table, diff, persistent comment box, and non-blank-tab downloads", async () => {
    const onReturnRework = vi.fn(async () => true);
    const onApproveReview = vi.fn(async () => true);
    const baseItem = {
      topicId: "ct_1",
      projectId: "proj-a",
      projectName: "零售运营",
      issueKey: "EXP-1",
      title: "导出对账表",
      category: "waiting_review",
      state: "waiting_review",
      stateLabel: "待苏宁复核",
      versionLabel: "V1",
      candidateId: "dc_v1",
      headline: "V1 待你复核 · 6 笔",
      primaryAction: "复核通过",
      forMe: true,
      allowedActions: ["approve_review", "return_rework", "download"],
      artifact: {
        path: "result.csv",
        fileName: "result.csv",
        downloadUrl: "/api/collab/topics/ct_1/sources/src_v1/raw",
        isTable: true,
        table: {
          headers: ["id"],
          rows: [["DD2019"], ["DD2008"], ["DD2031"], ["DD2042"], ["DD2026"], ["DD2067"]],
          totalRows: 6,
          truncated: false,
        },
      },
      versions: [
        {
          candidateId: "dc_v1",
          versionLabel: "V1",
          isCurrent: true,
          returned: false,
          artifacts: [
            {
              path: "result.csv",
              fileName: "result.csv",
              downloadUrl: "/api/collab/topics/ct_1/sources/src_v1/raw",
            },
          ],
        },
      ],
    };

    const { rerender } = render(
      <HomeWelcome
        onOpenView={vi.fn()}
        onReturnRework={onReturnRework}
        onApproveReview={onApproveReview}
        collabInbox={{ needsAction: [baseItem], running: [], completed: [], summary: { waitingReview: 1 } }}
      />,
    );

    // All 6 rows are visible directly inline (not folded).
    for (const id of ["DD2019", "DD2008", "DD2031", "DD2042", "DD2026", "DD2067"]) {
      expect(screen.getByText(id)).toBeInTheDocument();
    }
    const dlLink = screen.getByRole("link", { name: /下载 V1/ });
    expect(dlLink).toHaveAttribute("download", "result.csv");
    expect(dlLink).not.toHaveAttribute("target", "_blank");

    // Verify button order stays stable when typing a note (prevents accidental click-swap into 复核通过!)
    const buttonsBefore = screen
      .getAllByRole("button")
      .filter((b) => /复核通过|退回重做/.test(b.textContent || ""))
      .map((b) => b.dataset.homeAction);
    expect(buttonsBefore).toEqual(["approve_review", "return_rework"]);

    // Type comment and simulate a polling re-render -> typed comment MUST survive AND buttons MUST NOT swap!
    const input = screen.getByLabelText(/修改或复核意见/);
    fireEvent.change(input, { target: { value: "剔除 DD2031，其余不变" } });
    const buttonsAfter = screen
      .getAllByRole("button")
      .filter((b) => /复核通过|退回重做/.test(b.textContent || ""))
      .map((b) => b.dataset.homeAction);
    expect(buttonsAfter).toEqual(["approve_review", "return_rework"]);

    rerender(
      <HomeWelcome
        onOpenView={vi.fn()}
        onReturnRework={onReturnRework}
        onApproveReview={onApproveReview}
        collabInbox={{
          needsAction: [{ ...baseItem }],
          running: [],
          completed: [],
          summary: { waitingReview: 1 },
        }}
      />,
    );
    expect(screen.getByLabelText(/修改或复核意见/)).toHaveValue("剔除 DD2031，其余不变");

    // Click 退回重做 button -> must invoke onReturnRework, NEVER onApproveReview.
    await userEvent.click(screen.getByRole("button", { name: "退回重做" }));
    expect(onApproveReview).not.toHaveBeenCalled();
    expect(onReturnRework).toHaveBeenCalledWith(expect.objectContaining({ topicId: "ct_1" }), "剔除 DD2031，其余不变");
  });

  test("business signoff card prioritizes title, digest, and primary actions above collapsed code preview with disambiguated learn.js paths", async () => {
    const onAcceptDelivery = vi.fn();
    const { container } = render(
      <HomeWelcome
        onOpenView={vi.fn()}
        onAcceptDelivery={onAcceptDelivery}
        onReturnRework={vi.fn()}
        collabInbox={{
          needsAction: [
            {
              topicId: "ct_wexam",
              projectId: "proj-wexam",
              projectName: "WExam",
              issueKey: "WEXAM-1",
              title: "AI 自习室第一关支持断点续学",
              description: "答完第 2 题退出，再进入时从第 3 题继续，保留错题和进度，不重复发放星星。",
              acceptanceCriteria: "答完第 2 题退出重进从第 3 题继续，不重复发星星",
              evidenceSummary: "已实现学习会话断点恢复与防重复发星校验，18/18 项检查通过",
              category: "ready_for_acceptance",
              state: "waiting_signoff",
              stateLabel: "待你签收",
              versionLabel: "V1",
              candidateId: "dc_w1",
              headline: "V1 待你签收 · 请在首页直接预览、下载或签收",
              primaryAction: "签收 V1",
              forMe: true,
              allowedActions: ["accept_delivery", "return_rework", "download"],
              artifact: {
                path: "public/js/learn.js",
                fileName: "learn.js",
                downloadUrl: "/api/collab/topics/ct_wexam/sources/src_1/raw",
                isTable: false,
                previewText: "export function resumeSession() {\n  return fetch('/api/resume');\n}\n".repeat(40),
              },
              artifacts: [
                {
                  path: "public/js/learn.js",
                  fileName: "learn.js",
                  downloadUrl: "/api/collab/topics/ct_wexam/sources/src_1/raw",
                },
                {
                  path: "server/routes/learn.js",
                  fileName: "learn.js",
                  downloadUrl: "/api/collab/topics/ct_wexam/sources/src_2/raw",
                },
              ],
              versions: [
                {
                  candidateId: "dc_w1",
                  versionLabel: "V1",
                  isCurrent: true,
                  artifacts: [
                    {
                      path: "public/js/learn.js",
                      fileName: "learn.js",
                      downloadUrl: "/api/collab/topics/ct_wexam/sources/src_1/raw",
                    },
                    {
                      path: "server/routes/learn.js",
                      fileName: "learn.js",
                      downloadUrl: "/api/collab/topics/ct_wexam/sources/src_2/raw",
                    },
                  ],
                },
              ],
            },
          ],
          running: [],
          completed: [],
          summary: { readyForAcceptance: 1, totalNeedsAction: 1, mineCount: 1 },
        }}
      />,
    );

    // 1. Concrete task title is prominently shown in the card header (never replaced by generic headline).
    expect(container.querySelector(".home-work-title")?.textContent).toBe("AI 自习室第一关支持断点续学");
    // 2. Business-friendly "做了什么" & "如何验证" digest is visible.
    expect(screen.getByText("做了什么")).toBeInTheDocument();
    expect(screen.getByText(/已实现学习会话断点恢复/)).toBeInTheDocument();
    expect(screen.getByText("如何验证")).toBeInTheDocument();
    expect(screen.getByText(/答完第 2 题退出重进从第 3 题继续/)).toBeInTheDocument();
    // 3. Raw JS source code is collapsed by default inside <details> AND placed AFTER the signoff button.
    const acceptBtn = screen.getByRole("button", { name: "签收 V1" });
    const codeDetails = container.querySelector('details[data-code-preview="collapsed"]');
    expect(codeDetails).toBeTruthy();
    expect(codeDetails.hasAttribute("open")).toBe(false);
    expect(acceptBtn.compareDocumentPosition(codeDetails) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    // 4. Duplicate basename learn.js download links show shortest unique paths (js/learn.js vs routes/learn.js).
    const links = screen.getAllByRole("link", { name: /learn\.js/ });
    expect(links.map((a) => a.textContent.trim())).toEqual([
      "下载 V1 (js/learn.js)",
      "下载 V1 (routes/learn.js)",
    ]);
    expect(links.map((a) => a.getAttribute("download"))).toEqual(["js-learn.js", "routes-learn.js"]);
  });

  test("bystander cards distinguish two different tasks by title and late feedback exposes explicit disposition buttons", async () => {
    const onAcceptDelivery = vi.fn();
    const onReturnRework = vi.fn(async () => true);
    const { container } = render(
      <HomeWelcome
        onOpenView={vi.fn()}
        onAcceptDelivery={onAcceptDelivery}
        onReturnRework={onReturnRework}
        collabInbox={{
          needsAction: [
            {
              topicId: "ct_late",
              projectId: "proj-wexam",
              projectName: "WExam",
              title: "双人并发返修任务",
              category: "ready_for_acceptance",
              state: "waiting_signoff",
              stateLabel: "待你签收",
              versionLabel: "V2",
              candidateId: "dc_v2",
              headline: "V2 待你签收",
              forMe: true,
              allowedActions: ["accept_delivery", "return_rework"],
              lateFeedbackCount: 1,
              pendingLateFeedback: [
                { entryId: "ce_l1", authorName: "林溪", body: "需要增加空表测试" },
              ],
            },
            {
              topicId: "ct_b1",
              projectId: "proj-wexam",
              projectName: "WExam",
              title: "任务甲：导出月度统计",
              category: "takeover_requested",
              state: "waiting_takeover",
              stateLabel: "等林溪接手",
              headline: "等待 林溪 接手",
              forMe: false,
            },
            {
              topicId: "ct_b2",
              projectId: "proj-wexam",
              projectName: "WExam",
              title: "任务乙：修复首页缓存",
              category: "takeover_requested",
              state: "waiting_takeover",
              stateLabel: "等林溪接手",
              headline: "等待 林溪 接手",
              forMe: false,
            },
          ],
          running: [],
          completed: [],
          summary: { totalNeedsAction: 3, mineCount: 1, teamCount: 2 },
        }}
      />,
    );

    // Bystander cards render distinct task titles instead of identical "等待 林溪 接手".
    const titles = Array.from(container.querySelectorAll(".home-work-title")).map((el) => el.textContent);
    expect(titles).toContain("任务甲：导出月度统计");
    expect(titles).toContain("任务乙：修复首页缓存");

    // Late feedback card shows exact pending item + explicit ignore button.
    expect(screen.getByText(/需要增加空表测试/)).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "纳入下一轮修改" })).toBeInTheDocument();
    await userEvent.click(screen.getByRole("button", { name: "忽略补充意见并签收" }));
    expect(onAcceptDelivery).toHaveBeenCalledWith(
      expect.objectContaining({ topicId: "ct_late" }),
      { ignorePendingLateFeedback: true },
    );
  });

  test("P2-4 (9360d8bf): mobile signoff '如何验证' strips Feishu provenance blockquote and duplicate title", () => {
    render(
      <HomeWelcome
        onOpenView={vi.fn()}
        onAcceptDelivery={vi.fn()}
        onReturnRework={vi.fn()}
        collabInbox={{
          needsAction: [
            {
              topicId: "ct_feishu_desc",
              projectId: "proj-wexam",
              projectName: "WExam",
              issueKey: "WEXAM-9",
              title: "AI自习室第一关支持断点续学",
              description:
                "# AI自习室第一关支持断点续学\n\n> 来自飞书会话 `oc_fake`（发送者 `ou_zhouyue`）\n\nAI自习室第一关支持断点续学。答完第2题退出，再进从第3题继续，保留错题和进度，不重复发星。\n请林溪执行，苏宁复核，我签收。",
              evidenceSummary: "已完成断点续学与防重复发星校验",
              category: "ready_for_acceptance",
              state: "waiting_signoff",
              stateLabel: "待周悦签收",
              versionLabel: "V1",
              candidateId: "dc_fs1",
              headline: "苏宁已复核 V1",
              primaryAction: "签收 V1",
              forMe: true,
              allowedActions: ["accept_delivery", "return_rework"],
            },
          ],
          running: [],
          completed: [],
          summary: { readyForAcceptance: 1, totalNeedsAction: 1, mineCount: 1 },
        }}
      />,
    );

    const digest = document.querySelector('[data-business-digest="true"]')?.textContent || "";
    expect(digest).toContain("答完第2题退出，再进从第3题继续");
    expect(digest).not.toContain("来自飞书会话");
    expect(digest).not.toContain("ou_zhouyue");
    expect(digest).not.toContain("请林溪执行");
  });

  test("P2 (f71eff00): takeover hides Feishu provenance behind collapsed details, verify hint picks actionable step over '支持断点续学', and incomplete artifacts shows '退回补齐'", async () => {
    const onReturnRework = vi.fn(async () => true);
    render(
      <HomeWelcome
        onOpenView={vi.fn()}
        onAcceptTakeover={vi.fn()}
        onApproveReview={vi.fn()}
        onReturnRework={onReturnRework}
        collabInbox={{
          needsAction: [
            {
              topicId: "ct_takeover_clean",
              projectId: "proj-wexam",
              projectName: "WExam",
              issueKey: "WEXAM-10",
              title: "AI自习室第一关支持断点续学",
              description:
                "# AI自习室第一关支持断点续学\n\n> 来自飞书会话 `oc_fake`（发送者 `ou_zhouyue`）\n\nAI自习室第一关支持断点续学。答完第2题退出，再进从第3题继续，保留错题和进度，不重复发星。",
              category: "waiting_takeover",
              state: "waiting_takeover",
              stateLabel: "等接手",
              primaryAction: "接手并开始",
              forMe: true,
              allowedActions: ["accept_takeover"],
            },
            {
              topicId: "ct_verify_step",
              projectId: "proj-wexam",
              projectName: "WExam",
              issueKey: "WEXAM-11",
              title: "断点续学",
              description:
                "AI自习室第一关支持断点续学。答完第2题退出，再进从第3题继续，保留错题和进度，不重复发星。",
              evidenceSummary: "已完成断点续学",
              category: "ready_for_acceptance",
              state: "waiting_signoff",
              stateLabel: "待周悦签收",
              versionLabel: "V1",
              candidateId: "dc_vs1",
              primaryAction: "签收 V1",
              forMe: true,
              allowedActions: ["accept_delivery", "return_rework"],
            },
            {
              topicId: "ct_incomplete_rev",
              projectId: "proj-intel",
              projectName: "INTEL",
              issueKey: "INTEL-9",
              title: "45 文件超限交付",
              evidenceSummary: "交付文件不完整：仅上传 40/45 个改动文件",
              category: "waiting_review",
              state: "waiting_review",
              stateLabel: "待苏宁复核",
              versionLabel: "V1",
              candidateId: "dc_inc1",
              primaryAction: "退回补齐",
              artifactsIncomplete: true,
              forMe: true,
              allowedActions: ["return_rework"],
            },
          ],
          running: [],
          completed: [],
          summary: { totalNeedsAction: 3, mineCount: 3 },
        }}
      />,
    );

    // 1. Takeover card .home-work-desc must NOT show raw Feishu provenance!
    const takeoverCard = document.querySelector('[data-topic-id="ct_takeover_clean"]');
    const descText = takeoverCard?.querySelector(".home-work-desc")?.textContent || "";
    expect(descText).not.toContain("来自飞书会话");
    expect(descText).not.toContain("ou_zhouyue");
    expect(descText).toContain("答完第2题退出");

    // 2. Verify hint must select actionable verification step ("答完第2题退出...") instead of summary ("AI自习室第一关支持断点续学。")!
    const verifyCard = document.querySelector('[data-topic-id="ct_verify_step"]');
    const verifyDigest = verifyCard?.querySelector('[data-business-digest="true"]')?.textContent || "";
    expect(verifyDigest).toContain("答完第2题退出");
    expect(verifyDigest).not.toContain("如何验证AI自习室第一关支持断点续学");

    // 3. Incomplete artifacts card must render EXACTLY ONE 1-click "退回补齐" button (no duplicate detail-open button!) and NO "复核通过"!
    const incCard = document.querySelector('[data-topic-id="ct_incomplete_rev"]');
    expect(incCard?.textContent || "").not.toContain("复核通过");
    const allReturnBtns = Array.from(incCard?.querySelectorAll("button") || []).filter((b) =>
      (b.textContent || "").includes("退回补齐"),
    );
    expect(allReturnBtns).toHaveLength(1);
    const returnBtn = incCard?.querySelector('button[data-home-action="return_rework"]');
    expect(returnBtn).toBeTruthy();
    expect(returnBtn?.textContent).toContain("退回补齐");
    expect(returnBtn).not.toBeDisabled();
    await userEvent.click(returnBtn);
    expect(onReturnRework).toHaveBeenCalledTimes(1);
  });

  test("P2 (7edc7241 home-phone & drop-stale45): takeover card never repeats title 3 times and withdrawn card never claims Git fetchable", () => {
    render(
      <HomeWelcome
        onOpenView={vi.fn()}
        onAcceptTakeover={vi.fn()}
        onReturnRework={vi.fn()}
        collabInbox={{
          needsAction: [
            {
              topicId: "ct_phone_takeover",
              projectId: "proj-wexam",
              projectName: "WExam",
              issueKey: "WEXAM-1",
              title: "AI自习室第一关支持断点续学",
              headline: "周悦请你AI自习室第一关支持断点续学",
              description: "AI自习室第一关支持断点续学。答完第2题退出，再进从第3题继续。",
              requestedBy: "周悦",
              category: "takeover_requested",
              state: "waiting_takeover",
              stateLabel: "等接手",
              primaryAction: "接手并开始",
              forMe: true,
              allowedActions: ["accept_takeover"],
            },
            {
              topicId: "ct_withdrawn_card",
              projectId: "proj-intel",
              projectName: "INTEL",
              issueKey: "INTEL-10",
              title: "共享分支撤回交付",
              evidenceSummary: "V2 补推并附说明（验证证据齐全；先前未同步的 1 个文件已随提交 c6b966a3 推送至共享仓库，可按精确提交通过 Git 获取）",
              category: "waiting_review",
              state: "waiting_review",
              stateLabel: "待苏宁复核",
              versionLabel: "V2",
              candidateId: "dc_w2",
              primaryAction: "退回补齐",
              artifactsIncomplete: true,
              unretrievableArtifacts: ["zextra/z-large.dat"],
              forMe: true,
              allowedActions: ["return_rework"],
            },
          ],
          running: [],
          completed: [],
          summary: { totalNeedsAction: 2, mineCount: 2 },
        }}
      />,
    );

    const tkCard = document.querySelector('[data-topic-id="ct_phone_takeover"]');
    const titleCount = (tkCard?.textContent || "").split("AI自习室第一关支持断点续学").length - 1;
    expect(titleCount).toBe(1);
    expect(tkCard?.querySelector(".home-work-line2")?.textContent || "").toContain("周悦请你接手");

    const wdCard = document.querySelector('[data-topic-id="ct_withdrawn_card"]');
    const wdDigest = wdCard?.querySelector('[data-business-digest="true"]')?.textContent || "";
    expect(wdDigest).not.toContain("可按精确提交通过 Git 获取");
    expect(wdDigest).toContain("zextra/z-large.dat");
  });

  test("P2 (31e2a709 home-phone truncated title): takeover card strips truncated ellipsis title prefix from body while keeping resume.patch and role line", () => {
    render(
      <HomeWelcome
        onOpenView={vi.fn()}
        onAcceptTakeover={vi.fn()}
        collabInbox={{
          needsAction: [
            {
              topicId: "ct_phone_trunc_31e",
              projectId: "proj-wexam",
              projectName: "WExam",
              issueKey: "WEXAM-1",
              title: "AI自习室第一关支持断点续学。答完第2题退出，再进从第3题继续，保留错题和进度，不重复发星。…",
              headline: "周悦请你接手",
              description:
                "# AI自习室第一关支持断点续学。答完第2题退出，再进从第3题继续，保留错题和进度，不重复发星。…\n\n> 来自飞书会话 `oc_fake`（发送者 `ou_zhouyue`）\n\nAI自习室第一关支持断点续学。答完第2题退出，再进从第3题继续，保留错题和进度，不重复发星。交付 resume.patch\n执行：林溪，复核：苏宁，签收：周悦。",
              requestedBy: "周悦",
              category: "takeover_requested",
              state: "waiting_takeover",
              stateLabel: "等接手",
              primaryAction: "接手并开始",
              forMe: true,
              allowedActions: ["accept_takeover"],
            },
          ],
          running: [],
          completed: [],
          summary: { totalNeedsAction: 1, mineCount: 1 },
        }}
      />,
    );

    const card = document.querySelector('[data-topic-id="ct_phone_trunc_31e"]');
    const descText = card?.querySelector(".home-work-desc")?.textContent || "";
    expect(descText).not.toContain("AI自习室第一关支持断点续学");
    expect(descText).toContain("交付 resume.patch");
    expect(descText).toContain("执行：林溪，复核：苏宁，签收：周悦");
  });

  test("P2 (e7eb69b6 ui36keep): current V3 download links render first while historical returned V1/V2 links collapse into details", () => {
    const { container } = render(
      <HomeWelcome
        onOpenView={vi.fn()}
        onApproveReview={vi.fn()}
        onReturnRework={vi.fn()}
        collabInbox={{
          needsAction: [
            {
              topicId: "ct_ui36keep_e7eb",
              projectId: "proj-wexam",
              projectName: "WExam",
              issueKey: "WEXAM-9",
              title: "批量多版本交付附件排序",
              category: "waiting_review",
              state: "waiting_review",
              stateLabel: "待你复核",
              versionLabel: "V3",
              candidateId: "dc_v3",
              primaryAction: "复核通过",
              forMe: true,
              allowedActions: ["approve_review", "return_rework", "download"],
              versions: [
                {
                  candidateId: "dc_v1",
                  versionLabel: "V1",
                  isCurrent: false,
                  returned: true,
                  artifacts: [{ path: "old1.txt", fileName: "old1.txt", downloadUrl: "/api/dl/v1-old1" }],
                },
                {
                  candidateId: "dc_v2",
                  versionLabel: "V2",
                  isCurrent: false,
                  returned: true,
                  artifacts: [{ path: "old2.txt", fileName: "old2.txt", downloadUrl: "/api/dl/v2-old2" }],
                },
                {
                  candidateId: "dc_v3",
                  versionLabel: "V3",
                  isCurrent: true,
                  returned: false,
                  artifacts: [
                    { path: "new3.txt", fileName: "new3.txt", downloadUrl: "/api/dl/v3-new3" },
                    { path: "changes.patch", fileName: "changes.patch", downloadUrl: "/api/dl/v3-patch" },
                  ],
                },
              ],
            },
          ],
          running: [],
          completed: [],
          summary: { waitingReview: 1, totalNeedsAction: 1, mineCount: 1 },
        }}
      />,
    );

    const links = Array.from(container.querySelectorAll(".home-work-download-link"));
    expect(links.length).toBeGreaterThanOrEqual(4);
    expect(links[0].getAttribute("data-download-version")).toBe("V3");
    expect(links[1].getAttribute("data-download-version")).toBe("V3");
    const historyDetails = container.querySelector(".home-work-history-downloads");
    expect(historyDetails).not.toBeNull();
    expect(historyDetails.hasAttribute("open")).toBe(false);
    expect(historyDetails.textContent).toContain("V1");
    expect(historyDetails.textContent).toContain("V2");
  });
});
