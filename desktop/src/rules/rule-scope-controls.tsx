import { useId, useRef, useState } from "react";
import { Textarea } from "@/components/ui/textarea";
import type { CliOutcome } from "../cli/bridge";
import type { RuleModeSetting, RuleScopePreview } from "../cli/types";
import { Button, Field } from "../ui/controls";
import { Note, Row, Stack } from "../ui/layout";
import { Badge } from "../ui/parts";

export function scopePreview(out: CliOutcome | null): RuleScopePreview | null {
  if (out?.kind !== "document" && out?.kind !== "result") return null;
  const p = out.body.preview as Partial<RuleScopePreview> | undefined;
  if (typeof p?.checked !== "string" || typeof p.skipped !== "string") return null;
  return { checked: p.checked, skipped: p.skipped, unmatched: Array.isArray(p.unmatched) ? p.unmatched.filter(g => typeof g === "string") : [] };
}

/** What a rule is about. Nothing is saved before the developer has seen what stays checked and what no longer is. */
export function RuleScopeControls({ setting, disabled, preview, save }: {
  setting: RuleModeSetting; disabled: boolean;
  preview: (about: string[]) => Promise<RuleScopePreview | null>; save: (about: string[]) => void;
}) {
  const id = useId();
  const confirmed = Boolean(setting.about?.length);
  const saved = (confirmed ? setting.about! : setting.suggested_about ?? []).join("\n");
  const [text, setText] = useState(saved);
  const [shown, setShown] = useState<{ text: string; preview: RuleScopePreview } | null>(null);
  const latest = useRef(text);
  const about = text.split("\n").map(l => l.trim()).filter(Boolean);
  const flags = about.flatMap(line => ["--about", line]);
  const current = shown?.text === text ? shown.preview : null;
  async function review() {
    const asked = text;
    const result = await preview(flags);
    // An answer for words that were edited meanwhile says nothing about the new ones.
    if (result && latest.current === asked) setShown({ text: asked, preview: result });
  }
  return <Stack gap="sm">
    <Field label={<Row>Only check these actions {confirmed ? <Badge>Confirmed</Badge> : saved && <Badge>Suggested</Badge>}</Row>} htmlFor={id}>
      <Textarea id={id} rows={Math.max(2, about.length)} value={text} disabled={disabled} data-user-content
        className="font-mono text-xs"
        placeholder={"change src/legacy/**\ncommand git push"}
        onChange={e => { latest.current = e.target.value; setText(e.target.value); }} />
    </Field>
    <Note>One per line: change, read or delete with optional paths, network, or command and its first words. Without a scope, every action is checked.</Note>
    {current && <div role="status"><Stack gap="sm">
      {current.checked && <Note>Still checked: <span data-user-content>{current.checked}</span></Note>}
      {current.skipped && <Note>No longer checked: <span data-user-content>{current.skipped}</span></Note>}
      {Boolean(current.unmatched?.length) && <Note>Matches no file here yet: <span data-user-content>{current.unmatched!.join(", ")}</span></Note>}
      <Note>An action Catalyst can’t read in full is still checked.</Note>
    </Stack></div>}
    <Row>
      {current
        ? <Button size="sm" variant="secondary" disabled={disabled} onClick={() => save(flags)}>Confirm scope</Button>
        : <Button size="sm" variant="secondary" disabled={disabled || !about.length || (confirmed && text === saved)} onClick={() => void review()}>Review scope</Button>}
    </Row>
  </Stack>;
}
