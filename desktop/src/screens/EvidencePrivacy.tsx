import { ArchiveBrowser } from "./EvidenceArchive";
import { useDevice } from "../app-context";
import type { StatusDoc } from "../cli/types";
import { captureStateOf, retentionOf } from "../cli/coverage-types";
import { OPENS, opens } from "../ui/layout";
import { Badge, ToolLogo, toolName } from "../ui/parts";
import { SettingsItem, SettingsSection } from "./settings-rows";

/** What each capture state sends, as the row and its badge say it. */
const SENDS = {
  enabled: { description: "Prompts and command text, secrets removed", badge: <Badge tone="warn">Content</Badge> },
  disabled: { description: "Times and file names only", badge: <Badge>Basic</Badge> },
  unknown: { description: undefined, badge: <Badge>Unknown</Badge> },
} as const;

/** Mixed installations still need the Organization disclosures and controls. */
export function isPersonalOnly(status: StatusDoc | null) {
  return status?.mode === "standalone" && !status.tools.some((tool) => tool.selected && tool.mode === "cloud");
}


/**
 * Settings › Privacy › What leaves this device: each selected agent and what its events carry to an
 * organization, opening that agent's tab. Personal-only installations send nothing to one, so the
 * section is left out there. Saved evidence follows where the local store can preserve it.
 */
export default function EvidencePrivacy({ status, onOpen }: { status: StatusDoc | null; onOpen: (provider: string) => void }) {
  const tools = status?.tools.filter((tool) => tool.selected) ?? [];
  const device = useDevice();
  const title = `What leaves this ${device}`;
  return (
    <>
      {!isPersonalOnly(status) && tools.length > 0 && (
        <SettingsSection title={title}>
          {tools.map((tool) => {
            const sends = SENDS[captureStateOf(tool.capture)];
            return (
              <SettingsItem
                key={tool.provider}
                {...opens(() => onOpen(tool.provider))}
                className={OPENS}
                title={<span className="flex items-center gap-2"><ToolLogo provider={tool.provider} small />{toolName(tool.provider)}</span>}
                description={sends.description}
                control={sends.badge}
              />
            );
          })}
        </SettingsSection>
      )}
      {retentionOf(status?.retention)?.preservation_available && <ArchiveBrowser />}
    </>
  );
}
