import test from 'node:test';
import assert from 'node:assert/strict';
import { execFileSync } from 'node:child_process';
import fs from 'node:fs';
import path from 'node:path';

const BASE_URL = process.env.ADE_BASE_URL;
const REPO_DIR = process.env.ADE_REPO_DIR;
const PASSWORD = process.env.ADE_TEST_PASSWORD || 'ade-test-pass-2026';

assert.ok(BASE_URL, 'ADE_BASE_URL must be set');
assert.ok(REPO_DIR, 'ADE_REPO_DIR must be set');

function extractAuthCookie(res) {
  const cookies = typeof res.headers.getSetCookie === 'function'
    ? res.headers.getSetCookie()
    : [res.headers.get('set-cookie')].filter(Boolean);
  for (const raw of cookies) {
    const first = raw.split(';')[0].trim();
    if (first.startsWith('agentflow_user=')) {
      return first;
    }
  }
  return '';
}

async function api(cookie, method, urlPath, body) {
  const headers = { Origin: BASE_URL };
  if (cookie) headers.Cookie = cookie;
  if (body !== undefined) headers['Content-Type'] = 'application/json';
  const res = await fetch(`${BASE_URL}${urlPath}`, {
    method,
    headers,
    body: body !== undefined ? JSON.stringify(body) : undefined,
    redirect: 'manual',
  });
  const text = await res.text();
  let data = null;
  try {
    data = text ? JSON.parse(text) : null;
  } catch {
    data = text;
  }
  return { status: res.status, headers: res.headers, data, text };
}

async function loginAs(login) {
  const res = await api('', 'POST', '/api/auth/password', { login, password: PASSWORD });
  assert.equal(res.status, 200, `login ${login} failed: ${res.status} ${res.text}`);
  const cookie = extractAuthCookie(res);
  assert.ok(cookie, `missing auth cookie for ${login}`);
  return { cookie, user: res.data.user };
}

