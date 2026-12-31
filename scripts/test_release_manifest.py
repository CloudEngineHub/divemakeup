#!/usr/bin/env python3
"""End-to-end tests for generate_release_manifest.py, website release-manifest.ts, and CI validators."""

from __future__ import annotations

import hashlib
import json
import os
import subprocess
import sys
import tempfile
import textwrap
import unittest

import yaml

REPO_ROOT = os.path.abspath(os.path.join(os.path.dirname(__file__), ".."))
GENERATOR = os.path.join(REPO_ROOT, "scripts", "generate_release_manifest.py")
WEBSITE_DIR = os.path.join(REPO_ROOT, "website")
VERSION = "0.12.0"
TAG = f"v{VERSION}"
REPO = "web-casa/divemakeup"


def write_asset(directory: str, filename: str, content: bytes) -> tuple[str, int]:
    path = os.path.join(directory, filename)
    with open(path, "wb") as fh:
        fh.write(content)
    return hashlib.sha256(content).hexdigest(), len(content)


def build_synthetic_inputs(tmp_dir: str) -> tuple[str, str, str, int]:
    meta_dir = os.path.join(tmp_dir, "meta")
    assets_dir = os.path.join(tmp_dir, "assets")
    os.makedirs(meta_dir)
    os.makedirs(assets_dir)

    groups = [
        (
            "darwin",
            "arm64",
            [
                (f"DiveMakeup-{VERSION}-darwin-arm64.dmg", "dmg", True, True, True, True),
                (f"DiveMakeup-{VERSION}-darwin-arm64.app.tar.gz", "app-tar-gz", True, True, True, False),
            ],
        ),
        (
            "darwin",
            "amd64",
            [
                (f"DiveMakeup-{VERSION}-darwin-amd64.dmg", "dmg", True, True, True, True),
                (f"DiveMakeup-{VERSION}-darwin-amd64.app.tar.gz", "app-tar-gz", True, True, True, False),
            ],
        ),
        (
            "windows",
            "amd64",
            [
                (f"DiveMakeup-{VERSION}-windows-amd64-unsigned-setup.exe", "setup-exe", False, False, False, True),
                (f"DiveMakeup-{VERSION}-windows-amd64-portable.zip", "portable-zip", False, False, False, False),
                (f"DiveMakeup-{VERSION}-windows-amd64-unsigned.msix", "msix", False, False, False, False),
            ],
        ),
        (
            "windows",
            "arm64",
            [
                (f"DiveMakeup-{VERSION}-windows-arm64-setup.exe", "setup-exe", True, True, False, True),
                (f"DiveMakeup-{VERSION}-windows-arm64-portable.zip", "portable-zip", False, True, False, False),
                (f"DiveMakeup-{VERSION}-windows-arm64.msix", "msix", True, True, False, False),
            ],
        ),
        (
            "linux",
            "amd64",
            [
                (f"DiveMakeup-{VERSION}-linux-amd64-preview.deb", "deb", False, False, False, True),
                (f"DiveMakeup-{VERSION}-linux-amd64-preview.rpm", "rpm", False, False, False, False),
                (f"DiveMakeup-{VERSION}-linux-amd64-preview.pkg.tar.zst", "arch-pkg", False, False, False, False),
                (f"DiveMakeup-{VERSION}-linux-amd64-preview.tar.gz", "tar-gz", False, False, False, False),
            ],
        ),
        (
            "linux",
            "arm64",
            [
                (f"DiveMakeup-{VERSION}-linux-arm64-preview.deb", "deb", False, False, False, True),
                (f"DiveMakeup-{VERSION}-linux-arm64-preview.rpm", "rpm", False, False, False, False),
                (f"DiveMakeup-{VERSION}-linux-arm64-preview.pkg.tar.zst", "arch-pkg", False, False, False, False),
                (f"DiveMakeup-{VERSION}-linux-arm64-preview.tar.gz", "tar-gz", False, False, False, False),
            ],
        ),
    ]

    sum_lines: list[str] = []
    total = 0
    for os_name, arch, items in groups:
        artifacts = []
        for idx, (fname, fmt, art_signed, payload_signed, notarized, primary) in enumerate(items):
            digest, sz = write_asset(assets_dir, fname, f"payload-{os_name}-{arch}-{idx}-{fname}".encode())
            sum_lines.append(f"{digest}  {fname}")
            artifacts.append(
                {
                    "filename": fname,
                    "format": fmt,
                    "sha256": digest,
                    "size_bytes": sz,
                    "artifact_signed": art_signed,
                    "payload_signed": payload_signed,
                    "notarized": notarized,
                    "primary": primary,
                }
            )
            total += 1
        meta_path = os.path.join(meta_dir, f"release-meta-{os_name}-{arch}.json")
        with open(meta_path, "w", encoding="utf-8") as fh:
            json.dump(
                {
                    "schema_version": 1,
                    "os": os_name,
                    "arch": arch,
                    "bundle_mode": "thin",
                    "version": VERSION,
                    "artifacts": artifacts,
                },
                fh,
                indent=2,
            )

    checksums_path = os.path.join(tmp_dir, "SHA256SUMS.txt")
    with open(checksums_path, "w", encoding="utf-8") as fh:
        fh.write("\n".join(sum_lines) + "\n")

    return checksums_path, meta_dir, assets_dir, total


