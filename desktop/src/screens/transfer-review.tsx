import { useEffect, useState } from "react";
import type { TransferReview } from "../cli/types";
import { Callout } from "../ui/callout";
import { Button } from "../ui/controls";

const STATES = {
  pending: ["Waiting for confirmation", "Check the amount, source and masked recipient in the original test fixture’s system prompt. Only you can confirm once. Cancel to deny. A chat reply cannot approve it. If the prompt is missing, leave the transfer on hold and check the receiver."],
  approved: ["Approved once", "Only the original test fixture can use this approval. Delivery is unconfirmed. Do not start a new transfer."],
  refused: ["Refused", "The transfer was not authorised. This request cannot be reused."],
  expired: ["Expired", "The approval window has closed. This request cannot be reused."],
  consumed: ["Approval used", "Delivery is unconfirmed. Do not retry. Check the test receiver’s ledger."],
  uncertain: ["Delivery uncertain", "Do not retry. Check the test receiver’s ledger for the original transfer."],
  completed: ["Receiver confirmed", "The test receiver confirmed the transfer. Do not send it again."],
  unverified: ["Review unverified", "Do not retry. Check the original test fixture and receiver’s ledger before taking any action."],
} as const;

/** A session observation, separate from feedback and ordinary reply controls. */
export function TransferReviewNotice({ review, onOpenGoal }: { review: TransferReview; onOpenGoal?: () => void }) {
  const deadline = Date.parse(review.expires_at);
  const live = review.status === "pending" || review.status === "approved";
  const [, refresh] = useState(0);
  useEffect(() => {
    if (!live || !Number.isFinite(deadline)) return;
    let timer: ReturnType<typeof setTimeout>;
    function checkExpiry() {
      const remaining = deadline - Date.now();
      if (remaining > 0) timer = setTimeout(checkExpiry, Math.min(remaining, 2_147_483_647));
      else refresh(n => n + 1);
    }
    checkExpiry();
    return () => clearTimeout(timer);
  }, [deadline, live]);
  const status = !Number.isFinite(deadline) || !Object.hasOwn(STATES, review.status) ? "unverified"
    : live && deadline <= Date.now() ? "expired" : review.status as keyof typeof STATES;
  const [title, guidance] = STATES[status];
  // A test-fixture observation: release builds don’t show it.
  if (!import.meta.env.DEV) return null;
  return <Callout label="Transfer review" title={`Transfer review · ${title}`}
    tone={status === "completed" ? "neutral" : "warn"}
    action={onOpenGoal && <Button variant="secondary" size="sm" onClick={onOpenGoal}>Open Goal &amp; rules</Button>}>
    <p role="status" aria-atomic="true"><span className="sr-only">{title}. </span>{guidance}</p>
    {Number.isFinite(deadline) && <p>Review deadline <time dateTime={review.expires_at}>{new Date(deadline).toLocaleString()}</time></p>}
  </Callout>;
}
