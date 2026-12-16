# Supervisor unit examples

These launchd and systemd files are examples with placeholder paths. The installer renders each real unit for the developer's account using [laneservice](../internal/cli/laneservice/). Edit and test that package when changing a service.

1. [Configure the coding tool](../docs/getting-started.md). Setup writes the unit, starts it, checks readiness, and then routes the tool.
2. Check the result on the configured machine:

```sh
openbox doctor
```

3. For recovery or removal, follow [Operations](../docs/operations.md). Older gateway examples remain here to identify legacy installations.

Windows Desktop uses per-user scheduled tasks. Resources runs on macOS and Linux only.
