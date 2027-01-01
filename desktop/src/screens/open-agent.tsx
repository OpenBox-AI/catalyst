import { useState, type ReactNode } from "react";
import { useApp, useDevice } from "../app-context";
import { messageOf } from "../cli/bridge";
import { Callout } from "../ui/callout";
import { Button } from "../ui/controls";
import { Explain } from "../ui/explain";
import { Note } from "../ui/layout";
import { toolName } from "../ui/parts";

/** Why an agent didn't open, read from the app's message. Each has its own words and its own fix. */
export type OpenFailure = "request" | "folder" | "setup" | "changed" | "terminal" | "other";

export function openFailureOf(message: string): OpenFailure {
  if (message === "Invalid coding session request.") return "request";
  if (message === "Choose an existing workspace folder.") return "folder";
  if (message === "Finish setup before opening a coding session.") return "setup";
  if (/did not match the requested provider and surface|not verified|isn’t verified|not signed/i.test(message)) return "changed";
  if (message === "Terminal could not open the coding session.") return "terminal";
  return "other";
}

/** The code a bug report carries, so the details read the same in every language the app may add. */
const CODES: Record<OpenFailure, string> = {
  request: "open-agent-rejected",
  folder: "open-agent-folder-missing",
  setup: "open-agent-setup-busy",
  changed: "open-agent-unverified",
  terminal: "open-agent-terminal",
  other: "open-agent-failed",
};

const lastPart = (path: string) => path.split(/[\\/]/).filter(Boolean).at(-1) ?? path;

/** A failed open, as the screens keep it: the app's message and the folder it was for. */
export interface OpenFailureState { message: string; folder: string | null }

/**
 * Open an agent in a project folder, and when it can't open, say why in plain words with the one fix
 * that helps (see OpenAgentFailure). Callers keep their own checks before opening.
 */
export function useOpenAgent(provider: string, onOpened?: () => void) {
  const { platform } = useApp();
  const name = toolName(provider);
  const [busy, setBusy] = useState(false);
  const [failure, setFailure] = useState<OpenFailureState | null>(null);

  async function open(folder?: string) {
    const sessions = platform.bundledSessions;
    if (!sessions || busy) return;
    setBusy(true);
    setFailure(null);
    let chosen: string | null = folder ?? null;
    try {
      chosen ??= await platform.chooseFolder(`Open ${name} in a project`);
      if (!chosen) return;
      await sessions.launch(provider, chosen);
      onOpened?.();
    } catch (e) {
      setFailure({ message: messageOf(e), folder: chosen });
    } finally {
      setBusy(false);
    }
  }
  const error = failure && <OpenAgentFailure provider={provider} failure={failure} busy={busy} onOpen={(folder) => void open(folder)} />;
  return { open, busy, error };
}

/**
 * Couldn't open {agent}: what happened in one sentence, the fix that helps (Try again, Choose another
 * folder or Download verified copy) and "What happened?", which explains more and offers the details
 * to copy for a bug report. `onOpen` opens again: in the same folder, or with none to choose another.
 */
