<div align="center">

<p>
  <a href="./README.md">English</a> ·
  <a href="./README.zh-CN.md">简体中文</a> ·
  <a href="./README.zh-TW.md">繁體中文</a> ·
  <a href="./README.ja.md">日本語</a> ·
  <a href="./README.ko.md">한국어</a> ·
  <strong>Deutsch</strong> ·
  <a href="./README.es.md">Español</a> ·
  <a href="./README.fr.md">Français</a>
</p>

<img src="./packaging/assets/logo.svg" width="68" height="68" alt="Dive Makeup Logo" />

<h1>Dive Makeup</h1>

<p>
  <strong>Sag, was zu tun ist — und schau zu, wie es erledigt wird.</strong><br />
  Ein quelloffener KI-Begleiter für den Desktop. Er sieht deinen Bildschirm und zeigt dir den Weg oder erledigt es für dich.<br />
  <sub>macOS · Windows · Linux · nativ in reinem Go, etwa 30 MB RAM, kein Electron</sub>
</p>

<p>
  <a href="https://dive.makeup/de"><img src="https://img.shields.io/badge/Website-dive.makeup-121418?style=flat-square&labelColor=f6f5f2" alt="Website" /></a>
  <a href="https://github.com/web-casa/divemakeup/releases"><img src="https://img.shields.io/github/v/release/web-casa/divemakeup?style=flat-square&label=Release&labelColor=f6f5f2&color=121418" alt="Aktuelle Version" /></a>
  <a href="https://github.com/web-casa/divemakeup/actions/workflows/ci.yml"><img src="https://img.shields.io/github/actions/workflow/status/web-casa/divemakeup/ci.yml?branch=main&style=flat-square&label=CI&labelColor=f6f5f2" alt="CI-Status" /></a>
  <a href="LICENSE"><img src="https://img.shields.io/badge/License-Apache_2.0-121418?style=flat-square&labelColor=f6f5f2" alt="Apache-2.0 Lizenz" /></a>
</p>

<p>
  <a href="#sag-es-einfach">Sag es einfach</a> ·
  <a href="#zwei-arten-zu-helfen">Zwei Arten zu helfen</a> ·
  <a href="#downloads">Downloads</a> ·
  <a href="#schnellstart">Schnellstart</a> ·
  <a href="https://dive.makeup/de">Website</a> ·
  <a href="https://dive.makeup/de/skills">Skills</a>
</p>

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="./docs/assets/readme/de/hero-dark.webp" />
  <img src="./docs/assets/readme/de/hero-light.webp" width="100%" alt="Die schwebende Insel beim Zuhören, Nachdenken und Arbeiten, daneben die Schnelleinstellungen" />
</picture>

</div>

