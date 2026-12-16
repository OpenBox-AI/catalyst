import { useEffect, useId, useRef, useState, type ReactNode } from "react";
import { Checkbox } from "@/components/ui/checkbox";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { useApp, useCli } from "../app-context";
import { Button, Field } from "../ui/controls";
import { SettingRow } from "../ui/layout";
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

/**
 * Signing in to an organization: its name, or a self-hosted company's control and data plane, saved
 * with `auth` (which may wait on the browser), then `auth --login` to relink agents already
 * registered. `fields` draws the form as a dialog's stacked fields or as setup's setting rows.
 */
export function useOrgSignIn({ linkRegistered = false, initialBackend = "", initialCore = "" }: { linkRegistered?: boolean; initialBackend?: string; initialCore?: string }) {
  const cli = useCli();
  const id = useId();
  const [organization, setOrganization] = useState("");
  const [selfHosted, setSelfHosted] = useState(Boolean((initialBackend && initialBackend !== HOSTED_BACKEND) || (initialCore && initialCore !== HOSTED_CORE)));
  const [backendUrl, setBackendUrl] = useState(initialBackend);
  const [coreUrl, setCoreUrl] = useState(initialCore);
  // Set once the developer cancels, or the form goes away: a run still going stops at its next step.
  const stopped = useRef(false);
  useEffect(() => () => {
    stopped.current = true;
  }, []);
  const ready = selfHosted ? backendUrl.trim() !== "" && coreUrl.trim() !== "" : organization.trim() !== "";

  /** True once signed in (and relinked, where asked). */
  async function signIn(): Promise<boolean> {
    stopped.current = false;
    const backend = selfHosted ? backendUrl.trim() : HOSTED_BACKEND;
    const core = selfHosted ? coreUrl.trim() : HOSTED_CORE;
    if (selfHosted && (!isHttps(backend) || !isHttps(core))) {
      cli.setError("Both addresses must start with https://.");
      return false;
    }
    const saved = await cli.run(["auth"], { backend_url: backend, core_url: core, organization: selfHosted ? "" : organization.trim() });
    if (!saved || saved.kind !== "result" || !saved.ok || stopped.current) return false;
    if (linkRegistered) {
      const linked = await cli.run(["auth", "--login"]);
      if (!linked || linked.kind !== "result" || !linked.ok || stopped.current) return false;
    }
    return true;
  }

  function stop() {
    stopped.current = true;
  }

  const busy = cli.busy;
  const orgInput = (className?: string) => (
    <Input id={`${id}-org`} aria-label="Organization" className={className} placeholder="acme" value={organization} onChange={(e) => setOrganization(e.target.value)} disabled={busy} autoFocus />
  );
  const urlInput = (which: "control" | "data", className?: string) => (
    <Input
      id={`${id}-${which}`}
      aria-label={which === "control" ? "Control plane URL" : "Data plane URL"}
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
          {selfHosted && <SettingRow className="items-center" title="Control plane URL" control={urlInput("control", wide)} />}
          {selfHosted && <SettingRow className="items-center" title="Data plane URL" control={urlInput("data", wide)} />}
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
        {selfHosted && <Field label="Control plane URL" htmlFor={`${id}-control`}>{urlInput("control")}</Field>}
        {selfHosted && <Field label="Data plane URL" htmlFor={`${id}-data`}>{urlInput("data")}</Field>}
      </>
    );
  }

  return { cli, ready, busy, signIn, stop, fields, prompt: browserPrompt(cli) };
}

/**
 * Settings → Connect an Organization (or Sign In Again): the form, then Finish Signing In while the
 * browser holds the sign-in. Cancel closes it; a run still waiting stops there.
 */
export function ConnectOrganization({
  again = false,
  linkRegistered,
  initialBackend,
  initialCore,
  onClose,
  onSignedIn,
}: {
  again?: boolean;
  linkRegistered?: boolean;
  initialBackend?: string;
  initialCore?: string;
  onClose: () => void;
  onSignedIn: () => void;
}) {
  const sign = useOrgSignIn({ linkRegistered, initialBackend, initialCore });
  const openBrowser = useOpenBrowser(sign.cli);
  const cancel = () => {
    sign.stop();
    onClose();
  };

  if (sign.prompt) {
    return (
      <Modal
        label="Finish Signing In"
        title="Finish Signing In"
        actions={
          <>
            <Button variant="secondary" onClick={cancel}>
              Cancel
            </Button>
            <Button variant="primary" onClick={() => openBrowser(sign.prompt)} disabled={!sign.prompt.url}>
              Open Browser
            </Button>
          </>
        }
      >
        <BrowserWait prompt={sign.prompt} />
      </Modal>
    );
  }

  const title = again ? "Sign In Again" : "Connect an Organization";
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
            disabled={!sign.ready || sign.busy}
            onClick={() => void sign.signIn().then((done) => done && onSignedIn())}
          >
            {sign.busy && <Spinner />}
            Continue
          </Button>
        </>
      }
    >
      {sign.fields("dialog")}
      <StepList events={sign.cli.events} />
      <ErrorNote message={sign.cli.error} />
    </Modal>
  );
}
