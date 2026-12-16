import { useId, useRef, useState } from "react";
import { Textarea } from "@/components/ui/textarea";
import { useCli } from "../app-context";
import { protectionPath, sessionProtection, type ProtectionPreset } from "../cli/protection-types";
import { Button, Field } from "../ui/controls";
import { Icon } from "../ui/icons";
import { CardBody, Note, SettingRow } from "../ui/layout";
import { Card, EmptyState, ErrorNote, Modal } from "../ui/parts";

/** The most paths a session can protect at once (`session protection set`). */
export const PROTECT_LIMIT = 32;

const SESSION_REF = /^sref1_[a-f0-9]{64}$/;

/** The presets still protecting files; ended and removed ones are history. */
function activePresets(value: unknown): ProtectionPreset[] {
  return sessionProtection(value)?.presets.filter((preset) => preset.status === "active") ?? [];
}

/** How many paths the session protects now, and whether it can protect more: false when the CLI's
 *  protection view is unreadable here, or the session is at its limit. */
export function protectionRoom(value: unknown, sessionRef: string): { count: number; canAdd: boolean } {
  const count = activePresets(value).reduce((n, preset) => n + preset.paths.length, 0);
  return { count, canAdd: !!sessionProtection(value) && SESSION_REF.test(sessionRef) && count < PROTECT_LIMIT };
}

/**
 * Files the agent may not change for the rest of the session, up to 32 paths (`session protection
 * set` / `remove`, each sending the revision it saw). Removing one is easy to undo, so it acts at
 * once. Protect Files opens a Modal, from this card or from the session's Session Actions menu
 * (`adding`). After a change the session is read again, which remounts this card.
 */
export default function SessionProtection({ value, sessionRef, onChange, adding, onAdding }: { value: unknown; sessionRef: string; onChange: () => void; adding: boolean; onAdding: (adding: boolean) => void }) {
  const protection = sessionProtection(value);
  const action = useCli();
  const inFlight = useRef(false);
  const [draft, setDraft] = useState("");
  // A change waits for the session to be read again before another can start from the same revision.
  const [saved, setSaved] = useState(false);
  const pathsId = useId();
  const available = !!protection && SESSION_REF.test(sessionRef);
  const presets = activePresets(value);
  const { count } = protectionRoom(value, sessionRef);
  const left = PROTECT_LIMIT - count;
  const parsed = draft.split("\n").map((path) => path.trim()).filter(Boolean);
  const invalid = parsed.filter((path) => !protectionPath(path));
  const ready = parsed.length > 0 && parsed.length <= left && invalid.length === 0;
  const idle = !action.busy && !saved;

  async function mutate(verb: "set" | "remove", payload: Record<string, unknown>) {
    if (!protection || !available || inFlight.current || !idle) return;
    inFlight.current = true;
    const out = await action.run(["session", "protection", verb], { session_ref: sessionRef, expected_revision: protection.revision, ...payload });
    if (out?.kind === "result" && out.ok) {
      setSaved(true);
      setDraft("");
      onAdding(false);
      onChange();
    } else {
      inFlight.current = false;
    }
  }

  const close = () => {
    setDraft("");
    onAdding(false);
  };

  return (
    <Card
      title="Protected Files"
      label="Protected Files"
      right={available && (
        <Button size="sm" variant="secondary" disabled={left <= 0 || !idle} onClick={() => onAdding(true)}>
          <Icon name="plus" size={16} />
          Protect Files
        </Button>
      )}
    >
      {!available && <CardBody><Note>Protected files need a newer OpenBox CLI.</Note></CardBody>}
      {available && presets.length === 0 && <EmptyState title="No protected files" />}
      {presets.map((preset) => {
        const paths = preset.paths.join(", ");
        return (
          <SettingRow
            key={preset.id}
            className="items-center"
            title={
              <span data-user-content="" className="flex min-w-0 flex-col font-normal">
                {preset.paths.map((path) => <span key={path} className="block truncate font-mono text-xs" title={path}>{path}</span>)}
              </span>
            }
            control={<Button size="sm" variant="tertiary" disabled={!idle} aria-label={`Remove protection for ${paths}`} onClick={() => void mutate("remove", { id: preset.id })}>Remove</Button>}
          />
        );
      })}
      {action.error && !adding && <CardBody><ErrorNote message={action.error} /></CardBody>}
      {adding && available && (
        <Modal
          label="Protect Files"
          title="Protect Files"
          actions={
            <>
              <Button variant="secondary" onClick={close} disabled={action.busy}>Cancel</Button>
              <Button variant="primary" disabled={!ready || !idle} onClick={() => void mutate("set", { paths: parsed, lifetime: "until_session_end" })}>Protect</Button>
            </>
          }
        >
          <Field label="Paths, one per line" htmlFor={pathsId} hint={`The agent can't change these until the session ends. ${left} left.`}>
            <Textarea id={pathsId} rows={4} value={draft} onChange={(event) => setDraft(event.target.value)} placeholder={".github/workflows/**\nconfig.json"} className="font-mono text-xs" disabled={!idle} autoFocus />
          </Field>
          {invalid.length > 0 && <Note>Use paths inside this project, like src/**: {invalid[0]}</Note>}
          {parsed.length > left && <Note>Only {left} more can be protected.</Note>}
          <ErrorNote message={action.error} />
        </Modal>
      )}
    </Card>
  );
}
