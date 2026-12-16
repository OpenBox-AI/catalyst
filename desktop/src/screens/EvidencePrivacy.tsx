import { ArchiveBrowser } from "./EvidenceArchive";
import { useDevice } from "../app-context";
import type { StatusDoc } from "../cli/types";
import { captureStateOf, retentionOf } from "../cli/coverage-types";
import { OPENS, SettingRow, opens } from "../ui/layout";
import { Badge, Card, ToolLogo, toolName } from "../ui/parts";

/** What each capture state sends, as the row and its badge say it. */
const SENDS = {
  enabled: { description: "Prompts and command text, secrets removed", badge: <Badge tone="warn">Content</Badge> },
  disabled: { description: "Metadata only", badge: <Badge>Metadata</Badge> },
  unknown: { description: undefined, badge: <Badge>Unknown</Badge> },
} as const;

/** Mixed installations still need the Organization disclosures and controls. */
export function isPersonalOnly(status: StatusDoc | null) {
  return status?.mode === "standalone" && !status.tools.some((tool) => tool.selected && tool.mode === "cloud");
}

const PERSONAL_TITLE = "Your activity stays on this device";

export default function EvidencePrivacy({ status, onOpen }: { status: StatusDoc | null; onOpen: (provider: string) => void }) {
  const tools = status?.tools.filter((tool) => tool.selected) ?? [];
  const title = `What Leaves This ${useDevice()}`;
  return (
    <>
      {isPersonalOnly(status) ? (
        <Card
          title={PERSONAL_TITLE}
          label={PERSONAL_TITLE}
          sub="Catalyst stores your activity history locally. App analytics are shared only with your consent. Optional cloud features may connect to their configured providers."
        />
      ) : tools.length > 0 && (
        <Card title={title} label={title}>
          {tools.map((tool) => {
            const sends = SENDS[captureStateOf(tool.capture)];
            return (
              <SettingRow
                key={tool.provider}
                {...opens(() => onOpen(tool.provider))}
                className={`items-center ${OPENS}`}
                icon={<ToolLogo provider={tool.provider} small />}
                title={toolName(tool.provider)}
                description={sends.description}
                control={sends.badge}
              />
            );
          })}
        </Card>
      )}
      {retentionOf(status?.retention)?.preservation_available && <ArchiveBrowser />}
    </>
  );
}
