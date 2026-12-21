import type { CollabTopic } from '../client';
import { runLabel } from '../state/taskPresentation';
import { taskRun, type StudioRunRef, type StudioThreadShell } from '../state/taskRun';

export { runLabel };

export function useTaskRun(topic: CollabTopic): {
  ref: StudioRunRef | null;
  thread: StudioThreadShell | null;
  status: string | undefined;
  label: string | undefined;
} {
  const ref = taskRun(topic);
  return { ref, thread: null, status: undefined, label: undefined };
}

export function RunProgress({ phase }: { phase?: string }) {
  if (!phase) return null;
  return <span data-wb="run-progress">{phase}</span>;
}
