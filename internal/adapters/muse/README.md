# Muse Code adapter

[Connect Muse](../../../docs/getting-started.md) · [Provider coverage](../../../docs/coverage.md) · [Fleet policy](../../../deployments/managed/muse/README-mdm.md)

## Change a hook

1. Use Muse's native payload and [event mapping](mapper.go). Share provider-independent behavior through the common hook packages.
2. Check the expected answer for that event. Muse can discard an unsupported answer. A tool denial and a prompt block have different shapes. Its asynchronous post-tool hook can record an edit but cannot deliver an immediate overlap warning.
3. Keep the model-call gate separate from telemetry. The gate decides whether a request may proceed. The telemetry lane records what Muse subsequently reports.
4. Run the adapter tests from the repository root:

```bash
go test -race -count=1 ./internal/adapters/muse/...
```

## Verify on the host

- Test the native failure path as well as the successful hook. Muse's deny-only failure handler can respond when a gate fails. It cannot run if Muse skips the hook entirely.
- Check installation for the target OS. Muse keeps user-level hooks on macOS and Linux. [Managed settings](../../../deployments/managed/) documents the separate Windows path and its verification limits.
- Use [captured probe evidence](testdata/README.md) to distinguish behavior observed on a specific version from a unit-test expectation. Consult [coverage](../../../docs/coverage.md) before making a runtime assurance claim.
