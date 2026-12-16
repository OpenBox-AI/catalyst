// A sample trash for the tour and the web page: two ended sessions' leftovers and one running session's
// scratch, in the CLI's `openbox storage` shapes, so the real Storage page renders them. Restore, Empty Trash
// and the settings change this in-memory copy. Every path and size is made up.
import type { StorageItem, StorageSession, StorageStatusDoc } from "../../cli/storage-types";
import { STORY_AS_OF } from "./sample-story";

const NOW = Date.parse(STORY_AS_OF);
const HOUR = 3_600_000;
const ago = (hours: number) => new Date(NOW - hours * HOUR).toISOString().replace(/\.\d{3}Z$/, "Z");
const TMP = "/var/folders/7k/k2x9m1q50s3b8f4v6t0c2wq80000gn/T";

let serial = 0;
const id = (hoursAgo: number) => `${ago(hoursAgo).replace(/[-:]/g, "").slice(0, 15)}Z-${(0x1a2b3c00 + ++serial).toString(16)}`;

function seed(): { items: StorageItem[]; sessions: StorageSession[] } {
  serial = 0;
  const item = (key: string, provider: string, session: string, hoursAgo: number, path: string, kind: string, via: string, bytes: number): StorageItem =>
    ({ id: id(hoursAgo), original_path: path, kind, via, provider, session_id: session, session_key: key, trashed_at: ago(hoursAgo), bytes });
  const items = [
    item("3f9a0c1e7b24", "claude-code", "sim-claude-billing", 5, `${TMP}/openbox-scratch-501/3f9a0c1e7b24`, "dir", "scratch", 48_200_000),
    item("3f9a0c1e7b24", "claude-code", "sim-claude-billing", 5, `${TMP}/invoice-export-check.csv`, "file", "write", 2_400_000),
    item("3f9a0c1e7b24", "claude-code", "sim-claude-billing", 5, "/tmp/billing-api-clone", "dir", "shell", 312_000_000),
    item("a71c5e0d93b8", "codex", "sim-codex-portal", 30, `${TMP}/tmp.Qx81bD2kLm`, "dir", "mktemp", 6_800_000),
    item("a71c5e0d93b8", "codex", "sim-codex-portal", 30, `${TMP}/openbox-scratch-501/a71c5e0d93b8`, "dir", "scratch", 1_900_000),
  ];
  const ended = (key: string, provider: string, session: string, hoursAgo: number): StorageSession => ({
    key, provider, session_id: session, started_at: ago(hoursAgo + 2), last_seen: ago(hoursAgo), ended_at: ago(hoursAgo),
    scratch_dir: `${TMP}/openbox-scratch-501/${key}`, scratch_bytes: 0, asked: true, tracked: [],
  });
  const sessions: StorageSession[] = [
    ended("3f9a0c1e7b24", "claude-code", "sim-claude-billing", 5),
    ended("a71c5e0d93b8", "codex", "sim-codex-portal", 30),
    {
      key: "c40e8b2a6f17", provider: "claude-code", session_id: "sim-claude-openbox", started_at: ago(0.5), last_seen: ago(0.05),
      scratch_dir: `${TMP}/openbox-scratch-501/c40e8b2a6f17`, scratch_bytes: 21_500_000, asked: false,
      tracked: [
        { path: `${TMP}/approval-queue-bench`, kind: "dir", via: "shell", at: ago(0.3), exists: true, bytes: 88_000_000, movable: true },
        { path: "/Users/dev/Desktop/queue-notes.md", kind: "file", via: "write", at: ago(0.2), exists: true, bytes: 6_100, movable: false },
      ],
    },
  ];
  return { items, sessions };
}

/** A simulated Mac's storage: `history` false starts it empty, as on a Mac with no sessions yet. */
export function sampleStorage(history: boolean) {
  const start = history ? seed() : { items: [], sessions: [] };
  let items = start.items;
  const sessions = start.sessions;
  const config = { cleanup: true, retention_days: 7, session_tmpdir: true };
  const withPurge = (it: StorageItem): StorageItem => ({ ...it, purge_at: new Date(Date.parse(it.trashed_at) + config.retention_days * 24 * HOUR).toISOString().replace(/\.\d{3}Z$/, "Z") });
  const line = (doc: object) => JSON.stringify({ schema_version: 1, ...doc });

  function status(): string {
    const trash = items.map(withPurge).sort((a, b) => a.trashed_at.localeCompare(b.trashed_at) || a.original_path.localeCompare(b.original_path));
    const live = sessions.reduce((sum, s) => sum + s.scratch_bytes + s.tracked.filter((t) => t.exists).reduce((n, t) => n + t.bytes, 0), 0);
    const doc: Omit<StorageStatusDoc, "schema_version"> = {
      supported: true, config: { ...config }, trash_bytes: trash.reduce((n, it) => n + it.bytes, 0), live_bytes: live, trash, sessions,
      ...(history ? { last_purge: { at: ago(0.6), removed: 0, bytes: 0 } } : {}),
    };
    return line(doc);
  }

  /** Answers `storage …` (without --json), or undefined for another command. */
  return (args: string[]): { lines: string[]; code: number; stderr: string } | undefined => {
    if (args[0] !== "storage") return undefined;
    const ok = (doc: string) => ({ lines: [doc], code: 0, stderr: "" });
    const rest = args.slice(2);
    const flag = (name: string) => (rest.includes(name) ? rest[rest.indexOf(name) + 1] : undefined);
    const picked = (): StorageItem[] => {
      if (rest.includes("--all")) return items;
      const key = flag("--session");
      if (key) return items.filter((it) => it.session_key === key);
      return items.filter((it) => it.id === rest[0]);
    };
    switch (args[1]) {
      case "status":
        return ok(status());
      case "restore": {
        const chosen = picked();
        items = items.filter((it) => !chosen.includes(it));
        return ok(line({ restored: chosen.map(withPurge), failed: [] }));
      }
      case "empty": {
        const chosen = picked();
        items = items.filter((it) => !chosen.includes(it));
        return ok(line({ removed: chosen.map((it) => it.id), bytes: chosen.reduce((n, it) => n + it.bytes, 0), at: STORY_AS_OF }));
      }
      case "config": {
        const days = flag("--retention-days");
        const cleanup = flag("--cleanup");
        if (days) config.retention_days = Number(days);
        if (cleanup) config.cleanup = cleanup === "on";
        return ok(line({ ...config }));
      }
      default:
        return undefined;
    }
  };
}
