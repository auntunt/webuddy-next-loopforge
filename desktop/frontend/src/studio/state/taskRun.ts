import type { CollabTopic } from '../client';

export interface StudioRunRef {
  commandId: string;
  threadId: string;
  messageId: string;
  environmentId: string;
  projectId: string;
}

export interface StudioThreadShell {
  id: string;
  environmentId: string;
  projectId: string;
  modelSelection?: { model?: string } | null;
  hasPendingApprovals?: boolean;
  hasPendingUserInput?: boolean;
  latestRun?: { status?: string } | null;
}

export function taskRun(topic: CollabTopic): StudioRunRef | null {
  try {
    const raw = JSON.parse(topic.metricsJson || '{}') as { studioRun?: Partial<StudioRunRef> };
    const r = raw?.studioRun;
    if (r?.threadId && r?.environmentId && r?.projectId) {
      return {
        commandId: r.commandId || '',
        threadId: r.threadId,
        messageId: r.messageId || '',
        environmentId: r.environmentId,
        projectId: r.projectId,
      };
    }
  } catch {
    // ignore malformed metricsJson
  }
  return null;
}
