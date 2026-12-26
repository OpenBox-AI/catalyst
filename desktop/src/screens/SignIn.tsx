import { useEffect, useId, useRef, useState, type ReactNode } from "react";
import type { EventLine } from "../cli/types";
import { Checkbox } from "@/components/ui/checkbox";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { useApp, useCli } from "../app-context";
import { Button, Field } from "../ui/controls";
import { Note, SettingRow } from "../ui/layout";
import { ErrorNote, Modal, Spinner, StepList } from "../ui/parts";

const isHttps = (u: string) => /^https:\/\/[^\s]+$/.test(u);

const HOSTED_BACKEND = "https://api.openbox.ai";
const HOSTED_CORE = "https://core.openbox.ai";

type Cli = ReturnType<typeof useCli>;

/** What a sign-in waiting on the browser shows: the code to match, if any, and the page to open. */
export interface BrowserPrompt {
  code: string | null;
  url: string | null;
}

/** The browser step a running sign-in or agent registration is waiting on; null when it is not waiting. */
export function browserPrompt(cli: Cli): BrowserPrompt | null {
  const prompt = cli.busy ? cli.events.findLast((e) => e.event === "device_code" || e.event === "open_url") : undefined;
  if (!prompt) return null;
  const device = prompt.event === "device_code";
  const url = device ? prompt.verification_uri : prompt.url;
  return { code: device ? String(prompt.user_code) : null, url: typeof url === "string" ? url : null };
}

/** Opens the browser step's page; a failure shows as the run's error. */
export function useOpenBrowser(cli: Cli) {
  const { platform } = useApp();
  return (prompt: BrowserPrompt | null) => {
    if (prompt?.url) platform.openUrl(prompt.url).catch((e: unknown) => cli.setError(String(e)));
  };
}

/** The wait for an approval in the browser: the code to match there, and the page it is on. */
export function BrowserWait({ prompt }: { prompt: BrowserPrompt }) {
  return (
    <div className="flex flex-col items-start gap-3">
      {prompt.code && <span className="rounded-xl border border-dashed border-input bg-secondary px-6 py-4 font-mono text-3xl font-bold tracking-widest">{prompt.code}</span>}
      <p className="flex items-center gap-3 text-sm text-foreground">
        <Spinner />
        Waiting for the sign-in in your browser…
      </p>
      {prompt.url && (
        <span data-user-content className="font-mono text-xs break-all text-muted-foreground">
          {prompt.url}
        </span>
      )}
    </div>
  );
}

/** The organization a sign-in reached, as `auth` reported it saved (`saved_login`). */
export interface SignedInOrganization {
  /** The organization name; empty when a self-hosted company named none. */
  organization: string;
  backendUrl: string;
  coreUrl: string;
  selfHosted: boolean;
}

const sameOrganization = (a: string, b: string) => a.trim().toLowerCase() === b.trim().toLowerCase();

/** What `auth` saved, from its `saved_login` event; the asked-for values where it reported none. */
function signedInFrom(events: EventLine[], asked: SignedInOrganization): SignedInOrganization {
  const saved = events.findLast((e) => e.event === "saved_login");
  const text = (v: unknown, fallback: string) => (typeof v === "string" && v.trim() !== "" ? v.trim() : fallback);
  return {
    organization: text(saved?.organization, asked.organization),
    backendUrl: text(saved?.backend_url, asked.backendUrl),
    coreUrl: text(saved?.core_url, asked.coreUrl),
    selfHosted: asked.selfHosted,
  };
}

/**
 * Signing in to an organization: its name, or a self-hosted company's control and data plane, saved
 * with `auth` (which may wait on the browser), then `auth --login` to relink agents already
 * registered. `fields` draws the form as a dialog's stacked fields or as setup's setting rows.
 *
 * A sign-in that fails, is denied, expires, is cancelled or reaches another organization than the one
 * named ends there: nothing after `auth` runs, so no agent is set up and no setting changes.
 */
