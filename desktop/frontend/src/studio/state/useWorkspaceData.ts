import { useEffect, useState } from 'react';
import { useStableCallback } from '../adapters/utils';
import { webuddyCompanionApi as api, type CollabTopic, type CollabTopicDetail } from '../client';
import { loadTaskDetail } from './deliverySheet';

async function loadDetail(base: string, id: string) {
  const [detail, loop] = await Promise.all([
    loadTaskDetail(base, id),
    api
      .getCollabLoop(base, id)
      .then((r) => r.loop)
      .catch(() => null),
  ]);
  return { ...detail, loop };
}

export function useWorkspaceData(base: string) {
  const [topics, setTopics] = useState<CollabTopic[]>([]);
  const [details, setDetails] = useState<Record<string, CollabTopicDetail>>({});
  const [error, setError] = useState('');
  const [loading, setLoading] = useState(true);

  const apply = useStableCallback((detail: CollabTopicDetail) => {
    setDetails((old) => ({ ...old, [detail.topic.id]: detail }));
    setTopics((old) =>
      old.some((t) => t.id === detail.topic.id)
        ? old.map((t) => (t.id === detail.topic.id ? detail.topic : t))
        : [...old, detail.topic],
    );
  });

  const refresh = useStableCallback(async (id: string) => {
    const detail = await loadDetail(base, id);
    apply(detail);
    return detail;
  });

  const [removedId, setRemovedId] = useState('');
  function forget(id: string) {
    setTopics((old) => old.filter((t) => t.id !== id));
    setDetails(({ [id]: _removed, ...rest }) => rest);
    setRemovedId(id);
  }

  useEffect(() => {
    if (!base) return;
    let stopped = false;
    let timer: ReturnType<typeof setTimeout>;
    const versions = new Map<string, string>();
    let syncing = false;
    let resyncQueued = false;

    const wake = () => {
      if (!document.hidden) void sync();
    };

    const sync = async () => {
      if (stopped) return;
      if (syncing) {
        resyncQueued = true;
        return;
      }
      clearTimeout(timer);
      syncing = true;
      resyncQueued = false;
      let anyActive = false;
      try {
        const result = await api.fetchCollabTopics(base);
        if (stopped) return;
        const visible = (result.topics || []).filter((t) => t.id !== removedId);
        setTopics(visible);
        for (const topic of visible) {
          const version = `${topic.updatedAt}:${topic.entryCount}:${topic.sourceCount}:${topic.contextVersion ?? 0}:${topic.activeRound ?? 0}`;
          if (versions.get(topic.id) === version) continue;
          const detail = await loadDetail(base, topic.id).catch(() => null);
          if (!detail || stopped) continue;
          setDetails((old) => ({ ...old, [topic.id]: detail }));
          const hasPendingCmd = detail.commands?.some(
            (c) => c.status === 'queued' || c.status === 'claimed',
          );
          const hasActiveRun =
            detail.latestRun &&
            ['queued', 'queued_for_device', 'running', 'verifying'].includes(
              detail.latestRun.status ?? '',
            );
          const hasActiveLoop =
            detail.loop && ['queued', 'running', 'verifying'].includes(detail.loop.status);
          const hasOpenQuestion = detail.questions?.some(
            (q) => q.status === 'open' || q.status === 'replied',
          );
          const listTs = Date.parse(topic.updatedAt || '');
          const detailTs = Date.parse(detail.topic?.updatedAt || '');
          const sheetTs = Date.parse(detail.deliverySheet?.topic?.updatedAt || '');
          const detailLagging =
            (Number.isFinite(listTs) && Number.isFinite(detailTs) && detailTs < listTs) ||
            (Number.isFinite(sheetTs) && Number.isFinite(detailTs) && detailTs < sheetTs) ||
            (detail.topic?.status && detail.topic.status !== topic.status) ||
            (detail.workSummary?.state === 'waiting_review' &&
              Boolean(
                detail.deliverySheet?.formalReview?.valid &&
                  detail.deliverySheet?.formalReview?.status === 'approved',
              )) ||
            (detail.deliverySheet?.deliveryStage === 'business_accepted' &&
              detail.workSummary?.state !== 'completed');
          if (hasPendingCmd || hasActiveRun || hasActiveLoop || detailLagging) {
            anyActive = true;
          }
          if (
            !detail.deliveryError &&
            !hasActiveLoop &&
            !hasPendingCmd &&
            !hasActiveRun &&
            !hasOpenQuestion &&
            !detailLagging
          ) {
            versions.set(topic.id, version);
          }
        }
        setError('');
      } catch (e) {
        if (!stopped) setError(e instanceof Error ? e.message : String(e));
      }
      if (!stopped) {
        syncing = false;
        setLoading(false);
        if (resyncQueued) {
          resyncQueued = false;
          void sync();
          return;
        }
        timer = setTimeout(() => void sync(), anyActive ? 2500 : 8000);
      }
    };

    document.addEventListener('visibilitychange', wake);
    window.addEventListener('focus', wake);
    let es: EventSource | null = null;
    let sseTimer: ReturnType<typeof setTimeout> | null = null;
    const onServerEvent = () => {
      if (stopped) return;
      if (sseTimer) clearTimeout(sseTimer);
      sseTimer = setTimeout(() => {
        if (stopped) return;
        versions.clear();
        void sync();
      }, 150);
    };
    if (typeof EventSource !== 'undefined') {
      try {
        es = new EventSource(`${base.replace(/\/$/, '')}/api/v1/events`);
        es.addEventListener('work_item_changed', onServerEvent);
        es.addEventListener('candidate_changed', onServerEvent);
        es.addEventListener('review_changed', onServerEvent);
        es.addEventListener('preview_changed', onServerEvent);
        es.addEventListener('run_changed', onServerEvent);
      } catch {
        es = null;
      }
    }
    void sync();
    return () => {
      stopped = true;
      document.removeEventListener('visibilitychange', wake);
      window.removeEventListener('focus', wake);
      clearTimeout(timer);
      if (sseTimer) clearTimeout(sseTimer);
      if (es) es.close();
    };
  }, [base, removedId]);

  return { topics, details, error, loading, apply, refresh, forget };
}
