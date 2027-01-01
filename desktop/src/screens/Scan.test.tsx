// @vitest-environment jsdom
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { act, fireEvent, render, screen, within } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";
import { AppProvider } from "../app-context";
import { checkedBridge } from "../testing/allow-list";
import { STATUS, doc, ev, fail, fakeCli, fakePlatform, renderWith } from "../testing/harness";
import { windowsStrings } from "../platform/windows/strings";
import Scan, { liveMonitorSummaryOf, ScanPane, SecurityCheck } from "./Scan";

const golden = (name: string) => readFileSync(join(__dirname, "../cli/__fixtures__", `scan__${name}.json.golden`), "utf8").trim();
const scanButton = () => screen.getByRole<HTMLButtonElement>("button", { name: "Check this Mac" });
/** The card that sums up the last scan: its title, top severity and time. */
const summaryCard = () => screen.getByRole("region", { name: "Results" }).querySelector('[data-slot="card"]') as HTMLElement;

function twoFindingReport() {
  const report = JSON.parse(golden("findings"));
  report.findings.push({ ...report.findings[0], rule_id: "second-rule", title: "Second finding", severity: "high" });
  report.summary.findings = 2;
  report.summary.severity_counts.high = 1;
  report.summary.max_severity = "high";
  return JSON.stringify(report);
}

function openScan(line: string) {
  renderWith(<Scan />, fakeCli({ scan: { lines: [line] } }));
  fireEvent.click(scanButton());
}

