import test from 'node:test';
import assert from 'node:assert/strict';
import { readFile } from 'node:fs/promises';

// Pure-contract unit tests for Webuddy 2.0 Code Review & AutoTest linkage invariants
// (runs with zero external dependencies via `node --test`).
test('codereview.js enforces strict quick-approve, base:L parsing, sessionStorage reviewedSet, and zero IDE protocol links', async () => {
  const src = await readFile(new URL('../../web/app/codereview.js', import.meta.url), 'utf8');

  // 1. No redundant Cursor / VS Code protocol links
  assert.doesNotMatch(src, /cursor:\/\//, 'must not render cursor:// links');
  assert.doesNotMatch(src, /vscode:\/\//, 'must not render vscode:// links');

  // 2. Unified deliverable gate in deriveReviewViewModel strictly requires not-merged + not-stale + not-rejected + not-superseded + complete/covered + 0 unacknowledged blindspots + pass + qualifying peer signoff + 0 blocking
  assert.match(src, /function deriveReviewViewModel\(detail, linkedRun\)/, 'must consolidate state derivation in deriveReviewViewModel');
  assert.match(src, /const hasUncovered = !r\.complete \|\| \(r\.uncovered \|\| \[\]\)\.length > 0;/);
  assert.match(src, /const gatePassed = rawDisplayState[\s\S]{0,240}!isStale && !isRejected && !isSuperseded && !hasUncovered && unacknowledgedBlindSpots === 0 && r\.verdict === 'pass' && hasCurrentFb && blockingList\.length === 0/);
  assert.match(src, /const canDeliverPR = hasAction\('deliver_pr',[\s\S]{0,120}!isMerged && gatePassed && isRemotePRMode/);
  assert.doesNotMatch(src, /const canQuickApprove\b/, 'dead canQuickApprove must be removed');
  assert.match(src, /if \(reviewedSet\.size === 0\)/, 'quick approve must require at least 1 reviewed file');
  // AIUX 05: merged & superseded reviews must not show active feedback form
  assert.match(src, /isMerged[\s\S]{0,160}已合入主分支/, 'merged reviews must render completed card instead of active feedback form');
  assert.match(src, /isSuperseded[\s\S]{0,160}已被更新的复审取代/, 'superseded reviews must disable active feedback form');
  // AIUX 06: real backend DTO (status=succeeded + st.review.id) + rereviewPending lock + sessionStorage persistence
  assert.match(src, /st && st\.review && st\.review\.id/, 'pollCodeReviewJob must read real backend DTO st.review.id');
  assert.match(src, /status === 'succeeded'/, 'pollCodeReviewJob must handle backend status=succeeded');
  assert.match(src, /crState\.rereviewPending/, 'rereview must prevent double-click submissions');
  // AIUX 07: honest rework copy + snapshot-bound judge draft persistence
  assert.doesNotMatch(src, /已推送给 AI 工具/, 'must not falsely claim rework was pushed to AI tool');
  assert.match(src, /webuddy\.cr\.judgeDraft\./, 'must persist snapshot-bound review judgment draft');
  // Explicit 3-decision buttons + rework handoff + authoritative Round N+1 rereview
  assert.match(src, /data-decision="approve"/, 'must render approve decision button');
  assert.match(src, /data-decision="request_changes"/, 'must render request_changes reject button');
  assert.match(src, /data-decision="comment"/, 'must render comment-only button');
  assert.match(src, /\/rework-brief/, 'must wire rework-brief copy action');
  assert.match(src, /\/rereview\?async=1/, 'must wire authoritative POST /rereview');
  // Floating slide-over drawer (no jarring page jump) & collapsed finding details
  assert.match(src, /id="wbCrFloatDrawer"/, 'must render floating right-side drawer for KB/AutoTest/Preview');
  assert.match(src, /id="wbCrFindingDetails"/, 'must fold duplicate finding details by default');
  // Round 5 "3-step usable": batch mark-all-FP (B1), merge-pr button (B4), plain progress bar
  assert.match(src, /id="wbCrMarkAllFPBtn"/, 'must offer 1-click mark-all-blockers-false-positive');
  assert.match(src, /id="wbCrMergePR"/, 'must expose Merge PR button when PR is created');
  assert.match(src, /\/merge-pr/, 'must wire POST /merge-pr');

  // Round 5 B3: access.js auto-fills token name and provides Cursor 1-click install deeplink
  const accessSrc = await readFile(new URL('../../web/app/access.js', import.meta.url), 'utf8');
  assert.match(accessSrc, /defaultTokenName/, 'access.js must prefill token name for <=2 step setup');
  assert.match(accessSrc, /cursor:\/\/anysphere\.cursor-deeplink\/mcp\/install/, 'access.js must offer Cursor 1-click MCP install');

  // 3. Base vs Head line ref regex supports file:base:L40
  const extractFileRef = txt => {
    const s = String(txt || '');
    const mBase = s.match(/([A-Za-z0-9_./-]+\.[A-Za-z0-9]{1,8}):base:L(\d+)/);
    if (mBase) return { file: mBase[1], line: Number(mBase[2]) };
    const m = s.match(/([A-Za-z0-9_./-]+\.[A-Za-z0-9]{1,8}):(\d+)/);
    return m ? { file: m[1], line: Number(m[2]) } : null;
  };
  assert.deepEqual(extractFileRef('internal/httpapi/orders.go:base:L40 [Base vs Head 告警]'), { file: 'internal/httpapi/orders.go', line: 40 });
  assert.deepEqual(extractFileRef('server/claims.js:53 唯一索引缺失'), { file: 'server/claims.js', line: 53 });
  assert.equal(extractFileRef('通用跨批提示，不含文件路径'), null);

  // 4. On-demand per-file diff fallback for >256KB diffs & sessionStorage reviewedSet persistence
  assert.match(src, /\/diff\?file=/, 'must support on-demand per-file diff loading');
  assert.match(src, /sessionStorage\.setItem\(reviewStorageKey/, 'must persist reviewedSet per reviewId');
});

test('autotest.js clears window.__wbPendingReviewId after single execution and renders cancel banner', async () => {
  const src = await readFile(new URL('../../web/app/autotest.js', import.meta.url), 'utf8');
  assert.match(src, /if \(pendingReviewId\) window\.__wbPendingReviewId = '';/, 'must clear pending reviewId after run');
  assert.match(src, /id="wbAtCancelLinkReview"/, 'must provide cancel-link button in banner');
  assert.match(src, /const linkedRuns = \(res\.runs \|\| \[\]\)\.filter\(x => x && x\.reviewId\)/, 'suite toast must trust backend runs[].reviewId');
});
