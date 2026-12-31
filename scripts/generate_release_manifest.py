#!/usr/bin/env python3
"""Merge SHA256SUMS.txt and release-meta-*.json files into a verified latest.json manifest."""

from __future__ import annotations

import argparse
from datetime import datetime, timezone
import glob
import hashlib
import json
import os
import re
import sys
import tempfile

SEMVER_RE = re.compile(r"^[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.]+)?$")
REPO_RE = re.compile(r"^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$")
FILENAME_RE = re.compile(r"^[A-Za-z0-9][A-Za-z0-9._+-]*$")
SHA256_RE = re.compile(r"^[0-9a-f]{64}$")
VALID_OS = {"darwin", "windows", "linux"}
VALID_ARCH = {"arm64", "amd64"}
FORMAT_NORMALIZATION = {
    "dmg": "dmg",
    "app-tar-gz": "app.tar.gz",
    "app.tar.gz": "app.tar.gz",
    "setup-exe": "setup.exe",
    "setup.exe": "setup.exe",
    "portable-zip": "portable.zip",
    "portable.zip": "portable.zip",
    "msix": "msix",
    "deb": "deb",
    "rpm": "rpm",
    "arch-pkg": "pkg.tar.zst",
    "pkg.tar.zst": "pkg.tar.zst",
    "tar-gz": "tar.gz",
    "tar.gz": "tar.gz",
}
VALID_FORMATS_BY_OS = {
    "darwin": {"dmg", "app.tar.gz"},
    "windows": {"setup.exe", "portable.zip", "msix"},
    "linux": {"deb", "rpm", "pkg.tar.zst", "tar.gz"},
}


def fail(msg: str) -> None:
    print(f"FAIL: {msg}", file=sys.stderr)
    sys.exit(1)


def validate_repo(repo: str) -> str:
    if not REPO_RE.fullmatch(repo):
        fail(f"invalid repository slug: {repo!r}")
    owner, name = repo.split("/", 1)
    for seg in (owner, name):
        if seg in (".", "..") or ".." in seg or seg.startswith("."):
            fail(f"invalid repository slug: {repo!r}")
    return repo


def validate_filename(name: object, context: str) -> str:
    if not isinstance(name, str) or not FILENAME_RE.fullmatch(name) or ".." in name:
        fail(f"invalid filename {name!r} in {context}")
    return name


def parse_checksums(path: str) -> dict[str, str]:
    sums: dict[str, str] = {}
    with open(path, "r", encoding="utf-8") as fh:
        for line_no, raw in enumerate(fh, 1):
            line = raw.strip()
            if not line:
                continue
            parts = line.split(None, 1)
            if len(parts) != 2:
                fail(f"malformed line {line_no} in {path}: {raw!r}")
            digest = parts[0].lower()
            filename = parts[1].strip()
            if filename.startswith("*"):
                filename = filename[1:]
            if not SHA256_RE.fullmatch(digest):
                fail(f"invalid SHA-256 digest on line {line_no} in {path}: {digest!r}")
            validate_filename(filename, f"{path}:{line_no}")
            if filename in sums:
                fail(f"duplicate filename {filename!r} in {path}")
            sums[filename] = digest
    if not sums:
        fail(f"no checksum entries found in {path}")
    return sums


def sha256_file(path: str) -> str:
    h = hashlib.sha256()
    with open(path, "rb") as fh:
        while True:
            chunk = fh.read(1024 * 1024)
            if not chunk:
                break
            h.update(chunk)
    return h.hexdigest()


