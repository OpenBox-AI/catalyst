import type { RevisionInput, WorkspaceMode, WorkspaceAttachment, WorkspaceEvent, WorkspaceProvider, WorkspaceReply, WorkspaceSession } from "../../platform/workspace";
import { attachmentError, filesIn, settle, unsettled } from "./attachments";
import { toolName } from "../../ui/parts";
import { edit, submission, type Catalog, type Draft } from "./command-picker";

type Started = Extract<WorkspaceReply, { kind: "started" }>;
export type Project = Extract<WorkspaceReply, { kind: "project" }>;
interface Queued { id: string; draft: Draft }
export interface Conversation {
  mode?: WorkspaceMode;
  account?: string;
  executedPlan?: { turn: string; run: string };
  uncertainPlan?: string;
  planFailure?: { turn: string; message: string };
  queue?: Queued[];
  queuePaused?: boolean;
  queueSending?: string;
  lastQueuedTurn?: string;
  run: string;
  generation: number;
  provider: WorkspaceProvider;
  folder: Project;
  draft: Draft;
  catalog?: Catalog;
  messages: { turn: string; text: string; skill: boolean; attachments?: WorkspaceAttachment[] }[];
  events: WorkspaceEvent[];
  sequence: number;
  turn?: string;
  pending?: string;
  sessionRef?: string;
  providerSessionId?: string;
  uncertainTurn?: string;
  cancelling?: boolean;
  busy?: boolean;
  disconnected?: boolean;
  gap?: boolean;
  refreshingFailed?: boolean;
  error?: string;
  /** The error that asks for a choice about a linked file, until the choice is made. */
  hold?: string;
  scroll: { top?: number };
}

// Only a whole, completed answer to the latest request is a plan candidate.
// An earlier plan must not become executable again after a failed revision.
export function completedPlan(row: Conversation) {
  const last = row.events.at(-1);
  if (row.mode !== "plan" || row.turn || row.gap || row.uncertainTurn || row.uncertainPlan ||
    !last || last.type !== "completed" || last.sequence !== row.sequence ||
    row.messages.at(-1)?.turn !== last.turn || row.executedPlan?.turn === last.turn) return;
  const events = row.events.filter(e => e.turn === last.turn);
  if (events.some(e => e.run !== row.run || e.generation !== row.generation ||
    !["text", "completed"].includes(e.type) || e.detail?.kind === "userQuestion")) return;
  const text = events.filter(e => e.type === "text").map(e => e.text).join("");
  if (text.trim()) return { turn: last.turn, text };
}

export function canApprove(row: Conversation) {
  return !row.busy && !row.pending && !row.cancelling && !row.disconnected && !row.refreshingFailed &&
    !row.queue?.length && !row.queueSending && !row.error;
}

export function explanation(reply: WorkspaceReply) {
  if (reply.kind !== "unsupported") return "The agent returned an unexpected response.";
  return {
    engineMismatch: "The active Catalyst engine differs from the bundled version. Check Protection before connecting.",
    unqualified: "Catalyst couldn’t verify the features needed for this Workspace session. Check the agent again.",
    unavailable: "Check agent installation, sign-in and hooks in Protection.",
    browser: "Open the desktop app to connect a local agent.",
    unknownBilling: "Usage charges couldn’t be verified. Live sessions are unavailable.",
    invalid: "Check the selected project and message.",
    accountChanged: "The agent signed out or changed accounts. Check sign-in in Protection.",
    projectChanged: "The project changed. Choose its folder again.",
    busy: "The agent is busy. Try again shortly.",
    consentRequired: "Review the account and permissions before connecting.",
    closed: "This session is closed.",
    stale: "This selection expired. Check the project or select the command again.",
    ambiguous: "Couldn’t confirm the request. Check the agent before trying again.",
    protocol: "The agent returned an unreadable response.",
    unsafeResume: "This session can only be viewed.",
  }[reply.reason];
}

interface Operation { current: () => boolean; finish: (next?: Queued) => Promise<void> }
const target = ({ run, generation }: Conversation) => ({ run, generation, id: crypto.randomUUID() });

function validate(row: Conversation, draft: Draft) {
  if (!draft.text.trim() && !draft.attachments?.length) return { error: "Enter a message or attach a file." };
  if (draft.selection && row.mode && row.mode !== "execute") return { error: "Commands and skills need Make changes mode." };
  const problem = attachmentError(draft.attachments ?? [], draft.text);
  return problem ? { error: problem } : submission(draft, row.catalog, row.provider);
}

