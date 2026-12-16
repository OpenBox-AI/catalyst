import { useCli, useDocument } from "../app-context";
import { isGitHooks } from "../cli/git-hooks";
import { Button } from "../ui/controls";
import { SettingRow } from "../ui/layout";
import { Badge, Card, ErrorNote, Spinner, ToolLogo, toolName } from "../ui/parts";

/**
 * Commit stamping for one repository: its two Git hooks are ready, or one click sets them up
 * (`git-hooks status`, `install`). The hooks are shared by every coding agent, so they are read and
 * installed without a provider. Each protected agent's identity is read on its own, and an agent is
 * named only when it cannot record commits.
 */
export default function CommitStamping({ repo, providers }: { repo: string; providers: string[] }) {
  const status = useDocument(["git-hooks", "status", "--repo", repo], isGitHooks);
  const install = useCli();
  // A previous success is not current evidence while checking or after a failed read.
  const verified = !status.loading && !status.error ? status.doc : null;

  async function setUp() {
    if (!verified?.can_install) return;
    install.setError(null);
    const out = await install.run(["git-hooks", "install", "--repo", repo]);
    if (out && out.kind !== "error" && (out.kind !== "document" || !isGitHooks(out.body) || !out.body.ready)) {
      install.setError("Setup did not finish both hooks. Try again.");
    }
    status.reload();
  }

  let control;
  if (install.busy) control = <Button size="sm" variant="secondary" disabled><Spinner />Set Up</Button>;
  else if (status.loading) control = <Badge>Checking…</Badge>;
  else if (status.error) control = <Button size="sm" variant="secondary" onClick={status.reload}>Check Again</Button>;
  else if (verified?.ready) control = <Badge tone="ok" dot>Ready</Badge>;
  else if (verified?.can_install) control = <Button size="sm" variant="secondary" onClick={() => void setUp()}>Set Up</Button>;
  else if (verified) control = <Badge tone="warn" dot>Needs Attention</Badge>;
  const blocked = verified && !verified.ready && !verified.can_install ? verified.hooks.filter((h) => h.state !== "ready").map((h) => h.detail).join(" ") : undefined;

  return (
    <Card title="Commit Stamping" label="Commit Stamping">
      <SettingRow className="items-center" title="Stamp commits with their session" description={blocked} control={control}>
        <div role="status" aria-live="polite">
          <ErrorNote message={install.error ?? status.error} />
        </div>
      </SettingRow>
      {verified?.ready && providers.map((p) => <Identity key={p} repo={repo} provider={p} />)}
    </Card>
  );
}

/** One agent's identity for the repository, shown only when it cannot record commits. */
function Identity({ repo, provider }: { repo: string; provider: string }) {
  const status = useDocument(["git-hooks", "status", "--repo", repo, "--provider", provider], isGitHooks);
  if (status.loading || status.error || !status.doc) return null;
  const attribution = status.doc.attribution?.provider === provider ? status.doc.attribution : null;
  if (attribution && attribution.state !== "unavailable") return null;
  return (
    <SettingRow
      className="items-center"
      icon={<ToolLogo provider={provider} small />}
      title={toolName(provider)}
      description={attribution?.detail ?? `This OpenBox did not report whether ${toolName(provider)} can record commits. Update OpenBox.`}
      control={<Badge tone="warn" dot>Can’t Record Commits</Badge>}
    />
  );
}
