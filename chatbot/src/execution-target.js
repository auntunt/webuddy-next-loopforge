export function executionLocked(session) {
  // Legacy group sessions created with only a welcome message and no bound
  // executionTarget yet should stay unlocked so users can pick their executor.
  if (
    session?.groupMode &&
    !session?.executionTarget &&
    !session?.runId &&
    !session?.workspaceRunId &&
    !(session?.ownWorkspaceRunIds?.length) &&
    !session?.executor
  ) {
    return false;
  }
  return !!(session?.executionTargetLocked || session?.messages?.length ||
    session?.runId || session?.workspaceRunId || session?.ownWorkspaceRunIds?.length ||
    session?.parentSessionId || session?.taskId);
}
