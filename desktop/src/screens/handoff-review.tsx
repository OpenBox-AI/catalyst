import { useState } from "react";
import type { RuleReview, SessionDoc } from "../cli/types";
import { Button } from "../ui/controls";
import { Disclosure } from "../ui/disclosure";
import { Note } from "../ui/layout";
import { Badge, humanize } from "../ui/parts";

type Tracked = NonNullable<SessionDoc["tracked_rules"]>[number];

function receipt(rule: Tracked) {
  return rule.acknowledged ? "Acknowledged" : rule.delivered ? "Notice sent" : "No delivery receipt";
}

function ReviewList({ reviews, tracked }: { reviews: RuleReview[]; tracked: Map<string, Tracked> }) {
  return (
    <ul className="divide-y">
      {reviews.map((review) => {
        const observations = review.refs.flatMap((ref) => tracked.get(ref) ?? []);
        const receipts = [...new Set(observations.map(receipt))];
        return (
          <li key={review.refs[0]} className="flex flex-col gap-1 py-2 text-sm wrap-anywhere">
            <div className="flex flex-wrap items-baseline gap-2">
              <span className="font-medium" data-user-content="">{review.title}</span>
              {review.count > 1 && <Badge>{review.count} checks</Badge>}
            </div>
            <p data-user-content="">{review.reason}</p>
            {review.next_step && <p data-user-content="">{review.next_step}</p>}
            {!!receipts.length && <Note>Rule notice · {receipts.join(" · ")}</Note>}
          </li>
        );
      })}
    </ul>
  );
}

function Binding({ id }: { id: string }) {
  const [status, setStatus] = useState("");
  async function copy() {
    try {
      await navigator.clipboard.writeText(id);
      setStatus("Copied");
    } catch {
      setStatus("Select the reference to copy it manually.");
    }
  }
  return (
    <div className="flex flex-wrap items-center gap-2">
      <code className="select-all wrap-anywhere" data-user-content="">{id}</code>
      <Button variant="tertiary" size="sm" onClick={() => void copy()}>Copy handoff reference</Button>
      <span role="status">{status}</span>
    </div>
  );
}

export function HandoffReview({ reviews = [], tracked = [], binding, legacyReason }: {
  reviews?: RuleReview[];
  tracked?: Tracked[];
  binding?: string;
  legacyReason?: string;
}) {
  const byRef = new Map(tracked.map((rule) => [rule.ref, rule]));
  const open = reviews.filter((review) => review.outstanding);
  const closed = reviews.filter((review) => !review.outstanding);
  const reference = binding && /^[a-f0-9]{64}$/.test(binding) ? binding : undefined;
  const legacy = !reviews.length && legacyReason;
  return (
    <>
      {!!open.length && <ReviewList reviews={open} tracked={byRef} />}
      {!!closed.length && (
        <Disclosure summary={`No action needed (${closed.length})`}>
          <ReviewList reviews={closed} tracked={byRef} />
        </Disclosure>
      )}
      {!reviews.length && !!tracked.length && (
        <Note>Rule descriptions are unavailable. Check the rules in this session before deciding.</Note>
      )}
      {(reference || tracked.length > 0 || legacy) && (
        <Disclosure summary="Handoff technical details" contentClassName="flex flex-col gap-2 text-xs wrap-anywhere">
          {reference && <Binding key={reference} id={reference} />}
          {legacy && <p className="whitespace-pre-wrap" data-user-content="">{legacy}</p>}
          {tracked.map((rule) => (
            <div key={rule.ref}>
              <code data-user-content="" className="select-all">{rule.rule_uid}</code>
              <Note>{humanize(rule.mode)} · {receipt(rule)} · {humanize(rule.outcome)}</Note>
            </div>
          ))}
        </Disclosure>
      )}
    </>
  );
}
