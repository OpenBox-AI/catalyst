import { useId, useState } from "react";
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from "@/components/ui/dialog";
import { Input } from "@/components/ui/input";
import { useApp } from "../app-context";
import { Callout } from "../ui/callout";
import { Button } from "../ui/controls";
import { Icon, type IconName } from "../ui/icons";
import { Note } from "../ui/layout";
import { Badge, ErrorNote, Modal } from "../ui/parts";

/** The address Contact the team opens: an email to OpenBox about the Team plan. */
export const CONTACT_TEAM_URL = "mailto:contact@openbox.ai?subject=Upgrade%20to%20the%20Team%20plan";

/** What the Team plan adds to Personal: each one is a feature the app documents for the Team plan. */
const TEAM_BENEFITS = (device: string): [IconName, string, string, string][] => [
  ["shieldCheck", "Team rules", "One set of rules for all your team’s projects, set by an administrator.", "They run alongside your personal rules. When the two disagree, the stricter one wins."],
  ["userCheck", "Team approvals", "Send approvals to a colleague who can decide.", "When an action needs a yes or no and you’re not the right person, a teammate answers it from their own Catalyst."],
  ["chartColumn", "Team costs", "Compare usage across your team’s agents and projects.", "See which agents and projects use the most, so budgets don’t surprise anyone."],
  ["eye", "Team presence", "See what colleagues are working on, so two agents don’t edit the same thing.", "Catalyst warns you before your agent touches files a teammate’s agent is changing."],
  ["key", "Team Vault", "Request a shared account without passing its password around.", "Your agent gets access for the task. Nobody copies the password into chat or a file."],
  ["dashboard", "One dashboard", "Your organization’s rules, approvals and history in one place.", `Administrators manage everything from the web. Each ${device} keeps working if it goes offline.`],
];

/**
 * Upgrade to the Team plan, from the sidebar, Settings › General › Your plan or a team suggestion. On
 * Personal it is two steps: what the Team plan adds and how to get it (Contact the team emails
 * OpenBox), then, from "Connect your organization", the organization's name and an optional server
 * address, which Connect hands to the caller's sign-in; that reviews before anything takes effect.
 * Nothing here changes a setting. Once connected (`connected`), it says so, with Disconnect (the
 * caller's switch to Personal, confirmed there) and Done.
 */
