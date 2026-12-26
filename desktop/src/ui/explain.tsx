import { useState, type ReactNode } from "react";
import { cn } from "cn";
import { Button } from "./controls";
import { Modal } from "./parts";

/**
 * A question the developer may have, asked where it arises and answered in a dialog: a link that
 * opens it, titled with the question, closed with Done or Escape. Every screen answers its questions
 * this way, so an answer never pushes the screen's own content around. `label` is the link's text
 * when it is shorter than the question it opens (Why? → "Why can’t Catalyst use this copy?").
 */
export function Explain({ question, label, wide, className, actions, children }: { question: string; label?: string; wide?: boolean; className?: string;
  /** Buttons before Done, such as Copy details. */
  actions?: ReactNode; children: ReactNode }) {
  const [open, setOpen] = useState(false);
  return (
    <>
      <Button variant="link" size="sm" className={cn("h-auto px-0 py-0 align-baseline", className)} aria-haspopup="dialog" onClick={() => setOpen(true)}>{label ?? question}</Button>
      {open && (
        <Modal label={question} title={question} wide={wide} onClose={() => setOpen(false)}
          actions={<>{actions}<Button variant="primary" autoFocus onClick={() => setOpen(false)}>Done</Button></>}>
          <div className="flex flex-col gap-3 text-sm text-secondary-foreground">{children}</div>
        </Modal>
      )}
    </>
  );
}