const awaitsRelease = (row: Conversation) => !!row.turn && !!row.queue?.length && !row.queuePaused && !row.busy && !row.disconnected;

// Native text coalescing can skip numbers. A replay gap returns the entire retained window.
function validWindow(row: Conversation, reply: Extract<WorkspaceReply, { kind: "snapshot" }>) {
  let cursor = reply.gap ? 0 : row.sequence;
  for (const event of reply.events) {
    if (event.run !== row.run || event.generation !== row.generation ||
        !Number.isSafeInteger(event.sequence) || event.sequence <= cursor) return false;
    cursor = event.sequence;
  }
  return cursor === reply.sequence;
}

export class WorkspaceStore {
  private rows: Conversation[] = [];
  private listeners = new Set<() => void>();
  private requests = new Map<string, string>();
  private verifyAfterWrite = new Set<string>();
  private reading?: ReturnType<typeof setInterval>;
  private readingNow = false;
  private verifying = new Set<string>();
  constructor(private host: WorkspaceSession) {}
  snapshot = () => this.rows;
  subscribe = (listener: () => void) => {
    this.listeners.add(listener);
    return () => { this.listeners.delete(listener); };
  };
  private publish(rows: Conversation[]) {
    this.rows = rows;
    // A queued message goes out when the agent finishes, also while another
    // page or conversation is open. Only such conversations are read here.
    if (!rows.some(awaitsRelease)) {
      clearInterval(this.reading);
      this.reading = undefined;
    } else this.reading ??= setInterval(() => void this.readWaiting(), 1800);
    this.listeners.forEach(fn => fn());
  }
  // One conversation after another: the host takes one request at a time.
  private async readWaiting() {
    if (this.readingNow) return;
    this.readingNow = true;
    try {
      for (const { run } of this.rows.filter(awaitsRelease)) await this.refresh(run);
    } finally { this.readingNow = false; }
  }
  // The host refuses a request as busy before it does anything with it, while it
  // serves another one. What nobody clicked comes back a little later, and the
  // conversation stays free for a click until then.
  private async verify(run: string) {
    if (this.verifying.has(run)) return;
    this.verifying.add(run);
    try {
      for (let tries = 1; this.get(run); tries++) {
        if (this.get(run)?.busy) return void this.verifyAfterWrite.add(run);
        if (!await this.refresh(run, "verify", tries < 40)) return;
        await new Promise(resolve => setTimeout(resolve, 500));
      }
    } finally {
      this.verifying.delete(run);
      // Asked for again while this one ran. A busy conversation does it when it finishes.
      if (!this.get(run)?.busy && this.verifyAfterWrite.delete(run)) void this.verify(run);
    }
  }
  private releaseLater(run: string, tries: number) {
    setTimeout(() => {
      const row = this.get(run);
      if (!row?.queue?.length || row.queuePaused || row.turn) return;
      if (row.busy) this.releaseLater(run, tries);
      else void this.deliver(run, row.queue[0], tries);
    }, 500);
  }
  private get(run: string) { return this.rows.find(row => row.run === run); }
  private update(run: string, change: Partial<Conversation>) {
    const pause = change.disconnected || change.refreshingFailed || change.pending || change.cancelling || change.uncertainTurn || change.error;
    this.publish(this.rows.map(row => row.run === run
      ? { ...row, ...change, ...(pause && row.queue?.length && { queuePaused: true }) } : row));
  }
  dispose() {
    for (const row of this.rows) void this.host({ ...target(row), action: "close" }).catch(() => {});
    this.requests.clear();
    this.verifyAfterWrite.clear();
    this.publish([]);
  }
  add({ run, generation, mode = "execute" }: Started, folder: Project, provider: WorkspaceProvider, draft: Draft,
    options?: { account?: string; execution?: { turn: string; text: string } }) {
    if (this.get(run)) return;
    const execution = options?.execution;
    this.publish([{ run, generation, mode, provider, folder, account: options?.account, draft, sequence: 0, events: [],
      messages: execution ? [{ ...execution, skill: false }] : [], turn: execution?.turn, scroll: {} }, ...this.rows]);
    if (execution) return;
    if (draft.text.trim() || draft.attachments?.length) void this.send(run);
  }
  bind(run: string, generation: number, providerSessionId: string, sessionRef: string) {
    const row = this.get(run);
    if (row && !row.sessionRef && row.generation === generation && row.providerSessionId === providerSessionId) {
      this.update(run, { sessionRef });
    }
  }
  edit(run: string, draft: Draft) {
    const row = this.get(run);
    const decided = row?.hold && row.hold === row.error && !(draft.text === row.draft.text && draft.asText === row.draft.asText);
    this.update(run, { draft, ...(decided && { error: undefined, hold: undefined }) });
  }

