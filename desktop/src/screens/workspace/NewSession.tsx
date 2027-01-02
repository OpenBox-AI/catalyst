import { useEffect, useMemo, useRef, useState, type ReactNode } from "react";
import { Button } from "@/components/ui/button";
import { Checkbox } from "@/components/ui/checkbox";
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogTitle } from "@/components/ui/dialog";
import { DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuRadioGroup, DropdownMenuRadioItem, DropdownMenuSeparator, DropdownMenuTrigger } from "@/components/ui/dropdown-menu";
import { RadioGroup, RadioGroupItem } from "@/components/ui/radio-group";
import { cn } from "cn";
import { Explain } from "../../ui/explain";
import { useApp } from "../../app-context";
import type { SessionListEntry } from "../../cli/types";
import type { WorkspaceMode, WorkspaceProvider, WorkspaceReply } from "../../platform/workspace";
import { SegmentedControl } from "../../ui/controls";
import { Icon } from "../../ui/icons";
import { ToolLogo, toolName } from "../../ui/parts";
import { useShell } from "../../ui/window";
import Composer, { submission, type Draft } from "./Composer";
import { filesIn, settle } from "./attachments";
import { edit } from "./command-picker";
import { AgentNotSupported, useAgentSupport } from "./support";
import { takeStartRequest } from "./start-request";
import { explanation, type Project } from "./store";

interface Choice { path: string; ref?: string; folder?: Project }

export const AGENTS = ["claude-code", "codex", "muse"] as const;
const MODES: { value: WorkspaceMode; label: string }[] = [{ value: "execute", label: "Make changes" }, { value: "ask", label: "Ask" }, { value: "plan", label: "Plan only" }];
export const MODE_TEXT: Record<WorkspaceMode, string> = {
  execute: "The agent can run commands and change files, as far as its own settings allow.",
  ask: "Investigate without allowing changes to the project.",
  plan: "Review and edit a plan first. Approving it starts a new chat that carries it out.",
};
/** Projects offered as choices; the rest are a folder away. */
const MAX_PROJECTS = 6;
const lastPart = (path: string) => path.split(/[\\/]/).filter(Boolean).pop() || path;

/**
 * Starting a session: the project and agent chosen, the agent inspected for that folder (account,
 * billing, the modes it can restrict), consent where it needs it, then `start`. The New session
 * dialog and the Workspace's start view share it.
 */
