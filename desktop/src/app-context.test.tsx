// @vitest-environment jsdom
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { act, cleanup, fireEvent, screen, waitFor } from "@testing-library/react";
import { useState } from "react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { NestedSession, STATUS_SUMMARY_ARGS, useApp, useDocument, usePagedDocument, useScanController } from "./app-context";
import { isAttention, isReview, isSessionList, isStatus, type PageInfo, type ReviewDoc } from "./cli/types";
import { doc, fail, fakeCli, indexRefreshed, pageInfo, renderWith, sessionList, STALE_INDEX, STATUS, type Reply } from "./testing/harness";

const AS_OF_1 = "2026-11-11T09:00:00Z";
const AS_OF_2 = "2026-11-11T10:00:00Z";

/** One page of a review document whose single rule names the page it came from. */
const reviewPage = (label: string, number: number, as_of: string) => ({
  lines: [
    doc({
      window: "7d",
      since: "",
      settings_file: "",
      rules: [{ rule: label, kind: "rule", category: "c", blocked: 1, noisy: false, last_at: as_of }],
      page: { number, size: 10, total: 25, pages: 3, as_of } satisfies PageInfo,
    }),
  ],
});

/** Shows what usePagedDocument hands a screen and drives it with buttons. */
function Probe() {
  const [since, setSince] = useState("7d");
  const { doc: d, error, page, goTo, refresh } = usePagedDocument(["review", "--since", since], isReview, (r: ReviewDoc) => r.page);
  return (
    <div>
      <p>page {page}</p>
      <p>rows {d ? d.rules.map((r) => r.rule).join(",") : "none"}</p>
      {error && <p role="alert">{error}</p>}
      <button onClick={() => goTo(page + 1)}>next</button>
      <button onClick={refresh}>refresh</button>
      <button onClick={() => setSince("30d")}>30d</button>
    </div>
  );
}

beforeEach(() => window.localStorage.clear());
afterEach(cleanup);

function AttentionRefreshProbe({ args }: { args: string[] }) {
  const { documents } = useApp();
  const { doc: current } = useDocument(args, isAttention);
  return <>
    <p>{current?.as_of ?? "loading"}</p>
    <button onClick={documents.refreshPeriodic}>periodic</button>
    <button onClick={documents.refreshForeground}>foreground</button>
  </>;
}

it.each([
  { args: ["attention"], live: true },
  { args: ["attention", "--provider", "codex"], live: true },
  { args: ["attention", "--page", "2", "--as-of", AS_OF_1], live: false },
])("refreshes live attention but preserves a pinned page: $args", async ({ args, live }) => {
  const reply = (as_of: string) => ({ lines: [doc({ as_of, provider_counts: {}, total_groups: 0, total_items: 0, groups: [], page: { ...pageInfo(0, 1, 5), as_of } })] });
  const cli = fakeCli({ [args.join(" ")]: [reply(AS_OF_1), reply(AS_OF_2)] });
  renderWith(<AttentionRefreshProbe args={args} />, cli);
  await screen.findByText(AS_OF_1);
  fireEvent.click(screen.getByText("periodic"));
  if (live) await screen.findByText(AS_OF_2);
  expect(cli.calls).toHaveLength(live ? 2 : 1);
  fireEvent.click(screen.getByText("foreground"));
  await waitFor(() => expect(cli.calls).toHaveLength(live ? 3 : 1));
});

