import type { CliTransport } from "../cli/bridge";
import type { SessionListDoc } from "../cli/types";

// Both preview modes use ten invented sessions. Assign the same sample origins
// to those records before filtering so searches never change their labels.
export function sampleWorkspace(inner: CliTransport): CliTransport {
  return {
    run(args, stdin, onLine, signal, submit) {
      if (args[0] !== "session" || args[1] !== "list" || !args.includes("--workspace-view"))
        return inner.run(args, stdin, onLine, signal, submit);
      const flag = (name: string) => args.includes(name) ? args[args.indexOf(name) + 1] : undefined;
      const view = flag("--workspace-view"), agent = flag("--workspace-agent"), state = flag("--state");
      const query = stdin ? (JSON.parse(stdin) as { query: string }).query.toLowerCase() : "";
      return inner.run(["session", "list"], undefined, line => {
        const doc = JSON.parse(line) as SessionListDoc;
        const sessions = doc.sessions.map((row, i) => ({
          ...row, ...(i >= 7 ? { origin: "unknown", origin_reason: "missing_evidence" }
            : i >= 4 ? { origin: "background", origin_reason: "provider_background" }
              : { origin: "user", origin_reason: "provider_user" }),
        })).filter(row => {
          if (agent && row.tool !== agent) return false;
          if (state && state !== (row.pending_question ? "needs-you" : "on-track")) return false;
          if (query && ![row.goal.text, row.project_root, row.session_id].some(text => text?.toLowerCase().includes(query))) return false;
          if (view === "chats") return row.origin === "user" || row.pending_question;
          return view === "all" || row.origin === (view === "unconfirmed" ? "unknown" : "background");
        });
        onLine(JSON.stringify({ ...doc, sessions, workspace_view: view, origin_version: 1,
          page: { ...doc.page, total: sessions.length, pages: 1 } }));
      }, signal);
    },
  };
}
