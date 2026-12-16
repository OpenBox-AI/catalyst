#!/usr/bin/env python3
"""Pin official vendor releases for Desktop without running their installers."""

import argparse
import hashlib
import json
import re
import shutil
import struct
import subprocess
import sys
import tarfile
import tempfile
from pathlib import Path, PurePosixPath
from urllib.parse import urlsplit
from urllib.request import HTTPRedirectHandler, build_opener

TARGETS = {
    "aarch64-apple-darwin": ("darwin-arm64", "aarch64_macos", 0x0100000C),
    "x86_64-apple-darwin": ("darwin-x64", "x86_macos", 0x01000007),
    "aarch64-pc-windows-msvc": ("win32-arm64", "aarch64_windows", 0xAA64),
    "x86_64-pc-windows-msvc": ("win32-x64", "x86_windows", 0x8664),
}
PROVIDERS = ("claude", "codex", "muse")
CLAUDE = "https://downloads.claude.ai/claude-code-releases"
CODEX = "https://github.com/openai/codex/releases/download"
MUSE_HOST = "lookaside.facebook.com"
VERSION = re.compile(r"[0-9]+\.[0-9]+\.[0-9]+")
MUSE_VERSION = re.compile(r"[0-9]+\.[0-9]+\.[0-9]+-R[0-9]+(?:\.[0-9]+)?")
SHA256 = re.compile(r"[0-9a-f]{64}")
APPLE_TEAM = re.compile(r"[A-Z0-9]{10}")


def require(condition, message):
    if not condition:
        raise ValueError(message)


def sha256(path):
    result = hashlib.sha256()
    with path.open("rb") as source:
        for chunk in iter(lambda: source.read(1024 * 1024), b""):
            result.update(chunk)
    return result.hexdigest()


def official_url(url, allowed_hosts):
    parsed = urlsplit(url)
    require(
        parsed.scheme == "https" and parsed.netloc in allowed_hosts and not parsed.fragment,
        "artifact URL is outside the official HTTPS download hosts",
    )


class VendorRedirect(HTTPRedirectHandler):
    def __init__(self, hosts):
        self.hosts = hosts

    def redirect_request(self, req, fp, code, msg, headers, newurl):
        official_url(newurl, self.hosts)
        return super().redirect_request(req, fp, code, msg, headers, newurl)


def download(url, path, allowed_hosts, digest=None, size=None):
    official_url(url, allowed_hosts)
    if digest is not None:
        require(SHA256.fullmatch(digest), "invalid SHA-256 pin for " + path.name)
    opener = build_opener(VendorRedirect(allowed_hosts))
    with opener.open(url, timeout=120) as response, path.open("xb") as output:
        remaining = size if size is not None else 2 * 1024 * 1024
        while chunk := response.read(min(1024 * 1024, remaining + 1)):
            require(len(chunk) <= remaining, "download too large for " + path.name)
            output.write(chunk)
            remaining -= len(chunk)
        require(size is None or remaining == 0, "wrong download size for " + path.name)
    if digest is not None:
        require(sha256(path) == digest, "SHA-256 mismatch for " + path.name)


def validate_pins(lock, target):
    require(lock["schema_version"] == 1, "unsupported release lock schema")
    providers = lock["providers"]
    require(set(providers) == set(PROVIDERS), "release lock must cover all three providers")
    for provider in PROVIDERS:
        record = providers[provider]
        version = record["version"]
        pattern = MUSE_VERSION if provider == "muse" else VERSION
        require(pattern.fullmatch(version), provider + " requires a pinned release version")
        pin = record["targets"][target]
        require(SHA256.fullmatch(pin["sha256"]), provider + " requires an artifact SHA-256")
        require(type(pin["size"]) is int and pin["size"] > 0, provider + " requires an artifact size")
        if "darwin" in target:
            team = record["macos_signing_team"]
            require((provider == "muse" and team is None) or APPLE_TEAM.fullmatch(team or ""),
                    provider + " requires a pinned Apple Developer ID team")
        else:
            publisher = record["windows_publisher"]
            require(isinstance(publisher, str) and publisher.isprintable() and 0 < len(publisher) <= 128,
                    provider + " requires a pinned Authenticode publisher")
    muse = providers["muse"]
    official_url(muse["manifest_url"], {MUSE_HOST})
    require(SHA256.fullmatch(muse["manifest_sha256"]), "Muse requires a release manifest SHA-256")


