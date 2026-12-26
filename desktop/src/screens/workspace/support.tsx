import { useCallback, useEffect, useState } from "react";
import { useApp } from "../../app-context";
import type { AgentSupport } from "../../platform/types";
import { Button } from "../../ui/controls";
import { Explain } from "../../ui/explain";
import { Icon } from "../../ui/icons";
import { Spinner, toolName } from "../../ui/parts";
import type { WorkspaceProvider } from "../../platform/workspace";

const AGENTS: WorkspaceProvider[] = ["claude-code", "codex", "muse"];

/**
 * Whether the Workspace can run each agent as installed. Read before starting, so the app can say
 * which feature it needs, instead of failing once you choose a project. Builds
 * that can't ask (the browser preview) report nothing, and nothing is held back.
 */
export function useAgentSupport() {
  const { platform } = useApp();
  const ask = platform.workspaceAgentSupport;
  const [support, setSupport] = useState<Partial<Record<WorkspaceProvider, AgentSupport>>>({});
  const [checking, setChecking] = useState(!!ask);
  const check = useCallback(() => {
    if (!ask) return;
    let live = true;
    setChecking(true);
    void Promise.all(AGENTS.map(p => ask(p).catch(() => null))).then(replies => {
      if (!live) return;
      setSupport(Object.fromEntries(replies.flatMap((r, i) => r ? [[AGENTS[i]!, r]] : [])));
      setChecking(false);
    });
    return () => { live = false; };
  }, [ask]);
  useEffect(() => check(), [check]);
  /** The agent's support, once known and only when it can't run. */
  const blocked = (provider: string) => {
    const s = support[provider as WorkspaceProvider];
    return s && !s.ok ? s : undefined;
  };
  /** Agents that can run now, other than this one: what to offer instead. */
  const others = (provider: string) => AGENTS.filter(p => p !== provider && support[p]?.ok);
  // Only a build-wide restriction should redirect Open to the terminal.
  const liveUnavailable = !checking && AGENTS.every(p => support[p]?.missing === "trial");
  return { support, checking, check, blocked, others, liveUnavailable };
}

/** The heading and sentence for an agent the Workspace can't run, from what is known about it. */
export function notSupportedText(s: AgentSupport) {
  const name = toolName(s.provider);
  if (s.missing === "trial") return {
    title: "Live Workspace chats are unavailable",
    body: "This build of Catalyst doesn’t support live chats on this computer.",
  };
  if (!s.installed) return {
    title: `${name} isn’t ready for the Workspace`,
    body: `Catalyst couldn’t find a copy of ${name} it can run. Open Protection to fix it, then try again.`,
  };
  const body = s.missing === "source"
    ? `Open Protection to choose a supported installation of ${name}.`
    : s.missing
      ? `Catalyst couldn’t verify support for ${s.missing}. Check for an update to ${name} and try again.`
      : `Catalyst couldn’t check ${name}. Check the installation in Protection and try again.`;
  return {
    title: `${name}${s.version ? ` ${s.version}` : ""} can’t run in the Workspace yet`,
    body,
  };
}

/**
 * An agent the Workspace can't run, said plainly: which check failed and what to
 * do now. A working agent comes first, then Check again; the reason sits behind a question.
 */
export function AgentNotSupported({ support, others, checking, onUse, onCheck }: {
  support: AgentSupport; others: WorkspaceProvider[]; checking?: boolean;
  onUse: (provider: WorkspaceProvider) => void; onCheck: () => void;
}) {
  const { title, body } = notSupportedText(support);
  const name = toolName(support.provider);
  return (
    <section aria-label={title} data-slot="agent-not-supported" className="flex gap-3 rounded-xl border border-badge-warning-border bg-tint-warning px-4 py-3 text-sm">
      <span aria-hidden="true" className="mt-0.5 flex-none text-tint-warning-foreground"><Icon name="clock" size={18} /></span>
      <div className="flex min-w-0 flex-1 flex-col gap-2">
        <div>
          <h3 className="font-sans text-sm font-semibold text-foreground">{title}</h3>
          <p className="text-secondary-foreground">{body}</p>
        </div>
        <div className="flex flex-wrap items-center gap-2">
          {others.map((p, i) => <Button key={p} size="sm" variant={i === 0 ? "primary" : "secondary"} onClick={() => onUse(p)}>Use {toolName(p)}</Button>)}
          <Button size="sm" variant={others.length ? "secondary" : "primary"} disabled={checking} onClick={onCheck}>{checking && <Spinner />}Check again</Button>
          <Explain question="What does Catalyst check?" className="ml-1">
            <p>Catalyst checks whether this installation of {name} supports the commands needed for Workspace chats. It repeats the check when you start a session.</p>
            <p>If you update or reinstall {name}, choose Check again.</p>
          </Explain>
        </div>
      </div>
    </section>
  );
}