function useStartSession({ rows, path, agent, started, lazy = false }: { rows: SessionListEntry[]; path?: string; agent?: string; started: (run: string) => void; lazy?: boolean }) {
  // "Open Claude Code" elsewhere in the app arrives here with its agent and first prompt.
  const [request] = useState(() => lazy ? takeStartRequest() : null);
  // The start view checks the agent only once the developer begins (focus or a click inside it), or
  // straight away when it was opened to start one.
  const [armed, arm] = useState(!lazy || request !== null);
  const { workspace, platform: { workspaceSession: host } } = useApp();
  const [picked, setPicked] = useState<Project[]>([]);
  const choices = (() => {
    const options = new Map<string, Choice>();
    for (const row of rows) if (row.project_root && !row.archived && !row.backup_id && !options.has(row.project_root))
      options.set(row.project_root, { path: row.project_root, ref: row.session_ref });
    for (const { folder } of workspace.snapshot()) options.set(folder.path, { path: folder.path, folder });
    for (const folder of picked) options.set(folder.path, { path: folder.path, folder });
    return [...options.values()];
  })();
  const [selection, select] = useState<Choice>();
  // Arriving from Open {agent}, nothing is chosen for you: the project is the first step. A later
  // New session starts from the last project.
  const [initial, setInitial] = useState(request ? undefined : choices.find(c => c.path === path) ?? choices[0]);
  const choice = selection ?? initial;
  useEffect(() => {
    if (!request && !initial && choices.length) setInitial(choices.find(c => c.path === path) ?? choices[0]);
  }, [initial, choices, path, request]);
  const [provider, choose] = useState<WorkspaceProvider>(request?.provider ?? (AGENTS.find(a => a === agent) ?? "claude-code"));
  const [mode, setMode] = useState<WorkspaceMode>("execute");
  const [draft, setDraft] = useState<Draft>({ text: request?.text ?? "" });
  const [consent, setConsent] = useState(false);
  const [attempt, retry] = useState(0);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const [checked, setChecked] = useState<{ folder: Project; info: Extract<WorkspaceReply, { kind: "disclosure" }> }>();
  const locked = useRef(false);
  const success = useRef(false);
  const alive = useRef(true);
  const [held, setHeld] = useState<{ draft: Draft; text: string }>();
  useEffect(() => {
    alive.current = true;
    return () => { alive.current = false; };
  }, []);
  useEffect(() => {
    let stale = false;
    setChecked(undefined);
    setConsent(false);
    setError("");
    if (!choice || !armed) return;
    async function inspect(c: Choice) {
      const folder = c.folder ?? await host({ id: crypto.randomUUID(), action: "selectProject", sessionRef: c.ref! });
      if (stale) return;
      if (folder.kind !== "project") return setError(explanation(folder));
      const info = await host({ id: crypto.randomUUID(), action: "inspect", project: folder.project, provider });
      if (stale) return;
      if (info.kind === "unsupported" && info.reason === "accountChanged") { workspace.dispose(); setDraft({ text: "" }); }
      if (info.kind === "disclosure" && info.provider === provider && !info.resume && info.path === folder.path) setChecked({ folder, info });
      else setError(explanation(info));
    }
    void inspect(choice).catch(() => { if (!stale) setError("Couldn’t check this agent. Try again."); });
    return () => { stale = true; };
  }, [choice, provider, attempt, host, armed]);

  // A preview holds the lines of a file in the project it was made for.
  const previewed = useRef(choice?.path);
  useEffect(() => {
    if (previewed.current === choice?.path) return;
    previewed.current = choice?.path;
    setDraft(d => d.attachments?.some(a => a.name.startsWith("@")) ? { ...d, attachments: d.attachments.filter(a => !a.name.startsWith("@")) } : d);
  }, [choice?.path]);

  async function pick() {
    if (locked.current) return;
    locked.current = true;
    setBusy(true);
    try {
      const folder = await host({ id: crypto.randomUUID(), action: "pickProject" });
      if (folder.kind === "cancelled") return;
      if (folder.kind !== "project") return setError(explanation(folder));
      const next = { path: folder.path, folder };
      setPicked([...picked, folder]);
      select(next);
    } catch { setError("Couldn’t open the folder chooser."); }
    finally { locked.current = false; setBusy(false); }
  }

  const project = checked?.folder.project;
  const checkFiles = useMemo(() => project ? filesIn(host, project) : undefined, [host, project]);
  const readContext = useMemo(() => project ? async (path: string, start?: number, end?: number) => {
    const reply = await host({ id: crypto.randomUUID(), action: "previewFile", project, path, start, end });
    if (reply.kind !== "context") throw new Error("Unavailable");
    return reply.text;
  } : undefined, [host, project]);
  const extra = checked && (checked.info.apiBilling || checked.info.signIn);
  const available = (option: WorkspaceMode) => option === "execute" ||
    (Array.isArray(checked?.info.modes) && checked.info.modes.includes(option));
  const ready = !!checked && checked.info.provider === provider && checked.folder.path === choice?.path && available(mode) && !error && (!extra || consent) && !("error" in submission(draft, undefined, provider));
  async function start() {
    if (!checked || !ready || locked.current) return;
    locked.current = true;
    setBusy(true);
    try {
      // Before the agent starts: a message that waits for a choice must not leave an idle agent behind.
      const first = await settle(draft, checkFiles!);
      if ("failed" in first) return setError(explanation(first.failed));
      if ("hold" in first) return setHeld({ draft, text: first.hold });
      if (!alive.current) return;
      const reply = await host({ id: crypto.randomUUID(), action: "start", ticket: checked.info.ticket, trust: true, consent,
        ...(mode !== "execute" && { mode }) });
      if (reply.kind === "unsupported" && reply.reason === "accountChanged") { workspace.dispose(); setDraft({ text: "" }); }
      if (reply.kind !== "started") return setError(explanation(reply));
      if (!alive.current || (reply.mode ?? "execute") !== mode) {
        if (alive.current) setError(`${toolName(provider)} didn’t switch to ${MODES.find(m => m.value === mode)?.label ?? mode}, so your message wasn’t sent. Try again.`);
        await host({ id: crypto.randomUUID(), action: "close", run: reply.run, generation: reply.generation });
        return;
      }
      success.current = true;
      workspace.add(reply, checked.folder, provider, first.draft, { account: checked.info.account });
      started(reply.run);
    } catch { setError(`${toolName(provider)} didn’t start. Make sure it’s signed in, then try again.`); }
    finally { locked.current = false; setBusy(false); }
  }
  // The chosen project always stays a choice, even past the first few.
  const shown = choices.slice(0, MAX_PROJECTS);
  if (choice && !shown.some(c => c.path === choice.path)) shown.push(choice);
  return { choices: shown, choice, select, pick, provider, choose, mode, setMode, available, draft, setDraft, consent, setConsent, extra, checked,
    checkFiles, readContext, held: held?.draft === draft ? held.text : undefined, error, busy, retry: () => retry(attempt + 1), ready, start, success, armed, arm: () => arm(true) };
}
type Start = ReturnType<typeof useStartSession>;

