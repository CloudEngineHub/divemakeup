<div align="center">

<p>
  <a href="./README.md">English</a> ·
  <a href="./README.zh-CN.md">简体中文</a> ·
  <a href="./README.zh-TW.md">繁體中文</a> ·
  <a href="./README.ja.md">日本語</a> ·
  <a href="./README.ko.md">한국어</a> ·
  <a href="./README.de.md">Deutsch</a> ·
  <a href="./README.es.md">Español</a> ·
  <strong>Français</strong>
</p>

<img src="./packaging/assets/logo.svg" width="68" height="68" alt="Logo Dive Makeup" />

<h1>Dive Makeup</h1>

<p>
  <strong>Dites-le, regardez-le se faire.</strong><br />
  Un compagnon IA open source pour le bureau. Il voit votre écran, puis vous montre comment faire ou le fait pour vous.<br />
  <sub>macOS · Windows · Linux · natif en Go pur, environ 30 Mo de RAM, sans Electron</sub>
</p>

<p>
  <a href="https://dive.makeup/fr"><img src="https://img.shields.io/badge/Site%20web-dive.makeup-121418?style=flat-square&labelColor=f6f5f2" alt="Site web" /></a>
  <a href="https://github.com/web-casa/divemakeup/releases"><img src="https://img.shields.io/github/v/release/web-casa/divemakeup?style=flat-square&label=Version&labelColor=f6f5f2&color=121418" alt="Dernière version" /></a>
  <a href="https://github.com/web-casa/divemakeup/actions/workflows/ci.yml"><img src="https://img.shields.io/github/actions/workflow/status/web-casa/divemakeup/ci.yml?branch=main&style=flat-square&label=CI&labelColor=f6f5f2" alt="Statut CI" /></a>
  <a href="LICENSE"><img src="https://img.shields.io/badge/License-Apache_2.0-121418?style=flat-square&labelColor=f6f5f2" alt="Licence Apache-2.0" /></a>
</p>

<p>
  <a href="#il-suffit-de-le-dire">Il suffit de le dire</a> ·
  <a href="#deux-façons-daider">Deux façons d’aider</a> ·
  <a href="#téléchargements">Téléchargements</a> ·
  <a href="#démarrage-rapide">Démarrage rapide</a> ·
  <a href="https://dive.makeup/fr">Site web</a> ·
  <a href="https://dive.makeup/fr/skills">Skills</a>
</p>

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="./docs/assets/readme/fr/hero-dark.webp" />
  <img src="./docs/assets/readme/fr/hero-light.webp" width="100%" alt="L’île flottante qui écoute, réfléchit et agit, à côté des réglages rapides" />
</picture>

</div>