export default function UpgradeToOpenBox({ onClose, onConnect, connected, onDisconnect, disconnectNote }: {
  onClose: () => void;
  /** The organization's name, and the server address when the organization hosts OpenBox itself. */
  onConnect: (organization: string, server?: string) => void;
  /** Set once this device is in Organization mode: the organization's name, when known. */
  connected?: { name: string | null };
  onDisconnect?: () => void;
  /** Why Disconnect can't be offered here (managed settings or the shell profile set the mode). */
  disconnectNote?: string | null;
}) {
  const { platform } = useApp();
  const device = platform.strings.device;
  const nameId = useId();
  const serverId = useId();
  const [step, setStep] = useState<"intro" | "connect">("intro");
  const [organization, setOrganization] = useState("");
  const [server, setServer] = useState("");
  const [missingName, setMissingName] = useState(false);
  const [openError, setOpenError] = useState<string | null>(null);
  const name = organization.trim();

  if (connected) {
    return (
      <Modal
        label="Your Team plan"
        title="Your Team plan"
        onClose={onClose}
        actions={
          <>
            {onDisconnect && !disconnectNote && <Button variant="secondary" onClick={onDisconnect}>Disconnect</Button>}
            <Button variant="primary" onClick={onClose} autoFocus>Done</Button>
          </>
        }
      >
        <Callout tone="brand" icon="check" title={connected.name ? <>Connected to <span data-user-content>{connected.name}</span>.</> : "Connected to your organization."}>
          Your organization&rsquo;s rules now apply.
        </Callout>
        {disconnectNote && <Note>{disconnectNote}</Note>}
      </Modal>
    );
  }

  const connect = () => {
    if (name === "") {
      setMissingName(true);
      return;
    }
    const address = server.trim();
    onConnect(name, address === "" ? undefined : address);
  };
  const contact = () => {
    setOpenError(null);
    platform.openUrl(CONTACT_TEAM_URL).catch(() => setOpenError("Catalyst couldn’t open your email app. Write to contact@openbox.ai."));
  };

  return (
    <Dialog open onOpenChange={() => undefined}>
      <DialogContent
        showCloseButton={false}
        onEscapeKeyDown={(event) => { event.preventDefault(); onClose(); }}
        aria-modal="true"
        className="max-h-11/12 w-245 gap-4 overflow-y-auto rounded-2xl px-7 py-6 shadow-xl sm:max-w-[calc(100%-2rem)]"
      >
        <DialogHeader className="gap-1">
          <DialogTitle className="font-heading text-xl font-semibold text-foreground">Upgrade to the Team plan</DialogTitle>
          <DialogDescription className="text-sm text-muted-foreground">
            Everything in Personal stays. Team adds shared rules, approvals and visibility across your organization.
          </DialogDescription>
        </DialogHeader>
        <div className="flex items-center gap-3 rounded-lg bg-secondary px-3.5 py-2.5">
          <div className="min-w-0 flex-1">
            <span className="text-sm font-semibold text-foreground">Personal</span>{" "}
            <span className="text-sm text-muted-foreground">· Security Check and personal rules, free. Your history stays on this {device}.</span>
          </div>
          <Badge>Current</Badge>
        </div>
        {step === "intro" ? (
          <section aria-label="What the Team plan adds" className="flex flex-col gap-4">
            <div>
              <h3 className="mb-2.5 text-sm font-semibold text-foreground">What Team adds</h3>
              <ul className="grid grid-cols-3 gap-2.5">
                {TEAM_BENEFITS(device).map(([icon, title, summary, more]) => (
                  <li key={title} className="flex gap-3 rounded-xl border bg-secondary/40 p-3.5">
                    <span aria-hidden className="flex size-9 flex-none items-center justify-center rounded-lg bg-tint-brand text-tint-brand-foreground">
                      <Icon name={icon} size={18} />
                    </span>
                    <div className="min-w-0">
                      <div className="text-sm font-semibold text-foreground">{title}</div>
                      <p className="mt-0.5 text-sm text-secondary-foreground">{summary}</p>
                      <p className="mt-1 text-xs text-muted-foreground">{more}</p>
                    </div>
                  </li>
                ))}
              </ul>
            </div>
            <div>
              <h3 className="mb-2.5 text-sm font-semibold text-foreground">How it works</h3>
              <ol className="flex gap-4">
                {([
                  ["Contact the team", "Email contact@openbox.ai. We set up your organization’s Team plan with you."],
                  [`Connect this ${device}`, `Sign in with your organization. Your team’s rules download to this ${device}.`],
                  ["Work as before", "Catalyst checks your agents the same way, with your team’s rules added."],
                ] as const).map(([title, text], i) => (
                  <li key={title} className="flex flex-1 gap-2.5">
                    <span aria-hidden className="flex size-5.5 flex-none items-center justify-center rounded-full border border-current text-xs font-semibold text-primary">{i + 1}</span>
                    <div>
                      <div className="text-sm font-semibold text-foreground">{title}</div>
                      <p className="mt-0.5 text-xs text-muted-foreground">{text}</p>
                    </div>
                  </li>
                ))}
              </ol>
            </div>
            <ErrorNote message={openError} />
          </section>
        ) : (
          <section aria-label="Connect your organization" className="flex flex-col gap-3.5 rounded-xl border p-4.5">
            <div>
              <h3 className="text-base font-semibold text-foreground">Already on the Team plan?</h3>
              <p className="mt-0.5 text-sm text-muted-foreground">Sign in with your organization. Leave the server address blank unless your organization hosts OpenBox itself.</p>
            </div>
            <div className="flex flex-col gap-1.5">
              <label htmlFor={nameId} className="text-sm font-semibold text-foreground">Organization name</label>
              <Input
                id={nameId}
                placeholder="acme.dev"
                value={organization}
                autoFocus
                autoComplete="organization"
                aria-invalid={missingName && name === "" ? true : undefined}
                onChange={(e) => { setOrganization(e.target.value); setMissingName(false); }}
                onKeyDown={(e) => { if (e.key === "Enter") connect(); }}
              />
              {missingName && name === "" && <p role="alert" className="text-xs text-tint-error-foreground">Enter your organization’s name to connect.</p>}
            </div>
            <div className="flex flex-col gap-1.5">
              <label htmlFor={serverId} className="text-sm font-semibold text-foreground">
                Server address <span className="font-normal text-muted-foreground">(optional)</span>
              </label>
              <Input
                id={serverId}
                placeholder="https://openbox.example.com"
                value={server}
                autoComplete="url"
                onChange={(e) => setServer(e.target.value)}
                onKeyDown={(e) => { if (e.key === "Enter") connect(); }}
              />
            </div>
          </section>
        )}
        <DialogFooter className="flex-row items-center justify-between gap-2 sm:justify-between">
          {step === "intro" ? (
            <p className="text-sm text-muted-foreground">
              Already on the Team plan?
              <Button variant="link" size="sm" className="ml-1 h-auto p-0 align-baseline" onClick={() => setStep("connect")}>Connect your organization</Button>
            </p>
          ) : <span />}
          <div className="flex gap-2">
            {step === "intro" ? (
              <>
                <Button variant="tertiary" onClick={onClose}>Stay on Personal</Button>
                <Button variant="primary" onClick={contact}>Contact the team</Button>
              </>
            ) : (
              <>
                <Button variant="tertiary" onClick={() => setStep("intro")}>Back</Button>
                <Button variant="primary" onClick={connect}>Connect</Button>
              </>
            )}
          </div>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}