  async executePlan(run: string, turn: string, text: string) {
    const row = this.get(run);
    if (!row || !canApprove(row) || completedPlan(row)?.turn !== turn ||
      !text.trim() || text.includes("\0") || new TextEncoder().encode(text).length > 65536) return;
    const op = this.begin(row, true);
    this.update(run, { planFailure: undefined });
    try {
      const result = await this.host({ ...op.request, action: "executePlan", turn, text });
      if (!op.valid(result)) {
        if (result.kind === "started" && !this.get(result.run)) {
          await this.host({ action: "close", id: crypto.randomUUID(), run: result.run, generation: result.generation });
        }
        return;
      }
      if (result.kind === "unsupported" && result.reason !== "ambiguous") {
        this.update(run, { planFailure: { turn, message: explanation(result) } });
        return;
      }
      if (result.kind !== "started" || !result.run || this.get(result.run) ||
          !Number.isSafeInteger(result.generation) || result.generation <= row.generation ||
          (result.mode ?? "execute") !== "execute") throw new Error("Not sure it started");
      this.update(run, { executedPlan: { turn, run: result.run } });
      // The host already started the first turn under this request ID.
      this.add(result, row.folder, row.provider, { text: "" },
        { account: row.account, execution: { turn: op.request.id, text } });
      return result.run;
    } catch {
      if (op.current()) this.update(run, { uncertainPlan: turn,
        error: "Couldn’t confirm execution. Check the agent before starting another session." });
    } finally { op.finish(); }
  }

  enqueue(run: string) {
    const row = this.get(run);
    if (!row?.turn || row.busy || row.disconnected || row.refreshingFailed || row.cancelling || row.uncertainTurn) return;
    if (row.pending) return this.update(run, { error: "Review the pending action before queuing a message." });
    const queue = row.queue ?? [];
    if (queue.length >= 8) return this.update(run, { error: `Too many messages waiting. Remove one, or wait for ${toolName(row.provider)} to finish.` });
    const input = validate(row, row.draft);
    if ("error" in input) return this.update(run, { error: input.error });
    const add = (draft: Draft) => this.update(run, {
      draft: { text: "" }, error: undefined, queuePaused: !!queue.length && row.queuePaused,
      queue: [...queue, { id: crypto.randomUUID(), draft: structuredClone(draft) }],
    });
    if (!unsettled(row.draft).length) return add(row.draft);
    // Checked now, while the developer is still here to decide.
    return this.whileBusy(row, async op => {
      const draft = await this.settled(row, op, row.draft);
      if (draft) add(draft);
    });
  }

  private async whileBusy(row: Conversation, task: (op: Operation) => Promise<Queued | void>) {
    const op = this.begin(row, true);
    let next: Queued | void = undefined;
    try { next = await task(op); } finally { await op.finish(next ?? undefined); }
  }

  /** The draft once no @ word in it waits for a decision. Otherwise the chat says what to decide. */
  private async settled(row: Conversation, op: Operation, draft: Draft): Promise<Draft | undefined> {
    const result = await settle(draft, filesIn(this.host, row.folder.project));
    if (!op.current()) return;
    if ("draft" in result) return result.draft;
    this.update(row.run, "hold" in result ? { error: result.hold, hold: result.hold } : { error: explanation(result.failed) });
  }

  changeQueued(run: string, id: string, action: "up" | "down" | "remove" | Pick<Draft, "text" | "asText">) {
    const row = this.get(run);
    if (!row?.queue || row.busy) return;
    const queue = [...row.queue];
    const index = queue.findIndex(item => item.id === id);
    const item = queue[index];
    if (!item) return;
    if (typeof action === "object") {
      if (action.text.length > 65536) return;
      queue[index] = { id, draft: edit(action.asText ? { ...item.draft, asText: action.asText } : item.draft, action.text) };
    } else if (action === "remove") queue.splice(index, 1);
    else {
      const next = index + (action === "up" ? -1 : 1);
      if (!queue[next]) return;
      queue[index] = queue[next]!;
      queue[next] = item;
    }
    this.update(run, { queue, queuePaused: !!queue.length && (typeof action === "object" || row.queuePaused) });
  }

