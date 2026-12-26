# Commit trailers

Catalyst's Git hook adds an `OpenBox-Session` trailer when it can identify the coding session. Use a trailer because it travels with the commit. A local Git note can help recover a stripped trailer but is not pushed by default.

## Inspect a commit

From the repository you want to inspect:

```bash
git show -s --format='%(trailers:key=OpenBox-Session,valueonly)' HEAD
```

- No output means no trailer was recovered by this command. A missing engine or failed stamp must still let the commit succeed.
- Several IDs can be valid after a squash. Preserve distinct trailers and avoid adding a second copy of the same one.
- A trailer contains an opaque session ID. It makes a claim anyone with commit access could write. Check [deploy attribution](../../../actions/openbox-git-action/README.md) before treating it as verified ownership.

## Test a change

From the Catalyst repository root:

```bash
go test -race -count=1 ./internal/adapters/common/git/...
```

[Lineage](../../../../docs/lineage.md) covers attribution across rewrites and merges.
