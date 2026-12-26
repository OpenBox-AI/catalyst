import { useState } from "react";
import type { RuleReview, SessionDoc } from "../cli/types";
import { Button } from "../ui/controls";
import { Disclosure } from "../ui/disclosure";
import { Note } from "../ui/layout";
import { Badge, humanize, when } from "../ui/parts";

type Tracked = NonNullable<SessionDoc["tracked_rules"]>[number];

function receipt(rule: Tracked) {
  return rule.acknowledged ? "Acknowledged" : rule.delivered ? "Notice sent" : "Not confirmed delivered";
}

function sourceLabel(source: string) {
  return source === "repo" ? "Repository" : humanize(source);
}

const verificationLabel = {
  pending: "Pending",
  violated: "Broken",
  unverified: "Couldn’t check",
  verified: "Verified",
};

function ReviewList({ reviews }: { reviews: RuleReview[] }) {
  return (
    <ul className="divide-y">
      {reviews.map((review) => {
        const excluded = review.applicability === "not_applicable";
        const uncertain = review.applicability === "uncertain";
        const source = review.source && sourceLabel(review.source);
        // Older CLIs humanized a bare constraint reference as "C 2".
        const legacyNumber = !review.source || review.source === "session"
          ? review.title.match(/^(?:Session constraint )?C[- ](\d+)$/i)?.[1] : undefined;
        const id = review.constraint_id || (legacyNumber && `C-${legacyNumber}`);
        const title = legacyNumber || (id && !review.title) ? "Rule for this chat" : review.title || "Rule description unavailable";
        return (
          <li key={review.refs[0]} className="flex min-w-0 flex-col gap-1 py-3 text-sm wrap-anywhere">
            <p className="font-medium whitespace-pre-wrap" data-user-content="">{title}</p>
            <div className="flex flex-wrap items-baseline gap-2">
              {source && <Note>{source}</Note>}
              {id && <Note>{id}</Note>}
              {uncertain ? <Badge>Check what this covers</Badge> : !excluded && review.verification &&
                <Badge>{verificationLabel[review.verification]}</Badge>}
              {review.count > 1 && <Badge>{review.count} checks</Badge>}
            </div>
            {review.applies_because && review.applies_because !== review.reason && <Note data-user-content="">{review.applies_because}</Note>}
            {review.reason && <p data-user-content="">{review.reason}</p>}
            {review.next_step && !excluded && <p data-user-content=""><span className="font-medium">Next step · </span>{review.next_step}</p>}
          </li>
        );
      })}
    </ul>
  );
}

// Prefer an actionable observation over an overlapping completed or excluded group.
function reviewGroups(reviews: RuleReview[]) {
  const seen = new Set<string>();
  const take = (rows: RuleReview[]) => rows.flatMap((row) => {
    const refs = row.refs.filter((ref) => {
      if (seen.has(ref)) return false;
      seen.add(ref);
      return true;
    });
    return refs.length ? [{ ...row, refs, count: refs.length }] : [];
  });
  const applicable = reviews.filter((row) => row.applicability === "applies");
  const open = take(applicable.filter((row) => row.verification !== "verified" || row.outstanding));
  const uncertain = take(reviews.filter((row) => row.applicability === "uncertain"));
  const legacy = reviews.filter((row) => !row.applicability);
  const outstanding = take(legacy.filter((row) => row.outstanding));
  const verified = take(applicable.filter((row) => row.verification === "verified" && !row.outstanding));
  const closed = take(legacy.filter((row) => !row.outstanding));
  const excluded = take(reviews.filter((row) => row.applicability === "not_applicable"));
  return { open, uncertain, outstanding, verified, closed, excluded };
}

function count(rows: RuleReview[]) {
  return rows.reduce((total, row) => total + row.refs.length, 0);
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
      <Button variant="tertiary" size="sm" onClick={() => void copy()}>Copy handover reference</Button>
      <span role="status">{status}</span>
    </div>
  );
}

export function HandoffReview({ reviews = [], tracked = [], binding, legacyReason, readiness }: {
  readiness?: { complete?: boolean; stale: boolean; retired?: SessionDoc["retired_violations"] };
  reviews?: RuleReview[];
  tracked?: Tracked[];
  binding?: string;
  legacyReason?: string;
}) {
  const { open, uncertain, outstanding, verified, closed, excluded } = reviewGroups(reviews);
  const total = count(open) + count(verified);
  const needsReview = count(uncertain);
  const actionable = [...open, ...outstanding, ...uncertain];
  // Decisions only receives the actionable subset, never a session denominator.
  const summary: string[] = [];
  if (readiness?.stale) {
    summary.push("Showing previous results. Refresh to check the current work.");
  } else if (readiness) {
    const incomplete = readiness.complete === false || binding === "unverified";
    if (incomplete) summary.push("Last check incomplete");
    if (total) summary.push(`${count(verified)} of ${total} verified`);
    if (needsReview) summary.push(`${needsReview} ${needsReview === 1 ? "needs" : "need"} review`);
    if (readiness.complete && !binding && !summary.length && !outstanding.length && !closed.length) {
      summary.push("No rules apply right now");
    }
  }
  const reference = binding && /^[a-f0-9]{64}$/.test(binding) ? binding : undefined;
  const legacy = !reviews.length && legacyReason;
  return (
    <>
      {!!summary.length && <p role="status" className="text-sm font-medium">{summary.join(" · ")}</p>}
      {!!actionable.length && <ReviewList reviews={actionable} />}
      {!!verified.length && (
        <Disclosure summary={`Verified (${count(verified)})`}>
          <ReviewList reviews={verified} />
        </Disclosure>
      )}
      {!!closed.length && (
        <Disclosure summary={`No action needed (${count(closed)})`}>
          <ReviewList reviews={closed} />
        </Disclosure>
      )}
      {!!excluded.length && (
        <Disclosure summary={`Not applicable (${count(excluded)})`}>
          <ReviewList reviews={excluded} />
        </Disclosure>
      )}
      {!!readiness?.retired?.length && (
        <Disclosure summary={`Earlier violations (${readiness.retired.length})`}>
          <Note>These violations were recorded before the rules changed or were removed. They are excluded from current checks.</Note>
          <ul className="divide-y">
            {readiness.retired.map((item) => (
              <li key={item.ref} className="flex flex-col gap-1 py-2 text-sm">
                <Note>{sourceLabel(item.source)}{item.checked_at && <> · <time dateTime={item.checked_at}>{when(item.checked_at)}</time></>}</Note>
                <code className="select-all text-xs wrap-anywhere" data-user-content="">{item.ref}</code>
              </li>
            ))}
          </ul>
        </Disclosure>
      )}
      {readiness?.complete === undefined && !reviews.length && !!tracked.length && (
        <Note>Rule descriptions are unavailable. Check the rules in this session before deciding.</Note>
      )}
      {(reference || tracked.length > 0 || legacy) && (
        <Disclosure summary="Handover technical details" contentClassName="flex flex-col gap-2 text-xs wrap-anywhere">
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
