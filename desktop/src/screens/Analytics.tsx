import { Switch } from "@/components/ui/switch";
import { useCli } from "../app-context";
import { Callout } from "../ui/callout";
import { Button } from "../ui/controls";
import { Explain } from "../ui/explain";
import { ErrorNote } from "../ui/parts";
import { SettingsItem } from "./settings-rows";

const SHARE = "Share app analytics";
const ASK = "Share app analytics to help improve Catalyst?";
/** What is counted, who receives it and what is left out, shared by the question and the setting. */
const ANALYTICS_WHAT = "Catalyst uses Google Analytics to count which screens you use and whether setup works. It uses a random ID for this install, and never sends your code, prompts or file names. (Details: app opens, setup steps, tours, checked agents, chats, Security Checks, decisions, rule changes, cost views and feedback.)";
/** Setup's one line: sharing starts on, and where to turn it off. */
export const ANALYTICS_NOTICE = "Catalyst shares app analytics by default, never your code or prompts. To turn this off, go to Settings → Privacy → Share app analytics.";
export const analyticsDescription = `${ANALYTICS_WHAT} You can turn sharing off in Settings.`;
/** The setting's own description: what turning it off changes, in place of where to find it. */
const analyticsSetting = `${ANALYTICS_WHAT} Off: Catalyst stops sending usage data.`;

/**
 * Records the developer's answer with `openbox analytics enable|disable`, the one answer every
 * sender reads; onSaved runs once it is recorded.
 */
export function useAnalyticsAnswer(onSaved: () => void) {
  const cli = useCli();
  async function answer(share: boolean) {
    const out = await cli.run(["analytics", share ? "enable" : "disable"]);
    if (out && out.kind === "result" && out.ok) onSaved();
  }
  return { answer, busy: cli.busy, error: cli.error };
}

/** The question on Overview, asked once of a Mac set up before setup asked it. */
export function AnalyticsBanner({ onAnswered }: { onAnswered: () => void }) {
  const { answer, busy, error } = useAnalyticsAnswer(onAnswered);
  return (
    <Callout
      tone="brand"
      label={ASK}
      title={ASK}
      action={
        <div className="flex flex-none items-center gap-2">
          <Button variant="secondary" size="sm" onClick={() => void answer(false)} disabled={busy}>
            Not now
          </Button>
          <Button variant="primary" size="sm" onClick={() => void answer(true)} disabled={busy}>
            Share
          </Button>
        </div>
      }
    >
      {analyticsDescription}
      {error && <ErrorNote message={error} />}
    </Callout>
  );
}

/** Settings → Privacy → Share app analytics: the same answer, changed at any time. Settings holds
 *  the change for its save bar and records it on Save; `consent` is the saved answer, absent from a CLI
 *  that does not know the question, which leaves the switch disabled. What is counted is one click away. */
export default function AnalyticsSettings({ consent, checked, disabled, onChange }: { consent?: string; checked: boolean; disabled: boolean; onChange: (share: boolean) => void }) {
  return (
    <SettingsItem
      title={SHARE}
      description="Send optional usage statistics to help improve Catalyst."
      control={<Switch checked={checked} aria-label={SHARE} disabled={disabled || consent === undefined} onCheckedChange={onChange} />}
    >
      <Explain question="What is counted?" className="text-xs"><p>{analyticsSetting}</p></Explain>
    </SettingsItem>
  );
}