def compile_website_manifest_module(out_dir: str) -> str:
    tsc_bin = os.path.join(WEBSITE_DIR, "node_modules", ".bin", "tsc")
    cmd = [
        tsc_bin,
        "--target",
        "ES2022",
        "--module",
        "CommonJS",
        "--esModuleInterop",
        "--skipLibCheck",
        "--outDir",
        out_dir,
        os.path.join(WEBSITE_DIR, "src", "lib", "release-manifest.ts"),
        os.path.join(WEBSITE_DIR, "src", "lib", "shared.ts"),
    ]
    res = subprocess.run(cmd, capture_output=True, text=True, check=False)
    if res.returncode != 0:
        raise AssertionError(f"tsc failed:\nSTDOUT:\n{res.stdout}\nSTDERR:\n{res.stderr}")
    return os.path.join(out_dir, "release-manifest.js")


class TestReleaseManifestIntegration(unittest.TestCase):
    def test_generator_output_validates_in_website_ts(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            checksums, meta_dir, assets_dir, expected_count = build_synthetic_inputs(tmp)
            manifest_path = os.path.join(tmp, "latest.json")
            res = subprocess.run(
                [
                    sys.executable,
                    GENERATOR,
                    "--checksums",
                    checksums,
                    "--meta-dir",
                    meta_dir,
                    "--assets-dir",
                    assets_dir,
                    "--version",
                    VERSION,
                    "--repo",
                    REPO,
                    "--output",
                    manifest_path,
                    "--published-at",
                    "2026-12-31T00:00:00Z",
                ],
                capture_output=True,
                text=True,
                check=False,
            )
            self.assertEqual(res.returncode, 0, msg=res.stderr)

            with open(manifest_path, "r", encoding="utf-8") as fh:
                manifest = json.load(fh)
            self.assertEqual(len(manifest["assets"]), expected_count)
            for asset in manifest["assets"]:
                self.assertIn("name", asset)
                self.assertTrue(asset["url"].endswith("/" + asset["name"]))

            ts_out = os.path.join(tmp, "ts-out")
            manifest_js = compile_website_manifest_module(ts_out)
            shared_js = os.path.join(ts_out, "shared.js")

            node_script = textwrap.dedent(
                """
                const assert = require('node:assert/strict');
                const fs = require('node:fs');
                const rm = require(process.argv[1]);
                const shared = require(process.argv[2]);
                const raw = JSON.parse(fs.readFileSync(process.argv[3], 'utf8'));

                const validated = rm.validateReleaseManifest(raw);
                assert.ok(validated, 'validateReleaseManifest returned null');
                assert.equal(validated.assets.length, raw.assets.length, 'assets were dropped during validation');

                const expectedFormats = new Set(['dmg', 'app.tar.gz', 'setup.exe', 'portable.zip', 'msix', 'deb', 'rpm', 'pkg.tar.zst', 'tar.gz']);
                for (const a of validated.assets) {
                  assert.ok(expectedFormats.has(a.format), `unexpected format: ${a.format}`);
                  assert.equal(a.sha256.length, 64);
                  assert.ok(a.size_bytes > 0);
                }

                // Installer recommendation checks (signed & unsigned Windows, macOS, Linux)
                assert.equal(
                  rm.pickRecommendedAsset(validated, 'darwin', 'arm64').name,
                  'DiveMakeup-0.12.0-darwin-arm64.dmg',
                );
                assert.equal(
                  rm.pickRecommendedAsset(validated, 'darwin', 'amd64').name,
                  'DiveMakeup-0.12.0-darwin-amd64.dmg',
                );
                assert.equal(
                  rm.pickRecommendedAsset(validated, 'windows', 'amd64').name,
                  'DiveMakeup-0.12.0-windows-amd64-unsigned-setup.exe',
                );
                assert.equal(
                  rm.pickRecommendedAsset(validated, 'windows', 'arm64').name,
                  'DiveMakeup-0.12.0-windows-arm64-setup.exe',
                );
                for (const fmt of ['deb', 'rpm', 'pkg.tar.zst', 'tar.gz']) {
                  assert.equal(
                    rm.pickRecommendedAsset(validated, 'linux', 'amd64', fmt).format,
                    fmt,
                  );
                }

                // URL hardening checks
                assert.equal(rm.isSafeReleasePageUrl('https://github.com/web-casa/divemakeup/releases'), true);
                assert.equal(rm.isSafeReleasePageUrl('https://github.com/web-casa/divemakeup/releases/tag/v0.12.0'), true);
                for (const bad of [
                  'http://github.com/web-casa/divemakeup/releases/tag/v0.12.0',
                  'https://evil.com/web-casa/divemakeup/releases/tag/v0.12.0',
                  'https://user:pass@github.com/web-casa/divemakeup/releases/tag/v0.12.0',
                  'https://github.com:443/web-casa/divemakeup/releases/tag/v0.12.0',
                  'https://github.com/web-casa/divemakeup/releases/tag/v0.12.0?x=1',
                  'https://github.com/web-casa/divemakeup/releases/tag/v0.12.0#frag',
                  'https://github.com/web-casa/divemakeup/releases/tag/v0.12.0/../other',
                  'https://github.com/web-casa/divemakeup/releases/tag/v0.12.0%2fextra',
                ]) {
                  assert.equal(rm.isSafeReleasePageUrl(bad), false, `expected reject for ${bad}`);
                }

                assert.equal(
                  shared.isSafeReleaseAssetUrl('https://github.com/web-casa/divemakeup/releases/download/v0.12.0/DiveMakeup-0.12.0+build1.dmg'),
                  true,
                );
                assert.equal(
                  shared.isSafeReleaseAssetUrl('https://github.com/web-casa/divemakeup/releases/download/v0.12.0/../evil.dmg'),
                  false,
                );

                // Legacy hyphenated formats normalize; unknown formats are dropped.
                const mutated = structuredClone(raw);
                mutated.assets[0].format = 'app-tar-gz';
                mutated.assets[0].name = 'DiveMakeup-0.12.0-darwin-amd64.app.tar.gz';
                mutated.assets[0].url = 'https://github.com/web-casa/divemakeup/releases/download/v0.12.0/DiveMakeup-0.12.0-darwin-amd64.app.tar.gz';
                mutated.assets.push({ ...mutated.assets[0], format: 'evil-format' });
                const validatedMutated = rm.validateReleaseManifest(mutated);
                assert.equal(validatedMutated.assets.length, raw.assets.length);
                assert.equal(validatedMutated.assets[0].format, 'app.tar.gz');

                console.log('NODE_OK', validated.assets.length);
                """
            )
            node_res = subprocess.run(
                ["node", "-e", node_script, manifest_js, shared_js, manifest_path],
                capture_output=True,
                text=True,
                check=False,
            )
            self.assertEqual(node_res.returncode, 0, msg=f"STDOUT:\n{node_res.stdout}\nSTDERR:\n{node_res.stderr}")
            self.assertIn(f"NODE_OK {expected_count}", node_res.stdout)

    def test_generator_rejects_bad_filenames_and_repos(self) -> None:
        bad_repos = ["../repo", "owner/..", ".owner/repo", "owner/.repo", "owner/a..b", "a/b/c"]
        bad_filenames = ["../evil.dmg", ".hidden.dmg", "a b.dmg", "a?b.dmg", "a#b.dmg", "a%20b.dmg", "a\\b.dmg", "a..b.dmg"]
        with tempfile.TemporaryDirectory() as tmp:
            checksums, meta_dir, _, _ = build_synthetic_inputs(tmp)
            out = os.path.join(tmp, "out.json")
            for repo in bad_repos:
                res = subprocess.run(
                    [sys.executable, GENERATOR, "--checksums", checksums, "--meta-dir", meta_dir, "--version", VERSION, "--repo", repo, "--output", out],
                    capture_output=True,
                    text=True,
                    check=False,
                )
                self.assertNotEqual(res.returncode, 0, msg=f"repo should fail: {repo!r}")

            for fname in bad_filenames:
                bad_sums = os.path.join(tmp, "bad-sums.txt")
                with open(bad_sums, "w", encoding="utf-8") as fh:
                    fh.write(f"{'a' * 64}  {fname}\n")
                res = subprocess.run(
                    [sys.executable, GENERATOR, "--checksums", bad_sums, "--meta-dir", meta_dir, "--version", VERSION, "--repo", REPO, "--output", out],
                    capture_output=True,
                    text=True,
                    check=False,
                )
                self.assertNotEqual(res.returncode, 0, msg=f"filename should fail: {fname!r}")

    def test_ci_workflow_validators_accept_generated_and_reject_non_dict(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            checksums, meta_dir, assets_dir, _ = build_synthetic_inputs(tmp)
            manifest_path = os.path.join(tmp, "latest.json")
            subprocess.run(
                [
                    sys.executable,
                    GENERATOR,
                    "--checksums",
                    checksums,
                    "--meta-dir",
                    meta_dir,
                    "--assets-dir",
                    assets_dir,
                    "--version",
                    VERSION,
                    "--repo",
                    REPO,
                    "--output",
                    manifest_path,
                ],
                check=True,
                capture_output=True,
                text=True,
            )

            with open(os.path.join(REPO_ROOT, ".github", "workflows", "release.yml"), "r", encoding="utf-8") as fh:
                rel_wf = yaml.safe_load(fh)
            sync_step_script = rel_wf["jobs"]["sync-website"]["steps"][3]["run"]
            py_body = sync_step_script.split("<<'PY'\n", 1)[1].rsplit("\nPY", 1)[0]

            dst_ok = os.path.join(tmp, "dst-ok.json")
            ok_res = subprocess.run(
                [sys.executable, "-c", py_body, manifest_path, dst_ok, VERSION, TAG, REPO],
                capture_output=True,
                text=True,
                check=False,
            )
            self.assertEqual(ok_res.returncode, 0, msg=ok_res.stderr)

            with open(manifest_path, "r", encoding="utf-8") as fh:
                bad_manifest = json.load(fh)
            bad_manifest["assets"].append("not-a-dict")
            bad_path = os.path.join(tmp, "bad.json")
            with open(bad_path, "w", encoding="utf-8") as fh:
                json.dump(bad_manifest, fh)
            bad_res = subprocess.run(
                [sys.executable, "-c", py_body, bad_path, dst_ok, VERSION, TAG, REPO],
                capture_output=True,
                text=True,
                check=False,
            )
            self.assertNotEqual(bad_res.returncode, 0, msg="release.yml sync-website validator must reject non-dict asset")

            # Also verify website-ci.yml embedded attached-manifest & static-export validators.
            with open(os.path.join(REPO_ROOT, ".github", "workflows", "website-ci.yml"), "r", encoding="utf-8") as fh:
                web_wf = yaml.safe_load(fh)
            sync_step = next(s for s in web_wf["jobs"]["build-website"]["steps"] if "Sync latest stable" in s["name"])
            sync_py = sync_step["run"].split("<<'PY'\n", 1)[1].rsplit("\nPY", 1)[0]
            # Extract helper definitions up to `with open(MANIFEST_PATH` so we can unit-test without network.
            sync_defs = sync_py.split("\nwith open(MANIFEST_PATH", 1)[0]
            ns: dict = {}
            exec(compile(sync_defs, "website-ci-sync.py", "exec"), ns)
            with open(manifest_path, "r", encoding="utf-8") as fh:
                good_manifest = json.load(fh)
            self.assertTrue(ns["is_valid_attached_manifest"](good_manifest, VERSION, (0, 12, 0)))
            self.assertFalse(ns["is_valid_attached_manifest"](bad_manifest, VERSION, (0, 12, 0)))
            bad_url_manifest = json.loads(json.dumps(good_manifest))
            bad_url_manifest["release_url"] = f"https://github.com/{REPO}/releases/tag/{TAG}?x=1"
            self.assertFalse(ns["is_valid_attached_manifest"](bad_url_manifest, VERSION, (0, 12, 0)))

            verify_step = next(s for s in web_wf["jobs"]["build-website"]["steps"] if "Verify static export" in s["name"])
            verify_py = verify_step["run"].split("<<'PY'\n", 1)[1].rsplit("\nPY", 1)[0]
            fake_out = os.path.join(tmp, "out", "releases")
            os.makedirs(fake_out, exist_ok=True)
            with open(os.path.join(fake_out, "latest.json"), "w", encoding="utf-8") as fh:
                json.dump(good_manifest, fh)
            ok_verify = subprocess.run([sys.executable, "-c", verify_py], cwd=tmp, capture_output=True, text=True, check=False)
            self.assertEqual(ok_verify.returncode, 0, msg=ok_verify.stderr)
            with open(os.path.join(fake_out, "latest.json"), "w", encoding="utf-8") as fh:
                json.dump(bad_manifest, fh)
            bad_verify = subprocess.run([sys.executable, "-c", verify_py], cwd=tmp, capture_output=True, text=True, check=False)
            self.assertNotEqual(bad_verify.returncode, 0, msg="website-ci verify validator must reject non-dict asset")


if __name__ == "__main__":
    unittest.main(verbosity=2)
