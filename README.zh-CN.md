<div align="center">

<p>
  <a href="./README.md">English</a> ·
  <strong>简体中文</strong> ·
  <a href="./README.zh-TW.md">繁體中文</a> ·
  <a href="./README.ja.md">日本語</a> ·
  <a href="./README.ko.md">한국어</a> ·
  <a href="./README.de.md">Deutsch</a> ·
  <a href="./README.es.md">Español</a> ·
  <a href="./README.fr.md">Français</a>
</p>

<img src="./packaging/assets/logo.svg" width="68" height="68" alt="Dive Makeup 图标" />

<h1>Dive Makeup</h1>

<p>
  <strong>说一句话，看着它帮你做完。</strong><br />
  开源的桌面 AI 帮手：看得见你的屏幕，指给你看，或者直接替你做。<br />
  <sub>macOS · Windows · Linux · 纯 Go 原生渲染，约 30 MB 内存，不用 Electron</sub>
</p>

<p>
  <a href="https://dive.makeup/zh"><img src="https://img.shields.io/badge/%E5%AE%98%E7%BD%91-dive.makeup-121418?style=flat-square&labelColor=f6f5f2" alt="官网 dive.makeup" /></a>
  <a href="https://github.com/web-casa/divemakeup/releases"><img src="https://img.shields.io/github/v/release/web-casa/divemakeup?style=flat-square&label=%E7%89%88%E6%9C%AC&labelColor=f6f5f2&color=121418" alt="最新版本" /></a>
  <a href="https://github.com/web-casa/divemakeup/actions/workflows/ci.yml"><img src="https://img.shields.io/github/actions/workflow/status/web-casa/divemakeup/ci.yml?branch=main&style=flat-square&label=CI&labelColor=f6f5f2" alt="CI 状态" /></a>
  <a href="LICENSE"><img src="https://img.shields.io/badge/License-Apache_2.0-121418?style=flat-square&labelColor=f6f5f2" alt="Apache-2.0 协议" /></a>
</p>

<p>
  <a href="https://www.aat.ee/projects/dive-makeup" target="_blank" rel="noopener" title="aat.ee Top 1 Daily Winner"><picture><source media="(prefers-color-scheme: dark)" srcset="https://www.aat.ee/images/badges/top1-dark.svg" /><img src="https://www.aat.ee/images/badges/top1-light.svg" alt="aat.ee Top 1 Daily Winner" height="44" /></picture></a>&nbsp;&nbsp;<a href="https://hicyou.com" target="_blank" rel="dofollow" title="Featured on HiCyou"><picture><source media="(prefers-color-scheme: dark)" srcset="https://hicyou.com/badge/featured-dark.svg" /><img src="https://hicyou.com/badge/featured-light.svg" alt="Featured on HiCyou" height="44" /></picture></a>
</p>

<p>
  <a href="#这些话直接说就行">这些话，直接说就行</a> ·
  <a href="#两种帮法">两种帮法</a> ·
  <a href="#下载安装">下载安装</a> ·
  <a href="#快速开始">快速开始</a> ·
  <a href="https://dive.makeup/zh">官网</a> ·
  <a href="https://dive.makeup/zh/skills">桌面技能</a>
</p>

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="./docs/assets/readme/zh/hero-dark.webp" />
  <img src="./docs/assets/readme/zh/hero-light.webp" width="100%" alt="悬浮岛正在听、在想、在执行，旁边是快捷设置" />
</picture>

</div>

