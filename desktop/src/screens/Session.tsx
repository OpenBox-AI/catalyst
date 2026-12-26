import { useState } from "react";
import { Button as ShadButton } from "@/components/ui/button";
import { useCli, useDocument } from "../app-context";
import HandOff from "./HandOff";
import { isSession, timelineFilterChoices, timelineFilterNames, type SessionListEntry, type TimelineFilterName, type TimelineFilterValue, type TimelineFilters } from "../cli/types";
import { Button, Field, PopUp, RowMenu, SearchField, type PopUpItem } from "../ui/controls";
import { Icon } from "../ui/icons";
import { Page } from "../ui/layout";
import { useMenuCommand, useMenuState } from "../ui/menu";
import { Badge, ConfirmDialog, Drawer, ErrorNote, ToolLogo, toolName, when } from "../ui/parts";
import { firstLine, projectName } from "../ui/sections";
import { type SessionTab, Toolbar, Window } from "../ui/window";
import SessionGoal, { type GoalDialog } from "./SessionGoal";
import { protectionRoom } from "./SessionProtection";
import type { TimelineSelection } from "./SessionActivityList";
import SessionTimeline, { type TimelineView } from "./SessionTimeline";
import SessionWorkReceipts from "./SessionWorkReceipts";

/** "All" in a filter pop-up: Radix Select keeps "" for "nothing chosen", and the CLI is sent no flag. */
const ANY = "any";
/**
 * Each filter the conversation takes: its label, its "All" item, and a plain word for every value the
 * CLI accepts (typed against `timelineFilterChoices`, so a value the CLI adds needs a word here).
 */
const FILTERS: { [K in TimelineFilterName]: { label: string; any: string; words: Record<TimelineFilterValue<K>, string> } } = {
  kind: { label: "Kind", any: "All kinds", words: { prompt: "Prompt", tool: "Tool", model: "Model call", goal: "Goal", review: "Review", lifecycle: "Chat event", observation: "Observation" } },
  verdict: { label: "Catalyst decision", any: "All decisions", words: { allow: "Allowed", warn: "Warned", block: "Blocked", hold: "Waiting for you", halt: "Halted", unknown: "Unknown" } },
  result: { label: "Result", any: "All results", words: { succeeded: "Succeeded", failed: "Failed", cancelled: "Cancelled", unreported: "Unknown", not_observed: "Didn’t see the result", prevented: "Didn’t run" } },
  "evidence-state": { label: "Record", any: "All records", words: { complete: "Full", partial: "Partial", unknown: "Unknown" } },
  source: { label: "Seen by", any: "Everyone", words: { hook: "Agent", model: "AI check", inference: "Catalyst’s guess", openbox: "Catalyst" } },
};
const NO_FILTERS: TimelineFilters = {};

/** One filter's pop-up, offering only the values the CLI accepts for it. */
function FilterPopUp<K extends TimelineFilterName>({ name, filters, onChange }: { name: K; filters: TimelineFilters; onChange: (next: TimelineFilters) => void }) {
  const { label, any, words } = FILTERS[name];
  const choices: readonly TimelineFilterValue<K>[] = timelineFilterChoices[name];
  const items: PopUpItem[] = [{ value: ANY, label: any }, ...choices.map((value) => ({ value, label: words[value] }))];
  const choose = (value: string) => {
    const next = { ...filters };
    const chosen = choices.find((c) => c === value);
    // TypeScript cannot relate K through the mapped TimelineFilters type (TypeScript issue 30581);
    // `chosen` was found in timelineFilterChoices[name], so it is a value this flag accepts.
    if (chosen) next[name] = chosen as TimelineFilters[K]; else delete next[name];
    onChange(next);
  };
  return <Field label={label}><PopUp label={label} value={filters[name] ?? ANY} onChange={choose} items={items} /></Field>;
}

