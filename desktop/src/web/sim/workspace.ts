import type { WorkspaceGovernance } from "./workspace-governance";
import type { SetupPrerequisites } from "../../platform/types";
import type { WorkspaceCommand, WorkspaceEvent, WorkspaceProvider, WorkspaceReply, WorkspaceSession } from "../../platform/workspace";

type Project = { session_ref: string; project_root: string };
type Ticket = { provider: WorkspaceProvider; project: string };
type Step = Pick<WorkspaceEvent, "type" | "text" | "actionId">;
interface Session extends Ticket {
  events: WorkspaceEvent[];
  queue: Step[];
  turn?: string;
  pending?: string;
  providerSessionId?: string;
}

function commands(provider: WorkspaceProvider, project: string): WorkspaceCommand[] {
  const codex = provider === "codex";
  const entry = (trigger: "/" | "$", label: string, description: string, source: string): WorkspaceCommand =>
    ({ trigger, label, description, source, id: provider + trigger + label, hint: "", enabled: true });
  return [
    entry("/", "compact", "Compact this conversation", codex ? "Codex" : "Claude Code"),
    entry(codex ? "$" : "/", "review", "Review the changes in " + project.split("/").pop(), codex ? "repo" : "project"),
    entry(codex ? "$" : "/", "explain", "Explain how the code works", "user"),
  ];
}

function scenario(text: string, turn: string, entry?: WorkspaceCommand): Step[] {
  if (entry?.label === "compact") return [{ type: "text", text: "Simulated conversation compacted." }, { type: "completed", text: "" }];
  const read = turn + "-read";
  const check = turn + "-check";
  const steps: Step[] = [
    { type: "text", text: entry ? `Using ${entry.trigger}${entry.label}. ` : "I’ll check the setup instructions. " },
    { type: "toolStart", actionId: read, text: "Read README.md" },
    { type: "toolResult", actionId: read, text: "## Setup\nRun npm install." },
    { type: "text", text: "The README uses npm install. " },
    { type: "toolStart", actionId: check, text: "git ls-files package-lock.json" },
    { type: "toolResult", actionId: check, text: "package-lock.json" },
    { type: "text", text: "The lockfile is committed, so npm ci can install the same package versions for everyone." },
  ];
  if (/\b(edit|change|fix|update|apply|write)\b/i.test(text)) {
    steps.push({ type: "permission", actionId: turn + "-edit", text: "Simulate updating README.md to use npm ci?" });
  } else {
    steps.push({ type: "completed", text: "" });
  }
  return steps;
}

/** Only the offline and explicit simulation modes create these in-memory sessions.
 * Advance one step per poll so switching or closing views never leaves timers behind. */