const CHIP = "flex min-w-0 cursor-pointer items-center gap-2 rounded-lg border bg-card px-3 py-1.5 text-sm font-medium has-[[data-state=checked]]:border-primary has-[[data-state=checked]]:bg-tint-brand has-disabled:cursor-default has-disabled:opacity-60";

function ProjectChoice({ s, label }: { s: Start; label: string }) {
  return <RadioGroup aria-label={label} className="flex flex-wrap gap-2" value={s.choice?.path ?? ""} disabled={s.busy || s.draft.preparing}
    onValueChange={value => s.select(s.choices.find(c => c.path === value))}>
    {s.choices.map(c => <label key={c.path} className={CHIP} title={c.path}>
      <RadioGroupItem value={c.path} className="sr-only" /><Icon name="folder" size={14} /><span data-user-content="" className="truncate">{lastPart(c.path)}</span>
    </label>)}
  </RadioGroup>;
}

function AgentChoice({ s }: { s: Start }) {
  return <RadioGroup aria-label="Coding agent" className="flex flex-wrap gap-2" value={s.provider} disabled={s.busy || s.draft.preparing} onValueChange={v => s.choose(v as WorkspaceProvider)}>
    {AGENTS.map(agent => <label key={agent} className={CHIP}>
      <RadioGroupItem value={agent} className="sr-only" /><ToolLogo provider={agent} small />{toolName(agent)}
    </label>)}
  </RadioGroup>;
}

function ModeChoice({ s }: { s: Start }) {
  return <SegmentedControl label="Mode" value={s.mode} disabled={s.busy} onChange={s.setMode}
    options={MODES.map(m => ({ ...m, disabled: !s.available(m.value) }))} />;
}

/** What starting needs the developer to know or agree to, or why it can't start yet. */
/**
 * An agent the Workspace can't run, said before a project is chosen: which check failed and what to use instead. It outranks the bare "unqualified" a check returns.
 */
function AgentBlock({ s, support }: { s: Start; support: ReturnType<typeof useAgentSupport> }) {
  const blocked = support.blocked(s.provider);
  if (!blocked) return null;
  return <AgentNotSupported support={blocked} others={support.others(s.provider)} checking={support.checking}
    onUse={s.choose} onCheck={() => { support.check(); s.retry(); }} />;
}