/**
 * One session's page. The toolbar names it by its goal's first line, with the agent's logo and the
 * project and last activity under it; its views are Goal & Rules, Timeline and Work Receipts. The
 * Timeline's Show pop-up, Filters and search sit in the toolbar while it is shown (Filters and search
 * only for the conversation, not the raw trace), and Session Actions (⋯)
 * holds the same actions as the app’s Session menu. It opens
 * on `initialTab`, and titles itself from a list's `entry` until the session is read.
 */
export default function Session({ sessionRef, entry, initialTab = "goal", initialActivity, onBack, onChange, readOnly }: { sessionRef: string; entry?: SessionListEntry; initialTab?: SessionTab; initialActivity?: TimelineSelection; onBack: () => void; onChange?: () => void; readOnly?: boolean }) {
  const [tab, setTab] = useState<SessionTab>(initialTab);
  const [activity, setActivity] = useState(initialActivity);
  const [dialog, setDialog] = useState<GoalDialog | null>(null);
  const [releasing, setReleasing] = useState(false);
  const [handingOff, setHandingOff] = useState(false);
  const [show, setShow] = useState<TimelineView>("all");
  const [search, setSearch] = useState("");
  const [filters, setFilters] = useState<TimelineFilters>(NO_FILTERS);
  const [filtering, setFiltering] = useState(false);
  // The same read as the Goal & Rules tab's, so both show one copy of the session.
  const detail = useDocument(["session", "show", "--session-ref", sessionRef], isSession);
  const release = useCli();
  const doc = detail.doc;
  const archived = readOnly || doc?.archived || entry?.archived;
  const sessionId = doc?.session_id ?? entry?.session_id ?? "";
  const goal = doc?.goal ?? entry?.goal;
  const tool = doc?.tool ?? entry?.tool;
  const root = doc?.project_root ?? entry?.project_root;
  const project = root ? projectName(root) : "";
  const released = goal?.status === "released";
  const room = protectionRoom(doc?.protection, sessionRef);
  const lastActivity = entry?.updated_at ?? goal?.updated_at;

  useMenuState({ sessionOpen: !archived, sessionReleased: released });
  /** Edit Goal, Add Rule and Protect Files open on the Goal & Rules tab, where their cards are. */
  const openOnGoal = (next: GoalDialog) => {
    if (archived || !doc) return;
    setTab("goal");
    setDialog(next);
  };
  useMenuCommand("session:edit-goal", () => openOnGoal({ kind: "goal" }));
  useMenuCommand("session:add-rule", () => openOnGoal({ kind: "rule" }));
  useMenuCommand("session:protect-files", () => { if (room.canAdd) openOnGoal({ kind: "protect" }); });
  useMenuCommand("session:release", () => { if (!archived && doc && !released && sessionId) setReleasing(true); });

  async function confirmRelease() {
    const out = await release.run(["session", "goal", "release", "--session", sessionId]);
    if (out && out.kind === "result" && out.ok) {
      setReleasing(false);
      detail.reload();
      onChange?.();
    }
  }

  const title = firstLine(goal?.text ?? "") || project || "Chat";
  // The conversation's filters and search sit with Show; the raw trace takes neither.
  const conversation = tab === "timeline" && (show === "all" || show === "attention");
  const activeFilters = timelineFilterNames.filter((name) => filters[name]).length;
  return (
    <Window
      toolbar={<>
        <Toolbar
          onBack={onBack}
          // The goal tells sessions apart; the project is shared by every session in it.
          title={<span data-user-content="" title={goal?.text || undefined}>{title}</span>}
          // A narrow window gives the session's name the room; the agent stays named in the subtitle for VoiceOver.
          icon={tool && <span className="flex flex-none @max-window-narrow:hidden"><ToolLogo provider={tool} small /></span>}
          // The logo names the agent and is hidden from VoiceOver, so its name is read here instead.
          subtitle={tool && (
            <>
              <span className="sr-only">{toolName(tool)}, </span>
              <span data-user-content="">{project}</span>
              {lastActivity && ` · ${released ? "Released" : "Last activity"} ${when(lastActivity)}`}
            </>
          )}
          views={{ label: "Chat view", current: tab, onChange: setTab, tabs: [["goal", "Goal & rules"], ["timeline", "Timeline"], ...(!archived ? [["receipts", "Changes made"] as [SessionTab, string]] : [])], tour: "session-tabs" }}
        >
          {conversation && (
            <ShadButton variant="outline" size="sm" aria-label={activeFilters ? `Filters, ${activeFilters} on` : "Filters"} onClick={() => setFiltering(true)}>
              {/* A narrow window keeps the session's name readable: the button is its icon (its name is its label). */}
              <Icon name="sliders" size={16} /><span className="@max-window-narrow:sr-only">Filters</span>{activeFilters > 0 && <Badge tone="brand">{activeFilters}</Badge>}
            </ShadButton>
          )}
          {conversation && <SearchField fold label="Search this chat" value={search} onChange={setSearch} />}
          {archived ? <Badge>Restored</Badge> : released && <Badge>Released</Badge>}
          {!archived && doc && <RowMenu
            outline
            label="Chat actions"
            items={[
              { label: "Edit goal…", onSelect: () => openOnGoal({ kind: "goal" }) },
              { label: "Add rule…", onSelect: () => openOnGoal({ kind: "rule" }) },
              { label: "Protect files…", disabled: !room.canAdd, onSelect: () => openOnGoal({ kind: "protect" }) },
              "-",
              { label: "Hand over this task…", disabled: !sessionId, onSelect: () => setHandingOff(true) },
              { label: "Stop checking the goal…", disabled: released || !sessionId, onSelect: () => setReleasing(true) },
            ]}
          />}
        </Toolbar>
      </>}
    >
      {tab === "goal" && (
        <Page gap="lg">
          <SessionGoal key={sessionRef} sessionRef={sessionRef} sessionId={sessionId} onChange={onChange} dialog={dialog} onDialog={setDialog} readOnly={archived} />
        </Page>
      )}
      {/* The timeline scrolls inside itself, edge to edge, under the toolbar. */}
      {tab === "timeline" && (
        <div className="flex h-full min-h-0 flex-col">
          <SessionTimeline sessionRef={sessionRef} transferReview={archived ? undefined : doc?.transfer_review} initialActivity={activity} onInitialActivityOpened={() => setActivity(undefined)} provider={tool} projectRoot={root} onOpenGoal={() => setTab("goal")} view={show} onViewChange={setShow} query={conversation ? search : ""}
            filters={conversation ? filters : NO_FILTERS} onClearFilters={() => setFilters(NO_FILTERS)} />
        </div>
      )}
      {filtering && conversation && (
        <Drawer label="Filters" onClose={() => setFiltering(false)} head={<h2 className="font-heading text-lg font-semibold text-foreground">Filters</h2>} foot={<>
          <Button variant="secondary" disabled={!activeFilters} onClick={() => setFilters(NO_FILTERS)}>Clear</Button>
          <Button variant="primary" className="ml-auto" onClick={() => setFiltering(false)}>Done</Button>
        </>}>
          <div className="flex flex-col gap-4">
            {timelineFilterNames.map((name) => <FilterPopUp key={name} name={name} filters={filters} onChange={setFilters} />)}
          </div>
        </Drawer>
      )}
      {tab === "receipts" && !archived && <SessionWorkReceipts key={sessionRef} sessionRef={sessionRef} onOpenTimeline={() => setTab("timeline")} />}
      {handingOff && !archived && doc && <HandOff session={doc} onClose={() => setHandingOff(false)} onDone={() => { detail.reload(); onChange?.(); }} />}
      {releasing && !archived && (
        <ConfirmDialog title="Stop checking this chat’s goal?" confirmLabel="Stop checking" busy={release.busy} onConfirm={() => void confirmRelease()} onCancel={() => setReleasing(false)}>
          <p>Catalyst stops checking its goal and rules until you give it a new task.</p>
          <ErrorNote message={release.error} />
        </ConfirmDialog>
      )}
    </Window>
  );
}
