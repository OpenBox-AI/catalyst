/** Local decision metadata from `openbox checks review --json`. */
export interface RuleReviewItem {
  at: string;
  decision_id: string;
  occurrence_id?: string;
  row_id: string;
  rule_id?: string;
  action: "allow" | "record" | "warn" | "hold" | "deny";
  jev: "safe" | "risk";
}

interface Agreement {
  row_id: string;
  agreed: number;
  disagreed: number;
  missed: number;
  agreement_rate: number | null;
}

export interface RuleReviewDoc {
  schema_version: 1;
  rows: Agreement[];
  items: RuleReviewItem[];
  total_items: number;
  miss_reasons: Record<string, number>;
}

const obj = (v: unknown): v is Record<string, unknown> => !!v && typeof v === "object" && !Array.isArray(v);
const count = (v: unknown): v is number => typeof v === "number" && Number.isSafeInteger(v) && v >= 0;
const rowID = (v: unknown) => typeof v === "string" && /^[a-zA-Z0-9][a-zA-Z0-9._-]{0,127}$/.test(v);

function validRow(v: unknown) {
  if (!obj(v) || !rowID(v.row_id) || !count(v.agreed) || !count(v.disagreed) || !count(v.missed)) return false;
  const scored = v.agreed + v.disagreed;
  return v.agreement_rate === (scored ? v.agreed / scored : null);
}

function validItem(v: unknown) {
  return obj(v) && rowID(v.row_id) && typeof v.at === "string" && Number.isFinite(Date.parse(v.at)) &&
    typeof v.decision_id === "string" && /^[A-Z2-7]{26}$/.test(v.decision_id) &&
    (v.occurrence_id === undefined || (typeof v.occurrence_id === "string" && /^[a-f0-9]{32}$/.test(v.occurrence_id))) &&
    (v.rule_id === undefined || (typeof v.rule_id === "string" && /^[a-zA-Z0-9_./-]{1,64}$/.test(v.rule_id))) &&
    (v.action === "allow" || v.action === "record" ? v.jev === "risk" :
      (v.action === "warn" || v.action === "hold" || v.action === "deny") && v.jev === "safe");
}

export function isRuleReview(v: unknown): v is RuleReviewDoc {
  return obj(v) && v.schema_version === 1 && Array.isArray(v.rows) && v.rows.every(validRow) &&
    Array.isArray(v.items) && v.items.length <= 100 && v.items.every(validItem) &&
    count(v.total_items) && v.total_items >= v.items.length && obj(v.miss_reasons) &&
    Object.values(v.miss_reasons).every(count);
}
