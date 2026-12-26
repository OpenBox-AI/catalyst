import { Fragment, type ReactNode } from "react";
import { cn } from "cn";
import { useApp, useDevice } from "../app-context";
import { withDevice } from "../platform/strings";
import { Callout } from "../ui/callout";
import { Button, SegmentedControl } from "../ui/controls";
import { Note, SettingRow } from "../ui/layout";
import { Icon, type IconName } from "../ui/icons";
import { Wordmark } from "../ui/logo";
import { isBetaBuild } from "../beta";
import { Badge, Card, IconTile } from "../ui/parts";
import { Progress } from "@/components/ui/progress";

export type Start = "standalone" | "org";

/** Setup's three steps, as the header's stepper names them. */
export const SETUP_STEPS = ["Choose agents", "Allow checks", "Turn on"] as const;

/**
 * One first-run setup screen, filling the window: a title-bar strip that holds only the stepper (its
 * leading corner is the traffic lights'), then the small Catalyst wordmark (with the Beta tag on a beta
 * build) over the screen's title, purpose and content in one centred column, then the footer. A `hero`
 * screen (the beta welcome) shows the wordmark large and centred instead. The footer holds the way back and the way on: Back (and any
 * secondary link) at the left, the screen's primary action at the right.
 */
export function SetupPage({ title, lede, stage, icon, hero, onBack, backLabel = "Back", backDisabled, secondary, actions, children }: {
  title: ReactNode;
  /** One or two sentences under the title: what this screen is for. */
  lede?: ReactNode;
  /** The stepper's current step, an index into SETUP_STEPS; SETUP_STEPS.length marks every step done. No stepper without it. */
  stage?: number;
  /** A mark over the title, such as Catalyst is on's check. */
  icon?: ReactNode;
  /** The large, centred wordmark and the private beta badge over a centred title: the beta welcome. */
  hero?: boolean;
  onBack?: () => void;
  /** The left button's name: Back, Decline, Back to agents. */
  backLabel?: string;
  backDisabled?: boolean;
  /** Quiet links beside the left button. */
  secondary?: ReactNode;
  /** The screen's primary action, at the right edge. */
  actions: ReactNode;
  children: ReactNode;
}) {
  return (
    <div data-slot="onboarding" className="flex min-h-0 flex-1 flex-col bg-background">
      {/* The title bar: the traffic lights at its leading corner, the stepper at its trailing edge, nothing else. */}
      <header data-tauri-drag-region="deep" className="flex h-13 flex-none items-center justify-end gap-4 border-b bg-page pr-6 pl-20">
        {stage !== undefined && <SetupStepper at={stage} />}
      </header>
      <div className="flex min-h-0 flex-1 flex-col items-center overflow-auto px-6 py-6 sm:px-12">
        <div className="my-auto flex w-full max-w-(--width-lg) flex-col gap-5">
          <div className={cn("flex flex-col gap-3.5", hero ? "items-center text-center" : "items-start")}>
            {hero ? (
              <div className="flex flex-col items-center gap-4 pb-1 text-foreground">
                <Wordmark width={220} />
                <Badge tone="brand">PRIVATE BETA</Badge>
              </div>
            ) : (
              <span data-slot="setup-wordmark" className="flex items-center gap-2 text-foreground">
                <Wordmark width={76} />
                {isBetaBuild() && <span className="flex h-5 items-center rounded-full bg-tint-brand px-1.5 text-xs font-semibold text-primary">Beta</span>}
              </span>
            )}
            <div className="flex flex-col gap-1.5">
              {/* A status mark sits on the title's own line: "✓ Catalyst is on". */}
              <div className={cn("flex items-center gap-3", hero && "justify-center")}>
                {icon}
                <h1 className={cn("font-heading text-3xl leading-tight font-semibold tracking-tight text-foreground", hero && "text-center")}>{title}</h1>
              </div>
              {lede && <p className="text-base text-muted-foreground">{lede}</p>}
            </div>
          </div>
          {children}
        </div>
      </div>
      <footer className="flex flex-none justify-center border-t px-6 py-4 sm:px-12">
        <div className="flex w-full max-w-(--width-lg) flex-wrap items-center justify-between gap-3">
          <div className="flex min-w-0 flex-wrap items-center gap-3">
            {onBack && (
              <Button variant="tertiary" onClick={onBack} disabled={backDisabled}>
                {backLabel}
              </Button>
            )}
            {secondary}
          </div>
          {/* A hero screen's one way on sits in the middle, under its centred content. */}
          <div className={cn("flex min-w-0 items-center gap-3", hero && !onBack && !secondary ? "mx-auto" : "ml-auto")}>{actions}</div>
        </div>
      </footer>
    </div>
  );
}