function Disclosure({ s, close, support }: { s: Start; close?: () => void; support: ReturnType<typeof useAgentSupport> }) {
  const shell = useShell();
  const { platform: { workspaceSimulation } } = useApp();
  if (support.blocked(s.provider)) return null;
  if (s.error) return <div role="alert" className="text-sm">{s.error}
    <div className="mt-1 flex gap-2"><Button variant="outline" size="sm" disabled={s.busy} onClick={s.retry}>Check again</Button>
      <Button variant="ghost" size="sm" disabled={s.busy} onClick={() => { close?.(); shell.navigate("protection"); }}>Open Protection</Button></div>
  </div>;
  if (!s.armed) return null;
  if (!s.checked) return <p role="status" className="text-sm text-muted-foreground">{s.choice ? "Checking agent…" : "Choose a folder to begin."}</p>;
  return <div className="flex flex-col gap-2 text-sm wrap-anywhere">
    <p data-user-content="" className="text-muted-foreground">{s.checked.info.account} · {s.checked.info.path}</p>
    {!workspaceSimulation && <p className="text-xs text-muted-foreground">Before you start: {toolName(s.provider)} will be able to run commands and change files in this folder. Catalyst keeps copies of changed files while the chat is open so you can review them. Messages count toward your {toolName(s.provider)} plan (or are charged to your API account).</p>}
    {s.extra && <label className="flex gap-2"><Checkbox checked={s.consent} onCheckedChange={v => s.setConsent(v === true)} disabled={s.busy} />I understand</label>}
  </div>;
}

function ModeNote({ s }: { s: Start }) {
  return <div id="mode-details" className="text-xs text-muted-foreground">
    {s.available(s.mode) && <p>{MODE_TEXT[s.mode]}</p>}
    {s.checked && (!s.available("ask") || !s.available("plan")) && <p>
      {(["ask", "plan"] as const).filter(item => !s.available(item)).map(item => item === "ask" ? "Ask" : "Plan").join(" and ")}
      {" isn’t available: Catalyst can’t limit this agent’s actions in this mode."}
    </p>}
  </div>;
}

const FIELD = "flex flex-col gap-2 text-sm";
const LABEL = "text-sm font-semibold text-foreground";

/** The New session dialog: project, coding agent, mode and an optional first message. */
export default function NewSession({ rows, path, close, started }: {
  rows: SessionListEntry[]; path?: string; close: () => void; started: (run: string) => void;
}) {
  const { platform: { workspaceSimulation } } = useApp();
  const s = useStartSession({ rows, path, started });
  const support = useAgentSupport();
  return <Dialog open onOpenChange={open => { if (!open && !s.busy) close(); }}>
    <DialogContent className="max-h-[90dvh] overflow-y-auto" onCloseAutoFocus={event => { if (s.success.current) event.preventDefault(); }}>
      <div className="flex flex-col gap-1">
        <DialogTitle>New chat</DialogTitle>
        <DialogDescription className={workspaceSimulation ? undefined : "sr-only"}>{workspaceSimulation ? "Simulation only. No agent connects or changes files." : "Choose a project and agent for a new conversation."}</DialogDescription>
      </div>
      <div className={FIELD}>
        <span className={LABEL}>Project</span>
        <div className="flex flex-wrap items-center gap-2">
          <ProjectChoice s={s} label="Project" />
          <Button variant="outline" size="sm" disabled={s.busy || s.draft.preparing} onClick={() => void s.pick()}>Choose folder…</Button>
        </div>
      </div>
      <div className={FIELD}><span className={LABEL}>Coding agent</span><AgentChoice s={s} /></div>
      <div className={FIELD}><span className={LABEL}>Mode</span><ModeChoice s={s} /><ModeNote s={s} /></div>
      <AgentBlock s={s} support={support} />
      <Disclosure s={s} close={close} support={support} />
      <div className={FIELD}>
        <span className={LABEL}>First message (optional)</span>
        <Composer provider={s.provider} draft={s.draft} onChange={s.setDraft} onSend={() => void s.start()} initial disabled={s.busy} readContext={s.readContext} checkFiles={s.checkFiles} label="First message (optional)" placeholder="" />
        {s.held && <p role="alert">{s.held}</p>}
      </div>
      <DialogFooter>
        <Button variant="outline" disabled={s.busy} onClick={close}>Cancel</Button>
        <Button disabled={!s.ready || s.busy} onClick={() => void s.start()}>Start chat</Button>
      </DialogFooter>
    </DialogContent>
  </Dialog>;
}