def entrypoint(provider, target):
    suffix = ".exe" if "windows" in target else ""
    return provider + ("/bin/" if provider == "codex" else "/") + provider + suffix


def pin_binary(provider, record, target, output, scratch):
    version = record["version"]
    pin = record["targets"][target]
    claude_platform, muse_platform, _ = TARGETS[target]
    catalog_path = scratch / (provider + "-release.json")
    name = entrypoint(provider, target).split("/")[-1]
    if provider == "claude":
        base = f"{CLAUDE}/{version}"
        hosts = {"downloads.claude.ai"}
        download(base + "/manifest.json", catalog_path, hosts)
        catalog = json.loads(catalog_path.read_text(encoding="utf-8"))
        require(catalog["version"] == version, "Claude release manifest version mismatch")
        asset = catalog["platforms"][claude_platform]
        require(asset["binary"] == name, "unexpected Claude release binary")
        url = f"{base}/{claude_platform}/{name}"
    else:
        # The URL comes from Meta's official launcher channel. Pin the exact
        # release manifest rather than selecting from a moving channel.
        hosts = {MUSE_HOST}
        download(record["manifest_url"], catalog_path, hosts, record["manifest_sha256"])
        catalog = json.loads(catalog_path.read_text(encoding="utf-8"))
        require(catalog["version"] == version and catalog["checksum_algorithm"] == "sha256",
                "Muse release manifest version or checksum algorithm mismatch")
        asset = catalog["artifacts"][muse_platform]
        url = asset["url"]
    require(asset["checksum"] == pin["sha256"] and asset["size"] == pin["size"],
            provider + " vendor manifest disagrees with the release lock")
    download(url, output / name, hosts, pin["sha256"], pin["size"])
    (output / name).chmod(0o755)
    return url, hosts, "binary"


def unpack_codex(archive_path, output):
    seen = set()
    with tarfile.open(archive_path, "r:gz") as archive:
        for member in archive:
            path = PurePosixPath(member.name)
            require(not path.is_absolute() and ".." not in path.parts
                    and "\\" not in member.name and ":" not in member.name,
                    "invalid Codex archive path")
            require(member.isdir() or member.isfile(), "unexpected Codex archive entry type")
            key = path.as_posix().casefold()
            require(key not in seen, "duplicate Codex archive entry")
            seen.add(key)
            destination = output.joinpath(*path.parts)
            if member.isdir():
                destination.mkdir(parents=True, exist_ok=True)
            else:
                destination.parent.mkdir(parents=True, exist_ok=True)
                with archive.extractfile(member) as source, destination.open("xb") as target:
                    shutil.copyfileobj(source, target)
                destination.chmod(0o755 if member.mode & 0o111 else 0o644)


def pin_codex(record, target, output, scratch):
    version = record["version"]
    pin = record["targets"][target]
    tag = "rust-v" + version
    archive = scratch / "codex.tar.gz"
    url = f"{CODEX}/{tag}/codex-package-{target}.tar.gz"
    hosts = {"github.com", "release-assets.githubusercontent.com"}
    download(url, archive, hosts, pin["sha256"], pin["size"])
    unpack_codex(archive, output)
    suffix = ".exe" if "windows" in target else ""
    expected = [
        "codex-package.json",
        f"bin/codex-code-mode-host{suffix}",
        f"bin/codex-exec-server{suffix}",
        f"codex-path/rg{suffix}",
    ]
    if suffix:
        expected.extend(["codex-resources/codex-command-runner.exe",
                         "codex-resources/codex-windows-sandbox-setup.exe"])
    for path in expected:
        require((output / path).is_file(), "Codex package is missing " + path)
    metadata = json.loads((output / "codex-package.json").read_text(encoding="utf-8"))
    require(
        metadata["version"] == version and metadata["target"] == target
        and metadata["variant"] == "codex" and metadata["entrypoint"] == f"bin/codex{suffix}",
        "unexpected Codex package metadata",
    )

    return url, hosts, "tar.gz"


