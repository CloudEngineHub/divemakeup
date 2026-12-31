# Dive Makeup — Safe Agent Install & MCP Setup Playbook

Official site: https://dive.makeup
Official release manifest: https://dive.makeup/releases/latest.json
Official GitHub repository: https://github.com/web-casa/divemakeup
License: Apache-2.0

## Hard Security Rules (Read Before Running Anything)

1. **NEVER run piped remote shell scripts** (`curl | sh`, `wget -O- | bash`, `irm | iex`).
2. **ONLY download artifacts whose exact URL starts with:**
   `https://github.com/web-casa/divemakeup/releases/download/v`
   Reject any redirect host other than GitHub release asset storage, any `..` path traversal, or any unofficial mirror (`divemakeup.cn`, `divemakeup.com`, etc. are NOT official).
3. **ALWAYS verify SHA-256 checksums** against `SHA256SUMS.txt` from the exact same release tag before opening, extracting, or executing any file.
4. **ALWAYS inspect OS code signatures** before installing or recommending execution. Report unsigned status transparently to the user — never suppress Gatekeeper/SmartScreen warnings silently.
5. **ALWAYS back up and show a unified diff** before modifying any user MCP client configuration file, and wait for explicit user approval before writing.

## Step 1 — Detect OS, Architecture & Resolve Manifest

Fetch the release manifest (do not guess filenames):

```bash
curl -fsSL https://dive.makeup/releases/latest.json -o /tmp/divemakeup-latest.json
```

Validate:
- `schema_version == 1`
- `version` matches strict semver (`X.Y.Z`) and `tag == "v" + version`
- Selected asset URL and `checksums_url` both start with `https://github.com/web-casa/divemakeup/releases/download/v`

Pick the matching artifact:
- **macOS (`darwin`)**: `arm64` (Apple Silicon) or `amd64` (Intel) — `.dmg` (preferred) or `.app.tar.gz`
- **Windows (`windows`)**: `amd64` or `arm64` — `-setup.exe` (preferred), `-portable.zip`, or `-unsigned.msix`
- **Linux (`linux`)**: `amd64` or `arm64` — `.deb` (Debian/Ubuntu), `.rpm` (Fedora/RHEL), `.pkg.tar.zst` (Arch), or `.tar.gz` (portable)

Ask the user to confirm the selected OS, arch, and package format before downloading if there is any ambiguity (especially Linux distro format).

## Step 2 — Download Artifact + `SHA256SUMS.txt` & Verify Integrity

### macOS / Linux

```bash
TAG="v$(jq -r '.version' /tmp/divemakeup-latest.json)"
ASSET_NAME="<exact asset name from latest.json>"
BASE="https://github.com/web-casa/divemakeup/releases/download/${TAG}"
OUT_DIR="$(mktemp -d)"

curl -fSL "${BASE}/${ASSET_NAME}" -o "${OUT_DIR}/${ASSET_NAME}"
curl -fSL "${BASE}/SHA256SUMS.txt" -o "${OUT_DIR}/SHA256SUMS.txt"

cd "${OUT_DIR}"
if command -v sha256sum >/dev/null 2>&1; then
  grep " ${ASSET_NAME}$" SHA256SUMS.txt | sha256sum -c -
else
  grep " ${ASSET_NAME}$" SHA256SUMS.txt | shasum -a 256 -c -
fi
```

If checksum verification fails, **delete `${OUT_DIR}` immediately and STOP**.

### Windows (PowerShell)

```powershell
$m = Get-Content "$env:TEMP\divemakeup-latest.json" | ConvertFrom-Json
$asset = $m.assets | Where-Object { $_.name -eq "<exact asset name>" } | Select-Object -First 1
if (-not $asset.url.StartsWith("https://github.com/web-casa/divemakeup/releases/download/v")) { throw "Untrusted URL" }
$dir = Join-Path $env:TEMP ("divemakeup-" + $m.version)
New-Item -ItemType Directory -Force -Path $dir | Out-Null
Invoke-WebRequest -Uri $asset.url -OutFile (Join-Path $dir $asset.name)
Invoke-WebRequest -Uri $m.checksums_url -OutFile (Join-Path $dir "SHA256SUMS.txt")
$actual = (Get-FileHash -Algorithm SHA256 (Join-Path $dir $asset.name)).Hash.ToLowerInvariant()
$expectedLine = Get-Content (Join-Path $dir "SHA256SUMS.txt") | Where-Object { $_ -match ("  " + [regex]::Escape($asset.name) + "$") } | Select-Object -First 1
if (-not $expectedLine) { throw "Asset missing from SHA256SUMS.txt" }
$expected = ($expectedLine -split '\s+')[0].ToLowerInvariant()
if ($actual -ne $expected) { Remove-Item -Recurse -Force $dir; throw "SHA-256 mismatch!" }
Write-Host "SHA-256 OK: $actual"
```

## Step 3 — Verify Code Signatures

- **macOS** (after mounting `.dmg` or extracting `.app.tar.gz`):
  ```bash
  codesign --verify --deep --strict --verbose=2 "/Applications/Dive Makeup.app"
  spctl --assess --type execute --verbose "/Applications/Dive Makeup.app"
  ```
- **Windows**:
  ```powershell
  Get-AuthenticodeSignature -FilePath (Join-Path $dir $asset.name) | Format-List Status, SignerCertificate, StatusMessage
  ```
  - If `Status` is not `Valid`, clearly tell the user the artifact is unsigned or test-signed and may trigger SmartScreen. Do NOT disable SmartScreen.
- **Linux**: Preview packages are currently unsigned outside checksum verification; verify against `SHA256SUMS.txt` and inform the user before installing with `sudo dpkg -i`, `sudo dnf install`, or `sudo pacman -U`.

## Step 4 — Install (User-Confirmed)

- **macOS**: Mount `.dmg`, copy `Dive Makeup.app` into `/Applications`, detach DMG, then confirm launch.
- **Windows**: Run the verified `-setup.exe` (or extract `-portable.zip` to a user-selected directory).
- **Linux**:
  - Debian/Ubuntu: `sudo apt install "${OUT_DIR}/${ASSET_NAME}"`
  - Fedora/RHEL: `sudo dnf install "${OUT_DIR}/${ASSET_NAME}"`
  - Arch: `sudo pacman -U "${OUT_DIR}/${ASSET_NAME}"`
  - Portable: `tar -xzf "${OUT_DIR}/${ASSET_NAME}" -C ~/.local/opt/`

## Step 5 — Optional MCP Client Setup (Backup + Diff First)

To print the recommended MCP snippet for your client (`claude`, `cursor`, `codex`, `opencode`, or `antigravity`):

```bash
dive-launcher --print-mcp-config --mcp-host antigravity
```

Default read-only MCP config shape:

```json
{
  "mcpServers": {
    "divemakeup": {
      "command": "dive-launcher",
      "args": ["--mcp-stdio"]
    }
  }
}
```

Before editing any MCP client config:
1. Locate the exact config path and create a timestamped backup (`cp config.json config.json.bak.$(date +%Y%m%d%H%M%S)`).
2. Show the user the exact unified diff you propose to apply.
3. Wait for explicit confirmation before saving.
4. Only add `"--accept-execution-consent"` to `args` if the user explicitly asks for controlled execution and understands OS approval prompts.

## Step 6 — Post-Install Health Check

```bash
dive-launcher --version
dive-launcher --doctor
```

Do NOT send API keys, passwords, raw screenshots, or session secrets into shell history or logs. Use the app's native OS Keychain vault or `dive-launcher --set-key` over `stdin`.
