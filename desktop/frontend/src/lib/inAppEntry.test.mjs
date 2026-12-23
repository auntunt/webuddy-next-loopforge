import test from 'node:test';
import assert from 'node:assert/strict';
import {
  clearCanvasDetailDraft,
  deriveReusableRuleCandidate,
  loadCanvasDetailDraft,
  resolveInAppTopicEntry,
  saveCanvasDetailDraft,
} from './inAppEntry.ts';

test('resolveInAppTopicEntry routes pending loops and delivery items in-app without external jump', () => {
  const q = resolveInAppTopicEntry({
    topicId: 'topic-wexam-1',
    status: 'waiting_human',
    questionId: 'q-1',
  });
  assert.deepEqual(q, { kind: 'in_app_topic', topicId: 'topic-wexam-1', focus: 'questions' });

  const d = resolveInAppTopicEntry({
    collabTopicId: 'topic-wexam-2',
    status: 'in_review',
    title: '简答题防拖拽',
  });
  assert.deepEqual(d, { kind: 'in_app_topic', topicId: 'topic-wexam-2', focus: 'result' });

  const missing = resolveInAppTopicEntry({ title: '旧版工单' });
  assert.equal(missing.kind, 'missing_link');
  assert.match(missing.recoveryHint, /客户端内搜索/);
});

test('CanvasDetail draft store preserves unsent feedback and replies across returns', () => {
  const tid = 'topic-draft-preserve';
  clearCanvasDetailDraft(tid);
  saveCanvasDetailDraft(tid, {
    loopFeedback: '伊默未发出的验收意见：提示文案再直观一点',
    replyDrafts: { q1: '按 10 个汉字门槛处理' },
    teamChatText: '草稿消息',
    editing: true,
  });

  const restored = loadCanvasDetailDraft(tid);
  assert.equal(restored.loopFeedback, '伊默未发出的验收意见：提示文案再直观一点');
  assert.equal(restored.replyDrafts.q1, '按 10 个汉字门槛处理');
  assert.equal(restored.teamChatText, '草稿消息');
  assert.equal(restored.editing, true);

  clearCanvasDetailDraft(tid);
  const cleared = loadCanvasDetailDraft(tid);
  assert.equal(cleared.loopFeedback, '');
  assert.equal(cleared.editing, false);
});

test('deriveReusableRuleCandidate surfaces skippable candidate ONLY when reusable rework conclusion exists', () => {
  const singlePass = deriveReusableRuleCandidate({
    topicTitle: '首版一次通过',
    candidateCount: 1,
    currentVersionLabel: 'V1',
    currentEvidenceSummary: '首版通过',
    receipts: [{ stage: 'business_accepted', note: 'OK' }],
  });
  assert.equal(singlePass.eligible, false);

  const reworked = deriveReusableRuleCandidate({
    topicTitle: '简答题防拖拽',
    candidateCount: 2,
    currentVersionLabel: 'V2',
    currentEvidenceSummary: '补齐 drop/beforeinput 拦截并校验 10 个汉字门槛',
    receipts: [{ id: 'rcpt-1', stage: 'returned', note: '需补齐中文提示且防止拖拽绕过', actorName: '伊默' }],
  });
  assert.equal(reworked.eligible, true);
  assert.match(reworked.suggestedContent, /防拖拽|防止拖拽/);
  assert.equal(reworked.sourceEntryId, 'rcpt-1');
});
