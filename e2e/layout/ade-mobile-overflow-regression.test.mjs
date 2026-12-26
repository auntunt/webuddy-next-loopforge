import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { chromium } from '@playwright/test';

test('ADE Focus & Taste Graph resist adversarial XSS and avoid horizontal overflow at 390px with long badges', async (t) => {
  const harnessCSS = readFileSync(new URL('../../web/app/harness-ui.css', import.meta.url), 'utf8');
  const warmCSS = readFileSync(new URL('../../web/app/warm-collab.css', import.meta.url), 'utf8');
  const adeCSS = readFileSync(new URL('../../web/app/ade-workitems.css', import.meta.url), 'utf8');
  const workitemsJS = readFileSync(new URL('../../web/app/ade-workitems.js', import.meta.url), 'utf8');
  const tasteJS = readFileSync(new URL('../../web/app/ade-taste-graph.js', import.meta.url), 'utf8');

  const browser = await chromium.launch({ headless: true });
  t.after(() => browser.close());
  const page = await browser.newPage({ viewport: { width: 390, height: 844 } });

  await page.setContent(`<!doctype html>
  <html lang="zh-CN" data-theme="light">
  <head>
    <meta charset="utf-8">
    <style>${harnessCSS}\n${warmCSS}\n${adeCSS}</style>
  </head>
  <body class="ade-mode-focus">
    <main id="collabView" class="page-view active"><div id="collabRoot"></div></main>
    <section id="tasteHost" style="max-width:1440px;margin:0 auto;padding:18px 24px;box-sizing:border-box"></section>
  </body>
  </html>`);

  const xss = (tag) => `<img src=x onerror="window.__xss.push('${tag}')"><svg onload="window.__xss.push('${tag}_svg')">`;
  const longToken = 'X'.repeat(120);

  await page.evaluate(({ workitemsJS, tasteJS, xssTitle, xssIntent, xssKey, xssAtomTitle, xssAtomRule, xssAdvice, longToken }) => {
    window.__xss = [];
    window.state = {
      projectFilter: 'proj_1',
      currentUser: { id: 202, name: 'Reviewer' },
      data: {
        projects: [{ id: 'proj_1', name: 'Proj ' + xssTitle }],
        repositories: [{ id: 'repo_1', projectId: 'proj_1', name: 'Repo', defaultBranch: 'main' }],
        workflows: [{ id: 'wf_1', name: 'WF' }],
        users: [{ id: 101, name: 'Writer' }, { id: 202, name: 'Reviewer' }],
      },
    };
    window.toast = () => {};
    window.open = () => {};

    const wi = {
      id: 'wi_xss_1',
      key: xssKey,
      projectId: 'proj_1',
      repositoryId: 'repo_1',
      title: xssTitle + ' ' + longToken,
      intentMarkdown: xssIntent,
      status: 'awaiting_review',
      deliveryStage: 'awaiting_review',
      activeRound: 1,
      contextVersion: 2,
      decisionRevision: 1,
      assigneeUserId: 101,
      assigneeName: 'Writer',
      reviewerUserId: 202,
      reviewerName: 'Reviewer',
      currentCandidateId: 'cand_1',
      baseBranch: 'main',
      policy: { sopMode: 'attached', workflowId: 'wf_1', scheduleCron: '0 9 * * *' },
    };
    const sheet = {
      workItem: wi,
      currentCandidate: {
        id: 'cand_1',
        workItemId: 'wi_xss_1',
        versionLabel: 'V1',
        treeSha: 'deadbeef' + longToken,
        writerId: 'codex',
        writerFamily: 'openai',
        appliedRules: [{ id: 'r1', title: 'Rule_' + longToken }],
        changedFiles: ['a.go'],
      },
      candidates: [{ id: 'cand_1', versionLabel: 'V1', treeSha: 'deadbeef' }],
      subtasks: [{ id: 'st_1', key: xssKey, title: 'Sub ' + xssTitle, status: 'open', deliveryStage: 'not_started' }],
      entries: [{ id: 'e_1', kind: 'comment', authorName: 'Auth ' + xssTitle, bodyMarkdown: 'Body ' + xssTitle }],
      formalReview: { valid: false, status: 'pending', reviewerName: 'Reviewer' },
      codeReview: { verdict: 'pass', reviewer: 'ai' },
      highRiskHits: ['internal/auth/' + longToken],
      blindSpots: [{ id: 'bs_1', status: 'open' }],
      traceReplayRows: [{ id: 'tr_1', ticketNo: 'TR-1', scene: 'Scene', beforeText: longToken, afterText: longToken, pinned: false }],
      autoTests: [{ status: 'passed', summary: 'ok' }],
      roi: { roiMultiple: 2.0, tokensUsed: 100, costCny: 0.01, estimatedManualHoursSaved: 1, blockingDefectsCaught: 0 },
    };

    window.api = async (url) => {
      if (url.startsWith('/api/v1/work-items?')) return { items: [wi], total: 1 };
      if (url.endsWith('/delivery-sheet')) return sheet;
      if (url.includes('/ade-contract')) return { hasContract: false, detectedPreset: 'node_server' };
      if (url.startsWith('/api/v1/taste/report')) {
        return {
          overallScore: 65,
          dimensions: [
            { id: 'architecture', label: '架构', saturation: 80, status: 'distilled', distilledCount: 1, candidateCount: 1 },
          ],
          blindSpotAdvice: [xssAdvice],
          atoms: [
            {
              id: 'ta_1',
              dimension: 'architecture',
              title: xssAtomTitle + ' ' + longToken,
              rule: xssAtomRule,
              status: 'published',
              sharedKbId: 'kb_' + longToken,
            },
          ],
        };
      }
      return {};
    };

    eval(workitemsJS);
    eval(tasteJS);
    return Promise.all([
      window.WebuddyADE.mountFocusWorkspace('#collabRoot', 'wi_xss_1'),
      window.WebuddyTasteGraph.loadReport(document.querySelector('#tasteHost'), 'proj_1'),
    ]);
  }, {
    workitemsJS,
    tasteJS,
    xssTitle: xss('wi_title'),
    xssIntent: `</textarea>${xss('intent')}`,
    xssKey: xss('wi_key'),
    xssAtomTitle: xss('atom_title'),
    xssAtomRule: xss('atom_rule'),
    xssAdvice: xss('advice'),
    longToken,
  });

  await page.waitForTimeout(150);

  const probe = await page.evaluate(() => ({
    xssHits: window.__xss,
    imgs: document.querySelectorAll('img[src="x"]').length,
    svgs: document.querySelectorAll('svg[onload]').length,
    scrollWidth: document.documentElement.scrollWidth,
    clientWidth: document.documentElement.clientWidth,
  }));

  assert.deepEqual(probe.xssHits, [], 'adversarial XSS payloads must never execute');
  assert.equal(probe.imgs, 0, 'XSS <img> tags must be escaped');
  assert.equal(probe.svgs, 0, 'XSS <svg> tags must be escaped');
  assert.ok(
    probe.scrollWidth <= probe.clientWidth,
    `390px viewport must not overflow horizontally with long badge labels: scrollWidth=${probe.scrollWidth} > clientWidth=${probe.clientWidth}`,
  );
});