export function useOrgSignIn({ linkRegistered = false, initialBackend = "", initialCore = "", initialOrganization = "" }: { linkRegistered?: boolean; initialBackend?: string; initialCore?: string; initialOrganization?: string }) {
  const cli = useCli();
  const id = useId();
  const [organization, setOrganization] = useState(initialOrganization);
  const [selfHosted, setSelfHosted] = useState(Boolean((initialBackend && initialBackend !== HOSTED_BACKEND) || (initialCore && initialCore !== HOSTED_CORE)));
  const [backendUrl, setBackendUrl] = useState(initialBackend);
  const [coreUrl, setCoreUrl] = useState(initialCore);
  // Set once the developer cancels, or the form goes away: a run still going stops at its next step.
  const stopped = useRef(false);
  // Cancelled while the browser held the sign-in: `auth` cannot be stopped, so it may still be
  // waiting; the form comes back, and its outcome is ignored.
  const [abandoned, setAbandoned] = useState(false);
  useEffect(() => () => {
    stopped.current = true;
  }, []);
  const ready = selfHosted ? backendUrl.trim() !== "" && coreUrl.trim() !== "" : organization.trim() !== "";

  /** The organization signed in to (and relinked, where asked); null when the sign-in did not finish. */
  async function signIn(): Promise<SignedInOrganization | null> {
    stopped.current = false;
    setAbandoned(false);
    const backend = selfHosted ? backendUrl.trim() : HOSTED_BACKEND;
    const core = selfHosted ? coreUrl.trim() : HOSTED_CORE;
    if (selfHosted && (!isHttps(backend) || !isHttps(core))) {
      cli.setError("Both addresses must start with https://.");
      return null;
    }
    const asked = { organization: selfHosted ? "" : organization.trim(), backendUrl: backend, coreUrl: core, selfHosted };
    const saved = await cli.run(["auth"], { backend_url: backend, core_url: core, organization: asked.organization });
    if (!saved || saved.kind !== "result" || !saved.ok || stopped.current) return null;
    const reached = signedInFrom(saved.events, asked);
    if (!selfHosted && !sameOrganization(reached.organization, asked.organization)) {
      cli.setError(`You signed in to ${reached.organization}, not ${asked.organization}. Nothing was linked; check the organization name and try again.`);
      return null;
    }
    if (linkRegistered) {
      const linked = await cli.run(["auth", "--login"]);
      if (!linked || linked.kind !== "result" || !linked.ok || stopped.current) return null;
    }
    return reached;
  }

  /** Stops the sign-in: the CLI's own run too, while it waits on the browser. */
  function stop() {
    stopped.current = true;
    if (!saving) cli.cancel();
  }

  /** Back to the form from the browser wait; the waiting `auth`'s outcome is ignored. */
  function abandon() {
    stopped.current = true;
    setAbandoned(true);
  }

  // A cancelled sign-in still running leaves the form usable, but nothing new starts until it ends.
  const busy = cli.busy && !abandoned;
  // The CLI is writing the organization and the login and finishes that even if cancelled, so
  // Cancel is no longer offered (it would close the dialog over a save still going).
  const saving = busy && cli.events.some((e) => e.event === "saving_login");
  const orgInput = (className?: string) => (
    <Input id={`${id}-org`} aria-label="Organization" className={className} placeholder="acme" value={organization} onChange={(e) => setOrganization(e.target.value)} disabled={busy} autoFocus />
  );
  const urlInput = (which: "control" | "data", className?: string) => (
    <Input
      id={`${id}-${which}`}
      aria-label={which === "control" ? "Dashboard address" : "Data address"}
      className={className}
      placeholder={which === "control" ? "https://openbox.example.com" : "https://core.openbox.example.com"}
      value={which === "control" ? backendUrl : coreUrl}
      onChange={(e) => (which === "control" ? setBackendUrl : setCoreUrl)(e.target.value)}
      disabled={busy}
    />
  );
  const box = <Checkbox id={`${id}-self`} aria-label="Self-hosted" checked={selfHosted} onCheckedChange={(v) => setSelfHosted(v === true)} disabled={busy} />;

  function fields(layout: "dialog" | "rows"): ReactNode {
    if (layout === "rows") {
      const wide = "h-8 w-64";
      return (
        <>
          {!selfHosted && <SettingRow className="items-center" title="Organization" control={orgInput("h-8 w-48")} />}
          <SettingRow className="items-center" title="Self-hosted" control={box} />
          {selfHosted && <SettingRow className="items-center" title="Dashboard address" control={urlInput("control", wide)} />}
          {selfHosted && <SettingRow className="items-center" title="Data address" control={urlInput("data", wide)} />}
        </>
      );
    }
    return (
      <>
        {!selfHosted && <Field label="Organization" htmlFor={`${id}-org`}>{orgInput()}</Field>}
        <div className="flex items-center gap-2">
          {box}
          <Label htmlFor={`${id}-self`} className="font-normal text-foreground">Self-hosted</Label>
        </div>
        {selfHosted && <Field label="Dashboard address" htmlFor={`${id}-control`}>{urlInput("control")}</Field>}
        {selfHosted && <Field label="Data address" htmlFor={`${id}-data`}>{urlInput("data")}</Field>}
      </>
    );
  }

  return {
    cli,
    ready,
    busy,
    saving,
    /** A cancelled sign-in has not ended yet: Continue waits for it. */
    draining: cli.busy && abandoned,
    abandoned,
    signIn,
    stop,
    abandon,
    fields,
    prompt: abandoned ? null : browserPrompt(cli),
    error: abandoned ? null : cli.error,
  };
}

