import { type ReactNode, useEffect, useRef, useState } from "react";
import { createPortal } from "react-dom";
import { cn } from "cn";
import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert";
import {
  AlertDialog,
  AlertDialogAction,
  AlertDialogCancel,
  AlertDialogContent,
  AlertDialogDescription,
  AlertDialogFooter,
  AlertDialogHeader,
  AlertDialogTitle,
} from "@/components/ui/alert-dialog";
import { Badge as ShadBadge } from "@/components/ui/badge";
import { Button as ShadButton } from "@/components/ui/button";
import { Card as ShadCard, CardAction, CardDescription, CardHeader, CardTitle } from "@/components/ui/card";
import { Dialog, DialogContent, DialogFooter, DialogHeader, DialogTitle } from "@/components/ui/dialog";
import { Empty, EmptyDescription, EmptyHeader, EmptyTitle } from "@/components/ui/empty";
import { Sheet, SheetClose, SheetContent, SheetFooter, SheetHeader, SheetTitle } from "@/components/ui/sheet";
import { Skeleton } from "@/components/ui/skeleton";
import { Spinner as ShadSpinner } from "@/components/ui/spinner";
import { Switch } from "@/components/ui/switch";
import { Tabs as ShadTabs, TabsList, TabsTrigger } from "@/components/ui/tabs";
import { useApp, useCli } from "../app-context";
import type { EventLine } from "../cli/types";
import type { AdminReadiness } from "../platform/types";
import { agentMark } from "./agent-marks";
import { Callout } from "./callout";
import { Button, Upcoming } from "./controls";
import { Disclosure } from "./disclosure";
import { Icon, type IconName } from "./icons";
import { onTourPopover, tourRunning } from "./tour";

// Shared pieces, each composed from stock shadcn parts. Every string from the CLI is rendered as
// React text, never as HTML.

/** Output written for programs rather than people: session references, several lines (a stack or
 *  a stderr tail), or a wall of text. A command named in a sentence ("Run openbox init --force")
 *  is an instruction, so a flag alone does not make a message technical. */
export function looksTechnical(message: string): boolean {
  return /sref1_|\n/.test(message) || message.length > 400;
}

/**
 * An error. With a `title`, the title says what failed in plain words; the message follows when it
 * is written for people (an upgrade instruction, a refusal), and waits under Technical details when
 * it is raw CLI output. Without a title, the message is shown as it is. Installing OpenBox's hooks
 * stopping at the administrator step is not a failure to alarm anyone with: it reads as
 * HooksAdminNote says, whichever screen ran the install.
 */
export function ErrorNote({ message: said, title, details }: { message: string | null; title?: string; /** What the CLI said, for whoever needs it: under Details. */ details?: string | null }) {
  if (!said) return null;
  const message = inAppWords(said);
  const hooks = hooksAdminErrorOf(message);
  if (hooks) return <HooksAdminNote error={hooks} />;
  return (
    // The badge error text: the error text token falls under 4.5:1 on the light error tint.
    <Alert variant="destructive" className="border-transparent bg-tint-error text-badge-error-fg *:data-[slot=alert-description]:text-badge-error-fg *:data-[slot=alert-title]:text-badge-error-fg">
      {title && <AlertTitle>{title}</AlertTitle>}
      <AlertDescription>
        {title && looksTechnical(message) ? (
          <Disclosure summary="Technical details">
            <code className="font-mono text-xs wrap-anywhere whitespace-pre-wrap">{message}</code>
          </Disclosure>
        ) : (
          message
        )}
        {details && (
          <Disclosure summary="Details">
            <code className="font-mono text-xs wrap-anywhere whitespace-pre-wrap">{details}</code>
          </Disclosure>
        )}
      </AlertDescription>
    </Alert>
  );
}

/**
 * A command-line message in the app's words: the tool still names the app OpenBox, and the app is
 * Catalyst. Paths, file names and the OpenBox organisation platform keep their names.
 */
export function inAppWords(message: string): string {
  return message.replace(/(?<![/\w.-])OpenBox(?![/\w.-]| (?:platform|organi[sz]ation|account|administrator|team|sign-in|Team))/g, "Catalyst");
}

/** Why installing (or removing) Catalyst's hooks stopped at the administrator step. */
export type HooksAdminError =
  /** This account cannot become an administrator here; `options` are the ways IT can do it instead. */
  | { kind: "needs_admin"; tools: string[]; options: string[] }
  /** The administrator prompt was declined; `done` is what did not happen ("installed", "removed"). */
  | { kind: "declined"; tools: string[]; done: string };

// The command-line tool still calls the app OpenBox; the app's own words say Catalyst. Both are read.
const NEEDS_ADMIN = /installing (?:OpenBox|Catalyst)'s hooks for (.+?) needs an administrator:/;
const ASK_IT = /Ask IT for one of these: ([\s\S]+?)(?:\.\s*Nothing was changed\.?)?\s*$/;
const DECLINED = /the administrator step was declined, so (?:OpenBox|Catalyst)'s hooks were not (\w+) for (.+?)\. Nothing was changed/;

/** The CLI's message when installing Catalyst's hooks stops at the administrator step; null for any other error. */
export function hooksAdminErrorOf(message: string): HooksAdminError | null {
  const needs = NEEDS_ADMIN.exec(message);
  if (needs) {
    const ask = ASK_IT.exec(message);
    const options = ask ? ask[1]!.split(/,\s+or\s+/).map((o) => o.trim()).filter(Boolean).map(asSentence) : [];
    return { kind: "needs_admin", tools: needs[1]!.split(/,\s*/), options };
  }
  const declined = DECLINED.exec(message);
  return declined ? { kind: "declined", done: declined[1]!, tools: declined[2]!.split(/,\s*/) } : null;
}

