import { useEffect, useRef, useState, type ReactNode } from "react";
import { cn } from "cn";
import { Progress } from "@/components/ui/progress";
import { Checkbox } from "@/components/ui/checkbox";
import { useApp, useCli } from "../app-context";
import { detectedOf, pinnedRuntime, runtimeStatusOf, signInOf, type CheckerOption, type RuntimeStatus, type StatusTool } from "../cli/types";
import { messageOf } from "../cli/bridge";
import type { AgentDownload, SetupRequest } from "../platform/types";
import { Button, Hint } from "../ui/controls";
import { Explain } from "../ui/explain";
import { Note, SettingRow } from "../ui/layout";
import { Badge, ErrorNote, Spinner, ToolLogo, toolName } from "../ui/parts";
import { useAgentSignIn } from "./AgentSignIn";
import { splitChoice } from "./DefaultModel";

export type ModelChoice = SetupRequest["default_model"];

export function modelChoice(value: string, offered: CheckerOption[]): ModelChoice | null {
  const split = splitChoice(value);
  if (!split) return null;
  const [provider, model] = split;
  const efforts = offered.find((option) => option.provider === provider)?.models.find((item) => item.model === model)?.efforts ?? [];
  return { provider, model, effort: efforts.includes("default") ? "default" : efforts[0] ?? "default" };
}

export function useBundledModelCheck(choice: ModelChoice | null, revision: number, shown = true, reviewAgain?: () => void) {
  const cli = useCli();
  const [result, setResult] = useState<{ key: string; verified: boolean; billingConfirmed: boolean; reason?: string } | null>(null);
  const generation = useRef(0);
  const { cancel } = cli;
  const key = choice && JSON.stringify({ choice, revision });
  const current = result?.key === key ? result : null;

  useEffect(() => () => {
    generation.current += 1;
    cancel();
  }, [cancel, key, shown]);

  async function check(): Promise<boolean> {
    if (!shown || !choice || !key || cli.busy) return false;
    const run = ++generation.current;
    const { provider, model, effort } = choice;
    setResult(null);
    const out = await cli.run(["lms", "verify", "--provider", provider, "--model", model, "--effort", effort, "--require-bundled"]);
    if (run !== generation.current) return false;
    if (!out || (out.kind !== "document" && out.kind !== "result")) {
      setResult({ key, verified: false, billingConfirmed: false,
        reason: out?.kind === "error" ? out.message : "The model didn’t answer. Try again." });
      return false;
    }
    const body = out.body;
    const account = body.auth_mode === "subscription" || (provider === "muse" && body.auth_mode === "native_oauth");
    const verified = body.verified === true && account && pinnedRuntime(body.runtime_source)
      && body.provider === provider && body.model === model;
    setResult({ key, verified, billingConfirmed: verified && body.subscription_verified === true,
      reason: typeof body.reason === "string" ? body.reason : undefined });
    return verified;
  }

  return {
    check,
    verified: current?.verified === true,
    /** The check has run for this choice and said no: the only time it has something to show before it runs again. */
    failed: current?.verified === false,
    /** The model answered, but the provider did not confirm subscription billing: a warning worth keeping in view. */
    unconfirmed: current?.verified === true && !current.billingConfirmed,
    busy: cli.busy,
    /** Stops a check that is running; its result, if one still arrives, is dropped. */
    cancel: () => { generation.current += 1; cancel(); },
    row: choice && <SettingRow title="Model check" description="Catalyst sends a short test prompt to make sure the model answers."
      control={<>
        {current?.verified && <Badge tone="ok" dot>Model checked</Badge>}
        {cli.busy ? <Button size="sm" variant="secondary" onClick={() => { generation.current += 1; cancel(); }}>
          <Spinner /> Cancel check
        </Button> : reviewAgain ? current && <Button size="sm" variant="secondary" onClick={reviewAgain}>Check again</Button>
          : <Button size="sm" variant="secondary" onClick={() => void check()}>{current?.verified ? "Check again" : "Check model"}</Button>}
      </>}>
      <span className="sr-only" role="status">{cli.busy ? "Checking model…" : current?.verified ? "Model checked" : ""}</span>
      {current?.verified && !current.billingConfirmed && <Note>We couldn’t confirm this uses your Claude plan. It may be billed to your API account instead.</Note>}
      <ErrorNote title="Couldn’t confirm your plan covers this model" message={current?.verified === false ? current.reason || "Check you’re signed in with your plan, then try again." : null} />
    </SettingRow>,
  };
}

