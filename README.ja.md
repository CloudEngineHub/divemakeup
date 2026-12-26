<div align="center">

<p>
  <a href="./README.md">English</a> ·
  <a href="./README.zh-CN.md">简体中文</a> ·
  <a href="./README.zh-TW.md">繁體中文</a> ·
  <strong>日本語</strong> ·
  <a href="./README.ko.md">한국어</a> ·
  <a href="./README.de.md">Deutsch</a> ·
  <a href="./README.es.md">Español</a> ·
  <a href="./README.fr.md">Français</a>
</p>

<img src="./packaging/assets/logo.svg" width="68" height="68" alt="Dive Makeup ロゴ" />

<h1>Dive Makeup</h1>

<p>
  <strong>ひと言で依頼、そのまま完了を見守る。</strong><br />
  オープンソースのデスクトップ AI パートナー。画面を見て、やり方を指し示すか、代わりに操作します。<br />
  <sub>macOS · Windows · Linux · Pure Go ネイティブ描画、メモリ約 30 MB、Electron 不使用</sub>
</p>

<p>
  <a href="https://dive.makeup/ja"><img src="https://img.shields.io/badge/Website-dive.makeup-121418?style=flat-square&labelColor=f6f5f2" alt="公式サイト" /></a>
  <a href="https://github.com/web-casa/divemakeup/releases"><img src="https://img.shields.io/github/v/release/web-casa/divemakeup?style=flat-square&label=Release&labelColor=f6f5f2&color=121418" alt="最新リリース" /></a>
  <a href="https://github.com/web-casa/divemakeup/actions/workflows/ci.yml"><img src="https://img.shields.io/github/actions/workflow/status/web-casa/divemakeup/ci.yml?branch=main&style=flat-square&label=CI&labelColor=f6f5f2" alt="CI ステータス" /></a>
  <a href="LICENSE"><img src="https://img.shields.io/badge/License-Apache_2.0-121418?style=flat-square&labelColor=f6f5f2" alt="Apache-2.0 ライセンス" /></a>
</p>

<p>
  <a href="#こう話しかけるだけ">こう話しかけるだけ</a> ·
  <a href="#2-つの手伝い方">2 つの手伝い方</a> ·
  <a href="#ダウンロード">ダウンロード</a> ·
  <a href="#クイックスタート">クイックスタート</a> ·
  <a href="https://dive.makeup/ja">公式サイト</a> ·
  <a href="https://dive.makeup/ja/skills">スキル</a>
</p>

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="./docs/assets/readme/ja/hero-dark.webp" />
  <img src="./docs/assets/readme/ja/hero-light.webp" width="100%" alt="聞き取り・思考・実行中のフローティングアイランドと Quick Settings" />
</picture>

</div>

