import { Switch } from "@/components/ui/switch";
import { useCli } from "../app-context";
import { Callout } from "../ui/callout";
import { Button } from "../ui/controls";
import { SettingRow } from "../ui/layout";
import { Card, ErrorNote } from "../ui/parts";

const SHARE = "Share app analytics";
const ASK = "Share app analytics with OpenBox?";
export const analyticsDescription = "OpenBox uses Google Analytics to count app opens and screen visits, setup progress and failures, tour invitations and use, protected agents and coding sessions, completed scans, resolved decisions, rule changes, cost receipt views, and feedback submissions. Events include timing, the app version, and a random installation ID. Prompts, code, paths, rule text, decision answers, costs, and feedback content are excluded. You can turn sharing off in Settings.";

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
            Not Now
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

/** Settings → Privacy → Sharing: the same answer, changed at any time. Settings holds the change for
 *  its save bar and records it on Save; `consent` is the saved answer, absent from a CLI that does
 *  not know the question, which leaves the switch disabled. */
export default function AnalyticsSettings({ consent, checked, disabled, onChange }: { consent?: string; checked: boolean; disabled: boolean; onChange: (share: boolean) => void }) {
  return (
    <Card title="Sharing" label="Sharing">
      <SettingRow
        className="items-center"
        title={SHARE}
        description={analyticsDescription}
        control={<Switch checked={checked} aria-label={SHARE} disabled={disabled || consent === undefined} onCheckedChange={onChange} />}
      />
    </Card>
  );
}
