#!/usr/bin/env bash
# Append the generated directory to GITHUB_PATH to guard subsequent build steps.
set -euo pipefail
cd "$(git rev-parse --show-toplevel)"
while IFS= read -r -d '' file; do
  # Only the isolated device-key bridge and its capability probe use
  # CryptoKit. Ordinary Go, Rust and desktop builds still cannot invoke Swift.
  case "$file" in
    internal/relaykey/native/relaykey.swift|scripts/relay-ca-key-probe.swift) continue ;;
  esac
  if [[ -f "$file" ]]; then echo "First-party Swift source: $file" >&2; exit 1; fi
done < <(git ls-files -co --exclude-standard -z -- '*.swift' Package.resolved)
dir="$1"
mkdir -p "$dir"
for name in swift swiftc swift-build swift-test swift-package swift-run; do
  cat > "$dir/$name" <<'GUARD'
#!/bin/sh
echo "Swift tool invocation blocked: $0" >&2
touch "$(dirname "$0")/invoked"
exit 78
GUARD
  chmod +x "$dir/$name"
done