/** Ideas for a first message; picking one fills the message, it never sends it. */
export const SUGGESTIONS = ["Read the README and tell me how to run the tests.", "Explain how this project is organized", "Find and fix a failing test"];

type StepState = "current" | "done" | "waiting";

/** One numbered step of starting a chat: a tick once done, the blue number and edge while it is next. */
function Step({ n, title, state, aside, children }: { n: number; title: string; state: StepState; aside?: ReactNode; children: ReactNode }) {
  return <section aria-label={`Step ${n}: ${title}`} data-step-state={state}
    className={cn("flex gap-3.5 border-t px-5 py-4 first:border-t-0", state === "current" && "bg-tint-brand/40 shadow-[inset_3px_0_0_var(--color-primary)]")}>
    <span aria-hidden="true" className={cn("flex size-6 flex-none items-center justify-center rounded-full text-xs font-semibold",
      state === "done" ? "bg-tint-success text-badge-success-fg" : state === "current" ? "bg-primary text-primary-foreground" : "border border-input text-muted-foreground")}>
      {state === "done" ? <Icon name="check" size={14} className="[&_path]:stroke-[3]" /> : n}
    </span>
    <div className="flex min-w-0 flex-1 flex-col gap-2.5">
      <div className="flex items-baseline justify-between gap-3">
        <h3 className="font-sans text-sm font-semibold text-foreground">{title}{state === "done" && <span className="sr-only"> (done)</span>}</h3>{aside}
      </div>
      {children}
    </div>
  </section>;
}

/** The agents as cards with the installed version: the chosen one outlined. */
function AgentCards({ s, support }: { s: Start; support: ReturnType<typeof useAgentSupport> }) {
  return <RadioGroup aria-label="Coding agent" className="grid grid-cols-3 gap-2" value={s.provider} disabled={s.busy || s.draft.preparing} onValueChange={v => s.choose(v as WorkspaceProvider)}>
    {AGENTS.map(agent => <label key={agent} className="flex min-w-0 cursor-pointer items-center gap-2.5 rounded-lg border bg-card px-3 py-2 has-[[data-state=checked]]:border-primary has-[[data-state=checked]]:bg-tint-brand has-[[data-state=checked]]:ring-1 has-[[data-state=checked]]:ring-primary has-disabled:cursor-default has-disabled:opacity-60">
      <RadioGroupItem value={agent} className="sr-only" /><ToolLogo provider={agent} small />
      <span className="flex min-w-0 flex-col leading-tight"><span className="truncate text-sm font-semibold text-foreground">{toolName(agent)}</span>
        {support.support[agent]?.version && <span className="truncate text-xs text-muted-foreground">{support.support[agent]!.version}</span>}</span>
    </label>)}
  </RadioGroup>;
}

/** Execute, Ask or Plan, as one small menu: each says what it does, and why it is off when it is. */
function ModeMenu({ s }: { s: Start }) {
  const name = toolName(s.provider);
  const off = MODES.filter(m => !s.available(m.value));
  return <DropdownMenu modal={false}>
    <DropdownMenuTrigger asChild>
      <Button type="button" variant="outline" size="sm" className="h-8 gap-1.5" disabled={s.busy} aria-label={`Mode: ${MODES.find(m => m.value === s.mode)!.label}`}>
        {MODES.find(m => m.value === s.mode)!.label}<Icon name="down" size={14} />
      </Button>
    </DropdownMenuTrigger>
    <DropdownMenuContent align="end" className="w-72">
      <DropdownMenuRadioGroup value={s.mode} onValueChange={v => s.setMode(v as WorkspaceMode)}>
        {MODES.map(m => <DropdownMenuRadioItem key={m.value} value={m.value} disabled={!s.available(m.value)} className="items-start py-2">
          <span className="flex flex-col"><span className="font-semibold">{m.label}{!s.available(m.value) && s.checked ? ` · not available for ${name}` : ""}</span>
            <span className="text-xs text-muted-foreground">{MODE_SHORT[m.value]}</span></span>
        </DropdownMenuRadioItem>)}
      </DropdownMenuRadioGroup>
      {s.checked && off.length > 0 && <>
        <DropdownMenuSeparator />
        <p className="px-2 py-1.5 text-xs text-muted-foreground">{off.map(m => m.label).join(" and ")} aren’t available for this agent yet, because Catalyst can’t limit what it does in those modes.</p>
      </>}
    </DropdownMenuContent>
  </DropdownMenu>;
}

