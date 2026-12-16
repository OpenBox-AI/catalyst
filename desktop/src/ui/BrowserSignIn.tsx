import type { ReactNode } from "react";
import { useApp, type useCli } from "../app-context";
import { Button } from "./controls";
import { Icon } from "./icons";
import { ErrorNote, Spinner, StepList } from "./parts";

/** Both organization sign-in and agent registration can pause for approval in a browser. */
export default function BrowserSignIn({ cli, children }: { cli: ReturnType<typeof useCli>; children?: ReactNode }) {
  const { platform } = useApp();
  const prompt = cli.events.findLast((e) => e.event === "device_code" || e.event === "open_url");
  if (!cli.busy || !prompt) return children;

  const device = prompt.event === "device_code";
  const url = device ? prompt.verification_uri : prompt.url;
  return (
    <>
      <h2 className="font-heading text-2xl font-semibold text-foreground">{device ? "Confirm this code in your browser" : "Confirm your sign-in in your browser"}</h2>
      {device && (
        <>
          <p className="mt-2 mb-6 max-w-(--width-lg) text-base text-muted-foreground">Open <b>{String(url)}</b>, check the code matches, then approve.</p>
          <div>
            <span className="mt-1.5 mb-4 inline-block rounded-xl border border-dashed border-input bg-secondary px-6 py-4 font-mono text-4xl font-bold tracking-widest">{String(prompt.user_code)}</span>
          </div>
        </>
      )}
      <div className="mb-3 flex items-center gap-3"><Spinner /><span className="text-xs text-muted-foreground">Waiting for you to approve in the browser…</span></div>
      {typeof url === "string" && (
        <div className="mt-2 flex items-center gap-3">
          <Button variant="secondary" onClick={() => platform.openUrl(url).catch((e: unknown) => cli.setError(String(e)))}>
            <Icon name="ext" size={16} />{device ? "Open Browser" : "Continue in Browser"}
          </Button>
        </div>
      )}
      <StepList events={cli.events} />
      <ErrorNote message={cli.error} />
    </>
  );
}