describe("usePagedDocument", () => {
  it("loads page 1 without paging flags and later pages with page 1's as_of", async () => {
    const cli = fakeCli({
      "review --since 7d": reviewPage("first", 1, AS_OF_1),
      [`review --since 7d --page 2 --as-of ${AS_OF_1}`]: reviewPage("second", 2, AS_OF_1),
      [`review --since 7d --page 3 --as-of ${AS_OF_1}`]: reviewPage("third", 3, AS_OF_1),
    });
    renderWith(<Probe />, cli);
    await screen.findByText("rows first");
    // Storing as_of from page 1 must not refetch page 1.
    await waitFor(() => expect(cli.argsOf()).toEqual(["review --since 7d"]));

    fireEvent.click(screen.getByText("next"));
    await screen.findByText("rows second");
    expect(screen.getByText("page 2")).toBeTruthy();
    fireEvent.click(screen.getByText("next"));
    await screen.findByText("rows third");
    expect(cli.argsOf()).toEqual([
      "review --since 7d",
      `review --since 7d --page 2 --as-of ${AS_OF_1}`,
      `review --since 7d --page 3 --as-of ${AS_OF_1}`,
    ]);
  });

  it("refresh returns to a fresh page 1 and takes its new as_of", async () => {
    const cli = fakeCli({
      "review --since 7d": [reviewPage("first", 1, AS_OF_1), reviewPage("fresh", 1, AS_OF_2)],
      [`review --since 7d --page 2 --as-of ${AS_OF_1}`]: reviewPage("second", 2, AS_OF_1),
      [`review --since 7d --page 2 --as-of ${AS_OF_2}`]: reviewPage("second again", 2, AS_OF_2),
    });
    renderWith(<Probe />, cli);
    await screen.findByText("rows first");
    fireEvent.click(screen.getByText("next"));
    await screen.findByText("rows second");

    fireEvent.click(screen.getByText("refresh"));
    await screen.findByText("rows fresh");
    expect(screen.getByText("page 1")).toBeTruthy();
    fireEvent.click(screen.getByText("next"));
    await screen.findByText("rows second again");
    expect(cli.argsOf()).toEqual([
      "review --since 7d",
      `review --since 7d --page 2 --as-of ${AS_OF_1}`,
      "review --since 7d",
      `review --since 7d --page 2 --as-of ${AS_OF_2}`,
    ]);
  });

  it("a new base argv starts again at page 1 with no as_of", async () => {
    const cli = fakeCli({
      "review --since 7d": reviewPage("week", 1, AS_OF_1),
      [`review --since 7d --page 2 --as-of ${AS_OF_1}`]: reviewPage("week 2", 2, AS_OF_1),
      "review --since 30d": reviewPage("month", 1, AS_OF_2),
      [`review --since 30d --page 2 --as-of ${AS_OF_2}`]: reviewPage("month 2", 2, AS_OF_2),
    });
    renderWith(<Probe />, cli);
    await screen.findByText("rows week");
    fireEvent.click(screen.getByText("next"));
    await screen.findByText("rows week 2");

    fireEvent.click(screen.getByText("30d"));
    await screen.findByText("rows month");
    expect(screen.getByText("page 1")).toBeTruthy();
    fireEvent.click(screen.getByText("next"));
    await screen.findByText("rows month 2");
    // Never a 30d call carrying the 7d page or as_of.
    expect(cli.argsOf()).toEqual([
      "review --since 7d",
      `review --since 7d --page 2 --as-of ${AS_OF_1}`,
      "review --since 30d",
      `review --since 30d --page 2 --as-of ${AS_OF_2}`,
    ]);
  });

  it("surfaces a CLI error for a page", async () => {
    const cli = fakeCli({
      "review --since 7d": reviewPage("first", 1, AS_OF_1),
      [`review --since 7d --page 2 --as-of ${AS_OF_1}`]: {
        lines: [JSON.stringify({ schema_version: 1, event: "error", code: "usage", message: "--as-of must be an RFC3339 time" })],
        code: 2,
      },
    });
    renderWith(<Probe />, cli);
    await screen.findByText("rows first");
    fireEvent.click(screen.getByText("next"));
    expect((await screen.findByRole("alert")).textContent).toBe("--as-of must be an RFC3339 time");
  });
});

function StdinProbe() {
  const [query, setQuery] = useState("alpha");
  const result = useDocument(["session", "list", "--query-stdin"], isSessionList, { query });
  return (
    <div>
      <p>{result.doc?.sessions[0]?.goal.text ?? "none"}</p>
      <button onClick={() => setQuery("beta")}>beta</button>
    </div>
  );
}

