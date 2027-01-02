# Temporary Tauri D-Bus patches

The three plugin releases pinned by [Desktop](../src-tauri/Cargo.toml) require
`zbus` 5. [RUSTSEC-2026-0724](https://rustsec.org/advisories/RUSTSEC-2026-0724.html)
requires 6.9.0 or later. Since RUSTSEC-2026-0752, the minimum is 6.12.0, which
the Desktop lock holds. Cargo resolves target-specific dependencies into the
shared lockfile even on macOS and Windows. These local patches move the Linux
and BSD callers to the async API and keep one patched version across the
plugins and `notify-rust`. Desktop's capabilities and plugin registration stay
unchanged.

## Sources and review

Each directory contains the desktop build inputs from the corresponding
crates.io archive, including the original license files, permission defaults
and embedded scripts. Verify the archive SHA-256 before comparing or refreshing
a patch. Each upstream crate is licensed under Apache-2.0 OR MIT.

| Crate | Version | Original archive SHA-256 |
| --- | --- | --- |
| [tauri-plugin-notification](https://crates.io/crates/tauri-plugin-notification/2.8.0) | 2.8.0 | `5bc6c194a95a535abdfbe3bc1af9a43935b8b9b29c216b8e71af8b59132703cf` |
| [tauri-plugin-opener](https://crates.io/crates/tauri-plugin-opener/2.7.2) | 2.7.2 | `53810be1b4fed22bb6ac3f4cab5a2b80d9391d1af436bda145607532bc0bb219` |
| [tauri-plugin-single-instance](https://crates.io/crates/tauri-plugin-single-instance/2.5.5) | 2.5.5 | `726b6da0dd5bd1344f84f4108a622c07d01923baacb5c803a605189672c5352f` |

The manifests use the published versions, disable publication, and select
`zbus` 6.9 with its default runtime and the previously available Unix helper
transport. Tauri regenerates permission schemas and command permissions.
Mobile projects, generated files, package documentation and nested lockfiles
are omitted.

- Notification adapts [upstream proposal 3792](https://github.com/tauri-apps/plugins-workspace/pull/3792)
  at `b5658b33da66493972e5430d80817897aaaa5079` for sending, closing and
  receiving action signals. It uses `notify-rust` 4.19 and `zbus::DynamicType`.
- Single instance adapts [upstream proposal 3759](https://github.com/tauri-apps/plugins-workspace/pull/3759)
  at `6ec1da4909b1ee17fdd52afbfeb518051419485b` for the Linux implementation
  and tests. Keep blocking D-Bus work and lock release outside the callback,
  which runs on the thread serving the connection.
- Opener drives both async proxies on its existing scoped thread. The file
  manager still receives all requested URIs and a failed call still retries
  the first item through the portal. The Linux integration test checks the
  URIs received by a test file manager.

## Verify and retire

From the repository root, verify the resolved version and all incoming edges
with `cargo tree --locked --manifest-path desktop/src-tauri/Cargo.toml --target all -i zbus`.
Run the Desktop checks. To exercise the Linux paths, use a Linux host with
Tauri build prerequisites and `dbus-run-session`. This temporary test workspace
starts from the Desktop lock and lets Cargo resolve the plugins' test dependencies.

```sh
testdir=$(mktemp -d)
cp -R desktop/patches/notification desktop/patches/opener desktop/patches/single-instance "$testdir/"
cp desktop/src-tauri/Cargo.lock "$testdir/"
(
  cd "$testdir" || exit 1
  set -e
  printf '%s\n' '[workspace]' 'resolver = "3"' 'members = ["opener", "notification", "single-instance"]' > Cargo.toml
  cargo tree -i zbus
  cargo test --locked --workspace --lib --tests
  dbus-run-session -- cargo test --locked --workspace --tests -- --ignored --test-threads=1
)
```

As each upstream plugin supports a patched release, update its exact pin,
remove its path override, directory and corresponding source inventory entries,
then regenerate the Desktop lock. Recheck the tree, Linux behavior, Desktop
build and both lockfile audits with yanked crates denied. Remove the generated
permission ignore rules when the last patch is gone.
