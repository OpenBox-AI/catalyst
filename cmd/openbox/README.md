# OpenBox Catalyst CLI

Start with [installation and setup](../../docs/getting-started.md). For CLI development, run these from the repository root:

```bash
go run ./cmd/openbox help
go run ./cmd/openbox version --json
```

## Authentication and registration

1. In Organization mode, run `openbox auth` from your own terminal to sign in.
2. Run `openbox init` for each selected provider using the [setup guide](../../docs/getting-started.md). Registration creates the provider identity. A name collision needs resolution before an existing identity can be reused.
3. Keep credentials out of arguments, logs and fixtures. See [credential storage](../../docs/credentials-and-secrets.md).

## The hook argv

These invocations belong to the provider's hook registration:

| Form | Purpose |
|---|---|
| `openbox hook <provider> [--home <abs dir>] [--managed] <event>` | Read one native event from stdin. Muse can need an explicit absolute home. The managed marker prevents duplicate checks from an older user-level install. |
| `openbox hook <provider> [--home <abs dir>] --fail-closed <event>` | Muse's deny-only failure handler. It can refuse a gated event even when the configuration or identity cannot be loaded. |

## Build and test

Use the [contributor commands](../../docs/contributing.md). Keep tests inside the [CLI test harness](testmain_test.go). A temporary home alone cannot isolate service installation, port checks, or system approval prompts.
