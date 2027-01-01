import { useState } from "react";
import { useCli, useDocument } from "../app-context";
import { isSessionList, type SessionDoc } from "../cli/types";
import { Button, PopUp } from "../ui/controls";
import { Disclosure } from "../ui/disclosure";
import { Note } from "../ui/layout";
import { ErrorNote, Modal, toolName, when } from "../ui/parts";

/** What a handoff reported: the goal set or kept on the destination, and the restrictions added. */
interface HandOffResult {
  to: string;
  goal?: string;
  goal_set: boolean;
  kept_goal?: string;
  added: string[];
  already: number;
}

function isHandOffResult(v: unknown): v is HandOffResult {
  const o = v as Record<string, unknown> | null;
  return !!o && typeof o.to === "string" && typeof o.goal_set === "boolean" && Array.isArray(o.added) && typeof o.already === "number";
}

const firstWords = (text: string) => {
  const line = text.split("\n")[0]?.trim() ?? "";
  return line.length > 60 ? `${line.slice(0, 57)}…` : line;
};

/**
 * Hand over a task: this session's goal and standing restrictions go to another session in the same
 * project, which is told on its next prompt. A goal the destination already has stays; the full chat,
 * credentials, approvals and protected-file presets stay behind. The terminal command is under Details.
 */
export default function HandOff({ session, onClose, onDone }: { session: SessionDoc; onClose: () => void; onDone?: () => void }) {
  const list = useDocument(["session", "list", "--all"], isSessionList);
  const action = useCli();
  const [to, setTo] = useState("");
  const [done, setDone] = useState<HandOffResult | null>(null);
  const others = (list.doc?.sessions ?? []).filter((s) => s.project_root === session.project_root && s.session_id !== session.session_id && !s.archived);
  const chosen = others.find((s) => s.session_id === to);
  const rules = session.constraints.filter((c) => !c.released);
  const goal = session.goal.status !== "released" ? session.goal.text.trim() : "";
  const command = `openbox session handoff --from ${session.session_id} --to ${to || "<session>"}`;

  async function handOff() {
    const out = await action.run(["session", "handoff", "--from", session.session_id, "--to", to]);
    if (out?.kind === "document" && isHandOffResult(out.body)) {
      setDone(out.body);
      onDone?.();
    }
  }

  if (done) {
    const name = chosen ? toolName(chosen.tool) : "The other session";
    return (
      <Modal label="Handed over" title="Handed over" onClose={onClose} actions={<Button onClick={onClose}>Done</Button>}>
        <p className="text-sm">{name} will pick it up on its next prompt.</p>
        {done.goal_set && done.goal && <Note>Its goal is now: <span data-user-content="">{done.goal}</span></Note>}
        {done.kept_goal && <Note>It kept the goal it already had: <span data-user-content="">{done.kept_goal}</span></Note>}
        <Note>{done.added.length} {done.added.length === 1 ? "restriction" : "restrictions"} added{done.already ? `, ${done.already} already there` : ""}.</Note>
      </Modal>
    );
  }

  return (
    <Modal
      label="Hand over this task"
      title="Hand over this task"
      actions={<>
        <Button variant="secondary" onClick={onClose}>Cancel</Button>
        <Button disabled={!to || action.busy} onClick={() => void handOff()}>Hand over</Button>
      </>}
    >
      <div className="flex flex-col gap-3 text-sm">
        {others.length === 0 && list.doc
          ? <Note>There’s no other chat in this project yet. Start one, then hand this task to it.</Note>
          : <PopUp label="Hand over to" value={to} onChange={setTo}
              items={[{ value: "", label: "Choose a chat" }, ...others.map((s) => ({ value: s.session_id, label: `${firstWords(s.goal.text) || "No goal yet"} · ${toolName(s.tool)} · ${when(s.updated_at)}` }))]} />}
        <div className="flex flex-col gap-1">
          <p className="font-medium">Carries over</p>
          <ul className="list-disc pl-5">
            <li>{goal ? <>The goal: <span data-user-content="">{goal}</span>. A goal the other chat already has stays.</> : "No goal yet."}</li>
            <li>{rules.length ? `${rules.length} ${rules.length === 1 ? "rule" : "rules"}` : "No rules"}</li>
          </ul>
        </div>
        <div className="flex flex-col gap-1">
          <p className="font-medium">Stays behind</p>
          <p className="text-muted-foreground">The full chat, sign-ins, approvals and protected files.</p>
        </div>
        <ErrorNote message={action.error} />
        <Disclosure summary="Details">
          <Note>For the terminal: <code className="font-mono" data-user-content="">{command}</code></Note>
        </Disclosure>
      </div>
    </Modal>
  );
}