> [!NOTE]
> **公式チャネルのご案内**：**[dive.makeup](https://dive.makeup)** と **[github.com/web-casa/divemakeup](https://github.com/web-casa/divemakeup)** が唯一の公式配布元です。類似ドメイン（`divemakeup.cn` / `divemakeup.com` 等）とは一切関係ありません。ダウンロード時は `SHA256SUMS.txt` をご確認ください。

## こう話しかけるだけ

| あなた | 動き |
| :--- | :--- |
| 「佐藤さんに「火曜 10 時で大丈夫」と返して」 | メールを開いて返事を下書き。送るかはあなた次第 |
| 「モンステラの植え替え動画を探して」 | ブラウザで検索して再生 |
| 「木曜 15:30 の理学療法を予約して」 | 枠を選んで入力し、**支払う前に確認** |
| 「ダウンロードの領収書をフォルダーにまとめて」 | フォルダーを作って移動 |
| 「文字が小さいです。どう大きくしますか？」 | 画面のスライダーを丸で表示。動かすのはあなた |
| 「古いスクリーンショットを削除して」 | 探して選び、**削除前に確認** |

<sub>直接配布版の初期設定「AI 自動」での例です。うまくいくかは、選んだモデルと画面の内容によります。</sub>

## 2 つの手伝い方

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="./docs/assets/readme/ja/ways-dark.webp" />
  <img src="./docs/assets/readme/ja/ways-light.webp" width="100%" alt="初回起動の選択画面と、練習ポスターの誤りを示すガイドモード" />
</picture>

- **代わりに操作**：クリックと入力を代行します。「完全自動」以外では、ターミナル・支払い・削除は先に確認します。
- **教えるだけ**：画面に丸を付けて手順を説明し、マウスとキーボードはあなたのままです。署名付きデスクトップスキル 13 本で練習できます。

## 安心して任せる

- **見るのは許可した画面だけ。** API キーは OS の資格情報ストアに保存します。
- **4 段階の安全モード**：完全自動（確認なし。仮想マシン向け）、AI 自動、承認、読み取り専用。承認ウィンドウは別プロセスが表示します。
- **いつでも停止**：`Esc`、キー入力、クリックで、15 ms 以内に操作が戻ります。
- **元に戻す・再生**：取り消せる操作はモデルを呼ばずにワンクリックで戻せます。直近のタスクは手順ごとに再生できます。

<details>
<summary><strong>セキュリティ設計と設計記録</strong></summary>

<p align="center">
  <img src="./docs/assets/readme/en/architecture.svg" width="100%" alt="Dive Makeup マルチプロセス分離アーキテクチャ" />
</p>

- [Skydive-Arena ベンチマーク](docs/SKYDIVE_ARENA_BENCHMARK.md) · [デザイン仕様](docs/DESIGN.md) · [変更履歴](CHANGELOG.md) · [ロードマップ](docs/ROADMAP.md) · [QA &amp; E2E](qa/README.md)
- [ADR-0001](docs/adr/0001-architecture-baseline.md) · [ADR-0002](docs/adr/0002-m1-readonly-boundaries.md) · [ADR-0003](docs/adr/0003-m15-controlled-execution.md) · [ADR-0004](docs/adr/0004-unified-launcher-roleui-ipc.md) · [ADR-0005](docs/adr/0005-m15-optional-accessibility-boundaries.md) · [ADR-0006](docs/adr/0006-cli-subscription-bridge-trust-boundary.md)
- [プライバシーポリシー](https://dive.makeup/ja/privacy) · [Apache-2.0](LICENSE)

[セキュリティポリシー](./SECURITY.md)

</details>

## モデルは自由に選べます

- **クラウド（リアルタイム音声）**：Qwen、Gemini、OpenAI、Doubao、MOSS など。OpenRouter や OpenCode Go なら 1 つのキーで複数モデル。
- **ローカル（無料）**：内蔵 `llama-server`、Ollama、LM Studio、Lemonade、oMLX。
- **契約中のサブスク**：Codex、OpenCode、Claude Code などの CLI を接続（案内のみ、操作はしません）。
- **他のエージェント向け**：`stdio` / HTTP の MCP 2.0 サーバー。

<details>
<summary><strong>実機計測：Windows 11 での Skydive-Arena ベンチマーク</strong></summary>

隔離された実機 **Windows 11 LTSC 2024（`26100.1742`）** デスクトップ上で、純粋なスクリーンショット・ネイティブ `SendInput`・`SafetyBroker` 経由のみで計測（**DOM/CDP 注入ゼロ**、上流 `MiG-NJU/MiniSkydive` @ `ff8065f`）：

<p align="center">
  <img src="./docs/assets/readme/en/benchmark.svg" width="100%" alt="Dive Makeup v0.10.0 Skydive-Arena Windows 11 Core 5 ベンチマーク" />
</p>

| 実行 / 参照ベースライン | チャネル・モード | Core 5 平均 | `20.0` 比 | KV-Cache ヒット率 |
| :--- | :--- | :---: | :---: | :---: |
| **`GLM-5.4`**（`Sys12`） | OpenCode Go · `prefix_cache`（`64枚`） | **`443.0`** | **`22.15×`** | `53.7%` |
| **`DeepSeek-V4.1-Flash`**（`Sys12` 最大値） | OpenCode Go · `prefix_cache`（`64枚`） | **`416.6`**（2 回平均 `342.1`） | **`20.83×`** | `61.1%` |
| **`MiniMax-M4`**（`Sys12`） | OpenCode Go · `prefix_cache`（`64枚`） | **`319.2`** | **`15.96×`** | **`67.8%`** |
| `Baseline CUA`（*論文 Core 5 参照*） | `arXiv:2612.35593` マルチモーダル | `618.8` | — | — |
| `v0.9.3 初期ベースライン` | `deepseek-v4.1-flash` · `single_turn + off` | `20.0` | `1.00×` | — |

<sub>単一ストリーム離散視覚（`0.1–0.5 Hz`）ながら Core 5 で論文参照の `Open-Skydive`（`292.0`）および `Freefall`（`335.2`）を上回りました。詳細スコア・スクリーンショット・再現手順：**[`docs/SKYDIVE_ARENA_BENCHMARK.md`](./docs/SKYDIVE_ARENA_BENCHMARK.md)**。</sub>

</details>

## ダウンロード

**[GitHub Releases](https://github.com/web-casa/divemakeup/releases/latest)** または **[dive.makeup/ja](https://dive.makeup/ja)** から入手できます。

| プラットフォーム | アーキテクチャ | パッケージ | 備考 |
| :--- | :--- | :--- | :--- |
| **macOS 14+** | `arm64`, `amd64` | `.dmg`, `.app.tar.gz` | Apple Developer ID 署名・公証済み |
| **Windows 10/11** | `amd64`, `arm64` | `-portable.zip`, `.msix` | DXGI・HDR トーンマッピング・UIA 対応（[署名ポリシー](docs/CODE_SIGNING_POLICY.md)） |
| **Linux** | `amd64`, `arm64` | `.deb`, `.rpm`, `.pkg.tar.zst`, `.tar.gz`, AUR `divemakeup-bin` | Wayland Portal/PipeWire &amp; X11（`purego`・`CGO_ENABLED=0`） |

バージョンごとの変更：[CHANGELOG](./CHANGELOG.md) · [Releases](https://github.com/web-casa/divemakeup/releases)

## クイックスタート

**Go 1.27.5**（`GOTOOLCHAIN=local`）が必要です。起動は常に `dive-launcher` 経由で行います：

```bash
go build -o bin/ ./cmd/...
./bin/dive-launcher --lang ja

# MCP 2.0 設定出力（antigravity | claude | cursor | codex | opencode | all）
./bin/dive-launcher --print-mcp-config --mcp-host claude
```

<details>
<summary><strong>開発者向け検証ゲート・診断・ビルドコマンド</strong></summary>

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
  <sub><a href="LICENSE">Apache-2.0</a> オープンソース · OpenAI / Skydive とは無関係の独立プロジェクトです。</sub>
</p>