/** A CLI clause as a sentence: capitalized, closed, with typographic apostrophes. */
const asSentence = (s: string) => `${s.charAt(0).toUpperCase()}${s.slice(1).replace(/(\w)'(\w)/g, "$1’$2")}${/[.!?]$/.test(s) ? "" : "."}`;

/** "Codex", "Claude Code and Codex", "Claude Code, Codex and Muse Code". */
function namesOf(tools: string[]): string {
  const names = tools.map(toolName);
  return names.length > 1 ? `${names.slice(0, -1).join(", ")} and ${names.at(-1)}` : (names[0] ?? "");
}

/** Text with its `command` spans set as code. */
function withCode(text: string): ReactNode[] {
  return text.split(/`([^`]+)`/).map((part, i) => (i % 2 === 1 ? <code key={i}>{part}</code> : part));
}

/**
 * Installing Catalyst's hooks needs an administrator this account cannot be, or the administrator
 * prompt was declined: said plainly, with what IT can do, and that nothing changed. Announced like
 * any error, but not tinted as one.
 */
export function HooksAdminNote({ error }: { error: HooksAdminError }) {
  const { device } = useApp().platform.strings;
  const names = namesOf(error.tools);
  return (
    <div role="alert">
      {error.kind === "needs_admin" ? (
        <Callout tone="warn" icon="lock" title="Setting up Catalyst needs an administrator">
          <p>
            Catalyst puts its checks for {names} where only an administrator can change them, so agents can’t switch them off.
            This account isn’t an administrator. Nothing was changed.
          </p>
          {error.options.length > 0 && (
            <>
              <p>Ask whoever manages this {device} for one of these:</p>
              <ul>
                {error.options.map((option) => <li key={option}>{withCode(option)}</li>)}
              </ul>
            </>
          )}
        </Callout>
      ) : (
        <Callout icon="lock" title="The administrator step was declined">
          <p>
            Catalyst’s checks weren’t {error.done} for {names}. Nothing was changed.
            You can try again any time.
          </p>
        </Callout>
      )}
    </div>
  );
}

/** A step's state as the step list draws it: the mark and its tinted disc. */
function stepState(status: string): { tone: string; mark: ReactNode } {
  if (status === "done" || status === "ok" || status === "applied") return { tone: "bg-tint-success text-tint-success-foreground", mark: <Icon name="check" size={12} /> };
  if (status === "needs_admin") return { tone: "bg-tint-warning text-tint-warning-foreground", mark: "!" };
  if (status === "needs_user") return { tone: "bg-tint-brand text-tint-brand-foreground", mark: "i" };
  if (status === "skipped" || status === "skip") return { tone: "bg-secondary text-muted-foreground", mark: "–" };
  if (status === "failed" || status === "error") return { tone: "bg-tint-error text-tint-error-icon", mark: <Icon name="close" size={12} /> };
  if (status === "running" || status === "started") return { tone: "text-primary", mark: <Spinner /> };
  return { tone: "border border-dashed border-input", mark: "" };
}

/** Step names the CLI writes as identifiers, in the words its other steps use ("hooks", "system PAC"). */
const STEP_NAMES: Record<string, string> = { managed_hooks: "administrator-owned hooks" };

/** The steps a CLI run streams, each with its status mark. The status is also `data-status`. */
export function StepList({ events }: { events: EventLine[] }) {
  const steps = events.filter((e) => e.event === "step");
  if (steps.length === 0) return null;
  return (
    <ul className="flex flex-col gap-2 border-t pt-3 text-sm" aria-label="Progress">
      {steps.map((s, i) => {
        const status = String(s.status);
        const st = stepState(status);
        return (
          <li key={i} data-status={status} className="flex items-center gap-2">
            <span className={cn("grid size-5 flex-none place-items-center rounded-full text-xs leading-none font-bold", st.tone)} title={status}>
              {st.mark}
            </span>
            <span>{STEP_NAMES[String(s.name)] ?? String(s.name)}</span>
            {typeof s.detail === "string" && s.detail !== "" && <span className="text-muted-foreground"> {s.detail}</span>}
          </li>
        );
      })}
    </ul>
  );
}

/** The first needs_admin step of a run that names a plan. */
function adminStepOf(events: EventLine[]): EventLine | undefined {
  return events.find((e) => e.event === "step" && e.status === "needs_admin" && typeof e.plan === "string" && e.plan !== "");
}

/** The admin plan a run asks for: the `plan` of a needs_admin step. */
export function adminPlanOf(events: EventLine[]): string | null {
  const step = adminStepOf(events);
  return step ? String(step.plan) : null;
}

/** What an administrator step changes: Catalyst's hooks in administrator-owned settings, or the
 *  system proxy and certificate trust. */
export type AdminPurpose = "hooks" | "system";

/** What the plan adminPlanOf returns changes: the `managed_hooks` step's is the hooks. */
export function adminPurposeOf(events: EventLine[]): AdminPurpose {
  return adminStepOf(events)?.name === "managed_hooks" ? "hooks" : "system";
}

/** A result without streamed steps may still name its plan in follow_up. */
export function planFromResult(body: Record<string, unknown>): string | null {
  const list = Array.isArray(body.follow_up) ? (body.follow_up as Record<string, unknown>[]) : [];
  const admin = list.find((f) => f.kind === "admin" && typeof f.plan === "string");
  return admin ? String(admin.plan) : null;
}

/** The terminal commands a needs_admin step offers for doing the change by hand. */
export function adminManualOf(events: EventLine[]): string[] {
  for (const e of events) {
    if (e.event === "step" && e.status === "needs_admin" && Array.isArray(e.manual)) {
      return e.manual.filter((c): c is string => typeof c === "string" && c !== "");
    }
  }
  return [];
}

/** osascript's answer when the developer closes the password prompt. */
function isCancelled(message: string): boolean {
  return /\(-128\)|User cancell?ed/i.test(message);
}

/**
 * Ask once, run the administrator step through the signed in-app CLI, then
 * confirm it unprivileged. Whether this build can run the step at all is
 * known before the dialog opens, so it never offers a Continue that fails;
 * when it cannot, or the developer closes the password prompt, the CLI's own
 * terminal commands and a "Check again" finish the same plan.
 */
export function useAdminFlow(onDone: () => void, onCancel?: () => void) {
  const { platform } = useApp();
  const cli = useCli();
  const [plan, setPlan] = useState<string | null>(null);
  const [manual, setManual] = useState<string[]>([]);
  const [purpose, setPurpose] = useState<AdminPurpose>("system");
  const [readiness, setReadiness] = useState<AdminReadiness | null>(null);

  useEffect(() => {
    let live = true;
    platform
      .adminReadiness()
      .then((r) => live && setReadiness(r))
      .catch((e: unknown) => live && setReadiness({ ready: false, reason: e instanceof Error ? e.message : String(e) }));
    return () => {
      live = false;
    };
  }, [platform]);

  function request(next: string, commands: string[] = [], what: AdminPurpose = "system") {
    cli.setError(null);
    setManual(commands);
    setPurpose(what);
    setPlan(next);
  }

  function close() {
    setPlan(null);
    onCancel?.();
  }

  async function finalize() {
    if (!plan) return;
    const fin = await cli.run(["admin-finalize", "--plan", plan]);
    if (fin && fin.kind === "result" && fin.ok) {
      setPlan(null);
      onDone();
    } else if (fin && fin.kind === "result") {
      cli.setError(purpose === "hooks" ? platform.strings.hooksAdmin.stillPending : platform.strings.adminStillPending);
    }
  }

  async function approve() {
    if (!plan || !readiness?.ready) return;
    const applied = await cli.consume(platform.runAdmin(plan));
    if (!applied) return;
    if (applied.kind === "error") {
      if (isCancelled(applied.message)) cli.setError(platform.strings.adminCancelled);
      return;
    }
    await finalize();
  }

  return {
    plan,
    manual,
    purpose,
    readiness,
    request,
    approve,
    checkAgain: finalize,
    cancel: close,
    busy: cli.busy,
    error: cli.error,
    events: cli.events,
  };
}

/** Terminal commands with a copy button, closed under a technical fix until asked for. */
function ManualCommands({ intro, commands }: { intro: string; commands: string[] }) {
  const [copied, setCopied] = useState(false);
  if (commands.length === 0) return null;
  const text = commands.join("\n");
  return (
    <Disclosure summary="Technical fix (for advanced users)" contentClassName="flex flex-col items-start gap-2">
      <p className="text-xs text-muted-foreground">{intro}</p>
      <pre className="w-full overflow-auto rounded-md bg-snippet p-3 font-mono text-xs whitespace-pre-wrap text-snippet-foreground">{text}</pre>
      <Button
        variant="tertiary" size="sm"
        onClick={() =>
          void navigator.clipboard
            ?.writeText(text)
            .then(() => setCopied(true))
            .catch(() => setCopied(false))
        }
      >
        {copied ? "Copied" : "Copy commands"}
      </Button>
    </Disclosure>
  );
}

/** A centred dialog over the window. The screen that opens it owns closing it: a click outside does
 *  nothing, as an unanswered question must not vanish, and Escape closes it only through `onClose`,
 *  which only dialogs that ask nothing pass. With a `title` the heading is
 *  shown (and names the dialog, so pass the same text as `label`); without one `label` names it
 *  unseen. `actions` render as the footer row, in the order given: primary last.
 *  `scrollBody` keeps the header and actions visible while long content scrolls. */
export function Modal({ label, title, icon, tone, wide, scrollBody, actions, onClose, children }: { label: string; title?: ReactNode; icon?: IconName; tone?: "danger"; wide?: boolean; scrollBody?: boolean; actions?: ReactNode; /** Given, Escape closes the dialog through it; a click outside still does nothing. */ onClose?: () => void; children: ReactNode }) {
  // Read while rendering, before the dialog moves focus inside itself.
  const [opener] = useState(() => (document.activeElement instanceof HTMLElement ? document.activeElement : null));
  /** Radix returns focus only to its own trigger, which no dialog here has. A menu item that opened
   *  this is gone by now, so the page's title takes its place. */
  const returnFocus = (event: Event) => {
    event.preventDefault();
    if (document.activeElement && document.activeElement !== document.body) return;
    const back = opener?.isConnected && opener !== document.body ? opener : document.querySelector<HTMLElement>("h1[tabindex]");
    back?.focus({ preventScroll: true });
  };
  return (
    <Dialog open onOpenChange={() => undefined}>
      <DialogContent
        showCloseButton={false}
        onEscapeKeyDown={(event) => { event.preventDefault(); onClose?.(); }}
        onCloseAutoFocus={returnFocus}
        aria-modal="true"
        aria-describedby={undefined}
        className={cn(
          "max-h-11/12 rounded-2xl p-6 shadow-xl",
          scrollBody ? "flex flex-col overflow-hidden" : "overflow-y-auto",
          wide ? "sm:max-w-160" : "sm:max-w-120",
        )}
      >
        {icon || title ? (
          <DialogHeader className={cn("gap-4", scrollBody && "shrink-0")}>
            {icon && <IconTile icon={icon} tone={tone === "danger" ? "danger" : "brand"} />}
            <DialogTitle className={title ? "font-heading text-lg font-semibold text-foreground" : "sr-only"}>{title ?? label}</DialogTitle>
          </DialogHeader>
        ) : (
          <DialogTitle className="sr-only">{label}</DialogTitle>
        )}
        {scrollBody ? <div className="-mx-1 min-h-0 min-w-0 overflow-y-auto px-1">{children}</div> : children}
        {actions && <DialogFooter className={cn("mt-1", scrollBody && "shrink-0")}>{actions}</DialogFooter>}
      </DialogContent>
    </Dialog>
  );
}

/** A question the user must answer before something happens, for actions that delete, remove or
 *  stop: an alert dialog, so assistive tech announces it as one. It opens on Cancel, the safe answer,
 *  and the confirming action comes last. Like Modal, the screen that opens it owns closing it: the
 *  answers report through onConfirm and onCancel, and Escape or a click outside does nothing.
 *  `children` is the body, which also describes the dialog; `busy` disables both answers. */
export function ConfirmDialog({ title, icon, confirmLabel, cancelLabel = "Cancel", destructive, busy, onConfirm, onCancel, children }: { title: string; icon?: IconName; confirmLabel: string; cancelLabel?: string; destructive?: boolean; busy?: boolean; onConfirm: () => void; onCancel: () => void; children?: ReactNode }) {
  return (
    <AlertDialog open onOpenChange={() => undefined}>
      <AlertDialogContent
        aria-modal="true"
        {...(children ? {} : { "aria-describedby": undefined })}
        className="max-h-11/12 overflow-y-auto rounded-2xl p-6 shadow-xl sm:max-w-120"
        onEscapeKeyDown={(event) => event.preventDefault()}
      >
        <AlertDialogHeader className="place-items-start gap-4 text-left">
          {icon && <IconTile icon={icon} tone={destructive ? "danger" : "brand"} />}
          <AlertDialogTitle className="font-heading text-lg font-semibold text-foreground">{title}</AlertDialogTitle>
        </AlertDialogHeader>
        {children && (
          <AlertDialogDescription asChild>
            <div className="flex flex-col gap-4 text-sm text-secondary-foreground">{children}</div>
          </AlertDialogDescription>
        )}
        <AlertDialogFooter className="mt-1">
          <AlertDialogCancel onClick={onCancel} disabled={busy}>{cancelLabel}</AlertDialogCancel>
          <AlertDialogAction variant={destructive ? "destructive" : "default"} onClick={onConfirm} disabled={busy}>
            {confirmLabel}
          </AlertDialogAction>
        </AlertDialogFooter>
      </AlertDialogContent>
    </AlertDialog>
  );
}

/**
 * A panel that slides in from the right edge of the window. A modal drawer traps focus, starts on
 * Close, closes on Escape and hands focus back to whatever opened it. A non-modal drawer leaves
 * focus where it is and closes on Close or a click outside it. That click is swallowed: the
 * drawer's own backdrop takes it, so it closes the drawer and never reaches the control underneath
 * (closing on Radix's outside pointerdown instead would let the click that follows land on the page).
 */
export function Drawer({ label, onClose, head, foot, wide, modal = false, children }: { label: string; onClose: () => void; head: ReactNode; foot?: ReactNode; wide?: boolean; modal?: boolean; children: ReactNode }) {
  // Read while rendering, before the dialog moves focus inside itself.
  const [opener] = useState(() => (modal && document.activeElement instanceof HTMLElement ? document.activeElement : null));
  const close = useRef<HTMLButtonElement>(null);
  // Synchronous on unmount: Radix's own return-focus waits a task and only knows a Radix trigger.
  // StrictMode-safe: its replayed cleanup runs in the commit that mounts the drawer, before the
  // portalled content exists and takes focus, so it focuses the opener that still has focus.
  // kit.test.tsx ("Drawer under StrictMode") holds this.
  useEffect(() => () => {
    if (opener?.isConnected) opener.focus();
  }, [opener]);

  return (
    <>
      {!modal && createPortal(
        // Below the sheet (z-50), above the page. Not focusable and hidden from assistive tech: a pointer
        // target only, the Close button is the accessible way out. preventDefault on pointerdown keeps
        // focus and text selection where they are, as a non-modal drawer must.
        <div
          data-slot="drawer-backdrop"
          aria-hidden="true"
          className="fixed inset-0 z-49 bg-scrim animate-in fade-in-0 motion-reduce:animate-none"
          onPointerDown={(event) => event.preventDefault()}
          onMouseDown={(event) => event.preventDefault()}
          onClick={onClose}
        />,
        document.body,
      )}
      <Sheet open modal={modal} onOpenChange={(open) => { if (!open) onClose(); }}>
        <SheetContent
          side="right"
          showCloseButton={false}
          aria-modal={modal || undefined}
          aria-describedby={undefined}
          className={cn("w-full gap-0 motion-reduce:data-[state=closed]:animate-none motion-reduce:data-[state=open]:animate-none", wide ? "sm:max-w-140" : "sm:max-w-96")}
          onOpenAutoFocus={(event) => {
            event.preventDefault();
            // While a tour shows the drawer, focus stays on the tour's Next: with nothing focused in here, the
            // modal's focus trap has nothing to pull focus back to, so Enter and Space still move the tour on.
            if (modal && !tourRunning()) close.current?.focus();
          }}
          onCloseAutoFocus={(event) => event.preventDefault()}
          // Non-modal, as before: Escape and focus moving elsewhere leave it open.
          onEscapeKeyDown={modal ? undefined : (event) => event.preventDefault()}
          onFocusOutside={modal ? undefined : (event) => event.preventDefault()}
          // Non-modal: only the backdrop's click closes it, so the press is not also delivered underneath.
          onPointerDownOutside={modal ? undefined : (event) => event.preventDefault()}
          // A tour's popover over the drawer is not outside it: Next must not close what the step shows.
          onInteractOutside={(event) => {
            if (onTourPopover(event.target)) event.preventDefault();
          }}
        >
          <SheetHeader className="flex-row items-start gap-3 border-b px-6 py-4">
            <SheetTitle className="sr-only">{label}</SheetTitle>
            <div className="min-w-0 flex-1">{head}</div>
            <SheetClose asChild>
              <ShadButton ref={close} variant="ghost" size="icon-sm" aria-label="Close" data-tour="drawer-close">
                <Icon name="close" />
              </ShadButton>
            </SheetClose>
          </SheetHeader>
          <div className="flex-1 overflow-auto px-6 py-4">{children}</div>
          {foot && <SheetFooter className="mt-0 flex-row items-center gap-3 border-t px-6 py-4">{foot}</SheetFooter>}
        </SheetContent>
      </Sheet>
    </>
  );
}

export function AdminCard({ flow, uninstall = false }: { flow: ReturnType<typeof useAdminFlow>; uninstall?: boolean }) {
  const { platform } = useApp();
  if (!flow.plan) return null;
  const s = platform.strings;
  const unavailable = flow.readiness !== null && !flow.readiness.ready;
  // The terminal route is offered when the app cannot do it, or after the app's own attempt did not finish.
  const showManual = unavailable || flow.error !== null;
  const title = unavailable ? s.adminUnavailableTitle : s.adminTitle;
  // Said for what this plan changes: Catalyst's hooks, or the system proxy and certificate trust.
  const hooks = flow.purpose === "hooks";
  const removal = uninstall && !hooks ? s.uninstallAdmin : undefined;
  const copy = hooks ? s.hooksAdmin : removal ?? { explain: s.adminExplain, unavailable: s.adminUnavailable };
  const explain = unavailable ? copy.unavailable : copy.explain;
  // Older CLIs included a shell comment. A full terminal uninstall also
  // removes the plan, so it cannot be followed by admin-finalize.
  const retry = removal && flow.manual.length === 1 && /^openbox uninstall(?:\s+#.*)?$/.test(flow.manual[0] ?? "");
  return (
    <Modal
      label={title}
      title={title}
      icon="lock"
      actions={
        <>
          <Button variant="secondary" onClick={flow.cancel} disabled={flow.busy}>
            {unavailable ? "Close" : "Not now"}
          </Button>
          {showManual && !retry && flow.manual.length > 0 && (
            <Button variant="secondary" onClick={() => void flow.checkAgain()} disabled={flow.busy}>
              Check again
            </Button>
          )}
          {!unavailable && (
            <Button variant="primary" onClick={() => void flow.approve()} disabled={flow.busy || flow.readiness === null}>
              {s.adminApprove}
            </Button>
          )}
        </>
      }
    >
      <p className="text-sm text-muted-foreground">{explain}</p>
      {unavailable && flow.readiness?.reason && <p className="text-xs text-muted-foreground">{flow.readiness.reason}</p>}
      <StepList events={flow.events} />
      <ErrorNote message={flow.error} />
      {showManual && <ManualCommands intro={retry ? removal.retryIntro : s.adminManualIntro} commands={retry ? ["openbox uninstall"] : flow.manual} />}
    </Modal>
  );
}

/** A CLI-suggested command (`openbox init --json --provider x`) as runner arguments. */
export function cliArgsOf(argv: string[]): string[] {
  const rest = argv[0] === "openbox" ? argv.slice(1) : argv;
  return rest.filter((a) => a !== "--json");
}

/** What a screen shows when there is nothing in it yet, and why. */
export function EmptyState({ title, children }: { title: string; children?: ReactNode }) {
  return (
    <Empty className="flex-none gap-1 p-8 md:p-8">
      <EmptyHeader className="max-w-none gap-1">
        <EmptyTitle className="text-base text-secondary-foreground">{title}</EmptyTitle>
        {children && <EmptyDescription>{children}</EmptyDescription>}
      </EmptyHeader>
    </Empty>
  );
}

/** A bordered card with an optional header row. With a label it is a named region. Children are
 *  rendered as given, so a screen lays out its own body (CardBody from ./layout for padded content).
 *  It has no outer margin; the parent spaces cards. A className styles the card itself (e.g.
 *  `@container`). The header pads top and bottom alike; without a sub it reserves no second row. */
export function Card(props: { title?: ReactNode; sub?: ReactNode; right?: ReactNode; label?: string; className?: string; children?: ReactNode; /** The product tour's name for it (`data-tour`). */ tour?: string }) {
  return (
    <ShadCard role={props.label ? "region" : undefined} aria-label={props.label} data-tour={props.tour} className={cn("gap-0 overflow-hidden py-0", props.className)}>
      {(props.title || props.right) && (
        // Stock pads a ruled header's bottom by 24px ([.border-b]:pb-6) and keeps an empty
        // description row: the first is reset to the card inset, the second collapses without a sub.
        <CardHeader className={cn("items-center gap-1 border-b px-6 py-4 last:border-b-0 [.border-b]:pb-4", !props.sub && "gap-y-0")}>
          {props.title && (
            <CardTitle>
              <h3 className="font-heading text-base font-semibold">{props.title}</h3>
            </CardTitle>
          )}
          {props.sub && <CardDescription>{props.sub}</CardDescription>}
          {props.right && <CardAction className="self-center">{props.right}</CardAction>}
        </CardHeader>
      )}
      {props.children}
    </ShadCard>
  );
}

export type Tone = "gray" | "brand" | "ok" | "warn" | "err";

const BADGE_TONE: Record<Tone, string> = {
  gray: "border-badge-neutral-border bg-badge-neutral-bg text-badge-neutral-fg",
  brand: "border-badge-brand-border bg-badge-brand-bg text-badge-brand-fg",
  ok: "border-badge-success-border bg-badge-success-bg text-badge-success-fg",
  warn: "border-badge-warning-border bg-badge-warning-bg text-badge-warning-fg",
  err: "border-badge-error-border bg-badge-error-bg text-badge-error-fg",
};

export function Badge({ tone = "gray", dot, children }: { tone?: Tone; dot?: boolean; children: ReactNode }) {
  return (
    <ShadBadge variant="outline" className={BADGE_TONE[tone]}>
      {dot && <span className="size-1.5 rounded-full bg-current" aria-hidden="true" />}
      {children}
    </ShadBadge>
  );
}

const VERDICTS = new Set(["ALLOW", "CONSTRAIN", "REQUIRE_APPROVAL", "BLOCK", "HALT", "WATCH"]);

export function isVerdict(s: string | undefined): boolean {
  return s !== undefined && VERDICTS.has(s.toUpperCase());
}

/** The one place verdict colours are used: the design system's five verdicts, with the word shown. */
const VERDICT_COLOUR: Record<string, string> = {
  ALLOW: "bg-verdict-allow-bg text-verdict-allow",
  CONSTRAIN: "bg-verdict-constrain-bg text-verdict-constrain",
  REQUIRE_APPROVAL: "bg-verdict-require-approval-bg text-verdict-require-approval",
  BLOCK: "bg-verdict-block-bg text-verdict-block",
  HALT: "bg-verdict-halt-bg text-verdict-halt",
};

/** What each verdict did, in plain words. */
const VERDICT_WORD: Record<string, string> = {
  ALLOW: "Allowed",
  CONSTRAIN: "Limited",
  REQUIRE_APPROVAL: "Waiting for you",
  BLOCK: "Blocked",
  HALT: "Stopped",
  WATCH: "Warned",
};

/** A verdict tag in the design system's verdict colours. WATCH has no verdict colour, so it reads
 *  as a neutral "Warned" tag. */
export function Verdict({ verdict }: { verdict: string }) {
  const v = verdict.toUpperCase();
  const colour = VERDICT_COLOUR[v];
  return (
    <ShadBadge variant="outline" className={colour ? cn("border-transparent", colour) : BADGE_TONE.gray}>
      {VERDICT_WORD[v] ?? humanize(verdict.toLowerCase())}
    </ShadBadge>
  );
}

/** A headline figure with its label: a card of its own, or `inline` inside another card (no border,
 *  the smaller display size). A `caption` says in visible text what the figure means when that is not
 *  plain, beside it on its baseline so the figure stays level with its neighbours'. */
export function Metric({ label, value, caption, variant = "card" }: { label: string; value: ReactNode; caption?: string; variant?: "card" | "inline" }) {
  const figure = <b className={cn("font-heading font-semibold text-foreground", variant === "inline" ? "text-2xl" : "text-4xl")}>{value}</b>;
  const shown = caption ? <div className="flex flex-wrap items-baseline gap-x-2">{figure}<span className="text-sm text-muted-foreground">{caption}</span></div> : figure;
  if (variant === "inline") {
    return (
      <div className="flex flex-col gap-2">
        <span className="text-sm text-muted-foreground">{label}</span>
        {shown}
      </div>
    );
  }
  return (
    <ShadCard className="justify-between gap-2 p-6">
      <span className="text-sm text-muted-foreground">{label}</span>
      {shown}
    </ShadCard>
  );
}

const TILE = {
  brand: "bg-tint-brand text-tint-brand-foreground",
  success: "border-transparent bg-tint-success text-tint-success-foreground",
  warning: "border-transparent bg-tint-warning text-tint-warning-foreground",
  danger: "border-transparent bg-tint-error text-tint-error-icon",
} as const;

/** The tinted square that heads a first-run step, a dialog or a setting: an icon, or a short mark.
 *  Decorative: the heading beside it carries the meaning. */
export function IconTile({ icon, tone = "brand", children }: { icon?: IconName; tone?: keyof typeof TILE; children?: ReactNode }) {
  return (
    <span aria-hidden="true" className={cn("flex size-10 flex-none items-center justify-center rounded-lg border font-bold", TILE[tone])}>
      {icon ? <Icon name={icon} /> : children}
    </span>
  );
}

/**
 * A first-run step's title and lead, with an optional IconTile above. Inside the setup frame the
 * title takes the display size; elsewhere (the account sign-in in Settings) the page title size.
 */
export function StepIntro({ icon, title, children }: { icon?: ReactNode; title: ReactNode; children?: ReactNode }) {
  return (
    <div className="flex flex-col gap-4">
      {icon}
      <div className="flex flex-col gap-2">
        <h2 className="font-heading text-2xl font-semibold text-foreground in-data-[slot=onboarding]:text-3xl">{title}</h2>
        {children && <p className="max-w-lg text-base text-muted-foreground">{children}</p>}
      </div>
    </div>
  );
}

/** A panel's load error with its retry, side by side. Where several panels can fail on one screen,
 *  `retryLabel` names what the button retries ("Retry activity"). */
export function PanelError({ message, title, onRetry, retryLabel = "Try again" }: { message: string | null; title?: string; onRetry: () => void; retryLabel?: string }) {
  if (!message) return null;
  return (
    <div className="flex items-center gap-3 *:data-[slot=alert]:flex-1">
      <ErrorNote message={message} title={title} />
      <Button variant="secondary" size="sm" onClick={onRetry}>{retryLabel}</Button>
    </div>
  );
}

/** The window a review panel reads, its local snapshot time, and a refresh. */
export function ScopeBar({ title, snapshot, onRefresh }: { title: ReactNode; snapshot: string; onRefresh: () => void }) {
  return (
    <div className="flex items-center justify-between gap-4 border-b py-4">
      <div className="flex flex-col gap-0.5">
        <b className="text-sm font-semibold text-foreground">{title}</b>
        <span className="text-xs text-muted-foreground">Local snapshot <time dateTime={snapshot}>{when(snapshot)}</time></span>
      </div>
      <Button variant="secondary" size="sm" onClick={onRefresh}>Refresh</Button>
    </div>
  );
}

export type TabsProps<K extends string> = {
  tabs: [K, string][];
  upcoming?: ReadonlySet<K>;
  current: K;
  onChange: (k: K) => void;
  label: string;
  idPrefix?: string;
  variant?: "underline" | "pills";
  /** Classes for the tab list, e.g. the page gutter (the window Toolbar's views do that). */
  className?: string;
  /** The product tour's name for the tab list (`data-tour`); each tab is `${tour}-${key}`. */
  tour?: string;
};

/** The current underline tab: a brand underline (3:1 is enough for a non-text mark) under a
 *  primary-text label; brand-600 text is 3.39:1 on white, below 4.5:1 for small text. Written on the same variant stack as
 *  stock's line-variant rules, light and dark, so no stock rule outranks them in either theme. */
const UNDERLINE_ACTIVE = [
  "group-data-[variant=line]/tabs-list:data-[state=active]:text-foreground",
  "dark:group-data-[variant=line]/tabs-list:data-[state=active]:text-foreground",
  "group-data-[variant=line]/tabs-list:data-[state=active]:after:bg-primary",
  "dark:group-data-[variant=line]/tabs-list:data-[state=active]:after:bg-primary",
  // Stock draws the current tab in the foreground colour in dark mode; these replace those rules.
  "data-[state=active]:text-foreground dark:data-[state=active]:text-foreground",
].join(" ");

/** Events that end a press on a tab, wherever the pointer is when it happens. */
const PRESS_END = ["pointerup", "pointercancel", "mouseup"] as const;

/** A row of tabs; each tab is a button the screen switches on. Page tabs underline the current
 *  one; "pills" draws them as a segmented switch for a view toggle inside the content. A click
 *  reports its tab once, the current one included; the arrow, Home and End keys select as they move.
 *  With an idPrefix every tab is `${idPrefix}-tab-${k}` and controls `${idPrefix}-panel-${k}`. */
export function Tabs<K extends string>({ tabs, upcoming, current, onChange, label, idPrefix, variant = "underline", className, tour }: TabsProps<K>) {
  // Radix selects on mousedown and on focus. While a press is down those are left to the click, so
  // one click reports once; keyboard moves still select through Radix. A press starts on pointerdown
  // or mousedown (touch sends its mousedown after pointerup) and ends wherever it is released or
  // cancelled, so a right-click or a press dragged off a tab cannot leave it set and swallow the
  // next keyboard selection.
  const pressing = useRef(false);
  // Enter and Space: Radix selects in its keydown handler, then the button's own click reports the
  // same choice. The click is the one kept; the flag only spans the keydown dispatch.
  const keying = useRef(false);
  const release = useRef<(() => void) | null>(null);
  useEffect(() => () => release.current?.(), []);
  // In a strip narrower than its tabs, the current one is scrolled into view, so the selection is
  // never hidden past the edge. Only the strip scrolls sideways; the page itself never moves.
  const list = useRef<HTMLDivElement>(null);
  useEffect(() => {
    const strip = list.current?.parentElement;
    const tab = list.current?.querySelector<HTMLElement>('[data-state="active"]');
    if (!strip || !tab || strip.scrollWidth <= strip.clientWidth) return;
    const s = strip.getBoundingClientRect();
    const t = tab.getBoundingClientRect();
    if (t.left < s.left) strip.scrollLeft -= s.left - t.left;
    else if (t.right > s.right) strip.scrollLeft += t.right - s.right;
  }, [current]);

  function press() {
    if (pressing.current) return;
    pressing.current = true;
    const end = () => {
      pressing.current = false;
      for (const type of PRESS_END) window.removeEventListener(type, end, true);
      release.current = null;
    };
    for (const type of PRESS_END) window.addEventListener(type, end, true);
    release.current = end;
  }

  return (
    <ShadTabs
      value={current}
      onValueChange={(next) => {
        const tab = tabs.find(([k]) => k === next);
        if (tab && !pressing.current && !keying.current) onChange(tab[0]);
      }}
      // Page tabs wider than the window scroll sideways inside their own strip, shaded at the edge
      // that has more tabs, instead of widening the page; the rule under them spans every tab.
      data-scroll-affordance={variant === "underline" ? "" : undefined}
      className={cn("flex-none", variant === "underline" && "max-w-full min-w-0 overflow-x-auto overflow-y-hidden [scrollbar-width:thin]")}
    >
      <TabsList ref={list} aria-label={label} data-tour={tour} variant={variant === "underline" ? "line" : "default"} className={cn(variant === "underline" && "w-max min-w-full justify-start gap-4 border-b", className)}>
        {tabs.map(([k, l]) => upcoming?.has(k) ? (
          <Upcoming key={k} label={l} side="bottom" className="h-full flex-none">
            <TabsTrigger value={k} id={idPrefix ? `${idPrefix}-tab-${k}` : undefined} aria-controls={undefined} disabled>{l}</TabsTrigger>
          </Upcoming>
        ) : (
          <TabsTrigger
            key={k}
            value={k}
            data-tour={tour ? `${tour}-${k}` : undefined}
            // Explicit even when undefined: no tab points at a Radix panel the screen never renders.
            id={idPrefix ? `${idPrefix}-tab-${k}` : undefined}
            aria-controls={idPrefix ? `${idPrefix}-panel-${k}` : undefined}
            className={cn(variant === "underline" && cn("flex-none", UNDERLINE_ACTIVE))}
            onPointerDown={press}
            onMouseDown={press}
            onKeyDown={(event) => {
              if (event.key !== "Enter" && event.key !== " ") return;
              keying.current = true;
              // Radix's handler runs right after this one, in the same dispatch.
              queueMicrotask(() => { keying.current = false; });
            }}
            onClick={() => onChange(k)}
          >
            {l}
          </TabsTrigger>
        ))}
      </TabsList>
    </ShadTabs>
  );
}

export function Toggle({ on, label, disabled, onChange }: { on: boolean; label: string; disabled?: boolean; onChange: (on: boolean) => void }) {
  return <Switch checked={on} onCheckedChange={onChange} aria-label={label} disabled={disabled} />;
}

/** A panel whose content is still loading: placeholder lines in the content's place, announced as
 *  a status with `label`. An inline wait (a button, one value) uses Spinner instead. */
export function Loading({ label, lines = 3, className }: { label: string; lines?: number; className?: string }) {
  return (
    <div role="status" data-slot="loading" className={cn("flex flex-col gap-3", className)}>
      <span className="sr-only">{label}</span>
      {Array.from({ length: lines }, (_, i) => <Skeleton key={i} aria-hidden="true" className="h-4 w-full last:w-2/3" />)}
    </div>
  );
}

/** A busy indicator. The screen around it owns the status text, so it is hidden from assistive tech. */
export function Spinner() {
  return <ShadSpinner role="presentation" aria-label={undefined} aria-hidden="true" className="motion-reduce:animate-none" />;
}

const TOOL_NAMES: Record<string, string> = { "claude-code": "Claude Code", codex: "Codex", muse: "Muse Code" };
const TOOL_ABBR: Record<string, string> = { "claude-code": "CC", codex: "CX", muse: "MC" };

/** A tool's product name for display; the CLI's provider id stays in arguments. */
export function toolName(provider: string): string {
  return TOOL_NAMES[provider] ?? provider;
}

/** "Claude Code", "Claude Code and Codex", "Claude Code, Codex and Muse Code". */
export const listNames = (names: string[]) => names.length < 2 ? names.join("") : `${names.slice(0, -1).join(", ")} and ${names.at(-1)}`;

/** The mode's name as the developer reads it; the CLI's mode id stays in arguments. */
export function modeName(mode: string | undefined): string {
  if (mode === "standalone") return "Personal";
  if (mode === "cloud") return "Organization";
  return "Not set up";
}

/** Each coding agent's own mark colour: the only place the tool colours are used. */
const TOOL_TILE: Record<string, string> = { "claude-code": "bg-tool-claude-code", codex: "bg-tool-codex", muse: "bg-tool-muse" };

/** The tile that stands for a coding agent: its official mark, or for an agent without one its
 *  initials on a coloured tile. Decorative: the text beside it, or a visually hidden name, names it. */
export function ToolLogo({ provider, small }: { provider: string; small?: boolean }) {
  const mark = agentMark(provider, small);
  if (mark) return mark;
  return (
    <span
      className={cn(
        "grid flex-none place-items-center font-mono text-xs font-bold text-tool-ink ring-1 ring-tool-edge ring-inset",
        TOOL_TILE[provider] ?? "bg-tool-other",
        small ? "size-7 rounded-sm" : "size-9 rounded-md",
      )}
      aria-hidden="true"
    >
      {TOOL_ABBR[provider] ?? provider.slice(0, 2).toUpperCase()}
    </span>
  );
}

/** "context-exfiltration" or "secret_in_tool_call" -> "Context exfiltration", "Secret in tool call". */
export function humanize(id: string): string {
  const words = id.replace(/[._\-/]+/g, " ").trim();
  return words.charAt(0).toUpperCase() + words.slice(1);
}

/** A CLI timestamp as local wall-clock time; anything unparseable is shown as given. */
export function clock(ts: string): string {
  const d = new Date(ts);
  if (Number.isNaN(d.getTime())) return ts;
  return d.toLocaleTimeString([], { hour: "2-digit", minute: "2-digit" });
}

/** A CLI timestamp as a short local date and time. */
export function when(ts: string): string {
  const d = new Date(ts);
  if (Number.isNaN(d.getTime())) return ts;
  if (d.toDateString() === new Date().toDateString()) return `Today ${clock(ts)}`;
  return `${d.toLocaleDateString([], { month: "short", day: "numeric" })} ${clock(ts)}`;
}