def verify_architecture(path, target):
    expected = TARGETS[target][2]
    with path.open("rb") as binary:
        if "windows" in target:
            require(binary.read(2) == b"MZ", "expected Windows binary at " + path.name)
            binary.seek(60)
            binary.seek(struct.unpack("<I", binary.read(4))[0])
            require(binary.read(4) == b"PE\0\0", "invalid Windows binary at " + path.name)
            machine = struct.unpack("<H", binary.read(2))[0]
        else:
            require(binary.read(4) == b"\xcf\xfa\xed\xfe", "expected thin 64-bit Mach-O at " + path.name)
            machine = struct.unpack("<I", binary.read(4))[0]
    require(machine == expected, f"{path.name} is for a different target than {target}")


def der_items(data):
    """Yield (tag, whole element, contents) for each DER element in data."""
    i = 0
    while i < len(data) and data[i] != 0:  # Authenticode pads with zero bytes
        tag, length, j = data[i], data[i + 1], i + 2
        if length & 0x80:
            count = length & 0x7F
            length, j = int.from_bytes(data[j:j + count], "big"), j + count
        require(j + length <= len(data), "truncated signature")
        yield tag, data[i:j + length], data[j:j + length]
        i = j + length


def first_item(data):
    return next(der_items(data))


def signed_data_signer(der):
    """The common name of the certificate that signed a PKCS #7 SignedData."""
    oid, wrapped = list(der_items(first_item(der)[2]))[:2]
    require(oid[1] == bytes.fromhex("06092a864886f70d010702") and wrapped[0] == 0xA0, "not a PKCS #7 signature")
    parts = list(der_items(first_item(wrapped[2])[2]))
    certs = [whole for tag, _, body in parts if tag == 0xA0 for _, whole, _ in der_items(body)]
    signers = list(der_items(parts[-1][2]))
    require(parts[-1][0] == 0x31 and len(signers) == 1, "expected one Authenticode signer")
    sid = list(der_items(signers[0][2]))[1]
    require(sid[0] == 0x30, "unsupported Authenticode signer identifier")
    (_, issuer, _), (_, _, serial) = der_items(sid[2])
    for cert in certs:
        fields = list(der_items(first_item(first_item(cert)[2])[2]))
        if fields[0][0] == 0xA0:
            fields = fields[1:]
        if fields[0][2] == serial and fields[2][1] == issuer:
            for _, _, rdn in der_items(fields[4][2]):
                for _, _, pair in der_items(rdn):
                    name, value = list(der_items(pair))[:2]
                    if name[1] == bytes.fromhex("0603550403"):
                        return value[2].decode("utf-8")
    raise ValueError("the Authenticode signer certificate is missing")


def authenticode_signer(path):
    """The Authenticode signer of a Windows executable. The download is already SHA-pinned;
    this confirms the release carries the publisher that installs of the developer's must have."""
    with path.open("rb") as binary:
        header = binary.read(4096)
        optional = struct.unpack_from("<I", header, 60)[0] + 24
        directories = optional + (112 if struct.unpack_from("<H", header, optional)[0] == 0x20B else 96)
        table, size = struct.unpack_from("<II", header, directories + 32)
        require(table and 8 <= size <= 1 << 20, path.name + " has no Authenticode signature")
        binary.seek(table)
        data = binary.read(size)
    length, revision, kind = struct.unpack_from("<IHH", data)
    require(revision == 0x0200 and kind == 0x0002 and 8 <= length <= size, "unsupported Authenticode signature")
    return signed_data_signer(data[8:length])