def main() -> None:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--checksums", required=True, help="Path to combined SHA256SUMS.txt")
    parser.add_argument("--meta-dir", help="Directory containing release-meta-*.json files")
    parser.add_argument("--meta", action="append", default=[], help="Explicit release-meta JSON file (repeatable)")
    parser.add_argument("--assets-dir", help="Optional directory containing release asset files for on-disk verification")
    parser.add_argument("--version", required=True, help="Release semver version (without leading v)")
    parser.add_argument("--repo", required=True, help="GitHub repository slug (owner/name)")
    parser.add_argument("--output", required=True, help="Destination path for latest.json")
    parser.add_argument("--published-at", help="ISO-8601 UTC timestamp override")
    args = parser.parse_args()

    version = args.version.strip()
    if version.startswith("v"):
        version = version[1:]
    if not SEMVER_RE.fullmatch(version) or ".." in version:
        fail(f"invalid semver version: {version!r}")

    repo = validate_repo(args.repo.strip())

    tag = f"v{version}"
    published_at = args.published_at.strip() if args.published_at else datetime.now(timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")

    meta_files = list(args.meta)
    if args.meta_dir:
        meta_files.extend(sorted(glob.glob(os.path.join(args.meta_dir, "release-meta-*.json"))))
    meta_files = sorted(dict.fromkeys(os.path.abspath(p) for p in meta_files))
    if not meta_files:
        fail("no release-meta-*.json files provided or discovered")

    sums = parse_checksums(args.checksums)
    assets_by_name: dict[str, dict] = {}

    for mf in meta_files:
        try:
            with open(mf, "r", encoding="utf-8") as fh:
                doc = json.load(fh)
        except (OSError, json.JSONDecodeError) as exc:
            fail(f"failed to read metadata file {mf}: {exc}")

        if not isinstance(doc, dict):
            fail(f"{mf}: root must be a JSON object")
        if doc.get("schema_version") != 1:
            fail(f"{mf}: unsupported schema_version={doc.get('schema_version')!r}")
        if doc.get("version") != version:
            fail(f"{mf}: version mismatch ({doc.get('version')!r} != {version!r})")

        os_name = doc.get("os")
        arch = doc.get("arch")
        if os_name not in VALID_OS:
            fail(f"{mf}: invalid os={os_name!r}")
        if arch not in VALID_ARCH:
            fail(f"{mf}: invalid arch={arch!r}")

        artifacts = doc.get("artifacts")
        if not isinstance(artifacts, list) or not artifacts:
            fail(f"{mf}: artifacts must be a non-empty list")

        for idx, art in enumerate(artifacts):
            ctx = f"{mf}:artifacts[{idx}]"
            if not isinstance(art, dict):
                fail(f"{ctx} must be an object")
            filename = validate_filename(art.get("filename"), ctx)
            if filename in assets_by_name:
                fail(f"duplicate artifact filename {filename!r} across release-meta files")

            digest = str(art.get("sha256", "")).lower()
            if not SHA256_RE.fullmatch(digest):
                fail(f"{ctx}: invalid sha256={digest!r}")

            if filename not in sums:
                fail(f"{ctx}: {filename!r} missing from SHA256SUMS.txt")
            if sums[filename] != digest:
                fail(f"{ctx}: SHA-256 mismatch for {filename!r} (meta={digest}, sums={sums[filename]})")

            size_bytes = art.get("size_bytes")
            if type(size_bytes) is not int or size_bytes <= 0:
                fail(f"{ctx}: size_bytes must be a positive integer (got {size_bytes!r})")

            raw_fmt = art.get("format")
            if not isinstance(raw_fmt, str) or not raw_fmt.strip():
                fail(f"{ctx}: format must be a non-empty string")
            fmt = FORMAT_NORMALIZATION.get(raw_fmt.strip())
            if fmt is None or fmt not in VALID_FORMATS_BY_OS[os_name]:
                fail(f"{ctx}: unsupported format {raw_fmt!r} for os={os_name!r}")

            for bool_field in ("artifact_signed", "payload_signed", "notarized", "primary"):
                if type(art.get(bool_field)) is not bool:
                    fail(f"{ctx}: {bool_field} must be a boolean (got {art.get(bool_field)!r})")

            if args.assets_dir:
                disk_path = os.path.join(args.assets_dir, filename)
                if not os.path.isfile(disk_path):
                    fail(f"{ctx}: asset file missing on disk: {disk_path}")
                disk_size = os.path.getsize(disk_path)
                if disk_size != size_bytes:
                    fail(f"{ctx}: disk size mismatch for {filename!r} (disk={disk_size}, meta={size_bytes})")
                disk_sha = sha256_file(disk_path)
                if disk_sha != digest:
                    fail(f"{ctx}: disk SHA-256 mismatch for {filename!r} (disk={disk_sha}, meta={digest})")

            assets_by_name[filename] = {
                "name": filename,
                "os": os_name,
                "arch": arch,
                "format": fmt,
                "url": f"https://github.com/{repo}/releases/download/{tag}/{filename}",
                "sha256": digest,
                "size_bytes": size_bytes,
                "artifact_signed": art["artifact_signed"],
                "payload_signed": art["payload_signed"],
                "notarized": art["notarized"],
                "primary": art["primary"],
            }

    sum_set = set(sums.keys())
    meta_set = set(assets_by_name.keys())
    if sum_set != meta_set:
        only_in_sums = sorted(sum_set - meta_set)
        only_in_meta = sorted(meta_set - sum_set)
        fail(
            f"bidirectional set mismatch between SHA256SUMS.txt and release-meta-*.json: "
            f"only_in_checksums={only_in_sums}, only_in_meta={only_in_meta}"
        )

    sorted_assets = [
        assets_by_name[name]
        for name in sorted(
            assets_by_name.keys(),
            key=lambda n: (
                assets_by_name[n]["os"],
                assets_by_name[n]["arch"],
                not assets_by_name[n]["primary"],
                n,
            ),
        )
    ]

    manifest = {
        "schema_version": 1,
        "version": version,
        "tag": tag,
        "published_at": published_at,
        "release_url": f"https://github.com/{repo}/releases/tag/{tag}",
        "checksums_url": f"https://github.com/{repo}/releases/download/{tag}/SHA256SUMS.txt",
        "assets": sorted_assets,
    }

    out_path = os.path.abspath(args.output)
    out_dir = os.path.dirname(out_path)
    os.makedirs(out_dir, exist_ok=True)
    fd, tmp_path = tempfile.mkstemp(prefix=".latest.", suffix=".tmp", dir=out_dir)
    try:
        with os.fdopen(fd, "w", encoding="utf-8", newline="\n") as fh:
            json.dump(manifest, fh, indent=2)
            fh.write("\n")
        os.replace(tmp_path, out_path)
    except Exception:
        try:
            os.unlink(tmp_path)
        except OSError:
            pass
        raise

    print(f"Wrote verified release manifest ({len(sorted_assets)} assets) to {out_path}")


if __name__ == "__main__":
    main()
