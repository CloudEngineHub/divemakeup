# ADR-0007: `v0.11.0` Unified Single-Binary Architecture & UX-First Safety Model

- **Status**: Accepted
- **Date**: 2026-12-29
- **Supersedes (Direct Builds only)**: Multi-process 7-binary topology in `ADR-0002` / `ADR-0004`, and read-only-only CLI subscription bridge constraint in `ADR-0006`
- **Preserves**: Strict Store-build isolation (`-tags="mygo_appstore,mas"` for Mac App Store 0-SPI M1 Read-Only `./cmd/dive`, and `-tags="msstore"` zero-`os/exec` CLI bridge stub)

## Context

Through `v0.10.2`, Dive Makeup shipped 7 separate binaries (~92 MB uncompressed) with strict multi-process boundaries, repeated third-party AI consent popups, mandatory `--accept-execution-consent` CLI flags for `--mcp-stdio`, 4-step serial MCP action calls, aggressive hard-stop epoch revocations on ordinary human mouse/key interaction, `350ms` pointer-only approval dialogs, a compile-time ban on `SystemAudio` loopback capture, and read-only-only framing for CLI subscription bridges.

While those controls satisfied extreme worst-case isolation invariants, real-user feedback and peer benchmarking showed they caused severe friction:
1. Double TCC/Keychain prompts across macOS helper binaries and bloated downloads (~92 MB vs ~32 MB).
2. Broken first-paste MCP configs (`dive-launcher --mcp-stdio` failing with exit code 1) and verbose 4-call action loops.
3. Unnecessary second consent prompts after the user had already explicitly configured an API key, endpoint, or CLI bridge.
4. Abrupt task abortion whenever a user briefly touched the mouse wheel or clicked while Dive Makeup was running.
5. Sluggish, repetitive approval prompts for actions the user had just explicitly requested.
6. Unusable system audio capture (meetings, lectures, videos, audio benchmarks) and artificially blocked CLI subscription bridge execution in Direct builds.

## Decision

### 1. Single Unified Binary (`dive-launcher`) for Direct & MSStore Builds
- Direct and MSStore releases ship **one single executable**: `dive-launcher` (`dive-launcher.exe`).
- Existing external entry points (`CFBundleExecutable`, MSIX `ExecutionAlias`, Linux `.desktop` / `/usr/bin/divemakeup`, Arch AUR, and user MCP configs) already point to `dive-launcher`, making upgrades 100% compatible with zero config changes.
- Mac App Store (`-tags="mygo_appstore,mas"`) continues compiling `./cmd/dive` as a single-process, 0-SPI, M1 Read-Only Tutor application.
- Retired standalone binaries (`cmd/dive-broker`, `cmd/dive-runtime`, `cmd/dive-approval`, `cmd/dive-supervisor`, `cmd/dive-mcp`) are extracted into reusable internal packages:
  - `internal/brokerhost` (zero-MyGo)
  - `internal/runtimehost` (zero-MyGo)
  - `internal/supervisorhost` (zero-MyGo)
  - `internal/mcphost` (zero-MyGo)
  - `internal/approvalui` (MyGo UI, reusable in-process and standalone)

### 2. Single-Main-Process GUI Execution + Lightweight Crash-Recovery Watchdog
- Default GUI mode runs `ui.DesktopApp`, `approvalui` (in-process `mygo.Window`), `launcher.Orchestrator`, `brokerhost.HostedBroker` (`SafetyBroker` + `takeover.Watcher` + `store.Store` + local `b.sock` IPC listener), and `runtimehost` (`ClassicEngine` + HTTP/CLI-bridge planners) inside **one OS process** (`ExcludePIDs: []int{os.Getpid()}`).
- One lightweight self-spawned crash-recovery watchdog (`dive-launcher --internal-supervisor ...`) runs outside the Windows Job Object solely to release app-owned `InputLedger` keys/buttons if the main process terminates unexpectedly mid-drag or mid-hotkey.
- Standalone headless `--mcp-stdio` runs `brokerhost` and `mcphost` in-process (isolating state dir when no `--data-dir` is given), spawning `dive-launcher --internal-approval` on demand only when an approval prompt is actually needed.