  pauseQueue(run: string) {
    const row = this.get(run);
    if (row?.queue?.length && !row.queuePaused) this.update(run, { queuePaused: true });
  }

  async resumeQueue(run: string) {
    const row = this.get(run);
    const first = row?.queue?.[0];
    if (!row || !first || !row.queuePaused || row.busy || row.pending || row.uncertainTurn || row.cancelling || row.disconnected || row.refreshingFailed) return;
    const result = validate(row, first.draft);
    if ("error" in result) return this.update(run, { error: result.error });
    const queue = row.queue!;
    if (queue.some(item => unsettled(item.draft).length)) return this.whileBusy(row, async op => {
      const checked: Queued[] = [];
      for (const item of queue) {
        const draft = await this.settled(row, op, item.draft);
        if (!draft) return;
        checked.push({ ...item, draft });
      }
      this.update(run, { queue: checked, queuePaused: false, error: undefined });
      if (!row.turn) return checked[0];
    });
    this.update(run, { queuePaused: false, error: undefined });
    if (!row.turn) await this.deliver(run, first);
  }

  // A write supersedes any outstanding poll, even if it finishes before the poll returns.
  private begin(row: Conversation, busy: boolean) {
    const request = target(row);
    this.requests.set(row.run, request.id);
    if (busy) this.update(row.run, { busy: true, error: undefined });
    const current = () => this.requests.get(row.run) === request.id;
    return {
      request,
      current,
      valid: (reply: WorkspaceReply) => {
        if (!current()) return false;
        if (reply.kind !== "unsupported" || reply.reason !== "accountChanged") return true;
        this.dispose();
        return false;
      },
      finish: async (next?: Queued) => {
        if (!current()) return;
        this.requests.delete(row.run);
        if (busy && this.get(row.run)) this.update(row.run, { busy: false });
        // The message first: a check that waits runs once it is delivered.
        const delivery = next && this.deliver(row.run, next);
        if (!this.requests.has(row.run) && !this.verifying.has(row.run) && this.verifyAfterWrite.delete(row.run)) void this.verify(row.run);
        await delivery;
      },
    };
  }

  reconnect(run: string) { return this.refresh(run, "reconnect"); }

  // A foreground check never resends input or starts a replacement process. It
  // leaves the queue as it was unless it finds something wrong.
  async verifyAccounts() {
    for (const row of this.rows) {
      const current = this.get(row.run);
      if (!current) continue;
      if (current.busy) this.verifyAfterWrite.add(row.run);
      else await this.verify(row.run);
    }
  }

