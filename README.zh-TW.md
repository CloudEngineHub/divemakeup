<div align="center">

<p>
  <a href="./README.md">English</a> ·
  <a href="./README.zh-CN.md">简体中文</a> ·
  <strong>繁體中文</strong> ·
  <a href="./README.ja.md">日本語</a> ·
  <a href="./README.ko.md">한국어</a> ·
  <a href="./README.de.md">Deutsch</a> ·
  <a href="./README.es.md">Español</a> ·
  <a href="./README.fr.md">Français</a>
</p>

<img src="./packaging/assets/logo.svg" width="68" height="68" alt="Dive Makeup 圖示" />

<h1>Dive Makeup</h1>

<p>
  <strong>說一句話，看著它幫你做完。</strong><br />
  開源的桌面 AI 幫手：看得見你的畫面，指給你看，或者直接幫你做。<br />
  <sub>macOS · Windows · Linux · 純 Go 原生繪製，約 30 MB 記憶體，不用 Electron</sub>
</p>

<p>
  <a href="https://dive.makeup/zh-tw"><img src="https://img.shields.io/badge/%E5%AE%98%E7%B6%B2-dive.makeup-121418?style=flat-square&labelColor=f6f5f2" alt="官網 dive.makeup" /></a>
  <a href="https://github.com/web-casa/divemakeup/releases"><img src="https://img.shields.io/github/v/release/web-casa/divemakeup?style=flat-square&label=%E7%89%88%E6%9C%AC&labelColor=f6f5f2&color=121418" alt="最新版本" /></a>
  <a href="https://github.com/web-casa/divemakeup/actions/workflows/ci.yml"><img src="https://img.shields.io/github/actions/workflow/status/web-casa/divemakeup/ci.yml?branch=main&style=flat-square&label=CI&labelColor=f6f5f2" alt="CI 狀態" /></a>
  <a href="LICENSE"><img src="https://img.shields.io/badge/License-Apache_2.0-121418?style=flat-square&labelColor=f6f5f2" alt="Apache-2.0 授權" /></a>
</p>

<p>
  <a href="https://www.aat.ee/projects/dive-makeup" target="_blank" rel="noopener" title="aat.ee Top 1 Daily Winner"><picture><source media="(prefers-color-scheme: dark)" srcset="https://www.aat.ee/images/badges/top1-dark.svg" /><img src="https://www.aat.ee/images/badges/top1-light.svg" alt="aat.ee Top 1 Daily Winner" height="44" /></picture></a>&nbsp;&nbsp;<a href="https://hicyou.com" target="_blank" rel="dofollow" title="Featured on HiCyou"><picture><source media="(prefers-color-scheme: dark)" srcset="https://hicyou.com/badge/featured-dark.svg" /><img src="https://hicyou.com/badge/featured-light.svg" alt="Featured on HiCyou" height="44" /></picture></a>
</p>

<p>
  <a href="#這些話直接說就行">這些話，直接說就行</a> ·
  <a href="#兩種幫法">兩種幫法</a> ·
  <a href="#下載安裝">下載安裝</a> ·
  <a href="#快速開始">快速開始</a> ·
  <a href="https://dive.makeup/zh-tw">官網</a> ·
  <a href="https://dive.makeup/zh-tw/skills">桌面技能</a>
</p>

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="./docs/assets/readme/zh-tw/hero-dark.webp" />
  <img src="./docs/assets/readme/zh-tw/hero-light.webp" width="100%" alt="懸浮島正在聽、在想、在執行，旁邊是快速設定" />
</picture>

</div>

