# Attribute a deployment

The Git action reads session trailers from the pushed commit or range. It can report one deploy with several sessions after a squash or merge.

## Usage (CI)

1. From the Catalyst repository root, run `go build ./cmd/openbox-git-action` and put the binary on your path.
2. Preview the event in the repository you intend to deploy. This needs no credentials.

```sh
openbox-git-action --sha "$(git rev-parse HEAD)" --dry-run
```

3. Check `status` in the output. `inferred` means a session was named. `unattributed` means no usable claim was found. A preview never checks ownership, so it cannot show `attributed`, which requires a verified owner. Only use `verified_session_ids` when a join requires proof.
4. In the GitHub repository you deploy, open the Actions settings and add two variables: `OPENBOX_BASE_URL` (the Core address) and `OPENBOX_AGENT_ID` (the deploy agent's ID). Add two secrets: `OPENBOX_API_KEY` and `OPENBOX_WORKLOAD_PRIVATE_KEY`.
5. Add this job to the deploy workflow. Change `deploy` to the name of your deploy job, so that only a successful deploy is recorded. The full history lets the action read the commits behind a merge.

```yaml
attribute-deploy:
  needs: deploy
  runs-on: ubuntu-latest
  permissions:
    contents: read
  steps:
    - uses: actions/checkout@11d5960a326750d5838078e36cf38b85af677262 # v4
      with:
        fetch-depth: 0
    - uses: actions/checkout@11d5960a326750d5838078e36cf38b85af677262 # v4
      with:
        repository: OpenBox-AI/catalyst
        ref: v0.3.4 # the release you use
        path: catalyst
    - uses: actions/setup-go@40f1582b2485089dde7abd97c1529aa768e1baff # v5
      with:
        go-version-file: catalyst/go.mod
        cache: false
    - run: go build -C catalyst -o "$RUNNER_TEMP/openbox-git-action" ./cmd/openbox-git-action
      env:
        GOWORK: "off"
    - run: '"$RUNNER_TEMP/openbox-git-action" --sha "$GITHUB_SHA" --repo "$GITHUB_REPOSITORY" --environment production'
      env:
        OPENBOX_BASE_URL: ${{ vars.OPENBOX_BASE_URL }}
        OPENBOX_AGENT_ID: ${{ vars.OPENBOX_AGENT_ID }}
        OPENBOX_API_KEY: ${{ secrets.OPENBOX_API_KEY }}
        OPENBOX_WORKLOAD_PRIVATE_KEY: ${{ secrets.OPENBOX_WORKLOAD_PRIVATE_KEY }}
```

Change the job if one of these applies:

- **A push adds several commits.** Without `--base`, the action reads only the last commit, or the commits behind it if it is a merge. Add `--base` with the last commit you deployed before this one.
- **The workflow deploys a commit other than `GITHUB_SHA`**, as `workflow_run` workflows often do. Use that commit as `ref` in the first checkout and in `--sha`.
- **The secrets belong to a GitHub environment.** Add `environment:` with its name to the job.

Exit 2 means a usage or configuration error, or a commit that Git cannot find. Exit 0 can include a dropped telemetry delivery. Check the receiving platform before claiming delivery.

## Verify ownership

Verification is off by default. Configure `OPENBOX_OWNERSHIP_VERIFY=1`, the bare backend origin in `OPENBOX_OWNERSHIP_API_URL`, the deploy agent's `OPENBOX_AGENT_ID`, and a CI secret named `OPENBOX_ORG_API_KEY` limited to `read:agent_session`. In GitHub Actions, pass all four in the `env` of the last step above. Keep the runtime key and workload private key in the CI secret store too.

The [verifier](verifier.go) checks the authenticated agent and the returned session. A missing, mismatched, or unavailable witness cannot promote an inferred claim. See [Lineage](../../../docs/lineage.md) for trailer recovery and [wire mapping](../../../docs/mapping.md) for delivery.

## Test

From the repository root:

```sh
go test -count=1 ./internal/actions/openbox-git-action/...
```