### 3. UX-First Safety & Control Model
1. **Configure Provider = Consent**: Entering an API key, endpoint, or CLI bridge constitutes user consent. Blocking pre-task `MissingThirdPartyAIConsents` / `ErrThirdPartyAIConsentRequired` popups are retired; calm static privacy disclosures remain in Control Center -> Privacy & Budget.
2. **1-Step Out-of-the-Box MCP**:
   - `dive-launcher --mcp-stdio` works immediately without `--accept-execution-consent` (flag stays accepted for backward compatibility; `--readonly` remains available).
   - `divemakeup_propose_action` makes `action_id`, `session_id`, `epoch`, and `observation_id` optional, automatically generating an ID, acquiring the write lease, and capturing a fresh observation when omitted.
   - `ObserveTokenTTL` extends from `30s` to `5m`, tolerating benign `targetRev` increments (title/clock changes) while enforcing principal, role, session, epoch, `displayRev`, single-use consumption, and redaction.
3. **Skydive-Style `1.5s` Quiet-Period Yield & Silent Auto-Resume**:
   - Hard Stop (`<15ms`, epoch revocation + immediate input release) triggers strictly on **`Esc`**, **UI/Emergency Stop**, **Imperative Voice Stop**, watchdog faults, or opt-in `"strict"` mouse mode.
   - In default coexist mode, non-`Esc` human clicks, drags, wheel, or keys invoke `SafetyBroker.HandleHumanYield`: held virtual inputs release immediately, the task enters `"yielding"` for `1.5s` after the last physical input, then a fresh frame is captured and `ClassicEngine` silently resumes without failing the task.
4. **Frictionless Approval Dialog**:
   - Arming delay drops from `350ms` to `120ms`.
   - `Esc` rejects immediately; `Cmd+Enter` / `Ctrl+Enter` approves once armed (`OriginKeyboardShortcut`). Bare `Enter`/`Space` remain ignored, and `OriginVoice` remains rejected for `needsHand`.
   - **`Allow App for Session`** suppresses repetitive prompts for the same non-sensitive `TargetAppID` during the session (sensitive/password/payment/lockscreen windows always prompt).
   - In `AI Auto` (`relaxed_safe`), actions explicitly requested by the human prompt (send, delete, terminal) are de-duplicated when the session is not web-tainted; payment/currency and unrequested high-risk actions remain guarded.

### 4. Opt-In System Audio Loopback (Direct Builds Only)
- Direct builds unlock opt-in `AudioConfig.SystemAudioEnabled` (`audiocapture.Options{SystemAudio: true}`) behind the 8-locale **`Listen to computer audio` / `同时听电脑声音`** toggle (default `false`).
- Store builds (`-tags=mas` / `-tags=msstore`) keep `SystemAudio: false` and `KindSystem` forbidden at compile time via AST Gate 2d `-store=true`.

### 5. First-Class Sandboxed CLI Subscription Bridges (Direct Builds Only)
- Child CLI tool-locks (`claude --tools ""`, `codex sandbox: "read-only"`, `minimalChildEnv()`) remain intact so external CLIs cannot execute unrestricted shell tools.
- Direct builds recognize configured CLI bridges in `aiNotConnected()`, Controlled Execution, vision attachment (including `pi` and `claude` when supported), and read-only Screen Q&A fallback when zero API keys are configured.

## Consequences
- Disk footprint drops by ~65% (~92 MB -> ~32 MB).
- macOS TCC and Keychain ownership consolidate cleanly onto `com.webcasa.divemakeup` (`dive-launcher`).
- Store channels retain strict compile-time separation (`./cmd/dive` 0-SPI for MAS; zero-`os/exec` CLI bridge stub for MAS & MSStore).