/** The header's stepper: steps done, the one open now, and those still to come. */
export function SetupStepper({ at }: { at: number }) {
  return (
    <ol aria-label="Setup progress" className="flex flex-wrap items-center gap-2.5">
      {SETUP_STEPS.map((name, index) => {
        const done = index < at;
        const current = index === at;
        return (
          <Fragment key={name}>
            {index > 0 && <li aria-hidden="true" className={cn("h-px w-8 sm:w-14", index <= at ? "bg-primary" : "bg-border")} />}
            <li aria-current={current ? "step" : undefined}
              className={cn("flex items-center gap-2 text-sm", current ? "font-semibold text-foreground" : done ? "font-medium text-secondary-foreground" : "font-medium text-muted-foreground")}>
              <span aria-hidden="true" className={cn("flex size-6 flex-none items-center justify-center rounded-full font-heading text-xs tabular-nums",
                done && "bg-primary text-primary-foreground",
                current && "border-2 border-primary font-semibold text-primary",
                !done && !current && "border border-input text-muted-foreground")}>
                {done ? <Icon name="check" size={14} /> : index + 1}
              </span>
              {name}
              {done && <span className="sr-only">(done)</span>}
            </li>
          </Fragment>
        );
      })}
    </ol>
  );
}

/**
 * Setup's one way of showing work in progress: a card with what runs now and, at its right, how
 * long is left; a bar; and a line under it (`children` at the left, `action` at the right). `value`
 * is 0 to 1; `trailing` replaces the percentage. Without a value the bar is indeterminate.
 */
export function SetupProgress({ label, value, trailing, action, children }: { label: string; value?: number; trailing?: string; /** The right end of the line under the bar, such as a download speed. */ action?: ReactNode; children?: ReactNode }) {
  const percent = value === undefined ? undefined : Math.round(Math.min(1, Math.max(0, value)) * 100);
  return (
    <div data-slot="setup-progress" className="flex flex-col gap-2.5 rounded-xl border bg-card px-4.5 py-4">
      <div className="flex items-baseline justify-between gap-3">
        <span className="min-w-0 truncate font-semibold text-foreground" aria-live="polite">{label}</span>
        <span className="flex-none text-sm text-muted-foreground tabular-nums">{trailing ?? (percent === undefined ? "" : `${percent}%`)}</span>
      </div>
      {percent === undefined
        ? <div role="progressbar" aria-label={label} className="relative h-2 w-full overflow-hidden rounded-full bg-muted">
            <div className="absolute inset-y-0 left-0 w-1/3 animate-pulse rounded-full bg-primary motion-reduce:animate-none" />
          </div>
        : <Progress value={percent} aria-label={label} className="h-2 bg-muted" />}
      {(children || action) && (
        <div className="flex items-center justify-between gap-3 text-sm text-muted-foreground">
          <span>{children}</span>
          {action}
        </div>
      )}
    </div>
  );
}

/** What setup does, as Show Onboarding shows it: its screens after the install, agents first. */
export default function Welcome() {
  const { adminStep } = useApp().platform.strings;
  const milestones: [string, string][] = [
    ["Choose your agents", `Claude Code, Codex or Muse Code, signed in. ${adminStep.welcome}`],
    ["Allow background checks", "Catalyst prepares its local checks and connects to each agent, with administrator approval once."],
    ["Catalyst is on", "Start a chat in your agent and watch Catalyst check what it does."],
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
  ["standalone", "Just me", "Your history stays on this {device}. Catalyst uses your own AI plan to understand your prompts."],
  ["org", "My organization", "Your company’s rules, approvals and dashboard."],
];

/** Who OpenBox is for, as a switch over the agents step: OpenBox on this Mac only, or with an organization. */
export function ModeChoice({ mode, onMode }: { mode: Start; onMode: (mode: Start) => void }) {
  const device = useDevice();
  const sub = MODES.find(([value]) => value === mode)?.[2] ?? "";
  return (
    <div className="flex flex-col items-center gap-2">
      <SegmentedControl label="Who Catalyst is for" value={mode} onChange={onMode} options={MODES.map(([value, label]) => ({ value, label }))} />
      <Note className="text-center">{withDevice(sub, device)}</Note>
    </div>
  );
}

const EXPECT: [IconName, string, string][] = [
  ["pulse", "We ship often", "Updates arrive in the app. Install them when you’re asked."],
  ["tools", "Expect rough edges", "Some things will break or feel unclear. That’s what this is for."],
  ["chat", "You shape it", "The team reads every piece of feedback you send."],
];

/** The beta welcome's line under its title. */
export const BETA_WELCOME_LEDE = "You’re one of the first people to run Catalyst. Thank you for helping us build it. Here’s what to expect.";

/** The private beta's welcome, before setup on a beta build: what to expect, and where feedback goes
 *  when this build can send it. */
export function BetaWelcome({ feedback }: { feedback: boolean }) {
  return (
    <>
      <Card>
        {EXPECT.map(([icon, title, sub]) => (
          <SettingRow key={title} className="items-center" icon={<IconTile icon={icon} />} title={title} description={sub} />
        ))}
      </Card>
      {feedback && (
        <Callout tone="brand" icon="chat" title="Spot something? Tell us">
          Choose Help › Send feedback… It goes straight to the Catalyst team.
        </Callout>
      )}
    </>
  );
}