const MODE_SHORT: Record<WorkspaceMode, string> = {
  execute: "Runs commands and changes files. Each action is checked.",
  ask: "Answers without changing files.",
  plan: "Writes a plan for you to approve first.",
};

/** "Claude Team · you@…" → "Claude Team": the plan, not the address. */
const planOf = (account: string) => account.split(" · ")[0] || account;

/**
 * The Workspace's start view, with nothing open: one card, three steps. Project comes first and
 * nothing is chosen for you when you arrive from Open {agent}; a later New session starts from your
 * last project and agent, so it is one glance and Send. Agent shows each version, and says so in
 * place when one can't run. Message holds the first prompt, the mode menu and Send, which waits for
 * the steps above it.
 */
export function StartView({ rows, path, started, footer }: { rows: SessionListEntry[]; path?: string; started: (run: string) => void; footer?: ReactNode }) {
  const s = useStartSession({ rows, path, started, lazy: true });
  const support = useAgentSupport();
  const [changing, setChanging] = useState(false);
  const blocked = support.blocked(s.provider);
  const name = toolName(s.provider);
  const canStart = s.ready && !!s.draft.text.trim();
  const projectState: StepState = s.choice && !changing ? "done" : "current";
  const agentState: StepState = blocked ? (projectState === "done" ? "current" : "waiting") : "done";
  const messageState: StepState = projectState === "done" && agentState === "done" ? "current" : "waiting";
  const others = SUGGESTIONS.filter(text => text.trim() !== s.draft.text.trim());
  const sendNote = !s.choice ? "Choose a project, then send it. Nothing runs until you do."
    : blocked ? `Choose an agent that can run, then send it.`
    : !s.checked && !s.error ? (s.armed ? "Checking the agent for this project…" : "Ready when you are.")
    : null;
  return <div className="mx-auto flex w-full max-w-2xl flex-col gap-4 px-5 py-10 sm:px-8" onFocusCapture={s.arm} onPointerDownCapture={s.arm}>
    <div>
      <h2 className="font-heading text-2xl font-semibold text-foreground">Start a new chat</h2>
      <p className="text-secondary-foreground">Catalyst checks each action against what you ask for.</p>
    </div>
    <div className="overflow-hidden rounded-2xl border bg-card shadow-xs">
      <Step n={1} title="Project" state={projectState}>
        {projectState === "done" && s.choice
          ? <div className="flex items-center gap-2.5 rounded-lg bg-muted px-3 py-2.5">
              <Icon name="folder" size={18} className="flex-none text-secondary-foreground" />
              <div className="min-w-0 flex-1 leading-tight">
                <div data-user-content="" className="truncate text-sm font-semibold text-foreground">{lastPart(s.choice.path)}</div>
                <div data-user-content="" className="truncate text-xs text-muted-foreground" title={s.choice.path}>{s.choice.path}</div>
              </div>
              <Button variant="link" size="sm" disabled={s.busy} onClick={() => setChanging(true)}>Change</Button>
            </div>
          : <>
              <p className="text-sm text-secondary-foreground">{name} works inside one folder. Choose the project to start in.</p>
              <div className="flex flex-wrap items-center gap-2">
                <Button size="sm" disabled={s.busy || s.draft.preparing} onClick={() => { setChanging(false); void s.pick(); }}><Icon name="folder" size={16} />Choose a folder…</Button>
                {changing && s.choice && <Button variant="ghost" size="sm" onClick={() => setChanging(false)}>Use this folder</Button>}
              </div>
              {s.choices.length > 0 && <div className="flex flex-col gap-1.5">
                <span className="text-xs text-muted-foreground">Recent</span>
                <ProjectChoice s={{ ...s, select: (c) => { setChanging(false); s.select(c); } }} label="Recent projects" />
              </div>}
            </>}
      </Step>
      <Step n={2} title="Agent" state={agentState}>
        <AgentCards s={s} support={support} />
        {blocked
          ? <AgentBlock s={s} support={support} />
          : s.checked && <p className="text-xs text-muted-foreground">Signed in to {planOf(s.checked.info.account)}.{s.checked.info.apiBilling ? " Messages are charged to your API account." : " Messages use your plan’s allowance."}</p>}
      </Step>
      <Step n={3} title="Message" state={messageState}>
        <Composer provider={s.provider} draft={s.draft} onChange={s.setDraft} onSend={() => { if (canStart) void s.start(); }} initial sendButton sendDisabled={!canStart}
          disabled={s.busy} readContext={s.readContext} checkFiles={s.checkFiles} label="Message" placeholder="Describe the task to get started."
          extra={<ModeMenu s={s} />} />
        {s.held && <p role="alert" className="text-sm">{s.held}</p>}
        {sendNote
          ? <p role="status" className="text-xs text-muted-foreground">{sendNote}</p>
          : <StartNote s={s} name={name} />}
      </Step>
    </div>
    {others.length > 0 && <p className="text-center text-xs text-muted-foreground">Other ideas:{" "}
      {others.map((text, i) => <span key={text}>{i > 0 && " · "}<Button variant="link" size="sm" className="h-auto p-0 text-xs font-medium" disabled={s.busy}
        onClick={() => s.setDraft(edit(s.draft, text))}>{text}</Button></span>)}
    </p>}
    {footer}
  </div>;
}