describe("document request input", () => {
  it("keeps search text in stdin and isolates cache entries by input", async () => {
    const cli = fakeCli({
      "session list --query-stdin": (stdin) => {
        const query = String((JSON.parse(stdin ?? "{}") as { query?: string }).query ?? "missing");
        return sessionList([{ session_id: query, session_ref: `sref1_${(query === "alpha" ? "a" : "b").repeat(64)}`, tool: "codex", project_root: "/r", updated_at: AS_OF_1,
          goal: { text: query, status: "active", revision: 1 }, active_constraints: 0, pending_extraction: false, pending_question: false }], pageInfo(1));
      },
    });
    renderWith(<StdinProbe />, cli);
    expect(await screen.findByText("alpha")).toBeTruthy();
    expect(cli.argsOf()).toEqual(["session list --query-stdin"]);
    expect(cli.calls[0]?.stdin).toBe(JSON.stringify({ query: "alpha" }));

    fireEvent.click(screen.getByText("beta"));
    expect(await screen.findByText("beta")).toBeTruthy();
    expect(cli.argsOf()).toEqual(["session list --query-stdin", "session list --query-stdin"]);
    expect(cli.calls[1]?.stdin).toBe(JSON.stringify({ query: "beta" }));
  });
});

function RaceProbe() {
  const sessions = useDocument(["session", "list"], isSessionList);
  const { documents } = useApp();
  return (
    <div>
      <p>{sessions.doc?.sessions[0]?.goal.text ?? "none"}</p>
      <button onClick={() => void documents.load(["session", "list"], isSessionList)}>reconcile</button>
    </div>
  );
}

describe("document request ordering", () => {
  it("does not let an older read overwrite a later reconciliation", async () => {
    const entry = (text: string) => ({ session_id: text, session_ref: `sref1_${(text === "old" ? "a" : "b").repeat(64)}`, tool: "codex", project_root: "/r", updated_at: AS_OF_1,
      goal: { text, status: "active", revision: 1 }, active_constraints: 0, pending_extraction: false, pending_question: false });
    const cli = fakeCli({ "session list": [sessionList([entry("old")]), sessionList([entry("new")])] });
    const releaseOld = cli.holdCall("session list", 0);
    renderWith(<RaceProbe />, cli);
    fireEvent.click(screen.getByText("reconcile"));
    expect(await screen.findByText("new")).toBeTruthy();
    await act(async () => releaseOld());
    expect(screen.queryByText("old")).toBeNull();
  });
});

/** A screen showing two index reads; the session list can be reloaded by hand. */
function IndexProbe() {
  const sessions = useDocument(["session", "list"], isSessionList);
  const status = useDocument(STATUS_SUMMARY_ARGS, isStatus);
  return (
    <div>
      <p>{sessions.doc ? `sessions ${sessions.doc.sessions.map((s) => s.session_id).join(",") || "none"}` : "sessions loading"}</p>
      <p>{status.doc ? `status ${status.doc.health}` : "status loading"}</p>
      {(sessions.error || status.error) && <p role="alert">{sessions.error ?? status.error}</p>}
      <button onClick={sessions.reload}>reload sessions</button>
    </div>
  );
}

