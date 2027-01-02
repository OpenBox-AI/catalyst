import { useRef, useState } from "react";
import { STATUS_SUMMARY_ARGS, useApp, useDocument } from "../app-context";
import { isConfigGet, isStatus, type ConfigValue, type StatusDoc } from "../cli/types";
import { Button } from "../ui/controls";
import { Heading, KeyValue, Note, SettingRow, Stack } from "../ui/layout";
import { Badge, Card, ErrorNote, Modal, Spinner, toolName } from "../ui/parts";
import type { SignedInOrganization } from "./SignIn";
import { useProtectAgents } from "./Tools";

/** The sharing settings an agent's tab lists first, as Settings names them. */
export const SENT: [string, string, string?][] = [
  ["content_capture", "Send prompts and command text", "Passwords and keys that Catalyst recognizes are removed first. When off, only times and file names are sent, and your organization’s rules can’t check what a command or file says."],
  ["telemetry", "Send activity to OpenBox"],
  ["finops", "Send token usage"],
];

/**
 * What an organization receives whatever the settings say, as Data and privacy states it
 * (docs/data-and-privacy.md: Organization platform, What an enforced call sends, Account attribution).
 */
const ALWAYS_SENT = [
  "For every agent action: what kind it was, which file, and when — even with prompts and commands turned off.",
  "For each action your organization’s rules check: the agent, the action, the file and any connected tool.",
  "The email and organization ID of your Claude account, once per chat.",
];

/**
 * Agents still reporting Personal, or not registered, after linking: the organization's rules do not
 * apply to them yet. A tool without its own mode (an older CLI) is read by the machine's.
 */
export function notLinked(doc: StatusDoc, providers: string[]): string[] {
  return providers.filter((p) => {
    const tool = doc.tools.find((t) => t.provider === p);
    return !tool || !tool.governed || tool.needs_registration === true || (tool.mode ?? doc.mode) !== "cloud";
  });
}

const onOff = (v: unknown) => (v === true || v === "true" ? "On" : "Off");

/** One agent's sharing settings at the value in effect now, with who locked any it cannot change. */
function AgentSharing({ provider }: { provider: string }) {
  const values = useDocument(["config", "get", "--provider", provider], isConfigGet);
  const byKey = new Map((values.doc?.values ?? []).map((v): [string, ConfigValue] => [v.key, v]));
  const shown = SENT.filter(([key]) => byKey.has(key));
  return (
    <Stack gap="sm">
      <Heading level={4}>{toolName(provider)}</Heading>
      {values.error && <ErrorNote message={values.error} />}
      {!values.doc && !values.error && <Note>Reading settings…</Note>}
      {shown.length > 0 && (
        <KeyValue
          items={shown.map(([key, title]) => {
            const v = byKey.get(key)!;
            return {
              label: title,
              value: v.read_only ? <>{onOff(v.value)} · Locked by <span data-user-content>{v.reason ?? v.source}</span></> : onOff(v.value),
            };
          })}
        />
      )}
    </Stack>
  );
}

/**
 * Settings → Connect an Organization, once signed in: what connecting changes, before anything does.
 * The organization stays pending until every checked agent is set up and linked (`init --provider`,
 * then `auth --login`) and a fresh `status` shows each of them in Organization mode; only then does
 * `onConnected` report it. Back returns to the sign-in form; nothing has changed for the agents.
 */
export function OrganizationReview({ signedIn, onBack, onConnected }: { signedIn: SignedInOrganization; onBack: () => void; onConnected: (signedIn: SignedInOrganization, providers: string[]) => void }) {
  const { documents } = useApp();
  const linking = useRef<string[]>([]);
  const [verifying, setVerifying] = useState(false);
  const [problem, setProblem] = useState<string | null>(null);
  const agents = useProtectAgents({ standalone: false, link: true, onDone: () => void verify() });

  async function verify() {
    setVerifying(true);
    const doc = await documents.load(STATUS_SUMMARY_ARGS, isStatus);
    setVerifying(false);
    if (!doc) {
      setProblem("Linking finished, but Catalyst couldn’t confirm your agents’ status. Your organization’s rules may not apply yet.");
      return;
    }
    const left = notLinked(doc, linking.current);
    if (left.length > 0) {
      setProblem(`Linking finished, but ${left.map(toolName).join(", ")} still ${left.length === 1 ? "uses" : "use"} Personal mode. Your organization’s rules don’t apply to ${left.length === 1 ? "it" : "them"} yet.`);
      return;
    }
    onConnected(signedIn, linking.current);
  }

  function confirm() {
    setProblem(null);
    linking.current = agents.chosen;
    agents.start();
  }

  const busy = agents.busy || verifying;
  const name = signedIn.organization || "Self-hosted organization";
  return (
    <Modal
      label="Review organization"
      title="Review organization"
      wide
      scrollBody
      actions={
        <>
          <Button variant="secondary" onClick={onBack} disabled={busy}>
            Back
          </Button>
          <Button variant="primary" onClick={confirm} disabled={!agents.canContinue || verifying}>
            {busy && <Spinner />}
            Confirm
          </Button>
        </>
      }
    >
      <Stack>
        <Card title="Organization" label="Organization">
          <SettingRow
            className="items-center"
            title={<span data-user-content>{name}</span>}
            description="Pending until your agents are linked and your organization’s rules are confirmed. Nothing changes for your agents before you confirm."
            control={<Badge tone="warn">Pending</Badge>}
          />
          <div className="px-6 pb-4">
            <KeyValue
              items={[
                { label: "Dashboard address", value: <span data-user-content>{signedIn.backendUrl}</span>, mono: true },
                { label: "Data address", value: <span data-user-content>{signedIn.coreUrl}</span>, mono: true },
              ]}
            />
          </div>
        </Card>
        <Stack gap="sm">
          <Heading>Agents to link</Heading>
          <Note>Each ticked agent joins your organization. Its personal rules stop applying and your organization’s rules apply instead.</Note>
          {agents.picker}
        </Stack>
        <Card title="Required rules and reviewer" label="Required rules and reviewer">
          <SettingRow
            title="Not available until linked"
            description="Once your agents are linked, Catalyst gets your organization’s rules and who approves paused actions. You’ll see them on the Rules page."
          />
        </Card>
        <Card title="Your organization always receives" label="Your organization always receives">
          <ul className="list-disc space-y-1 py-4 pr-6 pl-10 text-sm text-foreground">
            {ALWAYS_SENT.map((line) => <li key={line}>{line}</li>)}
          </ul>
        </Card>
        {agents.chosen.length > 0 && (
          <Stack gap="sm">
            <Heading>Optional sharing</Heading>
            <Note>Your current settings. Once linked, your organization may lock some of them.</Note>
            {agents.chosen.map((p) => <AgentSharing key={p} provider={p} />)}
          </Stack>
        )}
        {verifying && <Note>Confirming your organization’s rules apply…</Note>}
        <ErrorNote message={problem} />
      </Stack>
    </Modal>
  );
}