def file_inventory(root, provider):
    files = {}
    directory = root / provider
    require(directory.is_dir() and not directory.is_symlink(), "missing provider resource directory")
    for path in sorted(directory.rglob("*")):
        require(not path.is_symlink(), "provider resources must not contain links")
        if path.is_file():
            files[path.relative_to(root).as_posix()] = sha256(path)
        else:
            require(path.is_dir(), "provider resources must contain ordinary files and directories")
    return files


def pin_release(lock_path, target, manifests):
    lock = json.loads(lock_path.read_text(encoding="utf-8"))
    validate_pins(lock, target)
    manifests.mkdir(parents=True, exist_ok=True)
    with tempfile.TemporaryDirectory() as temp:
        scratch = Path(temp)
        tree = scratch / "provider-runtimes"
        tree.mkdir()
        providers = {}
        for provider in PROVIDERS:
            record = lock["providers"][provider]
            artifact = record["targets"][target]
            output = tree / provider
            output.mkdir()
            print(f"{target}: verifying {provider} {record['version']}", flush=True)
            if provider == "codex":
                url, hosts, archive_format = pin_codex(record, target, output, scratch)
            else:
                url, hosts, archive_format = pin_binary(provider, record, target, output, scratch)
            entry = entrypoint(provider, target)
            verify_architecture(tree / entry, target)
            team = record["macos_signing_team"] if "darwin" in target else None
            publisher = None if "darwin" in target else record["windows_publisher"]
            if publisher:
                signer = authenticode_signer(tree / entry)
                require(signer == publisher, f"{provider} is signed by {signer!r}, not the pinned {publisher!r}")
            if "darwin" in target:
                if team:
                    requirement = f'anchor apple generic and certificate leaf[subject.OU] = "{team}"'
                    subprocess.run(["codesign", "--verify", "--strict", "-R=" + requirement, str(tree / entry)], check=True)
                else:
                    info = subprocess.run(["codesign", "-dv", str(tree / entry)], capture_output=True, text=True)
                    match = re.search(r"^TeamIdentifier=([A-Z0-9]{10})$", info.stderr, re.MULTILINE)
                    require(not match, f"{provider} has an Apple signing team; pin it in the release lock")
            providers[provider] = {
                "entrypoint": entry,
                "version": record["version"],
                "files": file_inventory(tree, provider),
                "source": {
                    "url": url,
                    "sha256": artifact["sha256"],
                    "size": artifact["size"],
                    "format": archive_format,
                    "allowed_hosts": sorted(hosts),
                    "macos_team": team,
                    "windows_publisher": publisher,
                },
            }
        manifest = {"schema_version": 2, "target": target, "providers": providers}
        path = manifests / (target + ".json")
        path.write_text(json.dumps(manifest, indent=2, sort_keys=True) + "\n", encoding="utf-8")
        print(path)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    commands = parser.add_subparsers(dest="command", required=True)
    command = commands.add_parser("pin")
    command.add_argument("--target", required=True, choices=TARGETS)
    command.add_argument("--lock", type=Path, default=Path(__file__).with_name("provider-runtime-lock.json"))
    command.add_argument("--output", type=Path, default=Path(__file__).resolve().parents[2] / "internal/providerruntime/manifests")
    args = parser.parse_args()
    try:
        pin_release(args.lock, args.target, args.output)
    except (OSError, ValueError, KeyError, TypeError, AttributeError, struct.error,
            tarfile.TarError, subprocess.CalledProcessError) as error:
        # urllib exceptions can contain temporary CDN query parameters.
        if getattr(error, "url", None):
            error = f"official download failed (HTTP {getattr(error, 'code', 'error')})"
        sys.exit(f"provider-runtimes: {error}")


if __name__ == "__main__":
    main()
