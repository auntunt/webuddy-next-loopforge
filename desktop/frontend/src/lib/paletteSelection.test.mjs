import test from 'node:test';
import assert from 'node:assert/strict';
import {
  reconcilePaletteSelection,
  resolveEnterCommand,
  stepPaletteSelection,
} from './paletteSelection.ts';

test('P1-01: keeps selection pinned to command ID when dynamic task rows disappear so Enter never jumps to stop-daemon', () => {
  const waitingItems = [
    { id: 'loop:lp_1', label: '等待网页答复：月度导出' },
    { id: 'act:manage-tasks', label: '管理或取消进行中的后台任务（共 1 项）' },
    { id: 'act:quit-window', label: '关闭窗口，继续任务（1 项）' },
    { id: 'act:distill', label: '打开自我蒸馏知识图谱（Taste）' },
    { id: 'act:new-wt', label: '新建 / 绑定隔离 Git Worktree' },
    { id: 'act:theme', label: '切换深色 / 浅色外观' },
    { id: 'act:settings', label: '打开 Companion 设置' },
    { id: 'act:quit-stop', label: '停止后台并退出' },
  ];

  // User presses ArrowDown 4 times from initial index 0 -> reaches index 4 (act:new-wt).
  let sel = waitingItems[0].id;
  for (let i = 0; i < 4; i++) {
    sel = stepPaletteSelection(sel, waitingItems, 1);
  }
  assert.equal(sel, 'act:new-wt');

  // Peer replies & task completes -> first 3 dynamic task rows disappear, list shrinks to 5 items!
  // Under old numeric index 4, index 4 became act:quit-stop!
  const deliveredItems = waitingItems.slice(3);
  assert.equal(deliveredItems[4].id, 'act:quit-stop', 'sanity: old index 4 would have landed on act:quit-stop');

  const rec = reconcilePaletteSelection(sel, deliveredItems);
  assert.equal(rec.selectedId, 'act:new-wt');
  assert.equal(rec.disappeared, false);

  const hit = resolveEnterCommand(rec.selectedId, deliveredItems);
  assert.equal(hit?.id, 'act:new-wt', 'Enter MUST still execute New Worktree, never stop-daemon');
});

test('P1-01: clears selection and blocks Enter when the highlighted dynamic item itself disappears', () => {
  const before = [
    { id: 'loop:lp_1' },
    { id: 'act:manage-tasks' },
    { id: 'act:quit-stop' },
  ];
  const after = [
    { id: 'act:new-wt' },
    { id: 'act:quit-stop' },
  ];

  const rec = reconcilePaletteSelection('act:manage-tasks', after);
  assert.equal(rec.selectedId, null);
  assert.equal(rec.disappeared, true);
  assert.equal(resolveEnterCommand(rec.selectedId, after), null, 'blind Enter after active item vanishes must be a no-op');

  // ArrowDown recovers cleanly to first item; ArrowUp to last item.
  assert.equal(stepPaletteSelection(rec.selectedId, after, 1), 'act:new-wt');
  assert.equal(stepPaletteSelection(rec.selectedId, after, -1), 'act:quit-stop');
  assert.equal(before.length, 3);
});