function useAgentDownload(tool: StatusTool, onDownloaded?: () => void) {
  const { platform, runCli } = useApp();
  const downloads = platform.agentDownloads;
  const provider = tool.provider;
  const [status, setStatus] = useState<RuntimeStatus | null>(null);
  const [job, setJob] = useState<AgentDownload | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [starting, setStarting] = useState(false);
  const events = useRef(0);
  const completed = useRef(onDownloaded);
  completed.current = onDownloaded;
  const phase = job?.phase;

  useEffect(() => {
    if (!downloads) return;
    let live = true;
    let off: (() => void) | undefined;
    void downloads.subscribe((next) => {
      if (!live || next.provider !== provider) return;
      events.current += 1;
      setJob(next);
      if (next.phase === "ready") completed.current?.();
    }).then(async (dispose) => {
      if (!live) return dispose();
      off = dispose;
      const previous = events.current;
      const snapshots = await downloads.snapshots();
      if (live && previous === events.current) setJob(snapshots.find((next) => next.provider === provider) ?? null);
    }).catch((e: unknown) => { if (live) setError(messageOf(e)); });
    return () => { live = false; off?.(); };
  }, [downloads, provider]);

  useEffect(() => {
    if (!downloads || phase === "downloading" || phase === "cancelling") return;
    let live = true;
    const read = runCli(["setup", "runtime"], { action: "status", provider });
    void read.done.then((result) => {
      if (!live) return;
      if (result.kind === "document") setStatus(runtimeStatusOf(result.body));
      else if (result.kind === "error") setError(result.message);
    }).catch((e: unknown) => { if (live) setError(messageOf(e)); });
    return () => { live = false; read.cancel?.(); };
  }, [downloads, phase, provider, runCli, tool]);

  async function start() {
    if (!downloads || starting || phase === "downloading" || phase === "cancelling") return;
    setError(null);
    setStarting(true);
    const previous = events.current;
    try {
      const next = await downloads.start(provider);
      if (events.current === previous) setJob(next);
    } catch (e) {
      setError(messageOf(e));
    } finally {
      setStarting(false);
    }
  }

  async function cancel() {
    try { await downloads?.cancel(provider); }
    catch (e) { setError(messageOf(e)); }
  }

  const working = starting || phase === "downloading" || phase === "cancelling";
  return { status, job, start, cancel, working, error, available: !!downloads };
}

const downloadSize = (bytes: number) => bytes >= 1_000_000_000
  ? `${(bytes / 1_000_000_000).toFixed(1)} GB`
  : `${Math.round(bytes / 1_000_000)} MB`;

/** Setup's agent name, with its version in a small tag when one is known. */
export function AgentTitle({ name, version }: { name: string; version?: string | null }) {
  return <span className="flex items-center gap-2">{name}{version && <span className="rounded-md border bg-page px-1.5 font-heading text-xs font-normal text-muted-foreground">{version}</span>}</span>;
}

/** Setup's one status line under an agent's name: a dot and a few words, coloured by how it stands. */
export function AgentStatus({ tone, children }: { tone: "ok" | "warn" | "muted"; children: ReactNode }) {
  return (
    <span data-slot="agent-status" className={cn("flex items-center gap-1.5", tone === "ok" ? "text-badge-success-fg" : tone === "warn" ? "text-badge-warning-fg" : "text-muted-foreground")}>
      <span aria-hidden="true" className="size-1.5 flex-none rounded-full bg-current" />{children}
    </span>
  );
}