> [!NOTE]
> **Nur offizielle Quellen**: **[dive.makeup](https://dive.makeup)** und **[github.com/web-casa/divemakeup](https://github.com/web-casa/divemakeup)** sind unsere einzigen offiziellen Kanäle. Ähnliche Domains wie `divemakeup.cn` oder `divemakeup.com` gehören **nicht** zu uns. Bitte prüfe stets `SHA256SUMS.txt`.

## Sag es einfach

| Du sagst | Es passiert |
| :--- | :--- |
| „Sag Lena, dass Dienstag um 10 passt“ | Öffnet die Mail und schreibt die Antwort. Senden entscheidest du. |
| „Such ein Video zum Umtopfen einer Monstera“ | Öffnet den Browser, sucht und spielt es ab |
| „Buche Physio am Donnerstag um 15:30“ | Wählt den Termin, füllt aus, **fragt vor dem Bezahlen** |
| „Leg die Belege aus Downloads in einen Ordner“ | Legt den Ordner an und verschiebt sie |
| „Die Schrift ist zu klein. Wie wird sie größer?“ | Kreist den Regler ein. Du ziehst ihn. |
| „Lösche die alten Screenshots in Downloads“ | Sucht und markiert sie, **fragt vor dem Löschen** |

<sub>Beispiele im Modus „KI Auto“, der Voreinstellung der Direkt-Downloads. Wie gut es klappt, hängt vom Modell und vom Bildschirminhalt ab.</sub>

## Zwei Arten zu helfen

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="./docs/assets/readme/de/ways-dark.webp" />
  <img src="./docs/assets/readme/de/ways-light.webp" width="100%" alt="Die Auswahl beim ersten Start neben dem Anleitungsmodus, der Fehler auf einem Übungsplakat markiert" />
</picture>

- **Für mich erledigen** – es klickt und tippt für dich. Außer im Modus „Vollautomatisch“ fragt es vorher bei Terminalbefehlen, Zahlungen und Löschungen.
- **Nur zeigen** – es kreist die Stelle ein und erklärt jeden Schritt; Maus und Tastatur behältst du. 13 signierte Desktop-Skills bieten Übungsstoff.

## Beruhigt abgeben

- **Es sieht nur den freigegebenen Bildschirm.** API-Schlüssel bleiben im Anmeldeinformationsspeicher des Systems.
- **Vier Sicherheitsmodi:** Vollautomatisch (fragt nie; für virtuelle Maschinen), KI Auto, Freigabe und Nur Lesen. Freigaben erscheinen in einem Fenster eines eigenen Prozesses.
- **Jederzeit anhalten:** `Esc`, eine Taste oder ein Klick, und die Kontrolle ist innerhalb von 15 ms zurück.
- **Rückgängig und Wiedergabe:** Umkehrbare Aktionen nimmst du ohne Modellaufruf mit einem Klick zurück, die letzte Aufgabe lässt sich Schritt für Schritt abspielen.

<details>
<summary><strong>Sicherheitsarchitektur und Entwurfsdokumente</strong></summary>

<p align="center">
  <img src="./docs/assets/readme/en/architecture.svg" width="100%" alt="Dive Makeup Mehrprozess-Sicherheitsarchitektur" />
</p>

- [Skydive-Arena Benchmark](docs/SKYDIVE_ARENA_BENCHMARK.md) · [Designsystem](docs/DESIGN.md) · [Changelog](CHANGELOG.md) · [Roadmap](docs/ROADMAP.md) · [QA &amp; E2E](qa/README.md)
- [ADR-0001](docs/adr/0001-architecture-baseline.md) · [ADR-0002](docs/adr/0002-m1-readonly-boundaries.md) · [ADR-0003](docs/adr/0003-m15-controlled-execution.md) · [ADR-0004](docs/adr/0004-unified-launcher-roleui-ipc.md) · [ADR-0005](docs/adr/0005-m15-optional-accessibility-boundaries.md) · [ADR-0006](docs/adr/0006-cli-subscription-bridge-trust-boundary.md)
- [Datenschutz](https://dive.makeup/de/privacy) · [Apache-2.0](LICENSE)

[Sicherheitsrichtlinie](./SECURITY.md)

</details>

## Dein Modell, deine Wahl

- **Cloud mit Live-Sprache:** Qwen, Gemini, OpenAI, Doubao, MOSS und mehr. Plattformen wie OpenRouter oder OpenCode Go bieten mehrere Modelle mit einem Schlüssel.
- **Lokal und kostenlos:** der eingebaute `llama-server` oder Ollama, LM Studio, Lemonade und oMLX.
- **Vorhandene Abos:** CLIs wie Codex, OpenCode oder Claude Code anbinden (nur Anleitung, keine Aktionen).
- **Für andere Agenten:** ein MCP-2.0-Server über `stdio` oder HTTP.

<details>
<summary><strong>Auf echtem Windows 11 gemessen: der Skydive-Arena-Benchmark</strong></summary>

End-to-End auf einem echten, isolierten **Windows 11 LTSC 2024 (`26100.1742`)** Desktop per reiner Bildschirmaufnahme, nativem `SendInput` und `SafetyBroker` gemessen (**null DOM/CDP-Injection**, Upstream `MiG-NJU/MiniSkydive` @ `ff8065f`):

<p align="center">
  <img src="./docs/assets/readme/en/benchmark.svg" width="100%" alt="Dive Makeup v0.10.0 Skydive-Arena Windows 11 Core 5 Benchmark" />
</p>

| Lauf / Referenz | Kanal &amp; Modus | Core 5 Ø | vs `20.0` | KV-Cache-Treffer |
| :--- | :--- | :---: | :---: | :---: |
| **`GLM-5.4`** (`Sys12`) | OpenCode Go · `prefix_cache` (`64f`) | **`443.0`** | **`22.15×`** | `53.7%` |
| **`DeepSeek-V4.1-Flash`** (`Sys12`, Spitze) | OpenCode Go · `prefix_cache` (`64f`) | **`416.6`** (2-Lauf-Mittel `342.1`) | **`20.83×`** | `61.1%` |
| **`MiniMax-M4`** (`Sys12`) | OpenCode Go · `prefix_cache` (`64f`) | **`319.2`** | **`15.96×`** | **`67.8%`** |
| `Baseline CUA` *(Paper Core 5)* | `arXiv:2612.35593` Referenz | `618.8` | — | — |
| `v0.9.3 Frühe Baseline` | `deepseek-v4.1-flash` · `single_turn + off` | `20.0` | `1.00×` | — |

<sub>Einzelstrom-Vision (`0.1–0.5 Hz`) übertrifft in Core 5 die Echtzeit-CUAs `Open-Skydive` (`292.0`) und `Freefall` (`335.2`). Vollständige Ergebnisse, Screenshots &amp; `dive-eval`-Anleitung: **[`docs/SKYDIVE_ARENA_BENCHMARK.md`](./docs/SKYDIVE_ARENA_BENCHMARK.md)**.</sub>

</details>

## Downloads

Verifizierte Installer unter **[GitHub Releases](https://github.com/web-casa/divemakeup/releases/latest)** oder **[dive.makeup/de](https://dive.makeup/de)**:

| Plattform | Architekturen | Pakete | Hinweise |
| :--- | :--- | :--- | :--- |
| **macOS 14+** | `arm64`, `amd64` | `.dmg`, `.app.tar.gz` | Mit Apple Developer ID signiert &amp; notarisiert |
| **Windows 10/11** | `amd64`, `arm64` | `-portable.zip`, `.msix` | DXGI, HDR-Tonemapping &amp; UIA ([Signaturrichtlinie](docs/CODE_SIGNING_POLICY.md)) |
| **Linux** | `amd64`, `arm64` | `.deb`, `.rpm`, `.pkg.tar.zst`, `.tar.gz`, AUR `divemakeup-bin` | Wayland Portal/PipeWire &amp; X11 (`purego`, `CGO_ENABLED=0`) |

Änderungen je Version: [CHANGELOG](./CHANGELOG.md) · [Releases](https://github.com/web-casa/divemakeup/releases)

## Schnellstart

Erfordert **Go 1.27.5** (`GOTOOLCHAIN=local`). Start stets über `dive-launcher`:

```bash
go build -o bin/ ./cmd/...
./bin/dive-launcher --lang de

# MCP-2.0-Konfiguration ausgeben (antigravity | claude | cursor | codex | opencode | all)
./bin/dive-launcher --print-mcp-config --mcp-host claude
```

<details>
<summary><strong>Entwickler-Gates, Diagnose &amp; lokales Packaging</strong></summary>

```bash
./bin/dive-launcher --doctor --json
./bin/dive-launcher --eval
./scripts/check_gates.sh
./scripts/check_third_party_licenses.sh
```

</details>

---

<div align="center">

<p>
  <a href="https://www.aat.ee/projects/dive-makeup" target="_blank" rel="noopener" title="aat.ee Top 1 Daily Winner"><picture><source media="(prefers-color-scheme: dark)" srcset="https://www.aat.ee/images/badges/top1-dark.svg" /><img src="https://www.aat.ee/images/badges/top1-light.svg" alt="aat.ee Top 1 Daily Winner" height="44" /></picture></a>&nbsp;&nbsp;<a href="https://hicyou.com" target="_blank" rel="dofollow" title="Featured on HiCyou"><picture><source media="(prefers-color-scheme: dark)" srcset="https://hicyou.com/badge/featured-dark.svg" /><img src="https://hicyou.com/badge/featured-light.svg" alt="Featured on HiCyou" height="44" /></picture></a>
</p>

</div>

<p align="center">
  <sub><a href="LICENSE">Apache-2.0</a> Open Source · Unabhängiges Projekt, nicht mit OpenAI oder Skydive verbunden.</sub>
</p>