> [!NOTE]
> **官方唯一渠道声明**：**[dive.makeup](https://dive.makeup)** 与 **[github.com/web-casa/divemakeup](https://github.com/web-casa/divemakeup)** 是本项目唯一官方地址。任何如 `divemakeup.cn`、`divemakeup.com` 等仿冒域名均与我们**无关**，下载后请核对 `SHA256SUMS.txt`。

## 这些话，直接说就行

| 你说 | 它做 |
| :--- | :--- |
| “帮我回陈静：周二上午 10 点可以” | 打开邮件写好回信，发不发由你决定 |
| “找一个龟背竹换盆的视频” | 打开浏览器，搜索并播放 |
| “帮我约周四下午 3 点半的理疗” | 选时间、填信息，**付款前先问你** |
| “把下载里的发票归到一个文件夹” | 新建文件夹，把发票移进去 |
| “屏幕上的字太小了，怎么调大？” | 在屏幕上圈出滑块，你来拖 |
| “把下载里的旧截图删掉” | 找出并选中，**删除前先问你** |

<sub>按直装版默认的“AI 自动”模式举例。做得怎么样，取决于你选的模型和屏幕上的内容。</sub>

## 两种帮法

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="./docs/assets/readme/zh/ways-dark.webp" />
  <img src="./docs/assets/readme/zh/ways-light.webp" width="100%" alt="首次启动时的两种选择，以及指引模式在练习海报上标出错误" />
</picture>

- **帮我操作**：代你点击和输入。除“全开放”模式外，终端命令、付款、删除这类操作会先问你。
- **只指给我看**：在屏幕上圈出位置、讲清步骤，鼠标键盘一直在你手里。内置 14 个签名桌面技能，可以照着练。

## 放心交给它

- **只看你授权的屏幕**，API 密钥存在系统自带的凭据库里。
- **四档安全模式**：全开放（从不询问，适合虚拟机）、AI 自动、审批、只读。审批窗口由独立进程弹出。
- **随时停下**：按 `Esc`、敲键盘或点一下鼠标，15 ms 内交还控制权。
- **能撤销、能回放**：可撤销的操作一键撤销（不经过模型），最近一次任务可以逐步回放。

<details>
<summary><strong>安全架构与设计记录</strong></summary>

Dive Makeup 将原生 GPU 界面与 **Zero-MyGo 纯 Go 核心**按职责硬隔离。自 `v0.11.0`（`ADR-0007`）起，Direct 与 Microsoft Store 构建合并为**单个统一 `dive-launcher` 可执行文件**（约 34–37 MB），通过 `--internal-supervisor` / `--internal-approval` / `--mcp-stdio` 承担各隔离角色；Mac App Store 的 `cmd/dive` 目标仍严格保持 `0-SPI` 只读，不链接任何键鼠写入、Broker、执行器或 SQLite 代码。所有受控写入均受系统级进程身份校验、HMAC-SHA256 IPC、实时物理接管守护与独立 `internal/approvalui` 审批通道保护。

<p align="center">
  <img src="./docs/assets/readme/zh/architecture.svg" width="100%" alt="Dive Makeup 多进程纵深安全隔离架构" />
</p>

| 组件 | 职责 | 硬性隔离门禁 |
| :--- | :--- | :--- |
| `cmd/dive-launcher` | 统一 `.app` / MSIX / Linux 单二进制入口与编排（`--internal-supervisor`、`--internal-approval`、`--mcp-stdio`） | 集成以下隔离包；MAS `cmd/dive` 保持零写入链接 |
| `cmd/dive` | Mac App Store / M1 只读原生 GPU 界面（悬浮岛、任务面板、控制中心、画圈白板） | ADR-0002/0004 只读白名单、`0-SPI` MAS 目标、零写入依赖 |
| `internal/brokerhost` | `SafetyBroker`、HMAC IPC、执行器、`ActionJournal`、SQLite WAL | Zero-MyGo、Fail-Closed 接管与目标校验 |
| `internal/approvalui` | 极简独立审批窗（`120ms` 防误触点击或 `CmdOrCtrl+Enter` 确认） | 零 DSL/UI/Broker/Store 依赖 |
| `internal/supervisorhost` | Broker 看门狗与崩溃键鼠状态安全释放 | Zero-MyGo |
| `internal/runtimehost` | 实时语音 + 经典双引擎规划器与 CLI 订阅桥接 | Zero-MyGo、零 Broker/执行器/Store |
| `internal/mcphost` | 官方 Go MCP 2.0 服务端（`stdio` + 本地 HTTP/SSE） | Zero-MyGo、Observe-First 护栏 |

- **设计与文档**：[Skydive-Arena 真机评测](docs/SKYDIVE_ARENA_BENCHMARK.zh-CN.md) · [设计规范](docs/DESIGN.md) · [产品概览](PRODUCT.md) · [更新日志](CHANGELOG.md) · [路线图](docs/ROADMAP.md) · [QA 与真机验证](qa/README.md)
- **架构决策（ADR）**：[ADR-0001](docs/adr/0001-architecture-baseline.md) · [ADR-0002](docs/adr/0002-m1-readonly-boundaries.md) · [ADR-0003](docs/adr/0003-m15-controlled-execution.md) · [ADR-0004](docs/adr/0004-unified-launcher-roleui-ipc.md) · [ADR-0005](docs/adr/0005-m15-optional-accessibility-boundaries.md) · [ADR-0006](docs/adr/0006-cli-subscription-bridge-trust-boundary.md) · [ADR-0007](docs/adr/0007-v0110-unified-single-binary-and-ux-first-safety.md)
- **合规与透明**：[代码签名政策](docs/CODE_SIGNING_POLICY.md) · [隐私政策](https://dive.makeup/zh/privacy) · [支持中心](https://dive.makeup/zh/support) · [Apache-2.0 许可证](LICENSE)

[安全策略](./SECURITY.md)

</details>

## 模型随你选

- **云端实时语音**：通义千问、Gemini、OpenAI、豆包、MOSS 等。OpenRouter、硅基流动、OpenCode Go 这类平台，一个密钥可用多个模型。
- **本地零费用**：内置 `llama-server`，或 Ollama、LM Studio、Lemonade、oMLX。
- **用已有的订阅**：Direct 构建支持桥接 Claude Code、Codex、OpenCode、Pi 等命令行工具进行完整桌面操作与屏幕问答（不支持视觉输入时自动回退纯文本）。
- **给其他智能体用**：提供 MCP 2.0 服务（`stdio` 或 HTTP）。

<details open>
<summary><strong>模型实测：Windows 11 真机上的 Skydive-Arena 评测</strong></summary>

在真实隔离的 **Windows 11 LTSC 2024（`26100.1742`）** 桌面上，以纯截图 + 原生 `SendInput` + `SafetyBroker` 完整黑盒实测（**零 DOM/CDP 注入**，上游锁定 `MiG-NJU/MiniSkydive` @ `ff8065f`）：

<p align="center">
  <img src="./docs/assets/readme/zh/benchmark.svg" width="100%" alt="Dive Makeup v0.10.0 Skydive-Arena Windows 11 Core 5 真机黑盒评测" />
</p>

| 运行轮次 / 参考基线 | 通道与模式 | Core 5 均分 | 较 `20.0` | KV-Cache 命中 |
| :--- | :--- | :---: | :---: | :---: |
| **`GLM-5.4`**（`Sys12`） | OpenCode Go · `prefix_cache`（`64帧`） | **`443.0`** | **`22.15×`** | `53.7%` |
| **`DeepSeek-V4.1-Flash`**（`Sys12` 峰值） | OpenCode Go · `prefix_cache`（`64帧`） | **`416.6`**（双轮均分 `342.1`） | **`20.83×`** | `61.1%` |
| **`MiniMax-M4`**（`Sys12`） | OpenCode Go · `prefix_cache`（`64帧`） | **`319.2`** | **`15.96×`** | **`67.8%`** |
| `Baseline CUA`（*论文 Core 5 参考*） | `arXiv:2612.35593` 多模态基线 | `618.8` | — | — |
| `v0.9.3 早期基线` | `deepseek-v4.1-flash` · `single_turn + off` | `20.0` | `1.00×` | — |

<sub>纯单路视觉离散截图（`0.1–0.5 Hz`）在 Core 5 子集上超越论文实时对照 `Open-Skydive`（`292.0`）与 `Freefall`（`335.2`）。完整榜单、方法论、真机 Bug 修复、结算截图与 `dive-eval` 复现命令见 **[`docs/SKYDIVE_ARENA_BENCHMARK.zh-CN.md`](./docs/SKYDIVE_ARENA_BENCHMARK.zh-CN.md)**。</sub>

</details>

## 下载安装

前往 **[GitHub Releases](https://github.com/web-casa/divemakeup/releases/latest)** 或 **[dive.makeup/zh](https://dive.makeup/zh)** 获取安装包：

| 平台 | 架构 | 安装包格式 | 说明 |
| :--- | :--- | :--- | :--- |
| **macOS 14+** | `arm64`, `amd64` | `.dmg`, `.app.tar.gz` | Apple Developer ID 签名并已通过公证 |
| **Windows 10/11** | `amd64`, `arm64` | `-portable.zip`, `.msix` | 原生 DXGI 抓屏、HDR 色调映射与 UIA 定位（[签名说明](docs/CODE_SIGNING_POLICY.md)） |
| **Linux** | `amd64`, `arm64` | `.deb`, `.rpm`, `.pkg.tar.zst`, `.tar.gz`, AUR `divemakeup-bin` | 纯 Go（`purego`）原生支持 Wayland Portal/PipeWire 与 X11 |

各版本更新记录：[CHANGELOG](./CHANGELOG.md) · [Releases](https://github.com/web-casa/divemakeup/releases)

## 快速开始

需安装 **Go 1.27.5**（`GOTOOLCHAIN=local`），统一通过 `dive-launcher` 启动：

```bash
# 编译统一 dive-launcher 单二进制并启动（自动跟随系统语言）
go build -o bin/dive-launcher ./cmd/dive-launcher
./bin/dive-launcher --lang zh

# 一键输出 MCP 2.0 配置（支持 antigravity | claude | cursor | codex | opencode | all）
./bin/dive-launcher --print-mcp-config --mcp-host claude
```

<details>
<summary><strong>开发者门禁验证、诊断命令、模糊测试与本地打包</strong></summary>

```bash
# 只读自检诊断、性能基准与离线沙盒评测
./bin/dive-launcher --doctor --json
./bin/dive-launcher --bench --json
./bin/dive-launcher --eval

# 完整 CI 安全门禁（AST 白名单、6 架构 CGO_ENABLED=0 交叉编译、-race 竞态测试与商店门禁）
./scripts/check_gates.sh
./scripts/check_third_party_licenses.sh

# 模糊测试、微基准与确定性视觉回归测试
make fuzz FUZZ_TIME=10s
make bench
make visual-offline

# 本地复现安装包构建
VERSION=0.11.1 ARCH=arm64 ./scripts/package_macos.sh
VERSION=0.11.1 ARCH=amd64 ./scripts/package_windows.sh
VERSION=0.11.1 ARCH=amd64 ./scripts/package_linux.sh
```

</details>

## 联系我们

- **邮箱**：[contact@web.casa](mailto:contact@web.casa)
- **微信（Base64 编码，请自行解码）**：`aGctY3V0ZQ==`

---

<p align="center">
  <sub>本项目是 <a href="https://web.casa">web.casa</a> 开源组织旗下的开源项目 · <a href="LICENSE">Apache-2.0</a> 协议 · 独立开源实现，与 OpenAI 或 Skydive 无关联。</sub>
</p>
