import { useEffect, useRef, useState, type ReactNode } from "react";
import { Progress } from "@/components/ui/progress";
import { Checkbox } from "@/components/ui/checkbox";
import { useApp, useCli } from "../app-context";
import { detectedOf, pinnedRuntime, runtimeStatusOf, signInOf, type CheckerOption, type RuntimeStatus, type StatusTool } from "../cli/types";
import { messageOf } from "../cli/bridge";
import type { AgentDownload, SetupRequest } from "../platform/types";
import { Button } from "../ui/controls";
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
        reason: out?.kind === "error" ? out.message : "The model check did not return a result." });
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
    busy: cli.busy,
    row: choice && <SettingRow title="Provider model" description="Send a short synthetic prompt through the signed-in provider."
      control={<>
        {current?.verified && <Badge tone="ok" dot>Model verified</Badge>}
        {cli.busy ? <Button size="sm" variant="secondary" onClick={() => { generation.current += 1; cancel(); }}>
          <Spinner /> Cancel Verification
        </Button> : reviewAgain ? current && <Button size="sm" variant="secondary" onClick={reviewAgain}>Check Again</Button>
          : <Button size="sm" variant="secondary" onClick={() => void check()}>{current?.verified ? "Verify Again" : "Verify Model"}</Button>}
      </>}>
      <span className="sr-only" role="status">{cli.busy ? "Verifying model" : current?.verified ? "Model verified" : ""}</span>
      {current?.verified && !current.billingConfirmed && <Note>Subscription billing hasn’t been confirmed by the provider.</Note>}
      <ErrorNote title="Couldn’t verify subscription model" message={current?.verified === false ? current.reason || "Check your subscription sign-in, then try again." : null} />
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

export function BundledAccountRow({ tool, onSignedIn, onDownloaded, selection, meta, extra }: {
  tool: StatusTool;
  onSignedIn: () => void;
  onDownloaded?: () => void;
  selection?: { checked: boolean; onChange: (checked: boolean) => void };
  meta?: ReactNode;
  extra?: ReactNode;
}) {
  const download = useAgentDownload(tool, onDownloaded);
  const name = toolName(tool.provider);
  const { job, status, working } = download;
  // A verified install of the developer's is in use until OpenBox's own copy is downloaded, which then wins.
  const external = tool.runtime_source === "external-verified" && tool.installed;
  const installed = external || (status?.installed ?? tool.installed);
  const ready = installed && !working;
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
  const useVerifiedCopy = external && !working && download.available && <Button variant="secondary" size="sm"
    aria-label={`Use OpenBox’s verified copy of ${name}`} onClick={() => void download.start()}>
    Use OpenBox’s Verified Copy{size ? ` (${downloadSize(size)})` : ""}
  </Button>;
  const detected = detectedOf(tool);
  const verifiedCopy = [status?.version, size && downloadSize(size)].filter(Boolean).join(", ");
  const description = ready && external
    ? `Using your installed ${name}${tool.runtime_version ? ` ${tool.runtime_version}` : ""}, signed by its publisher and verified by OpenBox.`
    : ready ? (tool.runtime_version ?? status?.version)
    : detected ? `OpenBox uses its own verified copy${verifiedCopy ? ` (${verifiedCopy})` : ""}.`
    : size ? downloadSize(size) : "Download required";
  // An install OpenBox would not run: where it is and why, never a version it would have to run to read.
  const unused = !installed && detected && !detected.verified
    ? `Found ${name} at ${detected.path}${detected.reason ? `, but OpenBox can’t use it: ${detected.reason}.` : "."}`
    : null;

  return (
    <SettingRow className="items-center" icon={<ToolLogo provider={tool.provider} />} title={name}
      description={description} control={<>
        {account.control}{startButton}
        {selection && <Checkbox aria-label={`Protect ${name}`} checked={selection.checked}
          disabled={!download.available && !ready && !selection.checked}
          onCheckedChange={(checked) => {
            selection.onChange(checked === true);
            if (checked === true && !ready && download.available) void download.start();
          }} />}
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
      {unused && <Note>{unused}</Note>}
      {ready && tool.auth_mode === "api_key" && <Note>This provider is using an API key. To verify subscription usage, switch to subscription sign-in in the provider.</Note>}
      {account.panel}
      {useVerifiedCopy && <div className="mt-2">{useVerifiedCopy}</div>}
      {ready && extra}
    </SettingRow>
  );
}
