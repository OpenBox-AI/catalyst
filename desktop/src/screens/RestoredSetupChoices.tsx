import { useRef, useState } from "react";
import { STATUS_SUMMARY_ARGS, useApp, useCli, useDocument } from "../app-context";
import { isStatus, type StatusDoc } from "../cli/types";
import type { RestoredSetupChoice } from "../platform/types";
import { Button } from "../ui/controls";
import { Card, ErrorNote, Spinner, toolName } from "../ui/parts";
import { useBackupStatus } from "./BackupData";
import { useShell } from "../ui/window";

const settingNames = (device: string) => ({
  content_capture: "Send prompts and command text",
  finops: "Model cost tracking",
  "local_constraints.enabled": "Local rule checks",
  "local_constraints.action": `What rules do on this ${device}`,
}) as const;

function connected(status: StatusDoc | null, provider: string) {
  return status?.tools.some((tool) =>
    tool.provider === provider && tool.installed && tool.governed && !tool.needs_registration) ?? false;
}

function settingText(value: boolean | "block" | "notify") {
  if (typeof value === "boolean") return value ? "On" : "Off";
  return value === "block" ? "Block" : "Warn";
}

export function RestoredSetupChoices() {
  const { status: backup } = useBackupStatus(true);
  const { connectCodingTools } = useShell();
  const choices = backup?.setupChoices ?? [];
  const status = useDocument(choices.length ? STATUS_SUMMARY_ARGS : null, isStatus);
  const { documents, platform } = useApp();
  const names = settingNames(platform.strings.device);
  const save = useCli();
  const applying = useRef(false);
  const [applied, setApplied] = useState<Set<string>>(() => new Set());

  async function apply(choice: RestoredSetupChoice) {
    if (applying.current) return;
    applying.current = true;
    save.setError(null);
    try {
      const current = await documents.load(STATUS_SUMMARY_ARGS, isStatus);
      if (!connected(current, choice.provider)) {
        save.setError(`Reconnect ${toolName(choice.provider)} before applying its restored preferences.`);
        return;
      }
      const out = await save.run(["config", "set"], { provider: choice.provider, changes: choice.changes });
      if (out?.kind === "result" && out.ok) {
        setApplied((previous) => new Set(previous).add(choice.provider));
        documents.refreshShown();
      }
    } finally {
      applying.current = false;
    }
  }

  if (!backup?.historyAvailable || backup.recoveryRequired || (!choices.length && !backup.setupChoicesUnavailable)) return null;
  return <Card title="Restored agent settings">
    {backup.setupChoicesUnavailable && <ErrorNote message="Catalyst couldn’t read the saved tool preferences. You can choose the settings for each tool after reconnecting it." />}
    {choices.map((choice) => {
      const name = toolName(choice.provider);
      const available = !connectCodingTools && connected(status.doc, choice.provider);
      const done = applied.has(choice.provider);
      const captureEnabled = choice.changes.content_capture === true;
      return <section className="grid gap-2 px-4 py-3 text-sm" key={choice.provider} aria-label={name}>
        <h3 className="font-medium">{name}</h3>
        <dl className="grid grid-cols-[1fr_auto] gap-x-4 gap-y-1">
          {(Object.keys(names) as Array<keyof typeof names>).map((key) => {
            const value = choice.changes[key];
            return value === undefined ? null : <div className="contents" key={key}>
              <dt>{names[key]}</dt><dd>{settingText(value)}</dd>
            </div>;
          })}
        </dl>
        {captureEnabled && <p className="text-muted-foreground">With this on, your prompts and commands are kept in each chat’s timeline. If you’re connected to an organization, they’re also sent to OpenBox, with secrets removed first.</p>}
        {done ? <p role="status">{name} preferences applied.</p> : <div className="flex flex-wrap items-center gap-2">
          <Button size="sm" variant="secondary" disabled={!available || status.loading || save.busy} onClick={() => void apply(choice)}>
            {save.busy && <Spinner />}Apply {name} preferences
          </Button>
          {!available && !status.loading && (connectCodingTools
            ? <Button size="sm" variant="link" onClick={() => connectCodingTools()}>Connect agents…</Button>
            : <span className="text-muted-foreground">Reconnect this tool before applying its preferences.</span>)}
        </div>}
      </section>;
    })}
    <ErrorNote message={save.error} />
  </Card>;
}
