import test from 'node:test';
import assert from 'node:assert/strict';
import {readFileSync} from 'node:fs';
import vm from 'node:vm';

const source = readFileSync(new URL('./collab.js', import.meta.url), 'utf8');

function makeResultEnv(candidate) {
  const nodes = new Map();
  const makeNode = () => ({
    dataset: {}, elements: {}, hidden: false, disabled: false, value: '', textContent: '', title: '', _html: '',
    classList: {add() {}, remove() {}, toggle() {}, contains: () => false},
    get innerHTML() { return this._html; },
    set innerHTML(v) { this._html = String(v ?? ''); },
    querySelector: () => null, querySelectorAll: () => [], contains: () => false,
    checkValidity: () => true, reportValidity: () => true, focus() {}, scrollIntoView() {}, select() {}, reset() {},
  });
  const root = {
    querySelectorAll: () => [],
    set innerHTML(html) {
      nodes.clear();
      nodes.set('.ct-pill-status', makeNode());
      for (const [, id] of html.matchAll(/ id="(\w+)"/g)) nodes.set('#' + id, makeNode());
      const doc = makeNode();
      doc.elements = {
        title: makeNode(), status: makeNode(), docMarkdown: makeNode(), baseBranch: makeNode(),
        headCommitSha: makeNode(), repositoryId: makeNode(), metricsJson: makeNode(),
        acceptanceCriteria: makeNode(), verifyCmd: makeNode(), maxAttempts: makeNode(), maxDurationSec: makeNode(),
      };
      nodes.set('#ctDoc', doc);
      nodes.set('#ctMarkdown', doc.elements.docMarkdown);
      const entry = makeNode();
      entry.elements = {bodyMarkdown: makeNode(), kind: makeNode(), stance: makeNode(), summary: makeNode(), agentName: makeNode(), commitSha: makeNode()};
      const follow = makeNode();
      follow.elements = {text: makeNode()};
      nodes.set('#ctEntry', entry);
      nodes.set('#ctFollow', follow);
    },
  };
  const $ = k => k === '#collabRoot' ? root : (k === '#collabView' ? {classList: {contains: () => false}} : nodes.get(k));
  const ctx = vm.createContext({
    $, crypto, AbortSignal, URL, CSS: {escape: s => s},
    location: {href: 'http://localhost:8095/#/collab', hash: '#collab:ct_1'},
    history: {pushState() {}, replaceState() {}},
    state: {projectFilter: 'proj-p', data: {projects: [{id: 'proj-p', name: 'P'}]}},
    document: {hidden: false, activeElement: null},
    navigator: {clipboard: {async writeText() {}}},
    setInterval: () => 1, clearInterval() {}, MutationObserver: class { observe() {} disconnect() {} },
    toast() {}, afConfirm: async () => true,
    escapeHTML: v => String(v ?? '').replaceAll('&', '&amp;').replaceAll('<', '&lt;').replaceAll('>', '&gt;').replaceAll('"', '&quot;'),
    renderMarkdown: v => String(v ?? ''),
    sessionStorage: {getItem: () => null, setItem() {}},
    FormData: class extends Map {},
    async api() { return {ok: true}; },
    async fetch() { throw new TypeError('blocked'); },
  });
  const ui = vm.runInContext(source + '\ncollabUI', ctx);
  ui.detail = {
    topic: {id: 'ct_1', slug: 'ct_1', projectId: 'proj-p', title: '导出', status: 'active', docMarkdown: '导出', updatedAt: '2026-12-15T01:00:00Z', contextVersion: 1},
    entries: [], sources: [], commands: [], rules: [], availableDevices: [],
    sheet: {deliveryStage: 'tech_ready', currentCandidate: candidate},
    run: {id: 'cdr_1', round: 1, status: 'done'},
  };
  ctx.collabRender();
  return nodes.get('#ctResult').innerHTML;
}

test('P1: collabResultHTML distinguishes applied rules (本轮已采用) from ordinary next-round rules (生效于下次)', () => {
  const html = makeResultEnv({
    id: 'dc_1', versionLabel: 'V1', sourceKind: 'loop_verified', evidenceComplete: true, verificationStatus: 'passed',
    appliedRules: [{id: 'r_old', version: 2, title: '强制脱敏', approvedBy: 'alice'}],
    nextRoundRules: [{id: 'r_new', version: 1, title: '建议按时间倒序', approvedBy: 'carol'}],
  });
  assert.match(html, /本轮已采用 1 条已批准规则/);
  assert.match(html, /强制脱敏/);
  assert.match(html, /另有 1 条新增普通规则（生效于下次）/);
  assert.match(html, /建议按时间倒序/);
});
