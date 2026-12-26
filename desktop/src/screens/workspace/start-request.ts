import type { WorkspaceProvider } from "../../platform/workspace";

/**
 * "Open Claude Code" anywhere in the app: the Workspace's start view, with that agent chosen and the
 * first prompt written, ready for the developer to pick the project and send. Agents run in the
 * Workspace, never in a separate Terminal window. The request is taken once, by the next start view.
 */
export interface StartRequest { provider: WorkspaceProvider; text: string }

let pending: StartRequest | null = null;

export function requestStart(request: StartRequest): void {
  pending = request;
}

/** Whether an Open is waiting for the Workspace's start view. */
export function hasStartRequest(): boolean { return pending !== null; }

export function takeStartRequest(): StartRequest | null {
  const request = pending;
  pending = null;
  return request;
}
