import { useEffect, useState, type ReactNode } from "react";
import { cn } from "cn";
import { Progress } from "@/components/ui/progress";
import { useApp } from "../app-context";
import { messageOf } from "../cli/bridge";
import type { UpdatePhase } from "../platform/types";
import { Button } from "./controls";
import { Note } from "./layout";
import { AppIcon } from "./logo";
import { ErrorNote, Modal } from "./parts";

const mb = (bytes: number) => `${(bytes / 1_000_000).toFixed(1)} MB`;

/**
 * Download progress; with no known size the empty track pulses instead. shadcn's Progress uses `value`
 * only to draw the bar and never hands it to Radix, so the percentage is stated for assistive tech here.
 */
function Bar({ value, total }: { value?: number; total?: number | null }) {
  const pct = value !== undefined && total ? Math.min(100, Math.round((value / total) * 100)) : null;
  return <Progress value={pct} aria-valuenow={pct ?? undefined} className={cn("my-3", pct === null && "animate-pulse motion-reduce:animate-none")} />;
}

/**
 * The Software Update window, laid out like other Mac apps': the offer, then a download progress
 * bar, then the install and a relaunch. "Install and relaunch" shows only when the install could not
 * start by itself. The Rust side drives it (`update.rs`); idle shows nothing.
 * OpenBox → Check for Updates… opens it with `requested`: native starts the check itself, so until
 * its first phase arrives this shows "Checking for updates…", and `onDone` reports the request
 * answered (by that phase, or by Cancel). `held`: a tour is up,
 * so an offer that arrives on its own (the launch or hourly check) waits; native keeps its phase, and the
 * window shows it once the tour ends, never over the tour, where Enter would answer it instead of moving
 * the tour on.
 */
export default function UpdateWindow({ requested = false, held = false, onDone }: { requested?: boolean; held?: boolean; onDone?: () => void }) {
  const { platform } = useApp();
  const [phase, setPhase] = useState<UpdatePhase>({ phase: "idle" });
  const [error, setError] = useState<string | null>(null);

  useEffect(() => {
    platform.updatePhase().then(setPhase, () => undefined);
    return platform.onUpdatePhase((p) => {
      setPhase(p);
      setError(null);
    });
  }, [platform]);

  // Once native shows a phase, it drives the window; the request is answered.
  useEffect(() => {
    if (requested && phase.phase !== "idle") onDone?.();
  }, [requested, phase.phase, onDone]);

  const act = (run: () => Promise<void>) => () => {
    setError(null);
    run().catch((e: unknown) => setError(messageOf(e)));
  };
  const close = act(() => platform.updateClose());
  const cancelRequest = () => {
    onDone?.();
    close();
  };

  if (held) return null;
  let title: string;
  let body: ReactNode = null;
  let actions: ReactNode;
  let onEscape: (() => void) | undefined;
  switch (phase.phase) {
    case "idle":
      if (!requested) return null;
      title = "Checking for updates…";
      actions = <Button variant="secondary" onClick={cancelRequest}>Cancel</Button>;
      break;
    case "checking":
      title = "Checking for updates…";
      actions = <Button variant="secondary" onClick={close}>Cancel</Button>;
      break;
    case "up_to_date":
      title = "Catalyst is up to date";
      body = <Note>Version {phase.current}</Note>;
      actions = (
        <Button variant="primary" onClick={close} autoFocus>
          OK
        </Button>
      );
      break;
    case "available":
      title = "A new version of Catalyst is available";
      onEscape = act(() => platform.updateChoose("later"));
      body = (
        <p>
          Catalyst {phase.version} is available. You have version {phase.current}. Do you want to install the new update?
        </p>
      );
      actions = (
        <>
          <Button variant="secondary" className="mr-auto" onClick={act(() => platform.updateChoose("skip"))}>
            Skip this version
          </Button>
          <Button variant="secondary" onClick={onEscape}>
            Cancel
          </Button>
          <Button variant="primary" onClick={act(() => platform.updateChoose("install"))} autoFocus>
            Update now
          </Button>
        </>
      );
      break;
    case "downloading":
      title = `Downloading Catalyst ${phase.version}…`;
      body = (
        <>
          <Bar value={phase.downloaded} total={phase.total} />
          <p className="text-xs tabular-nums">{phase.total ? `${mb(phase.downloaded)} of ${mb(phase.total)}` : mb(phase.downloaded)}</p>
        </>
      );
      actions = (
        <Button variant="secondary" onClick={close}>
          Cancel
        </Button>
      );
      break;
    case "ready":
      title = "Ready to install";
      body = (
        <>
          <Bar value={1} total={1} />
          <p>Catalyst {phase.version} has downloaded. Install it now and Catalyst will restart.</p>
          {phase.reason && <p>{phase.reason}</p>}
        </>
      );
      actions = (
        <>
          <Button variant="secondary" onClick={close}>
            Cancel
          </Button>
          <Button variant="primary" onClick={act(() => platform.updateInstall())} autoFocus>
            Install and relaunch
          </Button>
        </>
      );
      break;
    case "installing":
      title = `Installing Catalyst ${phase.version}…`;
      body = (
        <>
          <Bar />
          <p>Catalyst will relaunch when it is done.</p>
        </>
      );
      actions = null;
      break;
    case "failed":
      title = "Couldn’t update Catalyst";
      body = <p>{phase.message}</p>;
      actions = (
        <Button variant="primary" onClick={close} autoFocus>
          OK
        </Button>
      );
      break;
  }

  return (
    <Modal label="Software update" actions={actions} onClose={onEscape}>
      <div className="flex items-center gap-4">
        <AppIcon size={48} />
        <div className="flex min-w-0 flex-1 flex-col gap-1 text-sm text-secondary-foreground">
          <h2 className="font-heading text-base font-semibold text-foreground">{title}</h2>
          {body}
        </div>
      </div>
      <ErrorNote message={error} />
    </Modal>
  );
}
