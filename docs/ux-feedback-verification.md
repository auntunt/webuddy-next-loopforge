# Webuddy UX 反馈与修复验收报告（Round 2 / `WEBUDDY_UX_AGENT_TASK_v2`）

- 基准提交：`b123d61`（不回退任何前序已完成项）
- 本轮覆盖：`AIUX 01` – `AIUX 10`（P0：`04, 06, 01, 05, 09`；P1：`02, 03, 07, 08, 10`）
- 校验原则：严格区分「已执行自动化校验通过 / 失败」与「未执行（如真机/线上浏览器端到端）」，不做夸大宣称。

---

## 1. 逐项修复与验证矩阵

| 编号 | 优先级 | 问题摘要 | 修复位置 | 自动化验证结论 | 证据 |
| :--- | :--- | :--- | :--- | :--- | :--- |
| **AIUX 04** | P0 | 工作台快捷卡跳转 `knowledgebase`/`codereview`/`autotest` 被宿主页白名单拦截；Git 凭证缺少 `returnToQuickAccess` | `web/app.js`, `chatbot/src/credentials.js`, `chatbot/src/QuickAccessWizard.jsx` | **通过** | `webtest/tests/app-shell.test.mjs` 新增 `AIUX 04` 用例（含跨源拦截与 `gitToken` 返回 `#/settings/executors/quick-access`） |
| **AIUX 06** | P0 | `pollCodeReviewJob` 契约失配（真实 DTO 为 `status=succeeded` + `review.id`），缺少轮询进度、重入锁与刷新恢复 | `web/app/codereview.js` | **通过**（契约静态校验） | `webtest/tests/codereview-v2.test.mjs` 断言 `st.review.id`、`status === 'succeeded'`、`rereviewPending` |
| **AIUX 01** | P0 | 需求弹窗关闭即丢草稿、恢复后按钮未启用、未按账号/项目隔离、多仓默认全选导致基准分支静默禁用 | `web/app/composer.js` | **通过** | `webtest/tests/composer-actions.test.mjs` 新增 `AIUX 01` 用例 + `composer-flow.test.mjs` 全部通过 |
| **AIUX 05** | P0 | 审查详情存在死变量 `canQuickApprove`、主按钮/进度条门禁不一致、已合并/已取代轮次仍展示活动表单 | `web/app/codereview.js` | **通过**（契约静态校验） | `webtest/tests/codereview-v2.test.mjs` 断言统一 `canDeliverPR` 门禁、移除 `canQuickApprove`、`isMerged`/`isSuperseded` 禁用表单 |
| **AIUX 09** | P0 | AutoTest 演练模式直接改写原正式用例选择器与版本；残留「0-Token 极速复放」旧文案 | `internal/httpapi/webuddy_autotest.go`, `web/app/autotest.js` | **通过** | `go test -race ./internal/httpapi -run TestWebuddyAutoTest` 中 `TestWebuddyAutoTestDrillCopyIsolationAndBusinessAssertionNeverHealed` 通过（验证原用例零改动 + 业务断言失败永不被自愈转绿） |
| **AIUX 02** | P1 | 零项目新手引导不清、「新建项目」未直达建项态、托管模型/在线 Runner 未计入 `cliReady`、`--muted` 对比度偏低 | `chatbot/src/HomeWelcome.jsx`, `chatbot/src/App.jsx`, `chatbot/src/QuickAccessWizard.jsx`, `chatbot/src/styles.css` | **通过**（构建） / **部分失败**（`chatbot` 存量品牌改名用例） | `npm --prefix chatbot run build` 通过；`npm --prefix chatbot test` 中 50/57 测试文件通过（7 个失败文件均为既有品牌/执行器改名存量用例） |
| **AIUX 03** | P1 | GitHub Step 1 自动建仓后仍停在已完成的绑定仓步骤；「去提需求」未自动打开并聚焦 `#chatInput` | `web/app/project-wizard.js` | **通过** | `webtest/tests/project-wizard.test.mjs` 全部 4 项（含新增 `AIUX 03`）通过 |
| **AIUX 07** | P1 | 返工弹窗虚假宣称「已推送给 AI 工具」；审查判定草稿在刷新或浮层重载后丢失 | `web/app/codereview.js` | **通过**（契约静态校验） | `webtest/tests/codereview-v2.test.mjs` 断言无「已推送给 AI 工具」文案且具备 `webuddy.cr.judgeDraft.` 快照绑定持久化 |
| **AIUX 08** | P1 | `passFailedNode` 调用 `renderApprovals(true)` 失效且「手动通过」掩盖未验证事实；`renderRunDetail` 重绘冲掉人工补充输入；底部浮条漏掉 SOP 运行态、暗色硬编码且「清除已完成」未在面板过滤 | `web/app/approvals.js`, `web/app/runs.js`, `web/app/webuddy-floating.js` | **通过**（JSDOM 交互与契约测试） | `webtest/tests/ux-aiux-08-10.test.mjs` 验证浮条聚合 waiting SOP、暗色令牌、`dismissedDone` 过滤、`passFailedNode` 诚实文案与 `await renderApprovals()`、`runs.js` 输入保留 |
| **AIUX 10** | P1 | AutoTest 新建弹窗缺少 `role="dialog"`/`aria-modal`/`label for`、`Escape` 关闭与焦点恢复；列表项不可键盘聚焦；`.wb-at-pill` 缺少暗色主题令牌 | `web/app/autotest.js` | **通过**（JSDOM 交互与 a11y 测试） | `webtest/tests/ux-aiux-08-10.test.mjs` 验证 `role="dialog"`、`aria-modal`、`label[for]`、打开聚焦 `#wbAtTitle`、切高级保留草稿、`Escape` 关闭并恢复焦点、列表项键盘 `Enter` 切换 |

---

## 2. 实际执行命令与结果汇总

1. `npm --prefix chatbot run build`：**通过**（`web/native-chat` 产物构建成功，2503 modules transformed）。
2. `npm --prefix chatbot test`：**失败**（50 passed / 7 failed files，442 passed / 31 failed tests；全部 7 个失败文件均为历史品牌从 `LoopForge 云端` / `快速接入` / `codebuddy` 迁移产生的既有断言差异，与本轮改动无关）。
3. `cd webtest && node --test --test-reporter=spec tests/composer-actions.test.mjs tests/composer-flow.test.mjs tests/project-wizard.test.mjs tests/app-shell.test.mjs tests/codereview-v2.test.mjs`：**通过**（21 / 21 passed, 0 failed）。
4. `go test -race -v ./internal/httpapi -run 'TestWebuddyAutoTest'`：**通过**（`TestWebuddyAutoTestSolidifyReplaySelfHealFirewallAndRollback` 与新增 `TestWebuddyAutoTestDrillCopyIsolationAndBusinessAssertionNeverHealed` 全部通过）。
5. `go test -race ./internal/httpapi -run 'TestWebuddyAutoTest|TestWebuddyCodeReview|TestCodeReview'`：**失败**（AutoTest 2 项全通过；存量 `TestWebuddyCodeReviewAndKBEndpoints` 在 `webuddy_core_test.go:108` 因 `/api/webuddy/kb/mcp` 权限校验返回 `当前账号下无权访问任何已注册代码仓库` 而失败，属既有测试夹具未注册仓库，与本轮改动无关）。
6. 真实浏览器 / 线上环境可视化端到端（暗色模式、键盘焦点、真机 CodeReview 异步轮询）：**未执行**。
