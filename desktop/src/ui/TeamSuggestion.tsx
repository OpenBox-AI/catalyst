import { useCallback, useEffect, useId, useMemo, useRef, useState, useSyncExternalStore, type ReactNode } from "react";
import { useApp } from "../app-context";
import { withDevice } from "../platform/strings";
import UpgradeToOpenBox from "../screens/UpgradeToOpenBox";
import { Callout } from "./callout";
import { Button } from "./controls";
import { useShell } from "./window";

/** The moments a Personal Mac may be told what an organization adds, one topic each. */
export type TeamTopic = "rules" | "decisions" | "spend" | "presence" | "vault";

/** What each card asks and says. Every claim is one docs/capabilities.md and docs/data-and-privacy.md make. */
const COPY: Record<TeamTopic, { title: string; body: string; action: string }> = {
  rules: { title: "Use the same rule across your team?", body: "An administrator can apply the same rules to chosen projects.", action: "Explore team rules" },
  decisions: { title: "Need someone else to approve?", body: "Send requests to a colleague who can decide.", action: "Explore team approvals" },
  spend: { title: "How much did the whole team spend?", body: "Compare reported usage across agents and projects.", action: "Explore team costs" },
  presence: { title: "Is anyone else editing this project?", body: "See which teammates are working in this project. It’s off until you turn it on and never shows prompts, files or file names.", action: "Explore team presence" },
  vault: { title: "Need access to a team account?", body: "Share accounts through the Team Vault. Your organization approves this {device} first, and an administrator approves sensitive requests.", action: "Explore Team Vault" },
};

/** Where the choices are kept, in the session's storage (this Mac's, or a tour's example session's). */
const STORAGE_KEY = "openbox.team-suggestions";

export interface TeamSuggestionPrefs {
  /** Settings → General → Show team suggestions turned off: none shows. */
  hidden: boolean;
  /** Topics dismissed for good. */
  dismissed: TeamTopic[];
}

const TOPICS = new Set<string>(Object.keys(COPY));
const listeners = new Set<() => void>();

function raw(storage: Storage): string | null {
  try {
    return storage.getItem(STORAGE_KEY);
  } catch {
    return null;
  }
}

function parse(text: string | null): TeamSuggestionPrefs {
  try {
    const value: unknown = JSON.parse(text ?? "null");
    if (!value || typeof value !== "object") return { hidden: false, dismissed: [] };
    const { hidden, dismissed } = value as { hidden?: unknown; dismissed?: unknown };
    return {
      hidden: hidden === true,
      dismissed: Array.isArray(dismissed) ? dismissed.filter((t): t is TeamTopic => typeof t === "string" && TOPICS.has(t)) : [],
    };
  } catch {
    return { hidden: false, dismissed: [] };
  }
}

/** The saved choices in `storage`. */
export function readTeamSuggestions(storage: Storage): TeamSuggestionPrefs {
  return parse(raw(storage));
}

function write(storage: Storage, prefs: TeamSuggestionPrefs) {
  try {
    storage.setItem(STORAGE_KEY, JSON.stringify(prefs));
  } catch {
    // Not kept for relaunch; nothing else depends on it.
  }
  for (const listener of listeners) listener();
}

/** Settings → General → Show team suggestions. */
export function setTeamSuggestionsShown(storage: Storage, shown: boolean) {
  write(storage, { ...readTeamSuggestions(storage), hidden: !shown });
}

/** Hides one topic for good. */
export function dismissTeamSuggestion(storage: Storage, topic: TeamTopic) {
  const prefs = readTeamSuggestions(storage);
  if (!prefs.dismissed.includes(topic)) write(storage, { ...prefs, dismissed: [...prefs.dismissed, topic] });
}

function subscribe(listener: () => void) {
  listeners.add(listener);
  return () => void listeners.delete(listener);
}

/** The saved choices, redrawn when any are changed. Reads only the app's own storage, never the CLI. */
export function useTeamSuggestionPrefs(): TeamSuggestionPrefs & { dismiss: (topic: TeamTopic) => void; setShown: (shown: boolean) => void } {
  const { storage } = useApp();
  const text = useSyncExternalStore(subscribe, () => raw(storage));
  const prefs = useMemo(() => parse(text), [text]);
  const dismiss = useCallback((topic: TeamTopic) => dismissTeamSuggestion(storage, topic), [storage]);
  const setShown = useCallback((shown: boolean) => setTeamSuggestionsShown(storage, shown), [storage]);
  return { ...prefs, dismiss, setShown };
}

// At most one card on screen: the first one mounted holds the place until it goes.
let shownCards: string[] = [];
const cardListeners = new Set<() => void>();
function setShownCards(next: string[]) {
  shownCards = next;
  for (const listener of cardListeners) listener();
}
function subscribeCards(listener: () => void) {
  cardListeners.add(listener);
  return () => void cardListeners.delete(listener);
}

/**
 * A quiet, dismissible note on a Personal Mac about what an organization would add at this moment.
 * It shows only when the window allows it (`ShellApi.teamSuggestions`), the screen says the moment is
 * right (`when`), the developer has not turned suggestions off or dismissed this topic, and no other
 * card is already on screen. Its Explore button opens the comparison over the screen, leaving its state as it
 * is; nothing here runs the CLI or changes a setting.
 */
export function TeamSuggestion({ topic, when = true, className, children }: { topic: TeamTopic; when?: boolean; className?: string; children?: ReactNode }) {
  const shell = useShell();
  const { platform } = useApp();
  const prefs = useTeamSuggestionPrefs();
  const id = useId();
  const [comparing, setComparing] = useState(false);
  const learnMore = useRef<HTMLButtonElement>(null);
  const eligible = shell.teamSuggestions === true && when && !prefs.hidden && !prefs.dismissed.includes(topic);
  useEffect(() => {
    if (!eligible) return;
    setShownCards([...shownCards, id]);
    return () => setShownCards(shownCards.filter((card) => card !== id));
  }, [eligible, id]);
  const first = useSyncExternalStore(subscribeCards, () => shownCards[0] === id);

  // The comparison stays open even if the moment passes behind it, so it never vanishes under the pointer.
  if (!comparing && !(eligible && first)) return null;
  const copy = COPY[topic];
  const close = () => {
    setComparing(false);
    window.setTimeout(() => learnMore.current?.focus(), 0);
  };
  const connect = () => {
    setComparing(false);
    if (shell.connectCodingTools) shell.connectCodingTools("org");
    else shell.openSettings("general");
  };

  return (
    <>
      {eligible && first && (
        <Callout
          tone="neutral"
          icon="org"
          className={className}
          label={copy.title}
          title={copy.title}
          action={
            <div className="flex shrink-0 items-center gap-2">
              <Button variant="tertiary" size="sm" onClick={() => prefs.dismiss(topic)}>
                Dismiss
              </Button>
              <Button ref={learnMore} variant="secondary" size="sm" onClick={() => setComparing(true)}>
                {copy.action}
              </Button>
            </div>
          }
        >
          <span data-team-suggestion={topic}>{withDevice(copy.body, platform.strings.device)}</span>
          {children}
        </Callout>
      )}
      {comparing && <UpgradeToOpenBox onClose={close} onConnect={connect} />}
    </>
  );
}
