import { useEffect, useRef, useState } from "react";
import { STATUS_SUMMARY_ARGS, useApp, useCli, useDocument } from "../app-context";
import { messageOf } from "../cli/bridge";
import { isStatus, type StatusDoc } from "../cli/types";
import type { InstallView } from "../platform/types";
import { Callout } from "./callout";
import { Button } from "./controls";
import { AdminCard, ErrorNote, adminManualOf, adminPlanOf, adminPurposeOf, planFromResult, useAdminFlow } from "./parts";

function hookMoveCalls(status: StatusDoc, stable: string): string[][] {
  const path = status.hook_cli_path;
  if (!path || (status.hook_cli_current ?? (path === stable))) return [];
  return status.tools.filter((tool) => tool.governed).map((tool) => {
    const args = ["init", "--provider", tool.provider];
    if ((tool.mode ?? status.mode) === "standalone") args.push("--standalone");
    return args;
  });
}

/** The app's install of its bundled CLI: a newer copy to replace, hooks to move, or an error. */
export default function InstallBanner() {
  const { platform, documents } = useApp();
  const migrate = useCli();
  const [view, setView] = useState<InstallView | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [confirming, setConfirming] = useState(false);
  const [moving, setMoving] = useState(false);
  const [updating, setUpdating] = useState(false);
  const status = useDocument(view?.report ? STATUS_SUMMARY_ARGS : null, isStatus);
  // Moving hooks sets each agent up again; one whose hooks live in administrator-owned settings
  // waits for the administrator step, and the agents after it wait for that.
  const moveQueue = useRef<string[][]>([]);
  const moveAdmin = useAdminFlow(() => void moveNext(), () => { moveQueue.current = []; status.reload(); });

  useEffect(() => {
    let active = true;
    let received = false;
    let stop: (() => void) | undefined;
    async function watch() {
      const off = await platform.onInstallStatus((next) => {
        received = true;
        if (active) {
          setView(next);
          if (next.report) void documents.load(STATUS_SUMMARY_ARGS, isStatus);
        }
      });
      if (!active) return off();
      stop = off;
      const initial = await platform.installStatus();
      if (active && !received) setView(initial);
    }
    watch().catch((e: unknown) => { if (active) setError(messageOf(e)); });
    return () => { active = false; stop?.(); };
  }, [platform, documents]);

  async function replace() {
    try {
      setView(await platform.useBundledCli());
      status.reload();
      setConfirming(false);
    } catch (e) {
      setError(messageOf(e));
    }
  }

  async function updateProviderCli() {
    if (!platform.updateProviderCli || updating) return;
    setUpdating(true);
    setError(null);
    try {
      setView(await platform.updateProviderCli());
      status.reload();
    } catch (e) {
      setError(messageOf(e));
    } finally {
      setUpdating(false);
    }
  }

  async function moveHooks() {
    if (!view?.report || moving) return;
    setMoving(true);
    try {
      const current = await migrate.run(STATUS_SUMMARY_ARGS);
      if (!current || current.kind === "error") return;
      if (current.kind !== "document" || !isStatus(current.body)) {
        migrate.setError("Catalyst couldn’t confirm which version is checking your agents. Choose Repair in Agents.");
        return;
      }
      moveQueue.current = hookMoveCalls(current.body, view.report.cli_path);
      await moveNext();
    } finally {
      setMoving(false);
    }
  }

  async function moveNext() {
    try {
      while (moveQueue.current.length > 0) {
        const call = moveQueue.current.shift()!;
        const out = await migrate.run(call);
        if (!out || out.kind !== "result" || !out.ok) {
          moveQueue.current = [];
          return;
        }
        const plan = adminPlanOf(out.events) ?? planFromResult(out.body);
        if (plan) {
          moveAdmin.request(plan, adminManualOf(out.events), adminPurposeOf(out.events));
          return;
        }
      }
    } finally {
      status.reload();
    }
  }

  const r = view?.report;
  const providerUpdate = view?.provider_runtime_update;
  const offerNewer = r?.decision.action === "installed_newer" && !providerUpdate;
  const offerMigrate = r && r.decision.action !== "installed_newer" && status.doc && !status.error && hookMoveCalls(status.doc, r.cli_path).length > 0;
  const problems = Boolean(error ?? view?.error) || (view?.reinit_errors.length ?? 0) > 0 || Boolean(migrate.error);
  if (!providerUpdate && !offerNewer && !offerMigrate && !problems && !moveAdmin.plan) return null;
  return (
    <Callout tone="warn" className="mb-0">
      <ErrorNote message={error ?? view?.error ?? null} />
      {view?.reinit_errors.map((e) => (
        <p key={e} className="my-2 rounded-md bg-tint-error px-3 py-2 text-tint-error-foreground">
          {e}
        </p>
      ))}
      {providerUpdate === "required" && <p className="mb-1">
        Part of Catalyst needs updating to use the built-in agents.{" "}
        {platform.updateProviderCli && <Button variant="secondary" size="sm" disabled={updating} onClick={() => void updateProviderCli()}>Update</Button>}
      </p>}
      {providerUpdate === "newer_installed" && <p className="mb-1">
        This app is older than the rest of Catalyst. Update the app.
      </p>}
      {r && offerNewer && (
        <p className="mb-1">
          A newer version of Catalyst is installed ({r.installed_version}).{" "}
          {confirming ? (
            <Button variant="secondary" size="sm" onClick={() => void replace()}>{`Replace with ${r.bundled_version}`}</Button>
          ) : (
            <Button variant="secondary" size="sm" onClick={() => setConfirming(true)}>Use this version</Button>
          )}
        </p>
      )}
      {offerMigrate && (
        <p className="mb-1">
          Your agents are being checked by another copy of Catalyst.{" "}
          <Button variant="secondary" size="sm" onClick={() => void moveHooks()} disabled={moving || status.loading || moveAdmin.busy || moveAdmin.plan !== null}>
            Use this copy instead
          </Button>
        </p>
      )}
      <ErrorNote message={migrate.error} />
      <AdminCard flow={moveAdmin} />
    </Callout>
  );
}
