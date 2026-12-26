import { useEffect, useId, useRef, useState, type FormEvent, type ReactNode } from "react";
import { Input } from "@/components/ui/input";
import { useApp, useCli } from "../app-context";
import type { CliRun } from "../cli/bridge";
import type { SignInState } from "../cli/types";
import { Button, Field } from "../ui/controls";
import { Row, SettingRow, Stack } from "../ui/layout";
import { Badge, ErrorNote, Spinner, ToolLogo, toolName } from "../ui/parts";
import { BrowserWait, browserPrompt, useOpenBrowser } from "./SignIn";

/** A CLI message as a sentence: capitalized, ending in a period. */
function sentence(message: string): string {
  const text = message.trim();
  const capital = text.charAt(0).toUpperCase() + text.slice(1);
  return /[.!?]$/.test(capital) ? capital : `${capital}.`;
}

/**
 * Signs one coding tool's own CLI in, the CLI OpenBox lists models and runs checks through:
 * `lms login --provider`, which runs the tool's sign-in and waits on the browser. `control` is the
 * row's trailing control (Signed in, or Signed out with Sign in…); `panel` is what the row shows under
 * its title while the sign-in waits (the page, its code, Open Browser and Cancel) or after it failed.
 * `action` is Sign in… alone, for a row that already says the tool is signed out. Success calls
 * `onSignedIn`, which reloads the caller's document. Leaving the screen cancels a sign-in still
 * waiting, so no login process outlives the row.
 */
export function useAgentSignIn({ provider, state, onSignedIn, bundled = false, enabled = true }: { provider: string; state: SignInState | undefined; onSignedIn: () => void; bundled?: boolean; enabled?: boolean }): {
  control: ReactNode;
  action: ReactNode;
  panel: ReactNode;
  busy: boolean;
} {
  const cli = useCli();
  const { runCli } = useApp();
  const openBrowser = useOpenBrowser(cli);
  const { cancel } = cli;
  const codeId = useId();
  const codeInput = useRef<HTMLInputElement>(null);
  const activeLogin = useRef<CliRun | null>(null);
  const [codeState, setCodeState] = useState<"ready" | "submitted" | "failed">("ready");
  const statusRef = useRef<HTMLSpanElement>(null);
  const triggered = useRef(false);
  useEffect(() => cancel, [cancel]);
  useEffect(() => { if (!enabled) cancel(); }, [enabled, cancel]);
  useEffect(() => {
    if (bundled && triggered.current && !cli.busy) {
      triggered.current = false;
      statusRef.current?.focus();
    }
  }, [bundled, cli.busy]);

  async function signIn() {
    if (!enabled || activeLogin.current) return;
    triggered.current = true;
    setCodeState("ready");
    const run = runCli(["lms", "login", "--provider", provider, ...(bundled ? ["--require-bundled"] : [])]);
    activeLogin.current = run;
    const out = await cli.consume(run);
    activeLogin.current = null;
    if (out?.kind === "result" && out.ok) onSignedIn();
  }

  async function submitCode(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    const run = activeLogin.current;
    const input = codeInput.current;
    const code = input?.value.trim();
    if (!run?.submitAuthorizationCode || !input || !code || codeState !== "ready") return;
    input.value = "";
    setCodeState("submitted");
    try {
      await run.submitAuthorizationCode(code);
    } catch {
      if (activeLogin.current === run) setCodeState("failed");
    }
  }

  if (!enabled) return { control: null, action: null, panel: null, busy: false };

  const name = toolName(provider);
  const prompt = browserPrompt(cli);
  const codePrompt = bundled && provider === "claude-code" && cli.busy && activeLogin.current?.submitAuthorizationCode
    ? cli.events.findLast((event) => event.event === "paste_code")
    : undefined;
  const codePage = typeof codePrompt?.url === "string" ? codePrompt.url : null;
  const signing = (
    <Badge tone="brand">
      <Spinner />
      Signing in
    </Badge>
  );
  const action =
    state !== "signed_out" && !bundled ? null : cli.busy ? signing : (
      <Button variant="secondary" size="sm" aria-label={`Sign in to ${name}`} onClick={() => void signIn()}>
        Sign in…
      </Button>
    );
  let control: ReactNode = null;
  if (cli.busy) {
    control = signing;
  } else if (state === "signed_in") {
    control = <Badge tone="ok" dot>Signed in</Badge>;
  } else if (state === "signed_out" || bundled) {
    control = (
      <Row wrap justify="end">
        <Badge tone="warn" dot>{state === "signed_out" ? "Signed out" : "Can’t confirm sign-in"}</Badge>
        {action}
      </Row>
    );
  }

  const panel = (cli.busy || cli.error) && (
    <Stack gap="sm" className="mt-3 items-start">
      {cli.busy && prompt && <BrowserWait prompt={bundled && provider === "claude-code" ? { ...prompt, url: null } : prompt} />}
      {cli.busy && !prompt && (
        <p className="flex items-center gap-3 text-sm text-foreground">
          <Spinner />
          Starting {name} sign-in…
        </p>
      )}
      {cli.busy && (
        <Row>
          <Button variant="secondary" size="sm" onClick={() => {
            if (codeInput.current) codeInput.current.value = "";
            cancel();
          }}>
            Cancel
          </Button>
          <Button variant="secondary" size="sm" onClick={() => openBrowser(prompt)} disabled={!prompt?.url}>
            Open browser
          </Button>
        </Row>
      )}
      {codePrompt && codeState === "ready" && (
        <form className="flex w-full flex-col items-start gap-2" onSubmit={(event) => void submitCode(event)}>
          <Field label="Claude sign-in code" htmlFor={codeId}>
            <Input id={codeId} ref={codeInput} type="password" autoComplete="off" spellCheck={false} maxLength={4096} required />
          </Field>
          <p className="text-sm text-muted-foreground">If Claude asks you to copy a code, paste it here.</p>
          <Row wrap>
            <Button type="submit" size="sm">Submit code</Button>
            {codePage && codePage !== prompt?.url && (
              <Button size="sm" onClick={() => openBrowser({ url: codePage, code: null })}>Open code page</Button>
            )}
          </Row>
        </form>
      )}
      {codePrompt && codeState === "submitted" && <p role="status" className="text-sm text-muted-foreground">Finishing Claude Code sign-in…</p>}
      {codePrompt && codeState === "failed" && <ErrorNote title="Couldn’t submit the sign-in code" message="Cancel, then sign in again to get a new code." />}
      {!cli.busy && (unfinishedSignIn(cli.error)
        ? <ErrorNote title={`${name} didn’t finish signing in`} message="Try again." details={cli.error} />
        : <ErrorNote title={`Couldn’t sign in to ${name}`} message={cli.error && sentence(cli.error)} />)}
    </Stack>
  );

  if (bundled) {
    control = <span className="flex items-center" ref={statusRef} tabIndex={-1}>{control}</span>;
  }
  return { control, action, panel, busy: cli.busy };
}

