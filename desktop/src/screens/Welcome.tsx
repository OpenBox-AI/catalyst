import type { ReactNode } from "react";
import { cn } from "cn";
import { useApp, useDevice } from "../app-context";
import { withDevice } from "../platform/strings";
import { Callout } from "../ui/callout";
import { Button, SegmentedControl } from "../ui/controls";
import { Note, SettingRow } from "../ui/layout";
import { Icon, type IconName } from "../ui/icons";
import { AppIcon } from "../ui/logo";
import { Badge, Card, IconTile } from "../ui/parts";
import { Progress } from "@/components/ui/progress";

export type Start = "standalone" | "org";

/**
 * One first-run setup step, filling the window: room for the traffic lights, the app icon over the
 * step's one question, its answer, then the footer. The footer holds only the way back and the way
 * on: Back (or Cancel, `backLabel`, while something runs) at the left edge, "Step N of M" centred,
 * and the step's one primary action at the right edge. Anything else a step offers (check again,
 * add to the Vault, uninstall) sits in the page beside what it acts on.
 */
export function SetupPage({ title, lede, step, rail, onBack, backLabel = "Back", backDisabled, actions, children }: {
  title: ReactNode;
  /** One or two sentences under the title: what this step is for. */
  lede?: ReactNode;
  /** [this step, of how many]; none on the closing page. */
  step?: [number, number];
  /** Where this page sits on the setup rail (an index into SETUP_RAIL), and whether it failed. */
  rail?: { at: number; failed?: boolean };
  onBack?: () => void;
  /** The left button's name: Back, or Cancel while the step is running something. */
  backLabel?: string;
  backDisabled?: boolean;
  /** The step's primary action, at the right edge. */
  actions: ReactNode;
  children: ReactNode;
}) {
  const label = rail ? `Step ${rail.at + 1} of ${SETUP_RAIL.length}` : step ? `Step ${step[0]} of ${step[1]}` : "";
  return (
    <div data-slot="onboarding" className="flex min-h-0 flex-1 flex-col bg-page">
      <div data-tauri-drag-region className="h-12 flex-none" />
      <div className="flex min-h-0 flex-1">
        {rail && <SetupRail at={rail.at} failed={rail.failed} />}
        {rail ? (
          // A step on the rail: its name, title and purpose read from the left, above its content,
          // so the content starts high on the page instead of under a repeated logo.
          <div className="flex min-h-0 flex-1 flex-col gap-5 overflow-auto px-6 pt-2 pb-6 sm:px-10">
            <header className="flex max-w-2xl flex-col gap-1.5">
              <span className="text-xs font-medium text-muted-foreground">
                {SETUP_RAIL[rail.at]}{OPTIONAL_RAIL.has(SETUP_RAIL[rail.at] ?? "") ? " · Optional" : ""}
              </span>
              <h1 className="font-heading text-xl font-semibold text-foreground">{title}</h1>
              {lede && <p className="text-sm text-secondary-foreground">{lede}</p>}
            </header>
            <div className="flex w-full max-w-2xl flex-col gap-4">{children}</div>
          </div>
        ) : (
          <div className="flex min-h-0 flex-1 flex-col gap-6 overflow-auto px-6 pb-6 sm:px-12">
            <div className="flex flex-col items-center gap-3 pt-4 text-center">
              <AppIcon size={56} />
              <h1 className="font-heading text-xl font-semibold text-foreground">{title}</h1>
              {lede && <p className="max-w-xl text-sm text-secondary-foreground">{lede}</p>}
            </div>
            <div className="mx-auto flex w-full max-w-xl flex-col gap-4">{children}</div>
          </div>
        )}
      </div>
      <footer className="grid flex-none grid-cols-[1fr_auto_1fr] items-center gap-3 border-t px-6 py-4">
        <div className="flex min-w-0 justify-start">
          {onBack && (
            <Button variant="secondary" onClick={onBack} disabled={backDisabled}>
              {backLabel}
            </Button>
          )}
        </div>
        <span className="text-center text-xs text-muted-foreground tabular-nums">{label}</span>
        <div className="flex min-w-0 justify-end gap-3">{actions}</div>
      </footer>
    </div>
  );
}

/**
 * Setup's one way of showing work in progress: a card with what runs now, a bar, and how far it
 * has got. `value` is 0 to 1; `trailing` replaces the percentage when the work is counted in
 * stages it cannot weigh (the first scan's two). Without a value the bar is indeterminate.
 */
export function SetupProgress({ label, value, trailing, action, children }: { label: string; value?: number; trailing?: string; /** A quiet action under the bar, such as Cancel Setup. */ action?: ReactNode; children?: ReactNode }) {
  const percent = value === undefined ? undefined : Math.round(Math.min(1, Math.max(0, value)) * 100);
  return (
    <div data-slot="setup-progress" className="flex flex-col gap-4 rounded-xl border bg-card px-6 py-5 shadow-xs">
      <div className="flex items-end justify-between gap-4">
        <div className="flex min-w-0 flex-col gap-1">
          <span className="text-xs text-muted-foreground">Now</span>
          <span className="truncate text-base font-medium text-foreground" aria-live="polite">{label}</span>
        </div>
        <span className="flex-none font-heading text-3xl leading-10 font-semibold text-foreground tabular-nums">{trailing ?? (percent === undefined ? "" : `${percent}%`)}</span>
      </div>
      {percent === undefined
        ? <div role="progressbar" aria-label={label} className="relative h-2 w-full overflow-hidden rounded-full bg-muted">
            <div className="absolute inset-y-0 left-0 w-1/3 animate-pulse rounded-full bg-primary motion-reduce:animate-none" />
          </div>
        : <Progress value={percent} aria-label={label} className="bg-muted" />}
      {(children || action) && (
        <div className="flex items-center justify-between gap-4 text-xs text-muted-foreground">
          <span>{children}</span>
          {action}
        </div>
      )}
    </div>
  );
}