describe("background index refresh", () => {
  const entry = (id: string) => ({ session_id: id, session_ref: `sref1_${"c".repeat(64)}`, tool: "codex", project_root: "/r", updated_at: AS_OF_1,
    goal: { text: "g", status: "active", revision: 1 }, active_constraints: 0, pending_extraction: false, pending_question: false });
  /** Reads report a stale index until `index refresh` has run once. */
  function staleUntilRefreshed(refresh: Reply) {
    let ingested = false;
    const index = () => (ingested ? {} : { index: STALE_INDEX });
    const cli = fakeCli({
      "session list": () => ({ lines: [doc({ sessions: ingested ? [entry("s-new")] : [], page: pageInfo(ingested ? 1 : 0), ...index() })] }),
      status: () => ({ lines: [JSON.stringify({ ...STATUS, health: ingested ? "ok" : "degraded", ...index() })] }),
      "index refresh": () => {
        if (refresh === indexRefreshed) ingested = true;
        return refresh;
      },
    });
    const count = (key: string) => cli.argsOf().filter((args) => args === key).length;
    return { cli, count };
  }
  const settle = () => act(async () => { await new Promise((resolve) => setTimeout(resolve, 20)); });

  it("starts one refresh for several stale reads, keeps showing them, and re-fetches the visible screen once", async () => {
    const { cli, count } = staleUntilRefreshed(indexRefreshed);
    const release = cli.hold("index refresh");
    renderWith(<IndexProbe />, cli);
    expect(await screen.findByText("sessions none")).toBeTruthy();
    expect(await screen.findByText("status degraded")).toBeTruthy();
    await waitFor(() => expect(count("index refresh")).toBe(1));

    // A stale read arriving while the refresh runs starts no second one.
    fireEvent.click(screen.getByText("reload sessions"));
    await waitFor(() => expect(count("session list")).toBe(2));
    await settle();
    expect(count("index refresh")).toBe(1);
    expect(screen.getByText("sessions none")).toBeTruthy();

    await act(async () => release());
    expect(await screen.findByText("sessions s-new")).toBeTruthy();
    expect(await screen.findByText("status ok")).toBeTruthy();
    await settle();
    expect(count("session list")).toBe(3);
    expect(count("status --summary")).toBe(2);
    expect(count("index refresh")).toBe(1);
  });

  it("starts no refresh when the index is fresh", async () => {
    const cli = fakeCli({ "session list": sessionList([entry("s-1")]), status: { lines: [JSON.stringify(STATUS)] } });
    renderWith(<IndexProbe />, cli);
    expect(await screen.findByText("sessions s-1")).toBeTruthy();
    expect(await screen.findByText("status ok")).toBeTruthy();
    await settle();
    expect(cli.argsOf()).not.toContain("index refresh");
    expect(cli.argsOf().filter((args) => args === "session list")).toHaveLength(1);
  });

  it("ignores a failed refresh: no error on screen and no re-fetch", async () => {
    const warn = vi.spyOn(console, "warn").mockImplementation(() => undefined);
    const { cli, count } = staleUntilRefreshed(fail("index_locked", "the read index is busy"));
    renderWith(<IndexProbe />, cli);
    expect(await screen.findByText("sessions none")).toBeTruthy();
    await waitFor(() => expect(count("index refresh")).toBe(1));
    await settle();
    expect(warn).toHaveBeenCalled();
    expect(screen.queryByRole("alert")).toBeNull();
    expect(count("session list")).toBe(1);
    expect(count("status --summary")).toBe(1);
    warn.mockRestore();
  });
});

function ScanProbe({ onHide }: { onHide: () => void }) {
  const scan = useScanController();
  const [clearError, setClearError] = useState("");
  return (
    <div>
      <p>run {scan.runId}</p>
      <p>scan {scan.status}</p>
      <p>report {scan.report?.summary.scanned ?? "none"}</p>
      <p>summary {scan.summary?.counts.findings ?? "none"}</p>
      <button onClick={() => void scan.start()}>start scan</button>
      <button onClick={() => {
        try {
          scan.clear();
        } catch (error) {
          setClearError(error instanceof Error ? error.message : String(error));
        }
      }}>clear scan</button>
      {clearError && <p role="alert">{clearError}</p>}
      <button onClick={onHide}>hide probe</button>
    </div>
  );
}

function ScanHost() {
  const [shown, setShown] = useState(true);
  return shown
    ? <ScanProbe onHide={() => setShown(false)} />
    : <button onClick={() => setShown(true)}>show probe</button>;
}