test('4-Pillar ADE Full API End-to-End Flow', async () => {
  // 0. Unauthenticated fail-closed check
  const unauth = await api('', 'GET', '/api/v1/work-items');
  assert.equal(unauth.status, 401, 'unauthenticated /api/v1/work-items must fail closed with 401');

  // 1. Login distinct roles: writer, reviewer, signer
  const writer = await loginAs('writer');
  const reviewer = await loginAs('reviewer');
  const signer = await loginAs('signer');
  assert.notEqual(writer.user.id, reviewer.user.id);
  assert.notEqual(reviewer.user.id, signer.user.id);

  // 2. Retired legacy routes return 404 (no compat shims)
  for (const legacy of ['/api/collab/topics', '/api/rooms', '/api/spaces']) {
    const r = await api(writer.cookie, 'GET', legacy);
    assert.equal(r.status, 404, `legacy route ${legacy} must be retired (404)`);
  }

  // 3. Natural-language Smart Entry -> Subtask -> Policy Attachment (0 CLI execution)
  const sePayload = {
    requestId: 'ade-e2e-se-1',
    projectId: 'platform',
    repositoryId: 'repo-ade-demo',
    prompt: '为内部鉴权边界补充自动化校验并开启隔离预览验证',
    assigneeUserId: writer.user.id,
    subtasks: [{ title: '核查 internal/auth/guard.go 边界逻辑' }],
  };
  const se1 = await api(writer.cookie, 'POST', '/api/v1/work-items/smart-entry', sePayload);
  assert.equal(se1.status, 201, `smart-entry failed: ${se1.text}`);
  assert.equal(se1.data.run, null, 'smart-entry without autoDispatch must not execute AI CLI');
  assert.equal(se1.data.subtasks.length, 1);

  const seReplay = await api(writer.cookie, 'POST', '/api/v1/work-items/smart-entry', sePayload);
  assert.equal(seReplay.status, 200);
  assert.equal(seReplay.data.deduplicated, true);
  assert.equal(seReplay.data.workItem.id, se1.data.workItem.id);

  const wiId = se1.data.workItem.id;
  const polRes = await api(writer.cookie, 'PUT', `/api/v1/work-items/${wiId}/policy`, {
    sopMode: 'scheduled',
    workflowId: 'ade-delivery-sop',
    scheduleCron: '0 9 * * 1-5',
    scheduleEnabled: true,
    verifyCmd: 'npm test',
    requireHeteroAi: true,
    requireHumanReview: true,
  });
  assert.equal(polRes.status, 200, `policy attach failed: ${polRes.text}`);
  assert.equal(polRes.data.workItem.policy.sopMode, 'scheduled');

  // 4. L2 Preset detection -> L2-to-L1 .webuddy/ade.yaml export & generate (high_risk_paths)
  const cL2 = await api(writer.cookie, 'GET', '/api/v1/repositories/repo-ade-demo/ade-contract');
  assert.equal(cL2.status, 200, cL2.text);
  assert.equal(cL2.data.hasL1Contract, false);
  assert.equal(cL2.data.tier, 'l2_preset');
  assert.equal(cL2.data.preset?.preset, 'node_server');

  const expRes = await api(writer.cookie, 'POST', '/api/v1/repositories/repo-ade-demo/ade-contract/export', {});
  assert.equal(expRes.status, 200, `export ade.yaml failed: ${expRes.text}`);
  assert.ok(fs.existsSync(path.join(REPO_DIR, '.webuddy', 'ade.yaml')));

  const genRes = await api(writer.cookie, 'POST', '/api/v1/repositories/repo-ade-demo/ade-contract/generate', { persist: true });
  assert.equal(genRes.status, 200, `generate ade.yaml failed: ${genRes.text}`);
  assert.ok(genRes.data.contract.high_risk_paths.includes('internal/auth/**'));

  const cL1 = await api(writer.cookie, 'GET', '/api/v1/repositories/repo-ade-demo/ade-contract');
  assert.equal(cL1.status, 200);
  assert.equal(cL1.data.hasL1Contract, true);
  assert.equal(cL1.data.l1Valid, true);
  assert.equal(cL1.data.tier, 'l1_contract');

  // 5. Commit generated .webuddy/ade.yaml in isolated demo repo and create Candidate V1 bound to TreeSHA
  execFileSync('git', ['-C', REPO_DIR, 'add', '.webuddy/ade.yaml']);
  execFileSync('git', ['-C', REPO_DIR, 'commit', '-m', 'add ade.yaml contract']);
  const commitSha = execFileSync('git', ['-C', REPO_DIR, 'rev-parse', 'HEAD'], { encoding: 'utf8' }).trim();
  const treeSha = execFileSync('git', ['-C', REPO_DIR, 'rev-parse', 'HEAD^{tree}'], { encoding: 'utf8' }).trim();

  const forgedCand = await api(writer.cookie, 'POST', `/api/v1/work-items/${wiId}/candidates`, {
    commitSha,
    treeSha: 'deadbeefdeadbeefdeadbeefdeadbeefdeadbeef',
    changedFiles: ['internal/auth/guard.go'],
  });
  assert.equal(forgedCand.status, 400, 'forged TreeSHA must fail validation');

  const candRes = await api(writer.cookie, 'POST', `/api/v1/work-items/${wiId}/candidates`, {
    commitSha,
    treeSha,
    writerKind: 'human',
    writerId: writer.user.loginName,
    writerFamily: 'anthropic',
    changedFiles: ['internal/auth/guard.go', 'server.js'],
  });
  assert.equal(candRes.status, 201, `create candidate failed: ${candRes.text}`);
  const candId = candRes.data.candidate.id;
  assert.equal(candRes.data.candidate.versionLabel, 'V1');
  assert.equal(candRes.data.candidate.treeSha, treeSha);

  // 6. TMH Impact + high_risk_paths BlindSpot detection & acknowledgement
  const tmhRes = await api(writer.cookie, 'GET', `/api/v1/work-items/${wiId}/candidates/${candId}/tmh-impact`);
  assert.equal(tmhRes.status, 200, tmhRes.text);
  assert.ok(tmhRes.data.highRiskHits.includes('internal/auth/guard.go'));
  assert.ok(tmhRes.data.blindSpots.length >= 1);

  const ackRes = await api(reviewer.cookie, 'POST', `/api/v1/work-items/${wiId}/candidates/${candId}/blindspots/ack`, {
    ackAll: true,
    note: '已逐项人工核验 internal/auth/guard.go 边界',
    action: 'manual_verified',
  });
  assert.equal(ackRes.status, 200, ackRes.text);
  assert.ok(ackRes.data.acknowledged >= 1);

  // 7. CodeReview (Writer != Reviewer) & ABA Challenge Protection
  // 7a. Writer self-review MUST be blocked (422 when ReviewerUserID == 0)
  const selfChallenge = await api(writer.cookie, 'POST', `/api/v1/work-items/${wiId}/candidates/${candId}/confirm-challenge`, {
    action: 'review_approve',
  });
  assert.equal(selfChallenge.status, 422, `writer self-review must return 422: ${selfChallenge.text}`);
  assert.equal(selfChallenge.data.code, 'self_review_forbidden');

  // 7b. Automated AI review blocks same writer (422) and same model family (422), passes hetero AI
  const aiSelf = await api(writer.cookie, 'POST', `/api/v1/work-items/${wiId}/candidates/${candId}/reviews/run`, {
    reviewerExecutor: writer.user.loginName,
    reviewerFamily: 'openai',
    verdict: 'pass',
  });
  assert.equal(aiSelf.status, 422);

  const aiPass = await api(writer.cookie, 'POST', `/api/v1/work-items/${wiId}/candidates/${candId}/reviews/run`, {
    reviewerExecutor: 'codex-reviewer',
    reviewerFamily: 'openai',
    source: 'ai',
    verdict: 'pass',
    summary: '异构模型审查通过',
  });
  assert.equal(aiPass.status, 200, aiPass.text);

  // 7c. Assign explicit reviewer & signer; test ABA oscillation (A -> B -> A) blocked 409
  const setRoles = await api(writer.cookie, 'PATCH', `/api/v1/work-items/${wiId}`, {
    reviewerUserId: reviewer.user.id,
    signerUserId: signer.user.id,
  });
  assert.equal(setRoles.status, 200);
  const origTitle = setRoles.data.workItem.title;

  const chalStale = await api(reviewer.cookie, 'POST', `/api/v1/work-items/${wiId}/candidates/${candId}/confirm-challenge`, {
    action: 'review_approve',
  });
  assert.equal(chalStale.status, 201, chalStale.text);

  await api(writer.cookie, 'PATCH', `/api/v1/work-items/${wiId}`, { title: '临时标题修改' });
  const backTitle = await api(writer.cookie, 'PATCH', `/api/v1/work-items/${wiId}`, { title: origTitle });
  assert.equal(backTitle.status, 200);

  const abaBlocked = await api(reviewer.cookie, 'POST', `/api/v1/work-items/${wiId}/candidates/${candId}/reviews`, {
    decision: 'approved',
    note: 'ABA stale check',
    challengeNonce: chalStale.data.nonce,
    expectedTreeSha: treeSha,
    expectedContextVersion: chalStale.data.contextVersion,
    expectedDecisionRevision: chalStale.data.decisionRevision,
    expectedRound: chalStale.data.round,
  });
  assert.equal(abaBlocked.status, 409, `ABA state change must return 409: ${abaBlocked.text}`);
  assert.equal(abaBlocked.data.code, 'aba_state_changed');

  // 7d. Fresh challenge succeeds once, replay blocked 409
  const chalFresh = await api(reviewer.cookie, 'POST', `/api/v1/work-items/${wiId}/candidates/${candId}/confirm-challenge`, {
    action: 'review_approve',
  });
  assert.equal(chalFresh.status, 201);

  const revOK = await api(reviewer.cookie, 'POST', `/api/v1/work-items/${wiId}/candidates/${candId}/reviews`, {
    requestId: 'ade-e2e-rev-ok',
    decision: 'approved',
    note: '独立复核确认无误',
    challengeNonce: chalFresh.data.nonce,
    expectedTreeSha: treeSha,
    expectedContextVersion: chalFresh.data.contextVersion,
    expectedDecisionRevision: chalFresh.data.decisionRevision,
    expectedRound: chalFresh.data.round,
  });
  assert.equal(revOK.status, 200, revOK.text);

  const revReplay = await api(reviewer.cookie, 'POST', `/api/v1/work-items/${wiId}/candidates/${candId}/reviews`, {
    requestId: 'ade-e2e-rev-replay',
    decision: 'approved',
    note: 'replay',
    challengeNonce: chalFresh.data.nonce,
    expectedTreeSha: treeSha,
    expectedContextVersion: chalFresh.data.contextVersion,
    expectedDecisionRevision: chalFresh.data.decisionRevision,
    expectedRound: chalFresh.data.round,
  });
  assert.equal(revReplay.status, 409);
  assert.equal(revReplay.data.code, 'challenge_replayed');

  // 8. Isolated Preview Launch + Fail-Closed _auth verification + Stop
  const prevLaunch = await api(reviewer.cookie, 'POST', `/api/v1/work-items/${wiId}/candidates/${candId}/preview/launch`, {});
  assert.equal(prevLaunch.status, 200, `preview launch failed: ${prevLaunch.text}`);
  assert.equal(prevLaunch.data.running, true);
  assert.equal(prevLaunch.data.previewTier, 'l1_contract');
  assert.ok(prevLaunch.data.authBootstrapUrl);

  const unauthSess = await api('', 'GET', '/app-preview/_s/invalid-sid/');
  assert.equal(unauthSess.status, 401);
  const unauthCandApi = await api('', 'GET', `/app-preview/_cand/${candId}/api/ping`);
  assert.equal(unauthCandApi.status, 401);

  const authEx = await api(reviewer.cookie, 'GET', prevLaunch.data.authBootstrapUrl);
  assert.equal(authEx.status, 302, `preview _auth must 302 redirect: ${authEx.status}`);
  const sessLoc = authEx.headers.get('location');
  assert.ok(sessLoc && sessLoc.startsWith('/app-preview/_s/'));
  const pingRes = await api(reviewer.cookie, 'GET', `${sessLoc.replace(/\/$/, '')}/api/ping`);
  assert.equal(pingRes.status, 200, pingRes.text);
  assert.equal(pingRes.data.ok, true);

  const prevStop = await api(reviewer.cookie, 'POST', `/api/v1/work-items/${wiId}/candidates/${candId}/preview/stop`, {});
  assert.equal(prevStop.status, 200);

  // 9. Autotest + ABA Signoff
  const atRes = await api(reviewer.cookie, 'POST', `/api/v1/work-items/${wiId}/candidates/${candId}/autotest/run`, {
    suite: 'smoke',
    status: 'passed',
  });
  assert.equal(atRes.status, 200, atRes.text);

  const chalSign = await api(signer.cookie, 'POST', `/api/v1/work-items/${wiId}/candidates/${candId}/confirm-challenge`, {
    action: 'signoff_accept',
  });
  assert.equal(chalSign.status, 201, chalSign.text);

  const signOK = await api(signer.cookie, 'POST', `/api/v1/work-items/${wiId}/candidates/${candId}/signoffs`, {
    requestId: 'ade-e2e-sign-ok',
    stage: 'business_accepted',
    env: 'staging',
    note: '业务签收通过：所有高风险边界改动必须先经过 TMH 影响扫描',
    challengeNonce: chalSign.data.nonce,
    expectedTreeSha: treeSha,
    expectedContextVersion: chalSign.data.contextVersion,
    expectedDecisionRevision: chalSign.data.decisionRevision,
    expectedRound: chalSign.data.round,
  });
  assert.equal(signOK.status, 200, signOK.text);
  assert.equal(signOK.data.workItem.deliveryStage, 'signed_off');
  assert.equal(signOK.data.workItem.status, 'completed');

  // 10. Taste Graph Distill -> KB Publish -> Rule Promotion
  const distillRes = await api(signer.cookie, 'POST', '/api/v1/taste/distill-from-work-item', { workItemId: wiId });
  assert.equal(distillRes.status, 200, distillRes.text);
  assert.ok(distillRes.data.count >= 1);

  const atomId = distillRes.data.distilled[0].id;
  const pubRes = await api(signer.cookie, 'POST', '/api/v1/taste/publish', {
    atomId,
    projectId: 'platform',
    scope: 'project',
    mandatory: true,
    promoteAsRule: true,
  });
  assert.equal(pubRes.status, 200, pubRes.text);
  assert.equal(pubRes.data.atom.status, 'published');
  assert.ok(pubRes.data.atom.sharedKbId);
  assert.ok(pubRes.data.ruleId);

  const reportRes = await api(writer.cookie, 'GET', '/api/v1/taste/report?projectId=platform');
  assert.equal(reportRes.status, 200);
  assert.ok(reportRes.data.atoms.some((a) => a.id === atomId && a.status === 'published'));

  const sharedKBRes = await api(signer.cookie, 'GET', '/api/webuddy/kb/shared');
  assert.equal(sharedKBRes.status, 200);
  assert.ok(JSON.stringify(sharedKBRes.data).includes(pubRes.data.atom.sharedKbId));

  // 11. ROI Ledger projection
  const roiRes = await api(signer.cookie, 'GET', `/api/v1/work-items/${wiId}/roi`);
  assert.equal(roiRes.status, 200, roiRes.text);
  assert.equal(roiRes.data.ok, true);
  assert.ok(roiRes.data.autoTestPassed >= 1);
  assert.ok(roiRes.data.blindSpotsAcknowledged >= 1);

  // 12. Read-only VS Code serving & write rejection
  const vsDesc = await api(reviewer.cookie, 'GET', `/api/v1/work-items/${wiId}/vscode?candidateId=${candId}`);
  assert.equal(vsDesc.status, 200, vsDesc.text);
  assert.equal(vsDesc.data.readOnly, true);
  assert.ok(vsDesc.data.url.includes('readonly=1'));

  const vsTree = await api(reviewer.cookie, 'GET', `/api/v1/work-items/${wiId}/vscode/tree?candidateId=${candId}`);
  assert.equal(vsTree.status, 200, vsTree.text);
  assert.ok(JSON.stringify(vsTree.data).includes('internal/auth/guard.go'));

  const vsFile = await api(reviewer.cookie, 'GET', `/api/v1/work-items/${wiId}/vscode/file?candidateId=${candId}&path=internal/auth/guard.go`);
  assert.equal(vsFile.status, 200, vsFile.text);
  assert.equal(vsFile.data.readOnly, true);
  assert.ok(vsFile.data.content.includes('EnforceTenantBoundary'));

  const vsWrite = await api(reviewer.cookie, 'POST', `/api/v1/work-items/${wiId}/vscode/file`, { content: 'mutated' });
  assert.equal(vsWrite.status, 403);
  assert.equal(vsWrite.data.code, 'read_only_vscode');

  const vsTerm = await api(reviewer.cookie, 'POST', `/api/v1/work-items/${wiId}/vscode/terminal`, { command: 'ls' });
  assert.equal(vsTerm.status, 403);
  assert.equal(vsTerm.data.code, 'read_only_vscode');
});
