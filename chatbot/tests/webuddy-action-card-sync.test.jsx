import React from "react";
import { act, cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, beforeEach, expect, test, vi } from "vitest";

const { apiMock } = vi.hoisted(() => ({ apiMock: vi.fn() }));
vi.mock("../src/api", () => ({ api: apiMock }));

import WebuddyActionCard from "../src/WebuddyActionCard";
import { resetProjectActionSyncForTests } from "../src/projectActionSync";

const BOOTSTRAP_DATA = {
  workflows: [
    {
      id: "pstack-verifiable-delivery",
      name: "pstack · 小步迭代与实证交付 SOP",
      status: "published",
      generic: true,
    },
    {
      id: "sop-vue-audit",
      name: "Vue 迁移核验 SOP",
      status: "published",
      projectId: "proj-vue",
    },
  ],
  repositories: [
    {
      id: "repo-1",
      name: "comp-upload-table-web-test",
      projectId: "proj-vue",
    },
  ],
};

beforeEach(() => {
  apiMock.mockReset();
  resetProjectActionSyncForTests();
  if (typeof window !== "undefined" && window.localStorage) {
    window.localStorage.clear();
  }
  Object.defineProperty(document, "hidden", {
    configurable: true,
    value: false,
  });
});

afterEach(() => {
  cleanup();
  resetProjectActionSyncForTests();
  vi.useRealTimers();
});