export type AgentSignIn = ReturnType<typeof useAgentSignIn>;

/** The CLI's "<tool> did not finish signing in (exit status 1): …": the tool's own sign-in ended
 *  without an account. Said in words, with the exit status and the tool's last line under Details. */
export const unfinishedSignIn = (error: string | null) => !!error && / did not finish signing in \(/.test(error);

/** One signed-out agent's sign-in, for a row built by a list's own render function. */
export function AgentSignInScope({ provider, onSignedIn, children }: { provider: string; onSignedIn: () => void; children: (account: AgentSignIn) => ReactNode }) {
  return children(useAgentSignIn({ provider, state: "signed_out", onSignedIn }));
}

/** A chosen agent whose CLI is signed out, so it lists no models: its name, and Sign in…. */
export function SignedOutAgentRow({ provider, onSignedIn }: { provider: string; onSignedIn: () => void }) {
  const account = useAgentSignIn({ provider, state: "signed_out", onSignedIn });
  const name = toolName(provider);
  return (
    <SettingRow className="items-center" icon={<ToolLogo provider={provider} />} title={name} description={`Sign in to ${name} to list its models.`} control={account.control}>
      {account.panel}
    </SettingRow>
  );
}

/**
 * Reloads a document whenever the window comes back to the front while `active`: a sign-in finished in
 * a terminal or in the tool's own app shows up without Scan Again. It listens to the same window events
 * the app's own foreground refresh does, and starts no timer.
 */
export function useRecheckOnFocus(active: boolean, reload: () => void) {
  const latest = useRef(reload);
  latest.current = reload;
  useEffect(() => {
    if (!active) return;
    const recheck = () => {
      if (document.visibilityState === "visible") latest.current();
    };
    window.addEventListener("focus", recheck);
    document.addEventListener("visibilitychange", recheck);
    return () => {
      window.removeEventListener("focus", recheck);
      document.removeEventListener("visibilitychange", recheck);
    };
  }, [active]);
}