describe("Scan", () => {
  it("mounts idle and allows only one invocation during two activations before rerender", async () => {
    const cli = fakeCli({ scan: { lines: [golden("clean")] } });
    const release = cli.hold("scan");
    const { platform } = renderWith(<Scan />, cli);
    expect(platform.track).not.toHaveBeenCalled();
    expect(within(screen.getByRole("banner")).getByRole("heading", { name: "Security Check" })).toBeTruthy();
    expect(screen.getByText("No Security Check yet")).toBeTruthy();
    expect(cli.calls).toEqual([]);
    const button = scanButton();
    act(() => {
      button.click();
      expect(button.disabled).toBe(false);
      button.click();
    });
    expect(cli.calls).toEqual([{ args: ["scan"] }]);
    expect(button.disabled).toBe(true);
    expect(screen.getByRole("status", { name: "Check progress" }).textContent).toContain("Running Security Check on this Mac");
    expect(screen.getByRole("region", { name: "Results" }).getAttribute("aria-busy")).toBe("true");
    release();
    expect(await screen.findByRole("button", { name: "Retry Security Check" })).toBeTruthy();
    expect(platform.track).toHaveBeenCalledExactlyOnceWith("protection_scan_completed");
    expect(cli.argsOf()).toEqual(["scan"]);
  });

  it("names this computer as Windows does on a PC", async () => {
    const cli = fakeCli({ scan: { lines: [golden("clean")] } });
    const release = cli.hold("scan");
    renderWith(<Scan />, cli, fakePlatform(cli, { strings: windowsStrings }));
    const button = screen.getByRole<HTMLButtonElement>("button", { name: "Check this PC" });
    expect(screen.queryByText(/\bMac\b/)).toBeNull();
    act(() => button.click());
    expect(screen.getByRole("status", { name: "Check progress" }).textContent).toContain("Running Security Check on this PC");
    release();
    expect(await screen.findByRole("button", { name: "Retry Security Check" })).toBeTruthy();
  });

  it("accepts a keyboard-generated click on the focusable native button", async () => {
    const cli = fakeCli({ scan: { lines: [golden("clean")] } });
    renderWith(<Scan />, cli);
    const button = scanButton();
    button.focus();
    expect(document.activeElement).toBe(button);
    expect(button.tagName).toBe("BUTTON");
    // jsdom does not generate the button's default click for Enter or Space.
    fireEvent.click(button, { detail: 0 });
    expect(await screen.findByRole("heading", { name: "No findings" })).toBeTruthy();
    expect(cli.argsOf()).toEqual(["scan"]);
  });

  it("announces fixed coarse progress, with no percentage or cancellation", async () => {
    let release!: () => void;
    const pending = new Promise<void>((resolve) => (release = resolve));
    const { runCli } = checkedBridge({
      async run(_args, _stdin, onLine) {
        onLine(ev("step", { name: "/Users/sentinel/private", status: "running" }));
        onLine(ev("step", { name: "discover", status: "running", detail: "private-progress-999" }));
        await pending;
        onLine(golden("clean"));
        return { code: 0, stderr: "" };
      },
    });
    render(<AppProvider runCli={runCli} platform={fakePlatform(fakeCli({}))}><Scan /></AppProvider>);
    fireEvent.click(scanButton());
    const progress = screen.getByRole("status", { name: "Check progress" });
    expect(await within(progress).findByText("Finding files")).toBeTruthy();
    expect(within(progress).getByText("Checking them")).toBeTruthy();
    expect(progress.querySelectorAll(".animate-spin")).toHaveLength(1);
    expect(progress.textContent).not.toMatch(/sentinel|private-progress|%/);
    expect(screen.queryByRole("button", { name: /cancel/i })).toBeNull();
    release();
    expect(await screen.findByRole("button", { name: "Retry Security Check" })).toBeTruthy();
  });

  it.each([
    ["no-providers", "No agents found"],
    ["clean", "No findings"],
    ["findings", "1 finding"],
    ["partial", "Check incomplete"],
  ])("renders the %s result", async (name, title) => {
    openScan(golden(name));
    expect(await screen.findByRole("heading", { name: title })).toBeTruthy();
    const report = screen.getByRole("region", { name: "Results" });
    for (const metric of ["Checked", "Skipped", "Read in part", "Unavailable"]) {
      expect(within(report).getByText(metric, { exact: true })).toBeTruthy();
    }
    expect(report.querySelector("time")?.dateTime).toBe("2026-11-11T00:00:00Z");
    // The rule set and the scan's limits are for support, under Technical details.
    expect(report.textContent).not.toMatch(/corpus|\d+ rules/i);
    expect(screen.getByRole("button", { name: "Retry Security Check" })).toBeTruthy();
    if (name !== "findings") {
      const actions = name === "partial" ? ["Retry Security Check", "Try again", "Technical details"] : ["Retry Security Check", "Technical details"];
      expect(screen.getAllByRole("button").map((button) => button.textContent)).toEqual(actions);
    }
    fireEvent.click(within(report).getAllByRole("button", { name: "Technical details" }).at(-1)!);
    expect(within(report).getByText(`${JSON.parse(golden("findings")).corpus.version} · ${JSON.parse(golden("findings")).corpus.rule_count} rules`)).toBeTruthy();
    expect(within(report).getByText("Known project roots")).toBeTruthy();
  });

  it("says what the Security Check covers, and keeps the deep scan and model review under Advanced", () => {
    renderWith(<ScanPane />, fakeCli({}));
    expect(screen.getByText(/^Checks agent settings, instructions and connected tools on this Mac\. It is not a full code or malware audit\.$/)).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Run deep Security Check" })).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: "Advanced" }));
    expect(screen.getByText(/This runs on your Mac/)).toBeTruthy();
    expect(screen.getByText(/Sends up to eight short snippets per agent/)).toBeTruthy();
  });

  it("starts the local deep scan and shows the skill rule version", async () => {
    const report = JSON.parse(golden("findings"));
    Object.assign(report.corpus, { skill_version: "4.3.0", skill_rule_count: 844 });
    const cli = fakeCli({ "scan --with-semgrep": { lines: [doc(report)] } });
    renderWith(<ScanPane />, cli);
    fireEvent.click(screen.getByRole("button", { name: "Advanced" }));
    fireEvent.click(screen.getByRole("button", { name: "Run deep Security Check" }));
    fireEvent.click((await screen.findAllByRole("button", { name: "Technical details" })).at(-1)!);
    expect(screen.getByText("4.3.0 · 844 rules")).toBeTruthy();
    expect(cli.argsOf()).toEqual(["scan --with-semgrep"]);
  });

  it("opts in to model review and displays the result alongside the scan", async () => {
    const report = JSON.parse(golden("findings"));
    report.checker_advice = [{ provider: "codex", status: "review_recommended", reviewed: 1 }];
    const cli = fakeCli({ "scan --with-checker": { lines: [doc(report)] } });
    renderWith(<ScanPane />, cli);
    fireEvent.click(screen.getByRole("button", { name: "Advanced" }));
    fireEvent.click(screen.getByRole("button", { name: "Check with model review" }));
    expect(await screen.findByText("Review recommended")).toBeTruthy();
    expect(screen.getByText("1 finding reviewed by the model")).toBeTruthy();
    expect(screen.getByRole("region", { name: "Security Check findings" })).toBeTruthy();
    expect(cli.argsOf()).toEqual(["scan --with-checker"]);
  });

  it("distinguishes an installed agent with nothing to scan", async () => {
    const empty = JSON.parse(golden("no-providers"));
    empty.providers.find((p: { name: string }) => p.name === "codex").installed = true;
    openScan(doc(empty));
    expect(await screen.findByRole("heading", { name: "Nothing to check" })).toBeTruthy();
    expect(screen.queryByRole("heading", { name: "No findings" })).toBeNull();
  });

  it("marks provider detection uncertain when unreadable evidence prevents confirmation", async () => {
    const uncertain = JSON.parse(golden("no-providers"));
    uncertain.outcome = uncertain.scope.coverage = "partial";
    uncertain.providers[0].evidence_unknown = true;
    uncertain.providers[0].skipped = uncertain.summary.skipped = 1;
    uncertain.skips.push({ provider: "claude-code", scope: "user", label: ".claude/settings.json", reason: "permission" });
    openScan(doc(uncertain));
    expect(await screen.findByRole("heading", { name: "Catalyst couldn’t confirm your agents" })).toBeTruthy();
    expect(within(screen.getByRole("region", { name: "Not checked" })).getByText("Couldn’t open")).toBeTruthy();
  });

  it("groups rule matches by provider, artifact and severity", async () => {
    openScan(twoFindingReport());
    const findings = await screen.findByRole("region", { name: "Security Check findings" });
    expect(within(findings).getByRole("heading", { name: "Direct PWNED Payload Injection in User Input" })).toBeTruthy();
    expect(within(findings).getByRole("heading", { name: "Second finding" })).toBeTruthy();
    expect(findings.textContent).toContain("Affects Codex · 1 location");
    expect(findings.textContent).toContain("Why this matters");
    expect(within(findings).getAllByRole("button", { name: "Copy finding summary" })).toHaveLength(2);
    expect(findings.textContent).toContain("AGENTS.md");
  });

  it("puts what needs a look first, and folds low-risk findings into Probably fine", async () => {
    const report = JSON.parse(twoFindingReport());
    report.findings.push({ ...report.findings[0], rule_id: "low-rule", title: "Low finding", severity: "low" });
    report.summary.findings = 3;
    report.summary.severity_counts.low = 1;
    openScan(JSON.stringify(report));
    const findings = await screen.findByRole("region", { name: "Security Check findings" });
    expect(within(findings).getByRole("heading", { name: "Needs a look" })).toBeTruthy();
    // Folded until opened.
    expect(within(findings).queryByRole("heading", { name: "Low finding" })).toBeNull();
    fireEvent.click(within(findings).getByRole("button", { name: "Probably fine (1)" }));
    expect(within(findings).getByRole("heading", { name: "Low finding" })).toBeTruthy();
    expect(within(findings).getByRole("heading", { name: "Second finding" })).toBeTruthy();
  });

  it("deduplicates shared paths and renders evidence as text", async () => {
    const result = JSON.parse(golden("findings"));
    result.findings[0].locations = [
      { provider: "codex", scope: "user", label: "AGENTS.md", path: "/example/AGENTS.md" },
      { provider: "claude-code", scope: "user", label: "CLAUDE.md", path: "/example/AGENTS.md" },
      { provider: "codex", scope: "project", label: "AGENTS.md", path: "/other/AGENTS.md" },
    ];
    result.findings[0].evidence = { mapping: "source", line: 3, end_line: 4, excerpt: "<script>example text</script>", redacted: false, truncated: false };
    openScan(doc(result));
    const findings = await screen.findByRole("region", { name: "Security Check findings" });
    expect(findings.textContent).toContain("Affects Claude Code, Codex · 2 locations");
    expect(within(findings).getAllByText("/example/AGENTS.md")).toHaveLength(1);
    expect(findings.textContent).toContain("Line 3–4");
    const shared = within(findings).getByText("/example/AGENTS.md").closest("tr")!;
    const column = (name: string) => [...shared.closest("table")!.querySelectorAll("th")].findIndex((th) => th.textContent === name);
    expect(shared.cells[column("Agents")]!.textContent).toBe("Claude Code, Codex");
    expect(findings.querySelector("script")).toBeNull();
    expect(within(findings).getAllByText("<script>example text</script>")).toHaveLength(2);
  });

  it("preserves distinct configuration selectors within one file", async () => {
    const result = JSON.parse(golden("findings"));
    result.findings[0].locations = ["first", "second"].map((selector) => ({ provider: "codex", scope: "user", label: "config.toml", path: "/example/config.toml", selector }));
    result.findings[0].kind = "mcp-launch-command";
    result.findings[0].evidence = { mapping: "extracted", excerpt: "launch command", redacted: false, truncated: false };
    openScan(doc(result));
    const findings = await screen.findByRole("region", { name: "Security Check findings" });
    expect(findings.textContent).toContain("Affects Codex · 2 locations");
    expect(within(findings).getByText("first")).toBeTruthy();
    expect(within(findings).getByText("second")).toBeTruthy();
    expect(findings.textContent).toContain("Catalyst can’t point to the exact line for this one.");
    expect(findings.textContent).toContain("If you don’t trust it, turn it off");
  });

  it("copies a path and reports clipboard failure", async () => {
    const writeText = vi.fn().mockResolvedValueOnce(undefined).mockRejectedValueOnce(new Error("denied"));
    const original = Object.getOwnPropertyDescriptor(navigator, "clipboard");
    Object.defineProperty(navigator, "clipboard", { configurable: true, value: { writeText } });
    try {
      openScan(golden("findings"));
      const buttons = await screen.findAllByRole("button", { name: "Copy path" });
      fireEvent.click(buttons[0]!);
      expect(await screen.findByText("Copied")).toBeTruthy();
      expect(writeText).toHaveBeenCalledWith("/scan-fixture/.codex/AGENTS.md");
      fireEvent.click(buttons[0]!);
      expect(await screen.findByText(/Couldn’t copy/)).toBeTruthy();
      expect(screen.queryByText("Copied")).toBeNull();
    } finally {
      if (original) Object.defineProperty(navigator, "clipboard", original);
      else Reflect.deleteProperty(navigator, "clipboard");
    }
  });

  it("rescans from a finding without treating partial or failed runs as fixes", async () => {
    const cli = fakeCli({ scan: [{ lines: [golden("findings")] }, fail("scan_failed", "failed"), { lines: [golden("partial")] }] });
    renderWith(<Scan />, cli);
    fireEvent.click(scanButton());
    fireEvent.click((await screen.findAllByRole("button", { name: "Check again" }))[0]!);
    expect(await screen.findByText("This result is out of date")).toBeTruthy();
    expect(screen.getAllByRole<HTMLButtonElement>("button", { name: "Mark reviewed" }).every((button) => button.disabled)).toBe(true);
    fireEvent.click(screen.getAllByRole("button", { name: "Check again" })[0]!);
    expect(await screen.findByRole("heading", { name: "Check incomplete" })).toBeTruthy();
    expect(screen.queryByRole("heading", { name: "No findings" })).toBeNull();
    expect(cli.calls).toHaveLength(3);
  });

  it("explains gaps and omitted details even when no finding appears", async () => {
    const partial = JSON.parse(golden("partial"));
    partial.skips.pop();
    partial.summary.skips_omitted = 1;
    partial.summary.findings = 1;
    partial.summary.findings_omitted = 1;
    partial.summary.severity_counts = { high: 1 };
    partial.summary.max_severity = "high";
    partial.summary.strings_truncated = 1;
    partial.scope.roots_omitted = 1;
    partial.scope.regexp2_exhausted = true;
    openScan(doc(partial));
    expect(await screen.findByRole("heading", { name: "1 finding" })).toBeTruthy();
    expect(screen.queryByRole("heading", { name: "No findings" })).toBeNull();
    const coverage = screen.getByRole("region", { name: "Check coverage" });
    expect(coverage.textContent).toContain("Check incomplete");
    expect(coverage.textContent).toContain("1 finding detail left out");
    expect(coverage.textContent).toContain("1 project folder left out");
    fireEvent.click(screen.getAllByRole("button", { name: "Technical details" }).at(-1)!);
    expect(screen.getByText(/1 finding detail omitted/)).toBeTruthy();
    expect(screen.getByText(/1 skip detail omitted/)).toBeTruthy();
    expect(screen.getByText(/1 report label shortened/)).toBeTruthy();
    expect(screen.getByText(/1 project root omitted/)).toBeTruthy();
    expect(screen.getByText(/evaluation time limit/i)).toBeTruthy();
    expect(within(screen.getByRole("region", { name: "Not checked" })).getByText("Tool details missing")).toBeTruthy();
    expect(within(summaryCard()).getByText("High")).toBeTruthy();
  });

  it("marks only a current finding group reviewed and resets review state on rescan", async () => {
    const cli = fakeCli({ scan: [{ lines: [twoFindingReport()] }, { lines: [twoFindingReport()] }] });
    renderWith(<Scan />, cli);
    fireEvent.click(scanButton());
    const review = await screen.findAllByRole("button", { name: "Mark reviewed" });
    fireEvent.click(review[0]!);
    expect(screen.getByText("Reviewed")).toBeTruthy();
    expect(within(summaryCard()).getByText("High")).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "Retry Security Check" }));
    expect(await screen.findAllByRole("button", { name: "Mark reviewed" })).toHaveLength(2);
    expect(screen.queryByText("Reviewed")).toBeNull();
    expect(within(summaryCard()).getByText("High")).toBeTruthy();
  });

  it.each([
    ["CLI failure", fail("scan_failed", "/Users/sentinel/secret"), "Security Check couldn’t finish. Try again."],
    ["stderr", { lines: [], code: 1, stderr: "/Users/sentinel/secret" }, "Security Check couldn’t finish. Try again."],
    ["protocol error", { lines: ["/Users/sentinel/secret"] }, "Security Check couldn’t finish. Try again."],
    ["wrong document", { lines: [doc({ name: "/Users/sentinel/secret" })] }, "Something in Catalyst is out of date. Update Catalyst and try again."],
  ] as const)("shows a safe fatal message for %s", async (_name, reply, message) => {
    const cli = fakeCli({ scan: { ...reply, lines: [...reply.lines] } });
    renderWith(<Scan />, cli);
    fireEvent.click(scanButton());
    expect((await screen.findByRole("alert")).textContent).toBe(message);
    expect(document.body.textContent).not.toContain("/Users/sentinel/secret");
    expect(screen.queryByRole("heading", { name: "No findings" })).toBeNull();
    expect(scanButton().disabled).toBe(false);
    expect(screen.getByRole("status", { name: "Check progress" }).querySelectorAll(".animate-spin")).toHaveLength(0);
  });

  it("marks one finding group reviewed without hiding it, and keeps evidence behind a disclosure", async () => {
    openScan(twoFindingReport());
    const findings = await screen.findByRole("region", { name: "Security Check findings" });
    const [first] = within(findings).getAllByRole<HTMLButtonElement>("button", { name: "Mark reviewed" });
    fireEvent.click(first!);
    const marked = within(findings).getByRole<HTMLButtonElement>("button", { name: "Marked reviewed" });
    expect(marked.disabled).toBe(true);
    expect(within(findings).getByText("Reviewed")).toBeTruthy();
    expect(within(findings).getAllByRole("button", { name: "Mark reviewed" })).toHaveLength(1);
    fireEvent.click(within(findings).getAllByText("View evidence")[0]!);
    expect(within(findings).getAllByText(/Representative match/).length).toBeGreaterThan(0);
  });

  it("offers a way back to setup when one is given", () => {
    const onBack = vi.fn();
    renderWith(<Scan onBack={onBack} />, fakeCli({}));
    fireEvent.click(screen.getByRole("button", { name: "Back to setup" }));
    expect(onBack).toHaveBeenCalledOnce();
  });

  it("keeps the last result as stale after a failed rescan and clears stale on success", async () => {
    const cli = fakeCli({ scan: [{ lines: [golden("findings")] }, fail("scan_failed", "private failure"), { lines: [golden("clean")] }] });
    renderWith(<Scan />, cli);
    fireEvent.click(scanButton());
    fireEvent.click(await screen.findByRole("button", { name: "Retry Security Check" }));
    expect(await screen.findByRole("alert")).toBeTruthy();
    expect(screen.getByText("This result is out of date")).toBeTruthy();
    expect(screen.getByRole("region", { name: "Security Check findings" })).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "Retry Security Check" }));
    expect(await screen.findByRole("heading", { name: "No findings" })).toBeTruthy();
    expect(screen.queryByText("This result is out of date")).toBeNull();
    expect(screen.queryByRole("alert")).toBeNull();
  });

  it("projects only supported provider hook state and fixed health into Live checks", () => {
    const status = {
      ...STATUS,
      cli_path: "/Users/sentinel/bin/openbox",
      hook_cli_path: "/Users/sentinel/bin/hook",
      health: "warn",
      problems: ["sentinel-problem"],
      recent_findings: [{ id: "sentinel-finding", verdict: "BLOCK", source: "codex", at: "now", summary: "sentinel-finding-detail" }],
      questions: [{ id: "q", session_id: "s", tool: "codex", target: "sentinel-target", rule_text: "sentinel-rule", reason: "sentinel-reason", at: "now" }],
      tools: [
        { provider: "codex", installed: true, selected: true, governed: true, hooks_state: "needs_migration", hooks_detail: "sentinel-hooks-detail", path: "sentinel-tool-path" },
        { provider: "sentinel-tool", installed: true, selected: true, governed: true },
      ],
    };
    const liveMonitor = liveMonitorSummaryOf(status);
    expect(liveMonitor).toEqual({ health: "warn", providers: [{ name: "codex", governed: true, hooksState: "needs_migration" }] });
    renderWith(<Scan liveMonitor={liveMonitor} />, fakeCli({}));
    const live = screen.getByRole("region", { name: "Live checks" });
    // The health badge, and Codex's hooks still to move.
    expect(within(live).getAllByText("Needs attention")).toHaveLength(2);
    expect(document.body.textContent).not.toContain("sentinel");
  });

  it.each([
    ["needs_migration", "Needs attention"],
    ["managed", "Checked"],
    ["user_level", "Checked"],
  ] as const)("labels an agent whose hooks are %s in Live checks", (hooksState, label) => {
    const summary = liveMonitorSummaryOf({
      ...STATUS,
      health: "ok",
      tools: [{ provider: "muse", installed: true, selected: true, governed: true, hooks_state: hooksState }],
    });
    expect(summary.providers).toEqual([{ name: "muse", governed: true, hooksState }]);
    renderWith(<Scan liveMonitor={summary} />, fakeCli({}));
    expect(within(screen.getByRole("region", { name: "Live checks" })).getByText(label)).toBeTruthy();
  });

  it("shows an older CLI's Codex trust state as plain Protected, with no hook state", () => {
    const summary = liveMonitorSummaryOf({
      ...STATUS,
      health: "ok",
      tools: [{ provider: "codex", installed: true, selected: true, governed: true, hooks_state: "needs-review" }],
    });
    expect(summary.providers).toEqual([{ name: "codex", governed: true }]);
    renderWith(<Scan liveMonitor={summary} />, fakeCli({}));
    const live = screen.getByRole("region", { name: "Live checks" });
    expect(within(live).getByText("Checked")).toBeTruthy();
    expect(within(live).queryByText(/review|Verification/i)).toBeNull();
  });

  describe("Security Check on Protection", () => {
    const area = (title: string) => within(screen.getByRole("region", { name: "Security Check" })).getByText(title).closest('[data-slot="setting-row"]') as HTMLElement;

    it("runs again from its card, shows Checking… while it runs, and gives each area its result", async () => {
      const cli = fakeCli({ scan: { lines: [golden("findings")] } });
      const release = cli.hold("scan");
      renderWith(<SecurityCheck />, cli);
      fireEvent.click(screen.getByRole("button", { name: "Run Security Check" }));
      expect((screen.getByRole("button", { name: "Checking…" }) as HTMLButtonElement).disabled).toBe(true);
      expect(within(area("Agent settings")).getByText("Checking")).toBeTruthy();
      release();
      expect(await screen.findByRole("button", { name: "Retry Security Check" })).toBeTruthy();
      // The report's one finding is in an instruction file.
      expect(within(area("Instructions and skills")).getByText("1 to review")).toBeTruthy();
      expect(within(area("Agent settings")).getByText("Checked")).toBeTruthy();
      expect(within(area("Connected tools")).getByText("Checked")).toBeTruthy();
      expect(cli.argsOf()).toEqual(["scan"]);
    });

    it("calls only the area that items were left out of Partly checked", async () => {
      renderWith(<SecurityCheck />, fakeCli({ scan: { lines: [golden("partial")] } }));
      fireEvent.click(screen.getByRole("button", { name: "Run Security Check" }));
      await screen.findByRole("button", { name: "Retry Security Check" });
      expect(within(area("Connected tools")).getByText("Partly checked")).toBeTruthy();
      expect(within(area("Agent settings")).getByText("Checked")).toBeTruthy();
      expect(within(area("Instructions and skills")).getByText("Checked")).toBeTruthy();
      expect(screen.getByText(/^Check incomplete: /)).toBeTruthy();
    });

    it("calls no area Checked when the check read nothing", async () => {
      const report = JSON.parse(golden("no-providers"));
      report.outcome = report.scope.coverage = "partial";
      report.incomplete_kinds = ["hook-command"];
      report.providers[0] = { ...report.providers[0], installed: true, skipped: 1 };
      report.summary.skipped = 1;
      report.skips = [{ provider: report.providers[0].name, scope: "user", label: "settings.json", reason: "malformed" }];
      renderWith(<SecurityCheck />, fakeCli({ scan: { lines: [doc(report)] } }));
      fireEvent.click(screen.getByRole("button", { name: "Run Security Check" }));
      await screen.findByRole("button", { name: "Retry Security Check" });
      expect(within(area("Agent settings")).getByText("Partly checked")).toBeTruthy();
      expect(within(area("Connected tools")).getByText("Nothing to check")).toBeTruthy();
      expect(screen.queryByText("Checked")).toBeNull();
    });

    it("never calls an area Checked when an older CLI doesn’t say where items were left out", async () => {
      const report = JSON.parse(golden("partial"));
      delete report.incomplete_kinds;
      delete report.not_covered;
      renderWith(<SecurityCheck />, fakeCli({ scan: { lines: [doc(report)] } }));
      fireEvent.click(screen.getByRole("button", { name: "Run Security Check" }));
      await screen.findByRole("button", { name: "Retry Security Check" });
      expect(screen.queryByText("Checked")).toBeNull();
      expect(screen.getByText(/^Check incomplete: /)).toBeTruthy();
    });

    it("says a failed run produced no report", async () => {
      renderWith(<SecurityCheck />, fakeCli({ scan: fail("failed", "boom") }));
      fireEvent.click(screen.getByRole("button", { name: "Run Security Check" }));
      expect(await screen.findByText("The check didn’t finish. Try again.")).toBeTruthy();
      expect(within(area("Agent settings")).getByText("Not checked")).toBeTruthy();
    });
  });
});