export function simulatedWorkspace(projects: Project[], prerequisites: () => Promise<SetupPrerequisites>, governance?: WorkspaceGovernance): WorkspaceSession {
  const tickets = new Map<string, Ticket>();
  const runs = new Map<string, Session>();
  const paths = new Set<string>();
  const stale = { kind: "unsupported", reason: "stale" } as const;
  const busy = { kind: "unsupported", reason: "busy" } as const;
  return async (request): Promise<WorkspaceReply> => {
    switch (request.action) {
      case "pickProject":
      case "selectProject": {
        const path = request.action === "pickProject"
          ? window.prompt("Simulated project folder", "/workspace/release-tools")?.trim()
          : projects.find((p) => p.session_ref === request.sessionRef)?.project_root;
        if (!path) return request.action === "pickProject" ? { kind: "cancelled" } : stale;
        paths.add(path);
        return { kind: "project", project: path, path };
      }
      case "checkFiles": return paths.has(request.project) ? { kind: "files", present: request.paths.map(path => path === "README.md") } : stale;
      case "previewFile": return { kind: "unsupported", reason: "browser" };
      case "inspect": {
        const { project, provider } = request;
        if (!paths.has(project)) return stale;
        if (request.sessionRef) return { kind: "unsupported", reason: "unsafeResume" };
        const tool = (await prerequisites()).tools.find((tool) => tool.provider === provider);
        if (!tool?.installed || tool.sign_in === "signed_out") return { kind: "unsupported", reason: "unavailable" };
        if (provider === "muse") return { kind: "unsupported", reason: "unknownBilling" };
        tickets.set(request.id, { project, provider });
        return { kind: "disclosure", ticket: request.id, provider, path: project, account: "Simulated account", signIn: false, apiBilling: false, resume: false };
      }
      case "resume": return { kind: "unsupported", reason: "unsafeResume" };
      case "review":
      case "requestRevision":
      case "executePlan": return { kind: "unsupported", reason: "invalid" };
      case "start": {
        if (request.mode && request.mode !== "execute") return { kind: "unsupported", reason: "invalid" };
        const ticket = tickets.get(request.ticket);
        if (!ticket) return stale;
        if (!request.trust) return { kind: "unsupported", reason: "consentRequired" };
        tickets.delete(request.ticket);
        runs.set(request.id, { ...ticket, events: [], queue: [] });
        return { kind: "started", run: request.id, generation: 1 };
      }
    }
    const { run, generation } = request;
    const session = runs.get(run);
    if (!session || generation !== 1) return { kind: "unsupported", reason: "closed" };
    const { provider, project, events, turn } = session;
    const revision = run;
    switch (request.action) {
      case "close":
        governance?.cancel(run);
        runs.delete(run);
        return { kind: "closed" };
      case "readContext": return { kind: "unsupported", reason: "browser" };
      case "capabilities":
        return { kind: "capabilities", items: provider === "codex" ? ["catalog", "cancel", "reload"] : ["catalog", "cancel"] };
      case "catalog":
        return { kind: "catalog", project, provider, revision, entries: commands(provider, project) };
      case "reload":
        if (turn) return busy;
        if (provider !== "codex") return { kind: "unsupported", reason: "unavailable" };
        session.queue.push({ type: "capabilities", text: "" });
        return { kind: "reloading" };
      case "invoke":
      case "send": {
        if (turn) return busy;
        const entry = request.action === "invoke" ? commands(provider, project).find((c) => c.id === request.entry) : undefined;
        if (request.action === "invoke" && (request.revision !== revision || !entry)) return stale;
        if (!entry && !request.text.trim() && !(request.action === "send" && request.attachments?.length)) return { kind: "unsupported", reason: "invalid" };
        session.turn = request.id;
        if (governance && /\bprotected\b/i.test(request.text)) {
          session.queue.push({ type: "text", text: "OpenBox is waiting for a decision about README.md." });
          session.providerSessionId = governance.ask(run, provider, project, allow => {
            session.queue.push({ type: "text", text: allow ? " OpenBox allowed the simulated request once." : " OpenBox kept the simulated request blocked." },
              { type: "completed", text: "" });
          });
        } else session.queue.push(...scenario(request.text, request.id, entry));
        return { kind: "accepted", turn: request.id };
      }
      case "permission":
      case "cancel": {
        if (!turn || turn !== request.turn) return stale;
        if (request.action === "cancel") {
          governance?.cancel(run);
          session.queue = [{ type: "cancelled", text: "Stopped" }];
        } else {
          const { actionId, allow } = request;
          if (session.pending !== actionId) return stale;
          if (allow) session.queue.push({ type: "patch", actionId, text: "--- a/README.md\n+++ b/README.md\n@@ -2 +2 @@\n-Run npm install.\n+Run npm ci." });
          session.queue.push({ type: "text", text: allow ? " Simulated edit complete." : " No changes made." }, { type: "completed", text: "" });
        }
        session.pending = undefined;
        return { kind: "accepted", turn };
      }
      case "reconnect":
      case "poll": {
        const gap = request.after > events.length;
        const step = session.queue.shift();
        if (step) {
          events.push({ ...step, run, generation, turn: turn ?? "", sequence: events.length + 1 });
          if (step.type === "permission") session.pending = step.actionId;
          if (step.type === "completed" || step.type === "cancelled") session.turn = undefined;
        }
        return { kind: "snapshot", run, generation, gap, providerSessionId: session.providerSessionId, disconnected: false, pendingActionId: session.pending,
          sequence: events.length, events: events.slice(gap ? 0 : request.after), turn: session.turn };
      }
    }
  };
}
