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
});
