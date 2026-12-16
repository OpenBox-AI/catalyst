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

/**
 * Privacy → What Leaves This Mac: one row per selected agent. Each row opens that agent's tab, where
 * "Send prompts and command text" changes it. Saved evidence follows where this build can keep it.
 */
export default function EvidencePrivacy({ status, onOpen }: { status: StatusDoc | null; onOpen: (provider: string) => void }) {
  const tools = status?.tools.filter((tool) => tool.selected) ?? [];
  const title = `What Leaves This ${useDevice()}`;
  return (
    <>
      {tools.length > 0 && (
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