/** Under Send once it can go: what starting allows, any consent it needs, or why it can't start. */
function StartNote({ s, name }: { s: Start; name: string }) {
  const shell = useShell();
  const { platform: { workspaceSimulation } } = useApp();
  if (s.error) return <div role="alert" className="flex flex-col gap-2 text-sm">{s.error}
    <div className="flex gap-2"><Button variant="outline" size="sm" disabled={s.busy} onClick={s.retry}>Check again</Button>
      <Button variant="ghost" size="sm" disabled={s.busy} onClick={() => shell.navigate("protection")}>Open Protection</Button></div>
  </div>;
  if (!s.checked) return null;
  const folder = lastPart(s.checked.info.path);
  return <div className="flex flex-col gap-2 text-xs text-muted-foreground">
    <p className="flex flex-wrap items-center gap-x-1.5"><Icon name="lock" size={13} />
      <span>Starting lets {name} {s.mode === "execute" ? "run commands and change files" : "read files"} in <span data-user-content="">{folder}</span>.</span>
      {!workspaceSimulation && <Explain question="What does Catalyst keep?" className="text-xs">
        <p>{name} will be able to run commands and change files in this folder.</p>
        <p>Catalyst keeps copies of changed files while the chat is open so you can review them.</p>
        <p>Messages count toward your {name} plan (or are charged to your API account).</p>
      </Explain>}
    </p>
    {s.extra && <label className="flex gap-2 text-sm text-foreground"><Checkbox checked={s.consent} onCheckedChange={v => s.setConsent(v === true)} disabled={s.busy} />I understand</label>}
  </div>;
}