export function OpenAgentFailure({ provider, failure, busy, onOpen }: { provider: string; failure: OpenFailureState; busy: boolean; onOpen: (folder?: string) => void }) {
  const { platform } = useApp();
  const device = useDevice();
  const name = toolName(provider);
  const [downloading, setDownloading] = useState<"started" | string | null>(null);
  const [copied, setCopied] = useState(false);

  async function downloadVerified() {
    if (!platform.agentDownloads) return;
    try {
      await platform.agentDownloads.start(provider);
      setDownloading("started");
    } catch (e) {
      setDownloading(messageOf(e));
    }
  }
  if (downloading === "started") {
    return <Note role="status">Downloading Catalyst’s checked copy of {name}. Open it again when it finishes. You can follow progress in Settings › {name}.</Note>;
  }
  const kind = openFailureOf(failure.message);
  const where = failure.folder ? lastPart(failure.folder) : "your project";
  const again = <Button key="again" variant="primary" size="sm" disabled={busy} onClick={() => onOpen(failure.folder ?? undefined)}>Try again</Button>;
  const another = (primary: boolean) => <Button key="another" variant={primary ? "primary" : "secondary"} size="sm" disabled={busy} onClick={() => onOpen()}>Choose another folder</Button>;
  const words: Record<OpenFailure, { said: string; why: string; todo: string; actions: ReactNode[] }> = {
    request: {
      said: `Something went wrong on our side, so ${name} didn’t start. Nothing in your project changed.`,
      why: `Catalyst asked to open ${name} in ${where}, and the request was turned down before anything started. This is a problem in Catalyst, not something you did, and nothing in your project changed.`,
      todo: "Try again. If it happens again, copy the details below and send them to us, so we can fix it.",
      actions: [again, another(false)],
    },
    folder: {
      said: "The folder you chose isn’t there any more. It may have been moved or deleted.",
      why: `Catalyst couldn’t find ${failure.folder ?? "the folder you chose"}. It may have been moved, renamed or deleted, or it’s on a drive that isn’t connected.`,
      todo: "Choose the folder again, or another one.",
      actions: [another(true)],
    },
    setup: {
      said: "Catalyst is still finishing setup. Try again in a few seconds.",
      why: "Catalyst can’t open agents while it is still setting up, or while it is being removed.",
      todo: "Wait a few seconds, then try again. If it keeps happening, open Protection › Diagnostics.",
      actions: [again],
    },
    changed: {
      said: `${name} on this ${device} has changed since setup, so Catalyst can’t check it. Use Catalyst’s verified copy instead.`,
      why: `${name} on this ${device} isn’t the copy Catalyst checked during setup. It may have been updated, moved or replaced. Catalyst only opens a copy it can check.`,
      todo: `Download Catalyst’s verified copy of ${name}, then open it again.`,
      actions: platform.agentDownloads ? [<Button key="download" variant="primary" size="sm" onClick={() => void downloadVerified()}>Download verified copy</Button>] : [],
    },
    terminal: {
      said: `Terminal didn’t open, so ${name} couldn’t start. Check that Terminal can run, then try again.`,
      why: `Catalyst opens ${name} in Terminal, and Terminal didn’t start the session. macOS may have asked whether Catalyst can use Terminal, or Terminal may be busy.`,
      todo: "Try again. If macOS asks whether Catalyst can control Terminal, allow it.",
      actions: [again],
    },
    other: {
      said: `${name} didn’t start. Nothing in your project changed.`,
      why: `Catalyst tried to open ${name} in ${where}, and it didn’t start.`,
      todo: "Try again. If it happens again, copy the details below and send them to us, so we can fix it.",
      actions: [again],
    },
  };
  const w = words[kind];
  const details = [`Error: ${CODES[kind]}`, `Agent: ${provider}`, ...(failure.folder ? [`Folder: ${failure.folder}`] : []), `Message: ${failure.message}`].join("\n");
  return (
    <Callout tone="warn" title={`Couldn’t open ${name}`}>
      <div data-slot="open-agent-error" data-failure={kind} className="flex flex-col gap-2.5">
        <p>{w.said}</p>
        {downloading && <p className="text-tint-error-foreground">{downloading}</p>}
        <div className="flex flex-wrap items-center gap-2.5">
          {w.actions}
          <Explain question="What happened?" className="text-sm" wide
            actions={<Button variant="secondary" onClick={() => void navigator.clipboard?.writeText(details).then(() => setCopied(true), () => undefined)}>{copied ? "Copied" : "Copy details"}</Button>}>
            <p>{w.why}</p>
            <p><span className="font-semibold text-foreground">What you can do:</span> {w.todo}</p>
            <pre data-slot="open-agent-details" className="rounded-lg bg-muted p-3 font-mono text-xs whitespace-pre-wrap text-muted-foreground">{details}</pre>
          </Explain>
        </div>
      </div>
    </Callout>
  );
}

/** Open {agent} on its own, in a folder you choose: where this build's Workspace can't run live chats. */
export function OpenInTerminal({ provider, onOpened, size = "lg" }: { provider: string; onOpened?: () => void; size?: "sm" | "lg" }) {
  const { open, busy, error } = useOpenAgent(provider, onOpened);
  return <div className="flex flex-col gap-3">
    <div><Button variant="primary" size={size} disabled={busy} onClick={() => void open()}>Open {toolName(provider)}</Button></div>
    {error}
  </div>;
}