> [!NOTE]
> **官方唯一管道聲明**：**[dive.makeup](https://dive.makeup)** 與 **[github.com/web-casa/divemakeup](https://github.com/web-casa/divemakeup)** 為本專案唯一官方網址。仿冒網域如 `divemakeup.cn`、`divemakeup.com` 與我們**無關**，下載請驗證 `SHA256SUMS.txt`。

## 這些話，直接說就行

| 你說 | 它做 |
| :--- | :--- |
| 「幫我回陳靜：週二上午 10 點可以」 | 打開郵件寫好回信，要不要寄由你決定 |
| 「找一支龜背芋換盆的影片」 | 打開瀏覽器，搜尋並播放 |
| 「幫我約週四下午 3 點半的物理治療」 | 選時間、填資料，**付款前先問你** |
| 「把下載裡的發票收進一個資料夾」 | 新增資料夾，把發票移進去 |
| 「畫面上的字太小，怎麼調大？」 | 在畫面上圈出滑桿，換你拖 |
| 「把下載裡的舊截圖刪掉」 | 找出並選取，**刪除前先問你** |

<sub>以直接下載版預設的「AI 自動」模式舉例。做得如何，取決於你選的模型和畫面上的內容。</sub>

## 兩種幫法

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="./docs/assets/readme/zh-tw/ways-dark.webp" />
  <img src="./docs/assets/readme/zh-tw/ways-light.webp" width="100%" alt="首次啟動時的兩種選擇，以及指引模式在練習海報上標出錯誤" />
</picture>

- **幫我操作**：代你點擊和輸入。除「全開放」模式外，終端機指令、付款、刪除這類操作會先問你。
- **只指給我看**：在畫面上圈出位置、講清步驟，滑鼠鍵盤一直在你手上。內建 13 個簽章桌面技能，可以照著練。

## 放心交給它

- **只看你授權的畫面**，API 金鑰存在系統內建的憑證儲存區。
- **四種安全模式**：全開放（從不詢問，適合虛擬機）、AI 自動、審批、唯讀。審批視窗由獨立程序彈出。
- **隨時停下**：按 `Esc`、敲鍵盤或點一下滑鼠，15 ms 內交還控制權。
- **能復原、能回放**：可復原的操作一鍵復原（不經過模型），最近一次任務可以逐步回放。

<details>
<summary><strong>安全架構與設計紀錄</strong></summary>

<p align="center">
  <img src="./docs/assets/readme/zh/architecture.svg" width="100%" alt="Dive Makeup 多程序縱深安全隔離架構" />
</p>

- [Skydive-Arena 實機評測](docs/SKYDIVE_ARENA_BENCHMARK.zh-CN.md) · [設計規範](docs/DESIGN.md) · [更新日誌](CHANGELOG.md) · [路線圖](docs/ROADMAP.md) · [QA 與實機驗證](qa/README.md)
- [ADR-0001](docs/adr/0001-architecture-baseline.md) · [ADR-0002](docs/adr/0002-m1-readonly-boundaries.md) · [ADR-0003](docs/adr/0003-m15-controlled-execution.md) · [ADR-0004](docs/adr/0004-unified-launcher-roleui-ipc.md) · [ADR-0005](docs/adr/0005-m15-optional-accessibility-boundaries.md) · [ADR-0006](docs/adr/0006-cli-subscription-bridge-trust-boundary.md)
- [簽章政策](docs/CODE_SIGNING_POLICY.md) · [隱私政策](https://dive.makeup/zh-tw/privacy) · [Apache-2.0](LICENSE)

[安全政策](./SECURITY.md)

</details>

## 模型隨你選

- **雲端即時語音**：通義千問、Gemini、OpenAI、豆包、MOSS 等。OpenRouter、OpenCode Go 這類平台，一把金鑰可用多個模型。
- **本機零費用**：內建 `llama-server`，或 Ollama、LM Studio、Lemonade、oMLX。
- **用現有的訂閱**：橋接 Codex、OpenCode、Claude Code 等命令列工具（只做指引，不代操作）。
- **給其他代理用**：提供 MCP 2.0 服務（`stdio` 或 HTTP）。

<details open>
<summary><strong>模型實測：Windows 11 實機上的 Skydive-Arena 評測</strong></summary>

於真實隔離的 **Windows 11 LTSC 2024（`26100.1742`）** 桌面環境，以純截圖 + 原生 `SendInput` + `SafetyBroker` 全黑盒實測（**零 DOM/CDP 注入**，上游鎖定 `MiG-NJU/MiniSkydive` @ `ff8065f`）：

<p align="center">
  <img src="./docs/assets/readme/zh/benchmark.svg" width="100%" alt="Dive Makeup v0.10.0 Skydive-Arena Windows 11 Core 5 實機黑盒評測" />
</p>

| 輪次／參考基線 | 通道與模式 | Core 5 均分 | 較 `20.0` | KV-Cache 命中 |
| :--- | :--- | :---: | :---: | :---: |
| **`GLM-5.4`**（`Sys12`） | OpenCode Go · `prefix_cache`（`64幀`） | **`443.0`** | **`22.15×`** | `53.7%` |
| **`DeepSeek-V4.1-Flash`**（`Sys12` 峰值） | OpenCode Go · `prefix_cache`（`64幀`） | **`416.6`**（雙輪均分 `342.1`） | **`20.83×`** | `61.1%` |
| **`MiniMax-M4`**（`Sys12`） | OpenCode Go · `prefix_cache`（`64幀`） | **`319.2`** | **`15.96×`** | **`67.8%`** |
| `Baseline CUA`（*論文 Core 5 參考*） | `arXiv:2612.35593` 多模態基線 | `618.8` | — | — |
| `v0.9.3 早期基線` | `deepseek-v4.1-flash` · `single_turn + off` | `20.0` | `1.00×` | — |

<sub>單路視覺離散截圖（`0.1–0.5 Hz`）於 Core 5 子集超越論文即時對照 `Open-Skydive`（`292.0`）與 `Freefall`（`335.2`）。完整榜單、工程機制、截圖與復現命令詳見 **[`docs/SKYDIVE_ARENA_BENCHMARK.zh-CN.md`](./docs/SKYDIVE_ARENA_BENCHMARK.zh-CN.md)**。</sub>

</details>

## 下載安裝

前往 **[GitHub Releases](https://github.com/web-casa/divemakeup/releases/latest)** 或 **[dive.makeup/zh-tw](https://dive.makeup/zh-tw)** 下載安裝檔：

| 平台 | 架構 | 安裝包格式 | 說明 |
| :--- | :--- | :--- | :--- |
| **macOS 14+** | `arm64`, `amd64` | `.dmg`, `.app.tar.gz` | Apple Developer ID 簽章與公證 |
| **Windows 10/11** | `amd64`, `arm64` | `-portable.zip`, `.msix` | DXGI 擷取、HDR 映射與 UIA 定位（[簽章政策](docs/CODE_SIGNING_POLICY.md)） |
| **Linux** | `amd64`, `arm64` | `.deb`, `.rpm`, `.pkg.tar.zst`, `.tar.gz`, AUR `divemakeup-bin` | 純 Go（`purego`）支援 Wayland Portal/PipeWire 與 X11 |

各版本更新紀錄：[CHANGELOG](./CHANGELOG.md) · [Releases](https://github.com/web-casa/divemakeup/releases)

## 快速開始

需要 **Go 1.27.5**（`GOTOOLCHAIN=local`），統一透過 `dive-launcher` 啟動：

```bash
go build -o bin/ ./cmd/...
./bin/dive-launcher --lang zh-TW

# 產生 MCP 2.0 設定（antigravity | claude | cursor | codex | opencode | all）
./bin/dive-launcher --print-mcp-config --mcp-host claude
```

<details>
<summary><strong>開發者驗證門禁、診斷與本地打包命令</strong></summary>

```bash
./bin/dive-launcher --doctor --json
./bin/dive-launcher --bench --json
./bin/dive-launcher --eval
./scripts/check_gates.sh
./scripts/check_third_party_licenses.sh
```

</details>

## 聯絡我們

- **信箱**：[contact@web.casa](mailto:contact@web.casa)
- **微信（Base64 編碼，請自行解碼）**：`aGctY3V0ZQ==`

---

<p align="center">
  <sub>本專案是 <a href="https://web.casa">web.casa</a> 開源組織旗下的開源專案 · <a href="LICENSE">Apache-2.0</a> 授權條款 · 獨立開源實作，與 OpenAI 或 Skydive 無關。</sub>
</p>
