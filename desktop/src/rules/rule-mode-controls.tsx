import { useId, useState } from "react";
import { RadioGroup, RadioGroupItem } from "@/components/ui/radio-group";
import { Switch } from "@/components/ui/switch";
import type { RuleModeSetting } from "../cli/types";
import { Button, Field, SegmentedControl } from "../ui/controls";
import { Note, Row, Stack } from "../ui/layout";
import { Badge } from "../ui/parts";

export function RuleModeControls({ setting, disabled, save }: {
  setting: RuleModeSetting; disabled: boolean; save: (args: string[]) => void;
}) {
  const id = useId();
  const [mode, setMode] = useState(setting.mode ?? "enforcement");
  const [moment, setMoment] = useState(setting.moment || "every_prompt");
  const [changes, setChanges] = useState(setting.scope === "changes");
  const changed = mode !== setting.mode || (mode === "reminder" ? moment !== setting.moment : changes !== (setting.scope === "changes"));
  function saveMode() {
    const args = mode === "reminder" ? [mode, "--when", moment.replace("_", "-")] : [
      mode, ...(changes ? ["--changes-only"] : []), ...(setting.commands ?? []).flatMap(cmd => ["--command", cmd]),
    ];
    save(args);
  }
  return <Stack gap="sm">
    <Field label={<Row>Rule mode {setting.reconfirm ? <Badge tone="warn">Confirm again</Badge> : setting.chosen_by === "suggested" && <Badge>Suggested</Badge>}</Row>}>
      <Row><SegmentedControl label="Rule mode" value={mode} onChange={setMode} disabled={disabled}
        options={[{ value: "reminder", label: "Reminder" }, { value: "enforcement", label: "Check" }]} /></Row>
    </Field>
    {mode === "reminder" ? <>
      <Note>A reminder is passed to the agent but never checked.</Note>
      <RadioGroup aria-label="When to remind" value={moment} onValueChange={v => setMoment(v === "first_change" ? v : "every_prompt")} disabled={disabled}>
        {([["every_prompt", "Every prompt"], ["first_change", "Before the first file change in a turn"]] as const).map(([value, label]) =>
          <label key={value} className="flex items-center gap-2 text-sm"><RadioGroupItem value={value} />{label}</label>)}
      </RadioGroup>
      {setting.states_prohibition && <Note>This rule says never to do something. As a reminder, the agent is told about it, but Catalyst won’t check it.</Note>}
    </> : <>
      <label htmlFor={id} className="flex items-center gap-2 text-sm"><Switch id={id} size="sm" checked={changes} onCheckedChange={setChanges} disabled={disabled} />Only on file changes</label>
      {Boolean(setting.commands?.length) && <Note>Commands starting with: <span data-user-content>{setting.commands!.join(", ")}</span></Note>}
    </>}
    <Row>
      <Button size="sm" variant="secondary" disabled={disabled || (!changed && !setting.reconfirm && setting.chosen_by === "developer")} onClick={saveMode}>Save mode</Button>
      {(setting.chosen_by === "developer" || setting.reconfirm) && <Button size="sm" variant="link" disabled={disabled} onClick={() => save(["--suggested"])}>Use suggestion</Button>}
    </Row>
  </Stack>;
}
