export type WorkspaceMode = "ask" | "plan" | "execute";
export type WorkspaceProvider = "claude-code" | "codex" | "muse";

export interface WorkspaceAttachment {
  name: string;
  mime: "text/plain" | "image/png" | "image/jpeg";
  data: string;
}

export interface RevisionInput {
  turn?: string;
  version: string;
  path: string;
  line: number;
  side: "before" | "after";
  text: string;
}
export interface ReviewedChange {
  path: string;
  previousPath?: string;
  status: string;
  before?: string;
  after?: string;
  dirty: boolean;
  untracked: boolean;
}

interface Run {
  run: string;
  generation: number;
}

/** The caller supplies a stable UUID for each distinct operation. */
export type WorkspaceRequest = { id: string } & (
  | { action: "pickProject" }
  | { action: "selectProject"; sessionRef: string }
  | { action: "checkFiles"; project: string; paths: string[] }
  | { action: "previewFile"; project: string; path: string; start?: number; end?: number }
  | { action: "inspect"; provider: WorkspaceProvider; project: string; sessionRef?: string }
  | { action: "start" | "resume"; ticket: string; trust: boolean; consent: boolean; mode?: WorkspaceMode }
  | (Run & { action: "capabilities" | "close" })
  | (Run & { action: "reconnect" | "poll"; after: number })
  | (Run & { action: "catalog" | "reload" })
  | (Run & { action: "invoke"; revision: string; entry: string; text: string })
  | (Run & { action: "review"; turn?: string })
  | (Run & RevisionInput & { action: "requestRevision" })
  | (Run & { action: "executePlan"; turn: string; text: string })
  | (Run & { action: "send"; text: string; attachments?: WorkspaceAttachment[] })
  | (Run & { action: "readContext"; path: string; start?: number; end?: number })
  | (Run & { action: "cancel"; turn: string })
  | (Run & { action: "permission"; turn: string; actionId: string; allow: boolean })
);

/** Provider declarations are evidence only. They never grant a host action. */
export interface WorkspaceInventory extends Run {
  version: 1;
  project: string;
  provider: WorkspaceProvider;
  source: string;
  agentVersion: string;
  revision: string | null;
  maxFrameBytes: number;
  maxTextBytes: number;
  providerLimitBytes: number | null;
  steering: boolean | null;
  verifiedChanges: boolean | null;
  probe: {
    model: string | null;
    image: boolean | null;
    video: boolean | null;
    audio: boolean | null;
    embeddedContext: boolean | null;
    loadSession: boolean | null;
    readOnly: boolean | null;
    onRequest: boolean | null;
    resumed: boolean | null;
  };
}

export type OutcomeStatus = "unknown" | "started" | "completed" | "failed" | "declined" | "cancelled";
export type WorkspaceDetail =
  | { kind: "toolProposal"; toolId: string | null }
  | { kind: "toolOutcome"; toolId: string | null; proposalSequence: number | null; status: OutcomeStatus }
  | { kind: "commandStatus"; toolId: string | null; exitCode: number | null; command: string | null; cwd: string | null; status: OutcomeStatus; proposalSequence: number | null }
  | { kind: "planRevision"; revision: string }
  | { kind: "userQuestion"; questionId: string | null; question: string }
  | { kind: "verifiedChange"; changeId: string };

export interface WorkspaceEvent extends Run {
  detail?: WorkspaceDetail;
  sequence: number;
  turn: string;
  actionId?: string;
  type: "text" | "toolStart" | "toolResult" | "patch" | "permission" | "capabilities" | "completed" | "cancelled" | "error";
  text: string;
}

type UnsupportedReason =
  | "engineMismatch" | "browser" | "invalid" | "closed" | "busy" | "projectChanged" | "unavailable" | "unqualified"
  | "accountChanged" | "unknownBilling" | "consentRequired" | "unsafeResume" | "stale" | "ambiguous" | "protocol";

export interface WorkspaceCommand {
  id: string;
  trigger: "/" | "$";
  label: string;
  description: string;
  source: string;
  hint: string;
  enabled: boolean;
}

export type WorkspaceReply =
  | { kind: "context"; text: string }
  | { kind: "files"; present: boolean[] }
  | { kind: "catalog"; provider: WorkspaceProvider; project: string; revision: string; entries: WorkspaceCommand[] }
  | { kind: "reloading" }
  | { kind: "unsupported"; reason: UnsupportedReason }
  | { kind: "cancelled" }
  | { kind: "project"; project: string; path: string }
  | { kind: "disclosure"; ticket: string; provider: WorkspaceProvider; account: string; path: string; signIn: boolean; apiBilling: boolean; resume: boolean; modes?: WorkspaceMode[] }
  | { kind: "review"; version: string; git: string; drift: boolean; incomplete: boolean; changes: ReviewedChange[] }
  | (Run & { kind: "started"; mode?: WorkspaceMode })
  | { kind: "accepted"; turn: string }
  | { kind: "closed" }
  | { kind: "capabilities"; items: string[]; inventory?: WorkspaceInventory }
  | (Run & { kind: "snapshot"; gap: boolean; disconnected: boolean; pendingActionId?: string; catalogRevision?: string; sequence: number; events: WorkspaceEvent[]; providerSessionId?: string; sessionRef?: string; turn?: string });

export type WorkspaceSession = (request: WorkspaceRequest) => Promise<WorkspaceReply>;

export const disabledWorkspace: WorkspaceSession = async () => ({ kind: "unsupported", reason: "browser" });
