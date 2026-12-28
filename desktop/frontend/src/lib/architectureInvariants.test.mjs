import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import test from 'node:test';

const source = (path) => readFileSync(new URL('../' + path, import.meta.url), 'utf8');

test('Tailwind is imported after the cascade layer order is set', () => {
  const css = source('index.css').replace(/\/\*[\s\S]*?\*\//g, '');
  assert.match(css, /^\s*@layer\s+theme,\s*base,\s*legacy,\s*components,\s*utilities;\s*@import\s+["']tailwindcss["'];/);
});

// Ignore delimiters in CSS comments and strings. Only inspect complete root statements
// and blocks, leaving nested media queries, variants and keyframes inside their layer.
function assertLegacyStylesheet(path) {
  const css = source(path).replace(/\/\*[\s\S]*?\*\/|"(?:\\.|[^"\\])*"|'(?:\\.|[^'\\])*'/g,
    (part) => part.startsWith('/*') ? ' ' : '""');
  let depth = 0;
  let start = 0;
  let layers = 0;
  for (const { index, 0: delimiter } of css.matchAll(/[{};]/g)) {
    if (delimiter === '}') {
      assert.ok(depth > 0, path + ' has an unmatched }');
      if (--depth === 0) start = index + 1;
    } else if (delimiter === '{') {
      if (depth++ === 0) {
        const header = css.slice(start, index).trim();
        assert.match(header, /^@layer\s+legacy$/, path + ' has an unlayered block: ' + header);
        layers++;
      }
    } else if (depth === 0) {
      assert.match(css.slice(start, index).trim(), /^@(import|reference)\s+/, path);
      start = index + 1;
    }
  }
  assert.equal(depth, 0, path + ' has unclosed blocks');
  assert.equal(css.slice(start).trim(), '', path + ' has trailing CSS');
  assert.ok(layers > 0, path + ' needs @layer legacy');
}

test('all Studio and Desk selectors belong to the legacy layer', () => {
  assertLegacyStylesheet('studio/webuddy-canvas.css');
  assertLegacyStylesheet('components/deskHome.css');
});

test('task state never infers dispatch from localized sentence prefixes', () => {
  assert.doesNotMatch(
    source('studio/state/taskState.ts'),
    /\bstartsWith\s*\(\s*(["'`])(?:执行项目：|已发起第|本机执行器|已交给 )\1/,
  );
});

test('all five Studio views use the shared monitor and delegate local freeze', () => {
  for (const name of ['TaskBoard', 'InfiniteCanvasView', 'TaskFocusView', 'FocusFlowCockpit', 'CanvasDetail']) {
    const view = source('studio/components/' + name + '.tsx');
    assert.match(view, /^import\s+\{[^}]*\bLiveWorkspaceMonitorBar\b[^}]*\}\s+from\s+['"]\.\/LiveWorkspaceMonitorBar['"]/m, name);
    assert.match(view, /<LiveWorkspaceMonitorBar[\s/>]/, name);
    assert.doesNotMatch(view, /\/candidates\/cand_local\/local-freeze/, name);
  }
});

test('both work item detail views use the shared controller and question list', () => {
  for (const name of ['CanvasDetail', 'TaskFocusView']) {
    const view = source('studio/components/' + name + '.tsx');
    assert.match(view, /^import\s+\{[^}]*\buseWorkItemDetailController\b[^}]*\}\s+from\s+['"]\.\.\/state\/useWorkItemDetailController['"]/m, name);
    assert.match(view, /\buseWorkItemDetailController\s*\(/, name);
    assert.match(view, /^import\s+\{[^}]*\bWorkItemQuestionList\b[^}]*\}\s+from\s+['"]\.\/WorkItemQuestionList['"]/m, name);
    assert.match(view, /<WorkItemQuestionList[\s/>]/, name);
  }
});
