import { useApp } from "../app-context";
import { SettingsItem } from "../screens/settings-rows";
import { Button } from "./controls";
import { Modal } from "./parts";

/**
 * What is sent, in rows: what the model provider receives, what happens on this device, what app
 * analytics count while they are on, and what reaches an organization. The same rows sit under
 * setup's "What gets sent?" and in Settings › Privacy's "What is sent?" dialog, so the two can never say different things. `provider` names the
 * model the checks use; `organization` is true once an organization receives activity; `analytics`
 * is whether app analytics are shared. Saving and sending chat content are on by default
 * (devconfig.ResolveContentCapture), so these rows say what turning them off changes.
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
        description={`Jev, a model downloaded to this ${device}, helps check actions. Prompts, replies, commands and file text are saved here unless you turn off Save chat content in Settings › Privacy. Saved records and command line sign-ins aren’t encrypted.`}
      />
      {analytics && <SettingsItem title="App analytics" description="OpenBox receives counts of the screens and features you use through Google Analytics, under a random ID for this install. Never your code, prompts or file names. Turn it off in Settings → Privacy." />}
      {organization ? (
        <SettingsItem title="Your organization" description="Your organization may receive account details, tool names, operations and file paths even when optional reporting is off. Unless you turn off Send prompts and command text, your code, prompts and commands are also shared, sometimes in full." />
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