> [!NOTE]
> **Sources officielles uniquement** : **[dive.makeup](https://dive.makeup)** et **[github.com/web-casa/divemakeup](https://github.com/web-casa/divemakeup)** sont nos seuls canaux officiels. Les domaines tels que `divemakeup.cn` ou `divemakeup.com` ne nous sont **pas** affiliés. Vérifiez toujours `SHA256SUMS.txt`.

## Il suffit de le dire

| Vous dites | Il fait |
| :--- | :--- |
| « Dis à Chloé que mardi à 10 h me va » | Ouvre le mail et rédige la réponse. L’envoi vous revient. |
| « Trouve une vidéo pour rempoter un monstera » | Ouvre le navigateur, cherche et lance la vidéo |
| « Réserve la kiné jeudi à 15 h 30 » | Choisit le créneau, remplit et **demande avant de payer** |
| « Range les reçus des Téléchargements dans un dossier » | Crée le dossier et les y déplace |
| « Le texte est trop petit. Comment l’agrandir ? » | Entoure le curseur à l’écran. Vous le faites glisser. |
| « Supprime les vieilles captures des Téléchargements » | Les trouve, les sélectionne et **demande avant de supprimer** |

<sub>Exemples en mode « IA Auto », le réglage par défaut des téléchargements directs. Le résultat dépend du modèle et du contenu à l’écran.</sub>

## Deux façons d’aider

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="./docs/assets/readme/fr/ways-dark.webp" />
  <img src="./docs/assets/readme/fr/ways-light.webp" width="100%" alt="Le choix du premier lancement à côté du mode guide signalant des erreurs sur une affiche d’entraînement" />
</picture>

- **Le faire pour moi** : il clique et saisit à votre place. Sauf en « Auto total », il demande avant les commandes de terminal, les paiements et les suppressions.
- **Me montrer seulement** : il entoure l’endroit et explique chaque étape ; la souris et le clavier restent à vous. 13 skills de bureau signés pour s’exercer.

## Déléguer l’esprit tranquille

- **Il ne voit que l’écran autorisé.** Les clés API restent dans le coffre d’identifiants du système.
- **Quatre modes de sécurité :** Auto total (ne demande jamais ; pour les machines virtuelles), IA Auto, Validation et Lecture seule. Les validations s’affichent dans une fenêtre d’un processus séparé.
- **Arrêtez à tout moment :** `Échap`, une touche ou un clic, et la main vous revient en moins de 15 ms.
- **Annuler et revoir :** les actions réversibles s’annulent en un clic sans appeler de modèle, et la dernière tâche peut être rejouée étape par étape.

<details>
<summary><strong>Architecture de sécurité et dossiers de conception</strong></summary>

<p align="center">
  <img src="./docs/assets/readme/en/architecture.svg" width="100%" alt="Architecture multi-processus de défense en profondeur" />
</p>

- [Benchmark Skydive-Arena](docs/SKYDIVE_ARENA_BENCHMARK.md) · [Système de design](docs/DESIGN.md) · [Changelog](CHANGELOG.md) · [Feuille de route](docs/ROADMAP.md) · [QA &amp; E2E](qa/README.md)
- [ADR-0001](docs/adr/0001-architecture-baseline.md) · [ADR-0002](docs/adr/0002-m1-readonly-boundaries.md) · [ADR-0003](docs/adr/0003-m15-controlled-execution.md) · [ADR-0004](docs/adr/0004-unified-launcher-roleui-ipc.md) · [ADR-0005](docs/adr/0005-m15-optional-accessibility-boundaries.md) · [ADR-0006](docs/adr/0006-cli-subscription-bridge-trust-boundary.md)
- [Confidentialité](https://dive.makeup/fr/privacy) · [Apache-2.0](LICENSE)

[Politique de sécurité](./SECURITY.md)

</details>

## Le modèle de votre choix

- **Dans le cloud, avec voix en direct :** Qwen, Gemini, OpenAI, Doubao, MOSS et d’autres. Des plateformes comme OpenRouter ou OpenCode Go donnent plusieurs modèles avec une seule clé.
- **En local, gratuitement :** le `llama-server` intégré, ou Ollama, LM Studio, Lemonade et oMLX.
- **Vos abonnements actuels :** reliez des CLI comme Codex, OpenCode ou Claude Code (guidage seul, sans action).
- **Pour d’autres agents :** un serveur MCP 2.0 en `stdio` ou HTTP.

<details>
<summary><strong>Mesuré sous un vrai Windows 11 : le benchmark Skydive-Arena</strong></summary>

Évalué de bout en bout sur un bureau réel **Windows 11 LTSC 2024 (`26100.1742`)** par captures d'écran pures, `SendInput` natif et `SafetyBroker` (**zéro injection DOM/CDP**, upstream `MiG-NJU/MiniSkydive` @ `ff8065f`) :

<p align="center">
  <img src="./docs/assets/readme/en/benchmark.svg" width="100%" alt="Benchmark Dive Makeup v0.10.0 Skydive-Arena sur Windows 11 Core 5" />
</p>

| Exécution / Référence | Canal &amp; mode | Moyenne Core 5 | vs `20.0` | Taux KV-Cache |
| :--- | :--- | :---: | :---: | :---: |
| **`GLM-5.4`** (`Sys12`) | OpenCode Go · `prefix_cache` (`64f`) | **`443.0`** | **`22.15×`** | `53.7%` |
| **`DeepSeek-V4.1-Flash`** (`Sys12`, pic) | OpenCode Go · `prefix_cache` (`64f`) | **`416.6`** (moyenne sur 2 exécutions `342.1`) | **`20.83×`** | `61.1%` |
| **`MiniMax-M4`** (`Sys12`) | OpenCode Go · `prefix_cache` (`64f`) | **`319.2`** | **`15.96×`** | **`67.8%`** |
| `Baseline CUA` *(Paper Core 5)* | Référence multimodale `arXiv:2612.35593` | `618.8` | — | — |
| `v0.9.3 Baseline initiale` | `deepseek-v4.1-flash` · `single_turn + off` | `20.0` | `1.00×` | — |

<sub>En vision discrète (`0.1–0.5 Hz`), Dive Makeup dépasse sur Core 5 les CUA temps réel `Open-Skydive` (`292.0`) et `Freefall` (`335.2`). Tableau complet, captures et reproduction `dive-eval` : **[`docs/SKYDIVE_ARENA_BENCHMARK.md`](./docs/SKYDIVE_ARENA_BENCHMARK.md)**.</sub>

</details>

## Téléchargements

Téléchargez les installateurs vérifiés sur **[GitHub Releases](https://github.com/web-casa/divemakeup/releases/latest)** ou **[dive.makeup/fr](https://dive.makeup/fr)** :

| Plateforme | Architectures | Paquets | Remarques |
| :--- | :--- | :--- | :--- |
| **macOS 14+** | `arm64`, `amd64` | `.dmg`, `.app.tar.gz` | Signé et notarisé Apple Developer ID |
| **Windows 10/11** | `amd64`, `arm64` | `-portable.zip`, `.msix` | DXGI, tone-mapping HDR et UIA ([politique de signature](docs/CODE_SIGNING_POLICY.md)) |
| **Linux** | `amd64`, `arm64` | `.deb`, `.rpm`, `.pkg.tar.zst`, `.tar.gz`, AUR `divemakeup-bin` | Wayland Portal/PipeWire et X11 (`purego`, `CGO_ENABLED=0`) |

Les changements de chaque version : [CHANGELOG](./CHANGELOG.md) · [Releases](https://github.com/web-casa/divemakeup/releases)

## Démarrage rapide

Nécessite **Go 1.27.5** (`GOTOOLCHAIN=local`). Lancez toujours via `dive-launcher` :

```bash
go build -o bin/ ./cmd/...
./bin/dive-launcher --lang fr

# Exporter la configuration MCP 2.0 (antigravity | claude | cursor | codex | opencode | all)
./bin/dive-launcher --print-mcp-config --mcp-host claude
```

<details>
<summary><strong>Vérifications développeur, diagnostics et empaquetage local</strong></summary>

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
  <sub>Open source <a href="LICENSE">Apache-2.0</a> · Projet indépendant, non affilié à OpenAI ni Skydive.</sub>
</p>
