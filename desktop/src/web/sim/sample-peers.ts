// Sample live sessions for the Sessions page's Live Now panel and the web page: Claude Code and Codex working
// side by side in one repository, in the CLI's `openbox session peers` shape. Every path is made up.
import type { SessionPeersDoc } from "../../cli/types";
import { STORY_AS_OF } from "./sample-story";

const NOW = Date.parse(STORY_AS_OF);
const ago = (minutes: number) => new Date(NOW - minutes * 60_000).toISOString().replace(/\.\d{3}Z$/, "Z");

export function samplePeers(): SessionPeersDoc {
  return {
    schema_version: 1,
    enabled: true,
    repos: [{
      repo: "/Users/dev/code/billing-api/.git",
      sessions: [
        {
          tool: "Claude Code", provider: "claude-code", session_id: "sim-claude-billing-live", checkout: "/Users/dev/code/billing-api",
          branch: "feat/invoices-v2", started_at: ago(48), last_active_at: ago(2), goal: "move invoice generation to the v2 pricing tables",
          restrictions: ["do not change the public v1 endpoints"], areas: ["internal/invoices"], recent_edits: ["internal/invoices/render.go", "internal/invoices/totals.go"],
          todo: ["Switch render.go to the v2 price lookup", "Recompute totals with v2 tax rules", "Update the invoice snapshot tests"],
          claims: [{ path: "internal/invoices", reason: "moving invoice generation to v2 pricing", at: ago(40) }],
        },
        {
          tool: "Codex", provider: "codex", session_id: "sim-codex-billing-live", checkout: "/Users/dev/code/billing-api-tests",
          branch: "chore/invoice-fixtures", started_at: ago(20), last_active_at: ago(6), goal: "add fixtures for the v2 invoice tests",
          restrictions: [], areas: ["testdata/invoices"], recent_edits: ["testdata/invoices/v2-basic.json"],
          todo: ["Add v2 fixtures for basic, discounted and multi-currency invoices"], claims: [],
        },
      ],
      messages: [
        {
          id: "M-3f9a1c2e", kind: "ask", from_session_id: "sim-codex-billing-live", from_tool: "Codex", to_session_id: "sim-claude-billing-live",
          text: "Will totals.go still round per line item? My fixtures assume it does.", release: [], at: ago(9), answered: true,
        },
        {
          id: "M-7b2d4e6f", kind: "reply", from_session_id: "sim-claude-billing-live", from_tool: "Claude Code", to_session_id: "sim-codex-billing-live",
          in_reply_to: "M-3f9a1c2e", text: "Yes, per line, then the invoice total. Keep the fixtures as they are.", release: [], at: ago(7),
        },
      ],
    }],
  };
}
