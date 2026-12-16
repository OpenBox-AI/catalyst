# Manage provider hooks on a fleet

Use these templates with your MDM or configuration management system. Local setup installs OpenBox's hook entries. IT owns the fleet's permissions, sandbox settings, and rollout. An administrator can remove a local installation.

## Where OpenBox's hooks go

| Provider | macOS and Linux | Windows |
|---|---|---|
| [Claude Code](claude-code/managed-settings.json) | macOS uses `/Library/Application Support/ClaudeCode/managed-settings.json`. Linux uses `/etc/claude-code/managed-settings.json`. | `C:\Program Files\ClaudeCode\managed-settings.json` |
| [Codex](codex/README-mdm.md) | `/etc/codex/requirements.toml` | The requirements file under `%ProgramData%\OpenAI\Codex`, or the location set by machine policy. |
| [Muse Code](muse/README-mdm.md) | User-level hooks. Administrator policy cannot carry the hooks. | `%ProgramFiles%\muse\hooks.json`. Verify on the target runtime. |

The [path resolver](../../internal/adapters/common/devconfig/managedpaths.go) owns the paths. Each managed handler must name the administrator-owned engine by absolute path. On macOS this is `/Library/Application Support/OpenBox/bin/openbox`, on Linux `/opt/openbox/bin/openbox`, and on Windows `%ProgramFiles%\OpenBox\openbox.exe`.

## Deploying

1. Back up existing managed files. Merge other owners' entries and retain stricter settings. A commented example does not set policy.
2. Choose the provider template. Replace the engine placeholder in every handler. Keep the engine and its parent directory writable only by administrators. Preserve the `--managed` marker.
3. For Codex, keep the managed block markers, enable hooks, and allow the gated hook at least 30 seconds to respond. For Claude Code, verify the deployed version supports the template's failure policy. For Muse, follow the [platform-specific checks](muse/README-mdm.md).
4. Deploy to a test machine first. Use the normal device-management channel to distribute the validated configuration.

## Verify

```sh
openbox doctor
openbox status --json
```

Verify the actual hook in each target tool. A managed status establishes where OpenBox found its entries. It does not certify every fleet policy or every native failure path. See [provider coverage](../../docs/coverage.md).