  async refresh(run: string, check?: "reconnect" | "verify", mayWait = false): Promise<boolean | void> {
    const reconnect = !!check;
    const row = this.get(run);
    // Reconnect revalidates the account. A memory-only poll must never suppress it.
    if (!row || row.busy || (!reconnect && (row.disconnected || this.requests.has(run)))) return;
    if (check === "reconnect") this.pauseQueue(run);
    let release: Queued | undefined;
    const op = this.begin(row, reconnect);
    try {
      const reply = await this.host({ ...op.request, action: reconnect ? "reconnect" : "poll", after: row.sequence });
      if (!op.valid(reply)) return;
      // A poll comes back by itself.
      if ((!check || mayWait) && reply.kind === "unsupported" && reply.reason === "busy") return true;
      if (reply.kind !== "snapshot") {
        const closed = reply.kind === "unsupported" && reply.reason === "closed";
        this.update(run, { error: explanation(reply), refreshingFailed: !closed, disconnected: row.disconnected || closed });
        return;
      }
      if (reply.run !== run || reply.generation !== row.generation || reply.sequence < row.sequence || !validWindow(row, reply) ||
        (row.providerSessionId && reply.providerSessionId && row.providerSessionId !== reply.providerSessionId) ||
        (row.sessionRef && reply.sessionRef && row.sessionRef !== reply.sessionRef)) {
        this.update(run, { disconnected: true, error: "Couldn’t verify this session. Check the agent." });
        return;
      }
      const fresh = reply.events.filter(e => e.sequence > row.sequence);
      // Inspect only new terminal evidence. An idle snapshot or replayed
      // completion must never release an unsent follow-up.
      const completed = !!row.turn && !reply.turn && fresh.at(-1)?.type === "completed" &&
        fresh.at(-1)?.turn === row.turn && fresh.filter(e => e.type === "completed").length === 1;
      const interrupted = check === "reconnect" || reply.disconnected || reply.gap || row.cancelling || row.pending || reply.pendingActionId ||
        row.uncertainTurn || row.refreshingFailed || (!completed && row.turn !== reply.turn) ||
        (row.providerSessionId && !reply.providerSessionId) ||
        (row.catalog && reply.catalogRevision && row.catalog.revision !== reply.catalogRevision) ||
        fresh.some(e => e.type === "error" || e.type === "permission" || e.type === "cancelled" ||
          e.detail?.kind === "userQuestion" || e.detail?.kind === "planRevision" ||
          (e.type === "completed" && !completed) || (e.turn && e.turn !== row.turn));
      if (interrupted) this.pauseQueue(run);
      // The native host uses the send request ID as its turn ID. An idle snapshot
      // alone cannot establish whether the agent received the message.
      const confirmed = row.uncertainTurn && (reply.turn === row.uncertainTurn ||
        fresh.some(e => e.turn === row.uncertainTurn && e.type !== "capabilities"));
      if (reply.sequence !== row.sequence || reply.disconnected || row.disconnected || row.refreshingFailed ||
        reply.turn !== row.turn || reply.pendingActionId !== row.pending || (reply.gap && !row.gap) ||
        (reply.providerSessionId && !row.providerSessionId) || (reply.sessionRef && !row.sessionRef)) {
        this.update(run, {
          sequence: reply.sequence, disconnected: reply.disconnected, gap: row.gap || reply.gap,
          providerSessionId: reply.providerSessionId ?? row.providerSessionId, sessionRef: reply.sessionRef ?? row.sessionRef,
          turn: reply.turn, pending: reply.pendingActionId, refreshingFailed: false,
          cancelling: row.cancelling && reply.turn === row.turn,
          events: reply.gap ? reply.events.filter(e => e.type !== "capabilities") :
            fresh.length ? [...row.events, ...fresh.filter(e => e.type !== "capabilities")] : row.events,
          ...(confirmed && { uncertainTurn: undefined, error: undefined }),
        });
      }
      if (!reply.disconnected && (!row.catalog || (reply.catalogRevision && reply.catalogRevision !== row.catalog.revision) || fresh.some(e => e.type === "capabilities"))) {
        const catalog = await this.host({ ...target(row), action: "catalog" });
        // Without a list, or with an old one, the next read asks again.
        if (op.valid(catalog) && !(catalog.kind === "unsupported" && catalog.reason === "busy")) {
          const next = catalog.kind === "catalog" && catalog.project === row.folder.project && catalog.provider === row.provider ? catalog : undefined;
          if (!next || (row.catalog && next.revision !== row.catalog.revision)) this.pauseQueue(run);
          this.update(run, { catalog: next });
        }
      }
      const current = this.get(run);
      if (op.current() && completed && !interrupted && current?.queue?.length && !current.queuePaused) {
        release = current.queue[0];
      }
    } catch {
      if (op.current()) this.update(run, { refreshingFailed: true });
    } finally { await op.finish(release); }
  }

  async requestRevision(run: string, input: RevisionInput): Promise<boolean> {
    const row = this.get(run);
    if (!row || row.busy || row.turn || row.pending || row.cancelling || row.disconnected ||
        row.refreshingFailed || row.uncertainTurn || row.queue?.length || (row.mode && row.mode !== "execute")) return false;
    this.pauseQueue(run);
    const op = this.begin(row, true);
    const turn = op.request.id;
    const text = JSON.stringify({ path: input.path, side: input.side, line: input.line, version: input.version }) + "\n" + input.text;
    const messages = [...row.messages, { turn, text, skill: false }];
    try {
      const result = await this.host({ ...input, ...op.request, action: "requestRevision" });
      if (!op.valid(result)) return false;
      if (result.kind === "unsupported" && result.reason !== "ambiguous") {
        this.update(run, { error: result.reason === "stale" ? "Files changed. Refresh the review before sending." : explanation(result) });
        return false;
      }
      if (result.kind !== "accepted" || result.turn !== turn) throw new Error("Delivery uncertain");
      this.update(run, { turn, messages, error: undefined });
      return true;
    } catch {
      if (op.current()) this.update(run, { uncertainTurn: turn, messages, error: "Revision delivery uncertain. Check the agent." });
      return false;
    } finally { op.finish(); }
  }

