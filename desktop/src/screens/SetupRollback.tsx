import { Button } from "../ui/controls";
import { Callout } from "../ui/callout";
import { Note } from "../ui/layout";
import { Spinner, toolName } from "../ui/parts";

/** "Codex", "Claude Code and Codex", "Claude Code, Codex and Muse Code". */
function namesOf(providers: string[]): string {
  const names = providers.map(toolName);
  return names.length > 1 ? `${names.slice(0, -1).join(", ")} and ${names.at(-1)}` : (names[0] ?? "");
}

/**
 * What a rolled-back setup left. Setup restores only the settings the developer owns, so it says
 * "restored" only when nothing else remains; administrator-owned hooks it installed are named, with
 * Remove to take them out (which asks an administrator to approve again).
 */
export function SetupRollbackNote({ adminCleanup, busy, onRemove }: { adminCleanup: string[]; busy: boolean; onRemove: () => void }) {
  if (adminCleanup.length === 0) {
    return <Note>Setup didn’t finish. Changes from this attempt were restored. Review your choices and try again.</Note>;
  }
  const names = namesOf(adminCleanup);
  return (
    <Callout tone="warn" icon="lock" label="Administrator-owned hooks left by setup"
      title={`Administrator-owned hooks for ${names} are still installed`}
      action={<Button size="sm" disabled={busy} onClick={onRemove}>{busy && <Spinner />}Remove Hooks</Button>}>
      <p>
        Setup didn’t finish. It restored your own settings, but an administrator approved these hooks and setup can’t take
        them out by itself. Remove Hooks asks an administrator to approve their removal. You can also try setup again.
      </p>
    </Callout>
  );
}