describe("application scan controller", () => {
  it("keeps one run across consumer unmounts and rejects a parallel start", async () => {
    const clean = readFileSync(join(__dirname, "cli/__fixtures__/scan__clean.json.golden"), "utf8").trim();
    const cli = fakeCli({ scan: { lines: [clean] } });
    const release = cli.hold("scan");
    renderWith(<ScanHost />, cli);

    fireEvent.click(screen.getByText("start scan"));
    await screen.findByText("scan running");
    fireEvent.click(screen.getByText("start scan"));
    expect(cli.argsOf()).toEqual(["scan"]);

    fireEvent.click(screen.getByText("hide probe"));
    fireEvent.click(screen.getByText("show probe"));
    expect(screen.getByText("scan running")).toBeTruthy();
    expect(screen.getByText("run 1")).toBeTruthy();

    await release();
    expect(await screen.findByText("scan complete")).toBeTruthy();
    expect(screen.getByText("report 1")).toBeTruthy();
    expect(cli.argsOf()).toEqual(["scan"]);
  });

  it("invalidates an in-flight scan before a failed strict persisted-summary removal", async () => {
    const findings = readFileSync(join(__dirname, "cli/__fixtures__/scan__findings.json.golden"), "utf8").trim();
    const cli = fakeCli({ scan: { lines: [findings] } });
    const release = cli.hold("scan");
    renderWith(<ScanHost />, cli);
    fireEvent.click(screen.getByText("start scan"));
    await screen.findByText("scan running");

    const originalRemove = Storage.prototype.removeItem;
    const remove = vi.spyOn(Storage.prototype, "removeItem").mockImplementation(function (this: Storage, key: string) {
      if (key === "openbox.last-scan-summary.v1") throw new Error("scan summary is locked");
      return originalRemove.call(this, key);
    });
    try {
      fireEvent.click(screen.getByText("clear scan"));
      expect((await screen.findByRole("alert")).textContent).toContain("scan summary is locked");
    } finally {
      remove.mockRestore();
      await act(async () => release());
    }
    expect(window.localStorage.getItem("openbox.last-scan-summary.v1")).toBeNull();
    fireEvent.click(screen.getByText("clear scan"));
    expect(screen.getByText("scan idle")).toBeTruthy();
  });

  it("restores only the persisted summary and clears memory and storage together", async () => {
    const findings = readFileSync(join(__dirname, "cli/__fixtures__/scan__findings.json.golden"), "utf8").trim();
    const first = renderWith(<ScanHost />, fakeCli({ scan: { lines: [findings] } }));
    fireEvent.click(screen.getByText("start scan"));
    expect(await screen.findByText("summary 1")).toBeTruthy();
    expect(screen.getByText("report 1")).toBeTruthy();
    first.unmount();

    renderWith(<ScanHost />, fakeCli({}));
    expect(screen.getByText("summary 1")).toBeTruthy();
    expect(screen.getByText("report none")).toBeTruthy();
    fireEvent.click(screen.getByText("clear scan"));
    expect(screen.getByText("summary none")).toBeTruthy();
    expect(window.localStorage.length).toBe(0);
  });

  it("does not let an in-flight scan repopulate memory or storage after clear", async () => {
    const clean = readFileSync(join(__dirname, "cli/__fixtures__/scan__clean.json.golden"), "utf8").trim();
    const cli = fakeCli({ scan: { lines: [clean] } });
    const release = cli.hold("scan");
    renderWith(<ScanHost />, cli);

    fireEvent.click(screen.getByText("start scan"));
    await screen.findByText("scan running");
    fireEvent.click(screen.getByText("clear scan"));
    expect(screen.getByText("scan idle")).toBeTruthy();
    await act(async () => release());

    expect(screen.getByText("scan idle")).toBeTruthy();
    expect(screen.getByText("report none")).toBeTruthy();
    expect(screen.getByText("summary none")).toBeTruthy();
    expect(window.localStorage.length).toBe(0);
  });
});

describe("a reader's poll", () => {
  /** A screen that reads the session list every 5 seconds while it is shown, as Sessions does. */
  function PolledProbe() {
    const { doc: list } = useDocument(["session", "list"], isSessionList, undefined, 5_000);
    return <p>{list ? "read" : "loading"}</p>;
  }
  /** The same screen inside a nested session over the same CLI, as the tours' example is shown. */
  function InNestedSession() {
    const { runCli, platform } = useApp();
    return <NestedSession runCli={runCli} platform={platform} storage={window.sessionStorage}><PolledProbe /></NestedSession>;
  }
  const listReads = (cli: ReturnType<typeof fakeCli>) => cli.argsOf().filter((args) => args === "session list").length;

  afterEach(() => vi.useRealTimers());

  it("reads again on its interval in the window's session", async () => {
    vi.useFakeTimers({ toFake: ["setInterval", "clearInterval"] });
    const cli = fakeCli({ "session list": sessionList([]) });
    renderWith(<PolledProbe />, cli);
    await screen.findByText("read");
    expect(listReads(cli)).toBe(1);
    act(() => vi.advanceTimersByTime(5_000));
    await waitFor(() => expect(listReads(cli)).toBe(2));
  });

  it("never reads again on a timer in a nested session, whose data does not change on its own", async () => {
    vi.useFakeTimers({ toFake: ["setInterval", "clearInterval"] });
    const cli = fakeCli({ "session list": sessionList([]) });
    renderWith(<InNestedSession />, cli);
    await screen.findByText("read");
    act(() => vi.advanceTimersByTime(65_000));
    await new Promise((done) => setTimeout(done, 50));
    expect(listReads(cli)).toBe(1);
  });
});
