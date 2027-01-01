# Lineage: session → commit → deploy

Lineage answers: *for this commit or deploy, which coding session produced it,
with which agent, and how sure are we?*

## How the chain is built

```mermaid
flowchart LR
  S["coding session<br/>(events, sealed at end)"]
  C(["commit"])
  D["Deploy event<br/>run_id = deploy-&lt;env&gt;-&lt;sha&gt;"]
  L[("deploy_session_links")]
  S -- "commit hook stamps<br/>OpenBox-Session: &lt;session&gt;" --> C
  C -- "openbox-git-action reads the trailer" --> D
  D --> L
  L --> S
```

1. The commit hook adds the session trailer and mirrors it to Git notes.
2. For an attributable agent commit, the post-commit hook also emits `commit_created`. This separate event is the evidence behind stronger grades.
3. The CI action sends a Deploy signal for the commit and environment. The platform links this deploy by reference. Only a sealed session can support attestation.

## Standalone commit records

Personal mode records the session scope and commit/tree hashes in local history when the identity is readable. It does not upload the commit, patch or message, backfill older commits, or produce platform attestation. A missing identity skips the observation while Git can still commit.

## How sure are we

| State | Means |
|---|---|
| `unattributed` | no trailer: a human commit, or a tool with no adapter. Shown as a gap, never a guess |
| `unverified` | the trailer names the session that was live, but the platform found no matching commit event from the deploying agent's session. A trailer can be hand-written, so this is a claim, not proof |
| `linked` | the deploying agent's own session sent a `commit_created` event matching the claim commit and session; the platform tied it to this deploy, but that session has not sealed (yet, or ever) |
| `attested` | the commit event is a leaf in that session's sealed Merkle root, signed with a publicly verifiable key -- the strongest guarantee the platform makes. `verified` (as a boolean) is true only in this state |

`inferred` is a different, narrower name that survives only inside
`openbox-git-action`'s own `Resolution.Status`: "session id(s) were recovered
from the push, but ownership of the pusher was not verified." That is a
question about who pushed; the four grades above are a question about what the
platform can prove about the commit itself. Do not conflate the two.

## Limits

Handwritten trailers, human commits and rewritten SHAs cannot prove agent authorship. `linked` requires matching platform commit evidence. `attested` additionally requires the event to be covered by a publicly verifiable session seal. A local HMAC, a missing session end or an event arriving after sealing cannot qualify. A deploy linked before the session ends can be upgraded after sealing.

## Join keys

| Link | Key |
|---|---|
| session | `workflow_id` = the agent's derived attribution id, `run_id` = the tool's session id |
| commit → session | the `OpenBox-Session` trailer |
| commit evidence → session | `claim_commit_sha`, `evidence_state` (the commit event's own grading state, joined by the claim commit and claim session id, not by `link.session_id`) |
| deploy → commit → session | `deploy_session_links (deploy_id, commit_sha, session_run_id, session_id, verified, source)` |
| deploy | `run_id = deploy-<env>-<sha>` |

A push containing commits from several sessions gets one link row per session.

## Reading it back

The platform exposes the chain from any starting point:
`GET /lineage/deploys`, `/lineage/commits/:sha` and
`/lineage/sessions/:id/chain`. The dashboard renders each hop with its
evidence. A deployed commit with no authoring session has no chain: the
commit view returns 404.

## Commit stamping is automatic

Claude Code, Codex and Muse set up Git hooks at session start in a repository and before an agent Git command. Existing hooks remain intact. Repositories with custom `core.hooksPath` need manual setup. Check **Rules → Link commits to chats** or run:

```sh
repo=$(git rev-parse --show-toplevel) &&
  openbox git-hooks status --repo "$repo" --json
```

Muse uses its shell tool-use ID to look up the session. A real Git hook test covers the lookup. Live Muse commit attribution remains unverified. [Provider evidence](coverage.md)

## Try it

```bash
# in a governed session, commit as usual, then:
git log -1 --format='%(trailers:key=OpenBox-Session,valueonly)'

# in CI, after the push
openbox-git-action --sha "$GITHUB_SHA" --repo "$GITHUB_REPOSITORY" --environment production
```

Add `--dry-run` to print the resolved event without sending it. Use `--base`
to resolve a specific commit range (`base..sha`).
