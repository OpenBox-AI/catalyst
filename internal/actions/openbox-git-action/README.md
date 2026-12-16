# Attribute a deployment

The Git action reads session trailers from the pushed commit or range. It can report one deploy with several sessions after a squash or merge. Use Git 2.24 or newer.

## Usage (CI)

1. Preview the event in the repository you intend to deploy. This requires the action binary on your path and no credentials.

```sh
openbox-git-action --sha "$(git rev-parse HEAD)" --dry-run
```

2. Check the attribution. **Inferred** means a session was named. **Attributed** requires a verified owner. **Unattributed** means no usable claim was found. Only use `verified_session_ids` when a join requires proof.
3. To emit the deploy, configure the CI secret store with the deploy agent's workload credentials and platform settings. In GitHub Actions:

```sh
openbox-git-action --sha "$GITHUB_SHA" --repo "$GITHUB_REPOSITORY" --environment production
```

Exit 2 means a usage or configuration error. Exit 0 can include a dropped telemetry delivery. Check the receiving platform before claiming delivery.

## Verify ownership

Verification is off by default. Configure `OPENBOX_OWNERSHIP_VERIFY=1`, the bare backend origin in `OPENBOX_OWNERSHIP_API_URL`, the deploy agent's `OPENBOX_AGENT_ID`, and a CI secret named `OPENBOX_ORG_API_KEY` limited to `read:agent_session`. Keep the runtime key and workload private key in the CI secret store too.

The [verifier](verifier.go) checks the authenticated agent and the returned session. A missing, mismatched, or unavailable witness cannot promote an inferred claim. See [Lineage](../../../docs/lineage.md) for trailer recovery and [wire mapping](../../../docs/mapping.md) for delivery.

## Test

From the repository root:

```sh
go test -count=1 ./internal/actions/openbox-git-action/...
```
