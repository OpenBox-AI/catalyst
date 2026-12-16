import { useEffect, useRef } from "react";
import { cn } from "cn";
import { useApp } from "../app-context";
import type { SessionListEntry } from "../cli/types";
import { type GettingStarted, updateGettingStarted } from "../getting-started";
import { Button } from "../ui/controls";
import { Icon } from "../ui/icons";
import { CardBody } from "../ui/layout";
import { Card, ToolLogo, toolName } from "../ui/parts";
import { firstLine, projectName } from "../ui/sections";
import { GETTING_STARTED_TARGET } from "../ui/tours";

/** What Getting Started may do in the window: take the first-session tour on a session, and open a scan. */
export interface GettingStartedActions {
  onSessionTour: (session: SessionListEntry) => void;
  onScan: () => void;
}

/** The command that starts the first protected agent in a project, for the card's "start a session" item. */
function startCommand(providers: readonly string[]): string {
  if (providers.includes("claude-code")) return "cd your-project && claude";
  if (providers.includes("codex")) return "cd your-project && codex";
  return "cd your-project";
}

/** One item of the list: done (a check), or the next thing to do, with what it takes. */
function Item({ done, title, children, action }: { done: boolean; title: string; children?: React.ReactNode; action?: React.ReactNode }) {
  return (
    <li className="flex items-start gap-3 border-t px-4 py-3 first:border-t-0">
      <span
        aria-hidden="true"
        className={cn("mt-0.5 flex size-5 flex-none items-center justify-center rounded-full border", done ? "border-transparent bg-primary text-primary-foreground" : "bg-background")}
      >
        {done && <Icon name="check" size={14} />}
      </span>
      <div className="flex min-w-0 flex-1 flex-col gap-1">
        <span className={cn("text-sm font-semibold", done && "text-muted-foreground line-through")}>
          {title}
          <span className="sr-only">{done ? ", done" : ", to do"}</span>
        </span>
        {!done && children}
      </div>
      {!done && action}
    </li>
  );
}

/**
 * Overview's Getting Started card, after setup: the first five minutes as four items. Protected is done
 * already; then start a session (done once one shows up), take its tour, and run a scan. Hidden once
 * all four are done or the person hides it.
 */
export function GettingStartedCard({ state, protectedAgents, sessions, actions }: { state: GettingStarted; protectedAgents: readonly string[]; sessions: readonly SessionListEntry[] | null; actions: GettingStartedActions }) {
  const first = sessions?.[0];
  const items = [true, first !== undefined, state.sessionTour === "done", state.scanned];
  const done = items.filter(Boolean).length;
  if (done === items.length) return null;
  return (
    <Card
      title="Getting Started"
      label="Getting Started"
      tour={GETTING_STARTED_TARGET}
      right={
        <div className="flex items-center gap-2">
          <span className="text-xs text-muted-foreground tabular-nums">{done} of {items.length}</span>
          <Button variant="tertiary" size="sm" onClick={() => updateGettingStarted({ dismissed: true })}>Hide</Button>
        </div>
      }
    >
      <ol className="flex flex-col">
        <Item done title="Protect your agents" />
        <Item done={items[1]!} title="Start a session">
          <span className="text-sm text-muted-foreground">Use your agent as you normally would. OpenBox picks up the session as it starts.</span>
          <code className="w-fit rounded-md border bg-muted px-2 py-1 font-mono text-xs">{startCommand(protectedAgents)}</code>
        </Item>
        <Item
          done={items[2]!}
          title="Take the session tour"
          action={<Button size="sm" variant={first ? "primary" : "secondary"} disabled={!first} onClick={() => first && actions.onSessionTour(first)}>Show Me</Button>}
        >
          <span className="text-sm text-muted-foreground">{first ? "One minute, on your own session." : "Opens once your first session shows up."}</span>
        </Item>
        <Item done={items[3]!} title="Run a protection scan" action={<Button size="sm" variant="secondary" onClick={actions.onScan}>Scan</Button>}>
          <span className="text-sm text-muted-foreground">Checks your agents' settings, skills, hooks and MCP servers for known threats. It changes no files.</span>
        </Item>
      </ol>
    </Card>
  );
}

/**
 * The offer of the first-session tour, the first time a session shows up after setup: which session it
 * is, then Later or Show Me. Shown once; Getting Started still offers the tour after Later.
 */
export function SessionTourOffer({ session, onShow, onLater }: { session: SessionListEntry; onShow: () => void; onLater: () => void }) {
  const { platform } = useApp();
  const displayed = useRef(false);
  useEffect(() => {
    function shown() {
      if (document.visibilityState !== "visible" || displayed.current) return;
      displayed.current = true;
      platform.track("tutorial_offered");
    }
    shown();
    document.addEventListener("visibilitychange", shown);
    return () => document.removeEventListener("visibilitychange", shown);
  }, [platform]);
  return (
    <section aria-label="Your first session" className="fixed right-4 bottom-4 z-40 w-80 max-w-[calc(100vw-2rem)] rounded-xl border bg-card p-4 text-card-foreground shadow-lg">
      <h2 className="font-heading text-base font-semibold">Your first session is here</h2>
      <CardBody className="mt-3 flex items-center gap-3 rounded-lg border p-3">
        <ToolLogo provider={session.tool} small />
        <span className="min-w-0 flex-1">
          <span data-user-content="" className="block truncate text-sm">{firstLine(session.goal.text) || "No goal yet"}</span>
          <span className="block truncate text-xs text-muted-foreground">
            <span data-user-content="">{projectName(session.project_root)}</span> · {toolName(session.tool)}
          </span>
        </span>
      </CardBody>
      <p className="mt-3 text-sm text-muted-foreground">Take a one-minute tour of how OpenBox watches it, on the session itself.</p>
      <div className="mt-4 flex justify-end gap-2">
        <Button variant="secondary" size="sm" onClick={onLater}>Later</Button>
        <Button variant="primary" size="sm" onClick={onShow}>Show Me</Button>
      </div>
    </section>
  );
}
