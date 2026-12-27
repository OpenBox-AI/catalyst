#!/usr/bin/env bash
# Exercise the real installer with isolated downloads, PATH, HOME and destinations.
# No network, real OpenBox binary, provider configuration or system installation.
set -euo pipefail
repo="$(cd "$(dirname "$0")/.." && pwd)"
exec python3 - "$repo/install.sh" "$@" <<'PY'
import hashlib
import io
from pathlib import Path
import shutil
import subprocess
import sys
import tarfile
import tempfile
import unittest

INSTALLER = Path(sys.argv.pop(1)).resolve()
BASH = shutil.which("bash")
HASH_TOOL = shutil.which("sha256sum") or shutil.which("shasum")


class InstallerTests(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory(prefix="openbox-install-test-")
        self.addCleanup(self.temp.cleanup)
        self.root = Path(self.temp.name)
        self.bin = self.root / "bin"
        self.bin.mkdir()
        self.home = self.root / "home"
        self.home.mkdir()
        self.trace = self.root / "trace"
        self.destination = self.root / "installed"
        self.asset = "openbox_1.2.3_linux_amd64.tar.gz"
        self.archive = self.root / "release.tar.gz"
        payload = b'#!/bin/bash\nprintf "fixture-executed\\n" >> "$TRACE"\nprintf "fixture version\\n"\n'
        with tarfile.open(self.archive, "w:gz") as archive:
            member = tarfile.TarInfo("openbox")
            member.mode = 0o755
            member.size = len(payload)
            archive.addfile(member, io.BytesIO(payload))
        self.digest = hashlib.sha256(self.archive.read_bytes()).hexdigest()
        self.sums = self.root / "checksums.txt"
        self.sums.write_text(f"{self.digest}  {self.asset}\n")
        # GNU tar launches gzip through PATH; BSD tar handles gzip internally.
        for name in ("tr", "mktemp", "mkdir", "rm", "awk", "grep", "head", "cp", "chmod", "mv", "sed", "gzip"):
            executable = shutil.which(name)
            self.assertIsNotNone(executable, name)
            (self.bin / name).symlink_to(executable)
        self.assertIsNotNone(HASH_TOOL, "tests require sha256sum or shasum")
        self.hash_name = Path(HASH_TOOL).name
        (self.bin / self.hash_name).symlink_to(HASH_TOOL)
        self.script("uname", 'case "$1" in -s) echo "${TEST_OS:-Linux}";; -m) echo x86_64;; esac\n')
        self.script("tar", f'printf "extracted\\n" >> "$TRACE"\nexec "{shutil.which("tar")}" "$@"\n')
        self.script("git", 'printf "source-fallback\\n" >> "$TRACE"\nprintf "git:" >> "$TRACE"\nprintf " <%s>" "$@" >> "$TRACE"\nprintf "\\n" >> "$TRACE"\nexit 91\n')
        self.script("go", 'if [ "$1" = env ]; then echo go1.27.0; else printf "built\\n" >> "$TRACE"; exit 91; fi\n')
        # Releases come only from the public catalyst repository; any other URL fails.
        self.urls = self.root / "urls"
        self.script("curl", '''out=""
while [ "$#" -gt 0 ]; do
  case "$1" in -o) out="$2"; shift 2;; *) url="$1"; shift;; esac
done
printf "%s\\n" "$url" >> "$URLS"
releases="https://github.com/OpenBox-AI/catalyst/releases"
case "$url" in
  "$releases/latest") [ -n "${LATEST_TAG:-}" ] || exit 22; printf "%s/tag/%s" "$releases" "$LATEST_TAG";;
  "$releases/download/"*/checksums.txt) [ "${MISSING_SUMS:-0}" = 0 ] || exit 22; cp "$SUMS" "$out";;
  "$releases/download/"*.tar.gz) [ "${MISSING_ASSET:-0}" = 0 ] || exit 22; cp "$ARCHIVE" "$out";;
  *) exit 99;;
esac
''')
        self.script("gh", """case "$*" in
  "release verify v1.2.3 --repo github.com/OpenBox-AI/catalyst") kind=release;;
  "release verify-asset v1.2.3 "*/checksums.txt" --repo github.com/OpenBox-AI/catalyst") kind=sums;;
  "release verify-asset v1.2.3 "*/openbox_1.2.3_*_amd64.tar.gz" --repo github.com/OpenBox-AI/catalyst") kind=archive;;
  *) exit 98;;
esac
[ "$kind" != "${REJECT:-}" ]
""")
        self.env = {
            "PATH": str(self.bin), "HOME": str(self.home), "TMPDIR": str(self.root),
            "OPENBOX_INSTALL_DIR": str(self.destination), "OPENBOX_VERSION": "v1.2.3",
            "TRACE": str(self.trace), "SUMS": str(self.sums), "ARCHIVE": str(self.archive),
            "URLS": str(self.urls), "LC_ALL": "C",
        }

    def script(self, name, body):
        path = self.bin / name
        if path.exists():
            path.unlink()
        path.write_text("#!/bin/bash\nset -euo pipefail\n" + body)
        path.chmod(0o755)

    def run_installer(self, installer=INSTALLER):
        return subprocess.run([BASH, str(installer)], cwd=self.root, env=self.env,
                              text=True, stdout=subprocess.PIPE, stderr=subprocess.STDOUT,
                              timeout=20)

    def assert_rejected(self, message):
        result = self.run_installer()
        self.assertNotEqual(result.returncode, 0, result.stdout)
        self.assertIn(message, result.stdout)
        self.assertFalse(self.trace.exists(), "extracted, executed, or fell back before rejection")
        self.assertFalse(self.destination.exists(), "created an install destination before rejection")

    def test_verified_archive_installs(self):
        result = self.run_installer()
        self.assertEqual(result.returncode, 0, result.stdout)
        self.assertIn("Checksum verified", result.stdout)
        self.assertTrue((self.destination / "openbox").is_file())
        self.assertIn("extracted", self.trace.read_text())
        self.assertIn("fixture-executed", self.trace.read_text())
        self.assertNotIn("source-fallback", self.trace.read_text())
        self.assertEqual(self.urls.read_text().splitlines(), [
            f"https://github.com/OpenBox-AI/catalyst/releases/download/v1.2.3/{self.asset}",
            "https://github.com/OpenBox-AI/catalyst/releases/download/v1.2.3/checksums.txt",
        ])
        self.assertIn("https://docs.openbox.ai/", result.stdout)
        self.assertNotIn("openbox-shift-left", result.stdout)

    def administrator_folder(self, swap=":"):
        """A destination this account cannot write, and a copy of the installer
        whose sudo is a stand-in that only opens that folder for one command."""
        self.destination.mkdir()
        self.destination.chmod(0o555)
        self.addCleanup(self.destination.chmod, 0o755)
        stand_in = self.root / "stand-in"
        stand_in.write_text(f"""#!/bin/bash
set -euo pipefail
echo "elevated $1" >> "$TRACE"
{swap}
/bin/chmod 0755 "{self.destination}"
"$@"
/bin/chmod 0555 "{self.destination}"
""")
        stand_in.chmod(0o755)
        source = INSTALLER.read_text()
        for name, path, instead in (("SUDO", "/usr/bin/sudo", stand_in),
                                    ("CODESIGN", "/usr/bin/codesign", self.root / "root-copy-codesign")):
            line = f"\n{name}={path}\n"
            self.assertEqual((source.count(line), source.count(path)), (1, 1))
            source = source.replace(line, f"\n{name}={instead}\n")
        installer = self.root / "install.sh"
        installer.write_text(source)
        # One found on PATH must never be asked.
        self.script("sudo", 'echo "asked PATH" >> "$TRACE"\nexit 97\n')
        return installer

    def test_administrator_folder_gets_the_verified_file(self):
        result = self.run_installer(self.administrator_folder())
        self.assertEqual(result.returncode, 0, result.stdout)
        self.assertIn("fixture-executed", (self.destination / "openbox").read_text())
        self.assertEqual([path.name for path in self.destination.iterdir()], ["openbox"])
        trace = self.trace.read_text().splitlines()
        self.assertEqual([line for line in trace if line.startswith("elevated")],
                         ["elevated /usr/bin/install", "elevated /bin/mv"])
        self.assertNotIn("asked PATH", trace)

    def test_file_changed_before_the_administrator_copy_is_refused(self):
        result = self.run_installer(self.administrator_folder(
            'case "$1" in */install) echo swapped > "$4";; esac'))
        self.assertNotEqual(result.returncode, 0, result.stdout)
        self.assertIn("openbox changed after it was verified", result.stdout)
        self.assertEqual(list(self.destination.iterdir()), [])
        self.assertNotIn("elevated /bin/mv", self.trace.read_text())

    def test_mac_administrator_copy_carries_the_publisher_signature(self):
        identifiers = {"openbox": "ai.openbox.cli", "openbox-confirm": "ai.openbox.confirm",
                       "libopenbox-relay.dylib": "ai.openbox.relaykey"}
        self.env["TEST_OS"] = "Darwin"
        payload = b"#!/bin/bash\nexit 0\n"
        with tarfile.open(self.archive, "w:gz") as archive:
            for name in identifiers:
                member = tarfile.TarInfo(name)
                member.mode, member.size = 0o755, len(payload)
                archive.addfile(member, io.BytesIO(payload))
        digest = hashlib.sha256(self.archive.read_bytes()).hexdigest()
        self.sums.write_text(f"{digest}  {self.asset.replace('linux', 'darwin')}\n")
        self.script("lipo", "")
        self.script("codesign", "echo 'CodeDirectory v=20500 flags=0x10000(runtime)'\n")
        installer = self.administrator_folder()
        checker = self.root / "root-copy-codesign"
        checker.write_text('#!/bin/bash\necho "checked $3 ${4##*/}" >> "$TRACE"\n[[ "$3" != *"\\"$REJECT_ID\\""* ]]\n')
        checker.chmod(0o755)

        self.env["REJECT_ID"] = "ai.openbox.relaykey"
        result = self.run_installer(installer)
        self.assertNotEqual(result.returncode, 0, result.stdout)
        self.assertIn("libopenbox-relay.dylib is not signed by its publisher", result.stdout)
        self.assertEqual(list(self.destination.iterdir()), [])

        self.env["REJECT_ID"] = "none"
        self.trace.unlink()
        result = self.run_installer(installer)
        self.assertEqual(result.returncode, 0, result.stdout)
        self.assertEqual({path.name for path in self.destination.iterdir()}, set(identifiers))
        checked = [line for line in self.trace.read_text().splitlines() if line.startswith("checked")]
        self.assertEqual(len(checked), 3)
        for name, identifier in identifiers.items():
            self.assertTrue(any(f'-R=identifier "{identifier}" and anchor apple generic' in line
                                and f" .{name}.new." in line for line in checked), checked)

    def test_requires_pinned_version(self):
        for tag in ("", "--help", "v1.2.3/other"):
            self.env["OPENBOX_VERSION"] = tag
            self.assert_rejected("verified release tag")

    def test_missing_verifier(self):
        (self.bin / "gh").unlink()
        self.assert_rejected("gh is required")

    def test_verification_failure_preserves_install(self):
        self.destination.mkdir()
        old = self.destination / "openbox"
        old.write_bytes(b"existing")
        for kind in ("release", "sums", "archive"):
            with self.subTest(kind=kind):
                self.env["REJECT"] = kind
                result = self.run_installer()
                self.assertNotEqual(result.returncode, 0, result.stdout)
                self.assertIn("failed", result.stdout)
                self.assertFalse(self.trace.exists())
                self.assertEqual(old.read_bytes(), b"existing")

    def test_unsupported_platform(self):
        self.env["TEST_OS"] = "Unknown"
        self.assert_rejected("unsupported platform")

    def test_missing_checksums_rejected(self):
        self.env["MISSING_SUMS"] = "1"
        self.assert_rejected("could not download checksums.txt")

    def test_invalid_checksum_entries_rejected(self):
        for entries in (
            "",
            f"{self.digest}  another.tar.gz\n",
            f"not-a-sha256  {self.asset}\n",
            f"{self.digest[:-1]}  {self.asset}\n",
            f"{self.digest}  {self.asset}\n{self.digest}  {self.asset}\n",
            f"{self.digest}  {self.asset} extra\n",
        ):
            with self.subTest(entries=entries):
                self.sums.write_text(entries)
                self.assert_rejected("invalid checksum entry")

    def test_mismatching_checksum_rejected(self):
        self.sums.write_text(f"{'0' * 64}  {self.asset}\n")
        self.assert_rejected("checksum mismatch")

    def test_missing_hash_tool_rejected(self):
        (self.bin / self.hash_name).unlink()
        self.assert_rejected("could not compute SHA-256")

    def test_failing_hash_tool_rejected(self):
        # Even plausible output must not hide a failed hashing process.
        self.script(self.hash_name, f'echo "{self.digest}  $1"\nexit 1\n')
        self.assert_rejected("could not compute SHA-256")

    def test_malformed_hash_output_rejected(self):
        self.script(self.hash_name, 'echo "invalid  $1"\n')
        self.assert_rejected("invalid SHA-256 output")

    def test_missing_asset_rejected(self):
        self.env["MISSING_ASSET"] = "1"
        self.assert_rejected("could not download openbox")

    def assert_source_ref(self, expected):
        result = self.run_installer()
        self.assertNotEqual(result.returncode, 0, result.stdout)
        trace = self.trace.read_text()
        self.assertIn(f"<--branch> <{expected}>", trace)
        self.assertNotIn("extracted", trace)
        self.assertFalse(self.destination.exists())
        # Use the public source and preserve the requested release ref.
        self.assertIn("<https://github.com/OpenBox-AI/catalyst.git>", trace)
        self.assertIn("OPENBOX_SRC=/path/to/catalyst", result.stdout)
        self.assertIn("https://github.com/OpenBox-AI/catalyst/releases", result.stdout)

    def test_forced_source_preserves_explicit_version(self):
        self.env["OPENBOX_FROM_SOURCE"] = "1"
        self.assert_source_ref("v1.2.3")

    def test_forced_source_explicit_ref_overrides_version(self):
        self.env.update(OPENBOX_REF="release-fix", OPENBOX_FROM_SOURCE="1")
        self.assert_source_ref("release-fix")

    def test_no_release_defaults_to_main(self):
        self.env.pop("OPENBOX_VERSION")
        self.env["OPENBOX_FROM_SOURCE"] = "1"
        self.assert_source_ref("main")

    def test_no_release_keeps_explicit_ref(self):
        self.env.pop("OPENBOX_VERSION")
        self.env["OPENBOX_FROM_SOURCE"] = "1"
        self.env["OPENBOX_REF"] = "release-fix"
        self.assert_source_ref("release-fix")

    def test_source_ref_cannot_be_git_option(self):
        self.env.update(OPENBOX_REF="--orphan=unexpected", OPENBOX_FROM_SOURCE="1")
        self.assert_rejected("source ref must not start with '-'")

    def test_mac_release_verifies_all_components_before_execution_or_replacement(self):
        components = ("openbox", "openbox-confirm", "libopenbox-relay.dylib")
        self.env["TEST_OS"] = "Darwin"
        payload = b'#!/bin/bash\necho executed >> "$TRACE"\n'

        def stage(include_library):
            with tarfile.open(self.archive, "w:gz") as archive:
                for name in (components if include_library else components[:-1]):
                    member = tarfile.TarInfo(name)
                    member.mode, member.size = 0o755, len(payload)
                    archive.addfile(member, io.BytesIO(payload))
            digest = hashlib.sha256(self.archive.read_bytes()).hexdigest()
            self.sums.write_text(f"{digest}  {self.asset.replace('linux', 'darwin')}\n")

        self.destination.mkdir()
        for name in components:
            (self.destination / name).write_bytes(b"existing")
        self.script("lipo", 'test "$1" = -verify_arch && test "$2" = x86_64\n')
        self.script("codesign", """case "${!#}" in
  */openbox-confirm) id=ai.openbox.confirm;;
  */libopenbox-relay.dylib) id=ai.openbox.relaykey;;
  */openbox) id=ai.openbox.cli;;
  *) exit 8;;
esac
if [ "$1" = -dv ]; then
  [ "$FAIL" != runtime ] || exit 1
  echo 'CodeDirectory v=20500 flags=0x10000(runtime)'
else
  test "$1" = --verify && test "$2" = --strict || exit 9
  if [ "$#" = 3 ]; then test "$id" = ai.openbox.confirm; exit; fi
  expected='-R=identifier "'$id'" and anchor apple generic and certificate leaf[subject.OU] = "WN56UQT96S"'
  test "$3" = "$expected"
  test "$id" != "$FAIL"
fi
""")
        stage(False)
        self.env["FAIL"] = ""
        result = self.run_installer()
        self.assertNotEqual(result.returncode, 0, result.stdout)
        self.assertIn("missing or invalid Relay library", result.stdout)
        self.assertEqual(self.trace.read_text(), "extracted\n")
        stage(True)
        for failure in ("ai.openbox.cli", "ai.openbox.confirm", "ai.openbox.relaykey", "runtime"):
            with self.subTest(failure=failure):
                self.env["FAIL"] = failure
                self.trace.unlink(missing_ok=True)
                result = self.run_installer()
                self.assertNotEqual(result.returncode, 0, result.stdout)
                self.assertIn("missing hardened runtime" if failure == "runtime" else
                              "invalid publisher or identifier for " + failure, result.stdout)
                self.assertEqual(self.trace.read_text(), "extracted\n")
                for name in components:
                    self.assertEqual((self.destination / name).read_bytes(), b"existing")

        self.env["FAIL"] = ""
        result = self.run_installer()
        self.assertEqual(result.returncode, 0, result.stdout)
        for name in components:
            self.assertEqual((self.destination / name).read_bytes(), payload)

    def test_macos_missing_helper_rejected_with_source_instructions(self):
        self.env["TEST_OS"] = "Darwin"
        self.sums.write_text(f"{self.digest}  {self.asset.replace('linux', 'darwin')}\n")
        result = self.run_installer()
        self.assertNotEqual(result.returncode, 0, result.stdout)
        self.assertIn("missing signed openbox-confirm", result.stdout)
        self.assertIn('OPENBOX_SRC="$PWD" bash install.sh', result.stdout)
        self.assertIn("current source checkout", result.stdout)
        self.assertIn("Rust", result.stdout)
        self.assertIn("Xcode Command Line Tools", result.stdout)
        self.assertEqual(self.trace.read_text(), "extracted\n")
        self.assertFalse(self.destination.exists())

    def test_macos_current_checkout_source_route_installs_fixture_helpers(self):
        source = self.root / "checkout"
        native_script = source / "desktop/scripts/native-approvals.sh"
        native_script.parent.mkdir(parents=True)
        (source / "go.mod").write_text("module fixture\n")
        fixture = self.root / "fixture-cli"
        fixture.write_text('''#!/bin/bash
set -euo pipefail
case "$*" in
  version) printf "source-fixture-version\\n";;
  "lms migrate") printf "fixture-migrate\\n" >> "$TRACE";;
  *) exit 92;;
esac
''')
        fixture.chmod(0o755)
        native_script.write_text('''#!/bin/bash
set -euo pipefail
[ "$1" = x86_64-apple-darwin ]
printf "native-helpers-built\\n" >> "$TRACE"
cp "$FIXTURE_CLI" "$2/openbox-confirm"
''')
        native_script.chmod(0o755)
        self.script("git", '''[ "$3" = describe ] || exit 91
printf "v1.2.3-fixture\\n"
''')
        self.script("curl", 'printf "unexpected-download\\n" >> "$TRACE"\nexit 99\n')
        self.script("rustc", 'printf "host: x86_64-apple-darwin\\n"\n')
        self.script("cargo", "exit 91\n")
        self.script("xcrun", '[ "$*" = "--find clang" ]\n')
        self.script("codesign", '''case "$1" in
  -d) printf "CDHash=0123456789abcdef0123456789abcdef01234567\\n";;
  --verify) printf "helper-verified\\n" >> "$TRACE";;
  --force) printf "engine-signed: %s\\n" "$*" >> "$TRACE";;
  *) exit 91;;
esac
''')
        self.script("go", '''if [ "$1" = env ]; then echo go1.27.0; exit 0; fi
[ "$1" = build ] || exit 91
printf "go-build: %s\\n" "$*" >> "$TRACE"
while [ "$#" -gt 0 ]; do
  if [ "$1" = -o ]; then cp "$FIXTURE_CLI" "$2"; exit 0; fi
  shift
done
exit 91
''')
        self.env.update(TEST_OS="Darwin", OPENBOX_SRC=str(source), FIXTURE_CLI=str(fixture))
        result = self.run_installer()
        self.assertEqual(result.returncode, 0, result.stdout)
        trace = self.trace.read_text()
        self.assertIn("native-helpers-built", trace)
        self.assertIn("HelperCDHash=0123456789abcdef0123456789abcdef01234567", trace)
        self.assertIn("helper-verified", trace)
        self.assertIn("--options runtime --identifier ai.openbox.cli", trace)
        self.assertIn("fixture-migrate", trace)
        self.assertNotIn("unexpected-download", trace)
        self.assertEqual((self.destination / "openbox").read_bytes(), fixture.read_bytes())
        self.assertEqual((self.destination / "openbox-confirm").read_bytes(), fixture.read_bytes())

    def test_macos_source_prerequisites_checked_before_clone(self):
        self.env.update(TEST_OS="Darwin", OPENBOX_FROM_SOURCE="1")
        for missing in ("rustc", "cargo", "codesign", "xcrun"):
            with self.subTest(missing=missing):
                for tool in ("rustc", "cargo", "codesign", "xcrun"):
                    path = self.bin / tool
                    if path.exists():
                        path.unlink()
                    if tool != missing:
                        self.script(tool, "exit 0\n")
                self.assert_rejected(f"{missing} is required for a macOS source build")

    def test_unconfigured_macos_command_line_tools_rejected(self):
        self.env.update(TEST_OS="Darwin", OPENBOX_FROM_SOURCE="1")
        for tool in ("rustc", "cargo", "codesign"):
            self.script(tool, "exit 0\n")
        self.script("xcrun", "exit 1\n")
        self.assert_rejected("Xcode Command Line Tools are not ready")


unittest.main()
PY