/**
 * Settings → Connect an Organization (or Sign In Again): the form, then Finish Signing In while the
 * browser holds the sign-in. Cancel there returns to the form; Cancel on the form closes it. With
 * `review`, a finished sign-in shows the review it draws instead of ending, and its Back returns to
 * the form as it was filled in.
 */
export function ConnectOrganization({
  again = false,
  linkRegistered,
  initialBackend,
  initialCore,
  initialOrganization,
  onClose,
  onSignedIn,
  review,
}: {
  again?: boolean;
  linkRegistered?: boolean;
  initialBackend?: string;
  initialCore?: string;
  /** The organization's name, when it was already asked for (Upgrade to OpenBox). */
  initialOrganization?: string;
  onClose: () => void;
  onSignedIn: (signedIn: SignedInOrganization) => void;
  review?: (signedIn: SignedInOrganization, back: () => void) => ReactNode;
}) {
  const sign = useOrgSignIn({ linkRegistered, initialBackend, initialCore, initialOrganization });
  const openBrowser = useOpenBrowser(sign.cli);
  const [signedIn, setSignedIn] = useState<SignedInOrganization | null>(null);
  const cancel = () => {
    sign.stop();
    onClose();
  };

  if (signedIn && review) return <>{review(signedIn, () => setSignedIn(null))}</>;

  if (sign.prompt) {
    return (
      <Modal
        label="Finish signing in"
        title="Finish signing in"
        actions={
          <>
            <Button variant="secondary" onClick={cancel} disabled={sign.saving}>
              Cancel
            </Button>
            <Button variant="primary" onClick={() => openBrowser(sign.prompt)} disabled={!sign.prompt.url || sign.saving}>
              Open browser
            </Button>
          </>
        }
      >
        <BrowserWait prompt={sign.prompt} />
      </Modal>
    );
  }

  const title = again ? "Sign in again" : "Connect your organization";
  const failed = sign.error !== null && !sign.busy;
  return (
    <Modal
      label={title}
      title={title}
      actions={
        <>
          <Button variant="secondary" onClick={cancel} disabled={sign.busy}>
            Cancel
          </Button>
          <Button
            variant="primary"
            disabled={!sign.ready || sign.busy || sign.draining}
            onClick={() =>
              void sign.signIn().then((done) => {
                if (!done) return;
                if (review) setSignedIn(done);
                else onSignedIn(done);
              })
            }
          >
            {sign.busy && <Spinner />}
            Continue
          </Button>
        </>
      }
    >
      {sign.fields("dialog")}
      {!sign.abandoned && <StepList events={sign.cli.events} />}
      <ErrorNote message={sign.error} />
      {(failed || sign.abandoned) && (
        <Note>
          {sign.abandoned ? "Sign-in cancelled. " : ""}Your agents, rules and sharing settings are unchanged.
          {sign.draining ? " You can continue once you’ve finished or closed the sign-in in your browser." : ""}
        </Note>
      )}
    </Modal>
  );
}
