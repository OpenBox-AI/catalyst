import { useApp } from "../app-context";
import { SettingsItem } from "../screens/settings-rows";
import { Button } from "./controls";
import { Modal } from "./parts";

/**
 * What is sent, in three rows: what the model provider receives, what happens on this device, and
 * what reaches an organization. The same rows sit under setup's "What gets sent?" and in Settings ›
 * Privacy's "What is sent?" dialog, so the two can never say different things. `provider` names the
 * model the checks use; `organization` is true once an organization receives activity; `analytics`
 * is whether anonymous app analytics are on.
 */
export function WhatIsSent({ provider, organization = false, analytics = false }: { provider: string; organization?: boolean; analytics?: boolean }) {
  const { device } = useApp().platform.strings;
  return (
    <div role="region" aria-label="What is sent" className="flex flex-col">
      <SettingsItem
        title="Your model provider"
        description={`${provider} gets your prompts, with passwords and keys hidden, to work out your goal and rules. Catalyst may miss some private details. This uses your plan’s allowance.`}
      />
      <SettingsItem
        title={`On this ${device}`}
        description={`Jev, a model downloaded to this ${device}, helps check actions. Records on this ${device} aren’t encrypted. Saving full chat content is off.${analytics ? " Anonymous app analytics are shared: which screens are used, never your code or prompts." : ""}`}
      />
      {organization ? (
        <SettingsItem title="Your organization" description="Your organization may receive account details, tool names, operations and file paths even when optional reporting is off. If you turn on Send prompts and command text, your code, prompts and commands may also be shared, sometimes in full." />
      ) : (
        <SettingsItem title="Personal use" description="Your history isn’t sent to OpenBox. Your agent still talks to its own AI provider as usual." />
      )}
    </div>
  );
}

/** Settings › Privacy › What is sent?: the same rows, in a dialog with Done. */
export function WhatIsSentDialog({ onClose, ...props }: { provider: string; organization?: boolean; analytics?: boolean; onClose: () => void }) {
  return (
    <Modal label="What is sent?" title="What is sent?" onClose={onClose} actions={<Button variant="primary" onClick={onClose} autoFocus>Done</Button>}>
      <WhatIsSent {...props} />
    </Modal>
  );
}
