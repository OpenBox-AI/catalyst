import type { CliTransport } from "../../cli/bridge";
import type { AttentionDoc, AttentionGroup, SessionDoc } from "../../cli/types";
import { NO_INGEST } from "../../cli/index-freshness";

type Record = { doc: SessionDoc; answer?: (allow: boolean) => void };
const prefix = "sref1_fedcba98";
const flag = (args: string[], name: string) => args.includes(name) ? args[args.indexOf(name) + 1] : undefined;

/** Scoped to one simulator. Never resolve a live run to the project's sample history. */
export class WorkspaceGovernance {
  private records = new Map<string, Record>();
  clear() { this.records.clear(); }
  cancel(run: string) {
    const record = this.records.get(run);
    if (!record) return;
    record.answer = undefined;
    record.doc.questions = [];
  }
  ask(run: string, tool: string, project_root: string, answer: (allow: boolean) => void) {
    const id = crypto.randomUUID();
    const session_ref = this.records.get(run)?.doc.session_ref ?? prefix + (id + crypto.randomUUID()).replaceAll("-", "").slice(0, 56);
    const session_id = "sim-workspace-" + run;
    const question_id = "q-" + crypto.randomUUID().slice(0, 6);
    const doc: SessionDoc = {
      schema_version: 1, session_id, session_ref, project_root, tool, prompt_revision: 1,
      goal: { text: "Review the protected README", revision: 1, status: "active" },
      constraints: [{ authority: "accepted", source: "repo", text: "Ask before editing README.md", id: "C-1", uid: "readme", revision: 1, released: false }],
      questions: [{
        id, question_id, provider: tool, session_ref, kind: "rule", asked_at: new Date().toISOString(),
        summary: "Simulated edit to protected README.md", target: "README.md",
        reason: "A project rule requires confirmation before editing this file.",
        action: { type: "answer", session_ref, question_id },
      }],
    };
    this.records.set(run, { doc, answer });
    return session_id;
  }

  private attention(doc: AttentionDoc, args: string[]) {
    const groups: AttentionGroup[] = [];
    const provider = flag(args, "--provider");
    for (const { doc: session } of this.records.values()) {
      const { session_ref, session_id, tool, project_root, goal, questions } = session;
      const item = questions?.[0];
      const ref = flag(args, "--session-ref");
      if (!item || (provider && tool !== provider) || (ref && session_ref !== ref)) continue;
      groups.push({ session_ref, session_id, provider: tool, project_root, project: project_root.split(/[\\/]/).pop() || project_root,
        goal: goal.text, kind: item.kind, last_activity: item.asked_at, item_count: 1, remaining_items: 0, items: [item],
        route: { type: "open_session", session_ref } });
      doc.provider_counts[tool] = (doc.provider_counts[tool] ?? 0) + 1;
    }
    if (!groups.length) return doc;
    doc.total_items += groups.length;
    doc.total_groups += groups.length;
    const number = Number(flag(args, "--page")) || 1;
    doc.page = { ...doc.page, number, total: doc.total_groups, pages: Math.ceil(doc.total_groups / 5) };
    doc.groups = [...groups.reverse(), ...doc.groups].slice((number - 1) * 5, number * 5);
    return doc;
  }

  transport(base: CliTransport): CliTransport {
    return { run: async (argv, stdin, emit, signal, submit) => {
      const args = argv.filter(arg => arg !== NO_INGEST);
      if (args[0] === "attention" && args[1] !== "notifications" && !args.includes("resolved")) {
        return base.run(argv, stdin, line => emit(JSON.stringify(this.attention(JSON.parse(line), args))), signal, submit);
      }
      const ref = flag(args, "--session-ref");
      const id = flag(args, "--session");
      if (!ref?.startsWith(prefix) && !id?.startsWith("sim-workspace-")) return base.run(argv, stdin, emit, signal, submit);
      const record = [...this.records.values()].find(({ doc }) => ref ? doc.session_ref === ref : doc.session_id === id);
      const doc = record?.doc;
      const respond = (body: object, code = 0) => {
        emit(JSON.stringify({ schema_version: 1, ...body }));
        return { code, stderr: "" };
      };
      if (doc && args[0] === "session" && args[1] === "show") return respond(doc);
      if (doc && args[0] === "timeline" && !args.some(a => ["--activity-id", "--evidence-id", "--raw", "--raw-fresh", "--turns-stdin"].includes(a))) {
        return respond({ mode: "list", projection_version: 2, session_ref: doc.session_ref, snapshot: doc.session_ref,
          recorded_as_of: new Date().toISOString(), items: [], groups: [], session: { instruction_files: [] },
          page: { next_cursor: "", size: 25, total: 0 } });
      }
      if (record?.answer && ref && args[0] === "session" && args[1] === "answer" &&
          record.doc.questions?.[0]?.question_id === args.at(-2) && ["continue", "stop"].includes(args.at(-1)!)) {
        record.answer(args.at(-1) === "continue");
        record.answer = undefined;
        record.doc.questions = [];
        return respond({ event: "result", ok: true });
      }
      return respond({ event: "result", ok: false, message: "Simulated request expired or unavailable." }, 1);
    } };
  }
}