export function BundledAccountRow({ tool, onSignedIn, onDownloaded, selection, leading = false, className, meta, extra }: {
  tool: StatusTool;
  onSignedIn: () => void;
  onDownloaded?: () => void;
  selection?: { checked: boolean; onChange: (checked: boolean) => void };
  /** Puts the selection's checkbox before the agent's mark, as setup's agent list does, instead of at the row's end. */
  leading?: boolean;
  className?: string;
  meta?: ReactNode;
  extra?: ReactNode;
}) {
  const { platform } = useApp();
  const download = useAgentDownload(tool, onDownloaded);
  const name = toolName(tool.provider);
  const { job, status, working } = download;
  const external = tool.runtime_source === "external-verified" && tool.installed;
  const installed = external || (status?.installed ?? tool.installed);
  const ready = external || (installed && !working);
  const account = useAgentSignIn({ provider: tool.provider, state: signInOf(tool.sign_in), onSignedIn, bundled: true, enabled: ready });
  const size = status?.size ?? job?.total;
  const failure = download.error ?? (job?.phase === "failed" ? job.error ?? "Try again." : null);
  const pct = size ? Math.min(100, Math.round((job?.received ?? 0) * 100 / size)) : null;
  const finishing = !!job?.total && job?.received === job?.total;
  const downloadLabel = failure ? "Retry" : status?.state === "damaged" ? "Repair"
    : status?.state === "update_required" ? "Update" : "Download";
  const chooseDownload = () => {
    selection?.onChange(true);
    void download.start();
  };
  const startButton = !ready && !working && download.available && <Button variant="secondary" size="sm"
    aria-label={`${downloadLabel} ${name}`} onClick={chooseDownload}>{downloadLabel}</Button>;
  const fallback = external && status && !status.installed && !working && download.available && <Button variant="secondary" size="sm"
    aria-label={`${downloadLabel} fallback for ${name}`} onClick={() => void download.start()}>
    {downloadLabel} fallback{size ? ` (${downloadSize(size)})` : ""}
  </Button>;
  const detected = detectedOf(tool);
  const verifiedCopy = [status?.version, size && downloadSize(size)].filter(Boolean).join(", ");
  const description = ready && external
    ? `Using your installed ${name}${tool.runtime_version ? ` ${tool.runtime_version}` : ""}, signed by its publisher and verified by Catalyst.`
    : ready ? (tool.runtime_version ?? status?.version)
    : detected ? `Catalyst uses its own verified copy${verifiedCopy ? ` (${verifiedCopy})` : ""}.`
    : size ? downloadSize(size) : "Download required";
  // An install OpenBox would not run: where it is and why, never a version it would have to run to read.
  const unused = !installed && detected && !detected.verified ? `We found ${name}, but Catalyst can’t use this copy.` : null;
  // Where the copy is and why it can't be used, behind Why?.
  const unusedDetail = unused && detected
    ? `${detected.path}${detected.reason ? `: ${/[.!?]$/.test(detected.reason) ? detected.reason : `${detected.reason}.`}` : ""}`
    : null;

  const checkbox = selection && <Checkbox aria-label={`Use with ${name}`} checked={selection.checked}
    disabled={!download.available && !ready && !selection.checked}
    onCheckedChange={(checked) => {
      selection.onChange(checked === true);
      if (checked === true && !ready && download.available) void download.start();
    }} />;

  // Setup's agent list keeps each row to a name, its version, one status line and at most one button:
  // detail opens on request (Why?).
  if (selection) {
    const signIn = signInOf(tool.sign_in);
    const version = ready ? (tool.runtime_version ?? status?.version) : undefined;
    const line: [tone: "ok" | "warn" | "muted", text: string] | null = working ? null
      : ready ? (signIn === "signed_in" ? ["ok", "Signed in · Ready"] : ["warn", signIn === "signed_out" ? "Signed out" : "Can’t confirm sign-in"])
      : unused ? ["warn", `Can’t use the copy on this ${platform.strings.device}`]
      : ["muted", `Not installed on this ${platform.strings.device}`];
    // The tick is the row's only way to download: its progress shows at the row's end, then Sign in…
    // while sign-in is still needed.
    const downloading = working && <span className="flex items-center gap-1.5">
      <span className="flex w-28 flex-col gap-1">
        <span role="status" className="flex justify-between text-xs text-muted-foreground">
          <span>{job?.phase === "cancelling" ? "Cancelling…" : finishing ? "Checking…" : "Downloading…"}</span>{pct !== null && <span>{pct}%</span>}
        </span>
        <Progress value={pct} aria-valuenow={pct ?? undefined} aria-label={`Download ${name}`} />
      </span>
      <Button variant="tertiary" size="sm" className="px-1.5" aria-label={`Cancel ${name} download`} title="Cancel download"
        disabled={job?.phase === "cancelling"} onClick={() => void download.cancel()}>×</Button>
    </span>;
    const connect = ready && !account.busy && signIn !== "signed_in" && account.action
      && <Hint text="Opens sign-in in your browser"><span className="inline-flex w-28 [&>button]:w-full">{account.action}</span></Hint>;
    return (
      <SettingRow className={className ?? "items-center"} icon={<span className="flex items-center gap-3.5">{checkbox}<ToolLogo provider={tool.provider} /></span>}
        title={<AgentTitle name={name} version={version} />}
        description={line && <AgentStatus tone={line[0]}>{line[1]}{unused && <>
          <span aria-hidden="true" className="text-muted-foreground">·</span>
          <Explain question={`Why can’t Catalyst use this copy of ${name}?`} label="Why?" className="text-sm"><p>{unused}</p><p className="wrap-anywhere">{unusedDetail}</p></Explain>
        </>}</AgentStatus>}
        control={<>{ready && account.busy && account.control}{connect}{downloading}</>} meta={meta}>
        <ErrorNote title="Couldn’t download" message={failure} />
        {ready && tool.auth_mode === "api_key" && <Note>{`${name} is signed in with an API key. To use your plan instead, sign in to ${name} with your account.`}</Note>}
        {account.panel}
        {ready && extra}
      </SettingRow>
    );
  }

  return (
    <SettingRow className={className ?? "items-center"} icon={leading && checkbox
      ? <span className="flex items-center gap-3.5">{checkbox}<ToolLogo provider={tool.provider} /></span>
      : <ToolLogo provider={tool.provider} />} title={name}
      description={description} control={<>
        {account.control}{startButton}
        {!leading && checkbox}
      </>} meta={meta}>
      {working && <div className="mt-3 flex items-center gap-3">
        <div className="flex flex-1 flex-col gap-2">
          <span role="status">{job?.phase === "cancelling" ? "Cancelling…" : finishing ? "Checking download…" : "Downloading…"}</span>
          <Progress value={pct} aria-valuenow={pct ?? undefined} aria-label={`Download ${name}`} />
        </div>
        <Button variant="secondary" size="sm" aria-label={`Cancel ${name} download`}
          disabled={job?.phase === "cancelling"} onClick={() => void download.cancel()}>Cancel</Button>
      </div>}
      <ErrorNote title="Couldn’t download" message={failure} />
      {unused && <Note>{unused}{" "}<Explain question={`Why can’t Catalyst use this copy of ${name}?`} label="Why?" className="text-xs"><p className="wrap-anywhere">{unusedDetail}</p></Explain></Note>}
      {ready && tool.auth_mode === "api_key" && <Note>{`${name} is signed in with an API key. To use your plan instead, sign in to ${name} with your account.`}</Note>}
      {account.panel}
      {fallback && <div className="mt-2">{fallback}</div>}
      {ready && extra}
    </SettingRow>
  );
}