  send(run: string) { return this.deliver(run); }

  private async deliver(run: string, queued?: Queued, tries = 0): Promise<void> {
    const row = this.get(run);
    if (!row || row.busy || row.turn || row.pending || row.cancelling || row.disconnected || row.refreshingFailed || row.uncertainTurn) return;
    if (queued && (row.queuePaused || row.queue?.[0] !== queued)) return;
    const draft = queued?.draft ?? row.draft;
    const input = validate(row, draft);
    if ("error" in input) return this.update(run, { error: input.error });
    if (!queued) this.pauseQueue(run);
    const { attachments } = draft;
    // Retire the queued item on acceptance or uncertain delivery only.
    // Never replace the independent composer draft with queued text.
    const retired = (turn: string) => queued
      ? { queue: row.queue!.slice(1), lastQueuedTurn: turn }
      : this.get(run)?.draft === draft ? { draft: { text: "" } } : {};
    const op = this.begin(row, true);
    if (queued) this.update(run, { queueSending: queued.id });
    const { request } = op;
    try {
      if (unsettled(draft).length && !await this.settled(row, op, draft)) return;
      const result = await this.host(input.entry && input.revision
        ? { ...request, action: "invoke", entry: input.entry, revision: input.revision, text: input.text }
        : { ...request, action: "send", text: input.text, ...(attachments?.length && { attachments }) });
      if (!op.valid(result)) return;
      if (queued && tries < 40 && result.kind === "unsupported" && result.reason === "busy") return this.releaseLater(run, tries + 1);
      if ((result.kind === "unsupported" && result.reason === "ambiguous") ||
        (queued && (result.kind !== "unsupported" && (result.kind !== "accepted" || result.turn !== request.id)))) {
        throw new Error("Delivery uncertain");
      }
      if (result.kind !== "accepted") {
        this.update(run, { error: explanation(result), catalog: undefined });
        return;
      }
      row.scroll.top = undefined;
      this.update(run, { turn: result.turn, ...retired(result.turn),
        messages: [...row.messages, { turn: result.turn, text: draft.text, attachments, skill: !!input.entry }] });
    } catch {
      if (op.current()) this.update(run, { error: "Delivery uncertain. Check the agent before starting another session.",
        uncertainTurn: request.id, ...retired(request.id),
        messages: [...row.messages, { turn: request.id, text: draft.text, attachments, skill: false }] });
    } finally {
      if (queued && op.current()) this.update(run, { queueSending: undefined });
      op.finish();
    }
  }

  async act(run: string, action: "close" | "reload" | "cancel" | "permission",
    decision?: { generation: number; turn: string; actionId?: string; allow?: boolean }) {
    const row = this.get(run);
    if (!row || row.busy) return;
    const { turn, pending } = row;
    if (action !== "close" && (row.disconnected || row.refreshingFailed || row.uncertainTurn || row.cancelling)) return;
    if ((action === "permission" || action === "cancel") &&
      (!turn || decision?.turn !== turn || decision.generation !== row.generation)) return;
    if (action === "permission" && decision?.allow && row.mode && row.mode !== "execute") return;
    if (action === "permission" && (!pending || decision?.actionId !== pending || typeof decision.allow !== "boolean")) return;
    if (action === "reload" && (turn || row.provider !== "codex")) return;
    this.pauseQueue(run);
    const op = this.begin(row, true);
    const base = op.request;
    try {
      const result = await this.host(action === "permission" ? { ...base, action, turn: turn!, actionId: pending!, allow: decision!.allow! }
        : action === "cancel" ? { ...base, action, turn: turn! } : { ...base, action });
      if (!op.valid(result)) return;
      if (action === "close" && (result.kind === "closed" || result.kind === "unsupported" && result.reason === "closed")) {
        this.publish(this.rows.filter(r => r.run !== run));
      } else if (action === "reload" && result.kind === "reloading") this.update(run, { catalog: undefined });
      else if (result.kind === "accepted" && result.turn === turn) this.update(run, { pending: undefined, cancelling: action === "cancel" });
      else this.update(run, { error: explanation(result), refreshingFailed: true });
    } catch {
      if (op.current()) this.update(run, { error: "Couldn’t confirm the request. Check the agent.", refreshingFailed: true });
    } finally { op.finish(); }
  }
}