test("IssueConfirmCard hydrates existing project issue and running SOP on fresh mount (no duplicate submit)", async () => {
  apiMock.mockImplementation((path) => {
    if (path === "/api/bootstrap") return Promise.resolve(BOOTSTRAP_DATA);
    if (path === "/api/issues?projectId=proj-vue") {
      return Promise.resolve([
        {
          id: "iss-101",
          projectId: "proj-vue",
          number: 12,
          title: "将附件上传表格组件迁移至 Vue 3",
          status: "in_progress",
          workflowId: "pstack-verifiable-delivery",
          latestTaskId: "task-101",
        },
      ]);
    }
    if (path === "/api/runs?projectId=proj-vue") {
      return Promise.resolve([
        {
          id: "run-abc123",
          workflowId: "pstack-verifiable-delivery",
          workflowSnapshot: { name: "pstack · 小步迭代与实证交付 SOP" },
          status: "running",
          createdAt: new Date(Date.now() - 32000).toISOString(),
          executionContext: {
            projectId: "proj-vue",
            issueId: "iss-101",
            taskId: "task-101",
          },
        },
      ]);
    }
    return Promise.resolve([]);
  });

  render(
    <WebuddyActionCard
      projectId="proj-vue"
      spec={{
        type: "issue_confirm",
        title: "将附件上传表格组件迁移至 Vue 3",
        description: "迁移至 Vue 3 + Element Plus",
        suggestedSopId: "pstack-verifiable-delivery",
      }}
    />,
  );

  expect(await screen.findByText(/已规范化建单 · #12/)).toBeInTheDocument();
  expect(screen.getAllByText(/SOP 执行中/).length).toBeGreaterThan(0);
  expect(screen.getByRole("button", { name: /查看 SOP 运行进度/ })).toBeInTheDocument();
  expect(screen.getByRole("button", { name: /前往需求列表查看/ })).toBeInTheDocument();
  expect(screen.queryByRole("button", { name: /确认这是需求并建单/ })).not.toBeInTheDocument();
  expect(screen.queryByRole("button", { name: /建单并立即按 SOP 执行/ })).not.toBeInTheDocument();
});

test("IssueConfirmCard updates live status when parent shell forwards webuddy-sse-event", async () => {
  let currentRunStatus = "running";
  apiMock.mockImplementation((path) => {
    if (path === "/api/bootstrap") return Promise.resolve(BOOTSTRAP_DATA);
    if (path === "/api/issues?projectId=proj-vue") {
      return Promise.resolve([
        {
          id: "iss-102",
          projectId: "proj-vue",
          number: 15,
          title: "升级附件组件",
          status: currentRunStatus === "succeeded" ? "in_review" : "in_progress",
        },
      ]);
    }
    if (path === "/api/runs?projectId=proj-vue") {
      return Promise.resolve([
        {
          id: "run-sse-1",
          workflowId: "pstack-verifiable-delivery",
          workflowSnapshot: { name: "pstack · 小步迭代与实证交付 SOP" },
          status: currentRunStatus,
          createdAt: new Date(Date.now() - 10000).toISOString(),
          executionContext: { projectId: "proj-vue", issueId: "iss-102" },
        },
      ]);
    }
    return Promise.resolve([]);
  });

  render(
    <WebuddyActionCard
      projectId="proj-vue"
      spec={{
        type: "issue_confirm",
        title: "升级附件组件",
        suggestedSopId: "pstack-verifiable-delivery",
      }}
    />,
  );

  expect(await screen.findByText(/已规范化建单 · #15/)).toBeInTheDocument();
  expect(screen.getAllByText(/SOP 执行中/).length).toBeGreaterThan(0);

  currentRunStatus = "succeeded";
  await act(async () => {
    window.dispatchEvent(
      new MessageEvent("message", {
        origin: window.location.origin,
        data: {
          type: "webuddy-sse-event",
          event: { type: "run_changed", projectId: "proj-vue", entityId: "run-sse-1" },
        },
      }),
    );
  });

  expect(await screen.findAllByText(/SOP 已完成/)).toBeTruthy();
});

test("deduplicates project fetches across sibling cards and syncs edited-title submit across remount", async () => {
  const serverIssues = [];
  const serverRuns = [];
  let bootstrapCalls = 0;
  let issueListCalls = 0;
  let runListCalls = 0;

  apiMock.mockImplementation((path, init) => {
    if (path === "/api/bootstrap") {
      bootstrapCalls += 1;
      return Promise.resolve(BOOTSTRAP_DATA);
    }
    if (path === "/api/issues?projectId=proj-vue") {
      issueListCalls += 1;
      return Promise.resolve([...serverIssues]);
    }
    if (path === "/api/runs?projectId=proj-vue") {
      runListCalls += 1;
      return Promise.resolve([...serverRuns]);
    }
    if (path === "/api/issues" && init?.method === "POST") {
      const body = JSON.parse(init.body);
      const created = {
        id: "iss-new-1",
        projectId: body.projectId,
        number: 99,
        title: body.title,
        status: "todo",
        workflowId: body.workflowId,
      };
      serverIssues.push(created);
      return Promise.resolve(created);
    }
    if (path === "/api/issues/iss-new-1/dispatch" && init?.method === "POST") {
      const run = {
        id: "run-new-99",
        workflowId: "pstack-verifiable-delivery",
        workflowSnapshot: { name: "pstack · 小步迭代与实证交付 SOP" },
        status: "running",
        createdAt: new Date().toISOString(),
        executionContext: { projectId: "proj-vue", issueId: "iss-new-1", taskId: "task-99" },
      };
      serverRuns.push(run);
      return Promise.resolve({ id: "task-99", issueId: "iss-new-1", runId: "run-new-99", status: "running" });
    }
    return Promise.resolve({});
  });

  const spec = {
    type: "issue_confirm",
    title: "原始 AI 标题",
    suggestedSopId: "pstack-verifiable-delivery",
  };

  const view = render(
    <div>
      <WebuddyActionCard projectId="proj-vue" spec={spec} />
      <WebuddyActionCard projectId="proj-vue" spec={spec} />
    </div>,
  );

  await waitFor(() => {
    expect(screen.getAllByRole("button", { name: /建单并立即按 SOP 执行/ }).length).toBe(2);
  });
  expect(bootstrapCalls).toBe(1);
  expect(issueListCalls).toBe(1);
  expect(runListCalls).toBe(1);

  // User edits title before submitting on the first card
  const inputs = screen.getAllByPlaceholderText("输入规范化需求标题...");
  fireEvent.change(inputs[0], { target: { value: "用户手工改后的需求标题" } });
  fireEvent.click(screen.getAllByRole("button", { name: /建单并立即按 SOP 执行/ })[0]);

  await waitFor(() => {
    // Both sibling cards transition immediately to synced state
    expect(screen.getAllByText(/已规范化建单 · #99/).length).toBe(2);
  });

  // Simulate full reload (reset in-memory store, keep localStorage link + server state)
  view.unmount();
  resetProjectActionSyncForTests();

  render(<WebuddyActionCard projectId="proj-vue" spec={spec} />);
  expect(await screen.findByText(/已规范化建单 · #99/)).toBeInTheDocument();
  expect(screen.getByText(/用户手工改后的需求标题/)).toBeInTheDocument();
  expect(screen.getByRole("button", { name: /查看 SOP 运行进度/ })).toBeInTheDocument();
});

test("shows synced active project SOP banner on pending card when another SOP is running", async () => {
  apiMock.mockImplementation((path) => {
    if (path === "/api/bootstrap") return Promise.resolve(BOOTSTRAP_DATA);
    if (path === "/api/issues?projectId=proj-vue") return Promise.resolve([]);
    if (path === "/api/runs?projectId=proj-vue") {
      return Promise.resolve([
        {
          id: "run-other-1",
          workflowId: "pstack-verifiable-delivery",
          workflowSnapshot: { name: "pstack · 小步迭代与实证交付 SOP" },
          status: "running",
          input: "其他无关任务",
          createdAt: new Date(Date.now() - 25000).toISOString(),
          executionContext: { projectId: "proj-vue" },
        },
      ]);
    }
    return Promise.resolve([]);
  });

  render(
    <WebuddyActionCard
      projectId="proj-vue"
      spec={{
        type: "issue_confirm",
        title: "全新待确认需求",
        suggestedSopId: "pstack-verifiable-delivery",
      }}
    />,
  );

  const banner = await screen.findByTestId("project-active-sop-banner");
  expect(banner.textContent).toContain("pstack · 小步迭代与实证交付 SOP");
  expect(banner.textContent).toContain("SOP 执行中");
  // Still allows creating this distinct requirement
  expect(screen.getByRole("button", { name: /确认这是需求并建单/ })).toBeInTheDocument();
});

test("SopConfirmCard hydrates published SOP and active run from project state", async () => {
  apiMock.mockImplementation((path) => {
    if (path === "/api/bootstrap") return Promise.resolve(BOOTSTRAP_DATA);
    if (path === "/api/issues?projectId=proj-vue") return Promise.resolve([]);
    if (path === "/api/runs?projectId=proj-vue") {
      return Promise.resolve([
        {
          id: "run-sop-7",
          workflowId: "sop-vue-audit",
          workflowSnapshot: { name: "Vue 迁移核验 SOP" },
          status: "waiting_approval",
          input: "执行 Vue 3 兼容检查",
          createdAt: new Date().toISOString(),
          executionContext: { projectId: "proj-vue" },
        },
      ]);
    }
    return Promise.resolve([]);
  });

  render(
    <div>
      <WebuddyActionCard
        projectId="proj-vue"
        spec={{
          type: "sop_confirm",
          mode: "create",
          name: "Vue 迁移核验 SOP",
        }}
      />
      <WebuddyActionCard
        projectId="proj-vue"
        spec={{
          type: "sop_confirm",
          mode: "run",
          sopId: "sop-vue-audit",
          input: "执行 Vue 3 兼容检查",
        }}
      />
    </div>,
  );

  expect(await screen.findByText(/SOP 已规范构建并发布 · Vue 迁移核验 SOP/)).toBeInTheDocument();
  expect(await screen.findByText(/SOP 等待人工确认 · Vue 迁移核验 SOP/)).toBeInTheDocument();
  expect(screen.getByRole("button", { name: /前往人工确认/ })).toBeInTheDocument();
});

test("G3 hidden-tab invariant: pauses active-run polling while document.hidden is true", async () => {
  vi.useFakeTimers();
  let runCalls = 0;
  apiMock.mockImplementation((path) => {
    if (path === "/api/bootstrap") return Promise.resolve(BOOTSTRAP_DATA);
    if (path === "/api/issues?projectId=proj-vue") {
      return Promise.resolve([
        { id: "iss-h1", projectId: "proj-vue", number: 1, title: "隐藏页测试", status: "in_progress" },
      ]);
    }
    if (path === "/api/runs?projectId=proj-vue") {
      runCalls += 1;
      return Promise.resolve([
        {
          id: "run-h1",
          workflowId: "pstack-verifiable-delivery",
          status: "running",
          createdAt: new Date().toISOString(),
          executionContext: { projectId: "proj-vue", issueId: "iss-h1" },
        },
      ]);
    }
    return Promise.resolve([]);
  });

  render(
    <WebuddyActionCard
      projectId="proj-vue"
      spec={{ type: "issue_confirm", title: "隐藏页测试" }}
    />,
  );

  await act(async () => {
    await Promise.resolve();
    await Promise.resolve();
  });
  expect(runCalls).toBe(1);

  // Switch tab to hidden
  Object.defineProperty(document, "hidden", { configurable: true, value: true });
  await act(async () => {
    document.dispatchEvent(new Event("visibilitychange"));
  });

  // Advance 20s while hidden -> zero background polling requests!
  await act(async () => {
    await vi.advanceTimersByTimeAsync(20000);
  });
  expect(runCalls).toBe(1);
});