/** The project as a small menu under the message: recent projects, then Choose a folder…. */
function ProjectMenu({ s }: { s: Start }) {
  return <DropdownMenu modal={false}>
    <DropdownMenuTrigger asChild>
      <Button type="button" variant="ghost" size="sm" className="h-8 max-w-56 gap-1.5 text-secondary-foreground" disabled={s.busy || s.draft.preparing}
        aria-label={s.choice ? `Project: ${lastPart(s.choice.path)}` : "Choose a project"}>
        <Icon name="folder" size={15} /><span data-user-content="" className="truncate">{s.choice ? lastPart(s.choice.path) : "Choose a project"}</span><Icon name="down" size={14} />
      </Button>
    </DropdownMenuTrigger>
    <DropdownMenuContent align="start" className="w-64">
      {s.choices.length > 0 && <>
        <DropdownMenuRadioGroup value={s.choice?.path ?? ""} onValueChange={path => { const c = s.choices.find(x => x.path === path); if (c) s.select(c); }}>
          {s.choices.map(c => <DropdownMenuRadioItem key={c.path} value={c.path} title={c.path}><span data-user-content="" className="truncate">{lastPart(c.path)}</span></DropdownMenuRadioItem>)}
        </DropdownMenuRadioGroup>
        <DropdownMenuSeparator />
      </>}
      <DropdownMenuItem onSelect={() => void s.pick()}><Icon name="folder" size={15} />Choose a folder…</DropdownMenuItem>
    </DropdownMenuContent>
  </DropdownMenu>;
}

/** The coding agent as a small menu under the message, each with its installed version. */
function AgentMenu({ s, support }: { s: Start; support: ReturnType<typeof useAgentSupport> }) {
  return <DropdownMenu modal={false}>
    <DropdownMenuTrigger asChild>
      <Button type="button" variant="ghost" size="sm" className="h-8 gap-1.5 text-secondary-foreground" disabled={s.busy || s.draft.preparing} aria-label={`Agent: ${toolName(s.provider)}`}>
        <ToolLogo provider={s.provider} small />{toolName(s.provider)}<Icon name="down" size={14} />
      </Button>
    </DropdownMenuTrigger>
    <DropdownMenuContent align="start" className="w-56">
      <DropdownMenuRadioGroup value={s.provider} onValueChange={v => s.choose(v as WorkspaceProvider)}>
        {AGENTS.map(agent => <DropdownMenuRadioItem key={agent} value={agent}>
          <span className="flex min-w-0 flex-1 items-center gap-2"><ToolLogo provider={agent} small />{toolName(agent)}
            {support.support[agent]?.version && <span className="ml-auto text-xs text-muted-foreground">{support.support[agent]!.version}</span>}</span>
        </DropdownMenuRadioItem>)}
      </DropdownMenuRadioGroup>
    </DropdownMenuContent>
  </DropdownMenu>;
}

/**
 * New chat once the Workspace has chats: an empty chat, as a coding app opens one. The message comes
 * first, with the project and agent as small menus under it, already set to the last ones used.
 * Nothing is numbered and nothing is a step; Send waits only for a project and a message.
 */
export function NewChatView({ rows, path, agent, started }: { rows: SessionListEntry[]; path?: string; agent?: string; started: (run: string) => void }) {
  const s = useStartSession({ rows, path, agent, started });
  const support = useAgentSupport();
  const blocked = support.blocked(s.provider);
  const name = toolName(s.provider);
  const canStart = s.ready && !!s.draft.text.trim();
  const note = !s.choice ? "Choose a project to start in." : !blocked && !s.checked && !s.error ? "Checking the agent for this project…" : null;
  return <div className="mx-auto flex min-h-full w-full max-w-2xl flex-col justify-center gap-3 px-5 py-10 sm:px-8">
    <h2 className="text-center font-heading text-xl font-semibold text-foreground">What would you like to work on?</h2>
    <Composer provider={s.provider} draft={s.draft} onChange={s.setDraft} onSend={() => { if (canStart) void s.start(); }} initial sendButton sendDisabled={!canStart}
      disabled={s.busy} readContext={s.readContext} checkFiles={s.checkFiles} autoFocus label="Message" placeholder={`Ask ${name} to do something. Catalyst checks each action.`} extra={<ModeMenu s={s} />} />
    {s.held && <p role="alert" className="text-sm">{s.held}</p>}
    <div className="flex flex-wrap items-center gap-1">
      <ProjectMenu s={s} />
      <AgentMenu s={s} support={support} />
    </div>
    {blocked ? <AgentBlock s={s} support={support} />
      : note ? <p role="status" className="text-xs text-muted-foreground">{note}</p>
      : <StartNote s={s} name={name} />}
  </div>;
}