/** Setup's steps, as the rail beside every page after Welcome names them. Vault and Multiplayer can be skipped. */
export const SETUP_RAIL = ["Choose agents", "Your account", "Agents", "Protection", "First scan", "Vault", "Multiplayer", "Ready"] as const;
const OPTIONAL_RAIL = new Set<string>(["Vault", "Multiplayer"]);

/** The setup rail: steps done, the one open now (or the one that failed), and those still to come. */
export function SetupRail({ at, failed = false }: { at: number; failed?: boolean }) {
  return (
    <nav aria-label="Setup steps" className="hidden w-56 flex-none flex-col gap-1 border-r bg-card px-3 py-4 sm:flex">
      <ol className="flex flex-col gap-0.5">
        {SETUP_RAIL.map((name, index) => {
          const done = index < at;
          const current = index === at;
          return (
            <li key={name} aria-current={current ? "step" : undefined}
              className={cn("flex items-center gap-2.5 rounded-md px-2 py-1.5 text-sm",
                current && !failed && "bg-tint-brand font-semibold text-foreground",
                current && failed && "bg-tint-error font-semibold text-badge-error-fg",
                !current && (done ? "text-secondary-foreground" : "text-muted-foreground"))}>
              <span aria-hidden="true" className={cn("flex size-5 flex-none items-center justify-center rounded-full text-xs tabular-nums",
                done && "bg-tint-success text-badge-success-fg",
                current && !failed && "bg-primary text-primary-foreground",
                current && failed && "border border-badge-error-border bg-tint-error text-badge-error-fg",
                !done && !current && "border")}>
                {done ? <Icon name="check" size={12} /> : current && failed ? <Icon name="close" size={12} /> : index + 1}
              </span>
              <span>{name}{OPTIONAL_RAIL.has(name) && <span className="ml-1 text-xs font-normal text-muted-foreground">Optional</span>}</span>
              {done && <span className="sr-only">(done)</span>}
            </li>
          );
        })}
      </ol>
    </nav>
  );
}

/** What setup does, as Welcome shows it: choose agents before administrator approval. */
export default function Welcome() {
  const { adminStep, vault } = useApp().platform.strings;
  const milestones: [string, string][] = [
    ["Choose your agents", adminStep.welcome],
    ["Connect your agents", "Claude Code, Codex or Muse Code, whichever you use."],
    ["Turn on protection and run a first scan", "See what your agents did recently, and what needs a rule."],
    vault.unavailable
      ? ["Multiplayer", "You can view parallel agent sessions side by side."]
      : ["Vault and Multiplayer", "Optional: keep secrets out of reach, and see parallel sessions side by side."],
  ];
  return (
    <Card>
      <ol aria-label="Setup" className="contents">
        {milestones.map(([title, sub], index) => (
          <li key={title} className="contents">
            <SettingRow className="items-center" icon={<IconTile><span className="font-heading text-sm font-semibold">{index + 1}</span></IconTile>} title={title} description={sub} />
          </li>
        ))}
      </ol>
    </Card>
  );
}

const MODES: [Start, string, string][] = [
  ["standalone", "Just Me", "Rules and records stay on this {device}."],
  ["org", "My Organization", "Your company's rules, approvals and dashboard."],
];

/** Who OpenBox is for, as a switch over the agents step: OpenBox on this Mac only, or with an organization. */
export function ModeChoice({ mode, onMode }: { mode: Start; onMode: (mode: Start) => void }) {
  const device = useDevice();
  const sub = MODES.find(([value]) => value === mode)?.[2] ?? "";
  return (
    <div className="flex flex-col items-center gap-2">
      <SegmentedControl label="Who OpenBox is for" value={mode} onChange={onMode} options={MODES.map(([value, label]) => ({ value, label }))} />
      <Note className="text-center">{withDevice(sub, device)}</Note>
    </div>
  );
}

const EXPECT: [IconName, string, string][] = [
  ["pulse", "We ship often", "Updates arrive in the app. Install them when you're asked."],
  ["tools", "Expect rough edges", "Some things will break or feel unclear. That's what this is for."],
  ["chat", "You shape it", "The team reads every piece of feedback you send."],
];

/** The private beta's welcome, before setup on a beta build: what to expect, and where feedback goes
 *  when this build can send it. */
export function BetaWelcome({ feedback }: { feedback: boolean }) {
  return (
    <>
      <div className="flex justify-center">
        <Badge tone="brand">PRIVATE BETA</Badge>
      </div>
      <Note className="text-center">You're one of the first people to run OpenBox. Thank you for helping us build it. Here's what to expect.</Note>
      <Card>
        {EXPECT.map(([icon, title, sub]) => (
          <SettingRow key={title} className="items-center" icon={<IconTile icon={icon} />} title={title} description={sub} />
        ))}
      </Card>
      {feedback && (
        <Callout tone="brand" icon="chat" title="Spot something? Tell us">
          Choose Help › Send Feedback. It goes straight to the OpenBox team.
        </Callout>
      )}
    </>
  );
}
