<div align="center">

<p>
  <a href="./README.md">English</a> ·
  <a href="./README.zh-CN.md">简体中文</a> ·
  <a href="./README.zh-TW.md">繁體中文</a> ·
  <a href="./README.ja.md">日本語</a> ·
  <strong>한국어</strong> ·
  <a href="./README.de.md">Deutsch</a> ·
  <a href="./README.es.md">Español</a> ·
  <a href="./README.fr.md">Français</a>
</p>

<img src="./packaging/assets/logo.svg" width="68" height="68" alt="Dive Makeup 로고" />

<h1>Dive Makeup</h1>

<p>
  <strong>한마디로 시키고, 완료되는 과정을 지켜보세요.</strong><br />
  오픈소스 데스크톱 AI 도우미. 화면을 보고 방법을 가리켜 주거나 대신 해 줍니다.<br />
  <sub>macOS · Windows · Linux · Pure Go 네이티브 렌더링, 메모리 약 30 MB, Electron 없음</sub>
</p>

<p>
  <a href="https://dive.makeup/ko"><img src="https://img.shields.io/badge/Website-dive.makeup-121418?style=flat-square&labelColor=f6f5f2" alt="공식 웹사이트" /></a>
  <a href="https://github.com/web-casa/divemakeup/releases"><img src="https://img.shields.io/github/v/release/web-casa/divemakeup?style=flat-square&label=Release&labelColor=f6f5f2&color=121418" alt="최신 릴리스" /></a>
  <a href="https://github.com/web-casa/divemakeup/actions/workflows/ci.yml"><img src="https://img.shields.io/github/actions/workflow/status/web-casa/divemakeup/ci.yml?branch=main&style=flat-square&label=CI&labelColor=f6f5f2" alt="CI 상태" /></a>
  <a href="LICENSE"><img src="https://img.shields.io/badge/License-Apache_2.0-121418?style=flat-square&labelColor=f6f5f2" alt="Apache-2.0 라이선스" /></a>
</p>

<p>
  <a href="#이렇게-말하면-됩니다">이렇게 말하면 됩니다</a> ·
  <a href="#돕는-방식-두-가지">돕는 방식 두 가지</a> ·
  <a href="#다운로드">다운로드</a> ·
  <a href="#빠른-시작">빠른 시작</a> ·
  <a href="https://dive.makeup/ko">웹사이트</a> ·
  <a href="https://dive.makeup/ko/skills">스킬</a>
</p>

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="./docs/assets/readme/ko/hero-dark.webp" />
  <img src="./docs/assets/readme/ko/hero-light.webp" width="100%" alt="듣고, 생각하고, 실행하는 플로팅 아일랜드와 Quick Settings" />
</picture>

</div>

> [!NOTE]
> **공식 배포처 안내**: **[dive.makeup](https://dive.makeup)** 와 **[github.com/web-casa/divemakeup](https://github.com/web-casa/divemakeup)** 만이 유일한 공식 채널입니다. 유사 도메인(`divemakeup.cn`, `divemakeup.com` 등)은 무관하며, 다운로드 시 반드시 `SHA256SUMS.txt`를 확인하세요.

## 이렇게 말하면 됩니다

| 하는 말 | 하는 일 |
| :--- | :--- |
| “민지에게 화요일 10시 괜찮다고 답해 줘” | 메일을 열고 답장을 작성. 보낼지는 직접 결정 |
| “몬스테라 분갈이 영상 찾아 줘” | 브라우저에서 검색해 재생 |
| “목요일 3시 반 물리치료 예약해 줘” | 시간을 고르고 입력한 뒤 **결제 전에 확인** |
| “다운로드의 영수증을 한 폴더에 모아 줘” | 폴더를 만들어 옮김 |
| “글씨가 너무 작아. 어떻게 키워?” | 화면의 슬라이더를 표시. 끄는 건 직접 |
| “오래된 스크린샷 지워 줘” | 찾아서 선택하고 **삭제 전에 확인** |

<sub>직접 내려받은 버전의 기본값인 “AI 자동” 모드 기준 예시입니다. 결과는 선택한 모델과 화면 내용에 따라 달라집니다.</sub>

## 돕는 방식 두 가지

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="./docs/assets/readme/ko/ways-dark.webp" />
  <img src="./docs/assets/readme/ko/ways-light.webp" width="100%" alt="첫 실행의 두 가지 선택과, 연습용 포스터의 오류를 표시하는 안내 모드" />
</picture>

- **대신 조작하기**: 클릭과 입력을 대신합니다. ‘완전 자동’ 모드가 아니면 터미널 명령, 결제, 삭제는 먼저 묻습니다.
- **보여주기만**: 화면에 위치를 표시하고 단계를 설명하며, 마우스와 키보드는 계속 직접 씁니다. 서명된 데스크톱 스킬 13개로 연습할 수 있습니다.

## 안심하고 맡기기

- **허용한 화면만 봅니다.** API 키는 운영체제의 자격 증명 저장소에 보관합니다.
- **안전 모드 4단계**: 완전 자동(묻지 않음, 가상 머신용), AI 자동, 승인, 읽기 전용. 승인 창은 별도 프로세스가 띄웁니다.
- **언제든 중지**: `Esc`, 키 입력, 클릭이면 15 ms 안에 제어권이 돌아옵니다.
- **되돌리기와 다시 보기**: 되돌릴 수 있는 작업은 모델 호출 없이 한 번에 취소하고, 가장 최근 작업은 단계별로 다시 볼 수 있습니다.

<details>
<summary><strong>보안 아키텍처와 설계 기록</strong></summary>

<p align="center">
  <img src="./docs/assets/readme/en/architecture.svg" width="100%" alt="Dive Makeup 멀티 프로세스 격리 아키텍처" />
</p>

- [Skydive-Arena 벤치마크](docs/SKYDIVE_ARENA_BENCHMARK.md) · [디자인 시스템](docs/DESIGN.md) · [변경 이력](CHANGELOG.md) · [로드맵](docs/ROADMAP.md) · [QA &amp; E2E](qa/README.md)
- [ADR-0001](docs/adr/0001-architecture-baseline.md) · [ADR-0002](docs/adr/0002-m1-readonly-boundaries.md) · [ADR-0003](docs/adr/0003-m15-controlled-execution.md) · [ADR-0004](docs/adr/0004-unified-launcher-roleui-ipc.md) · [ADR-0005](docs/adr/0005-m15-optional-accessibility-boundaries.md) · [ADR-0006](docs/adr/0006-cli-subscription-bridge-trust-boundary.md)
- [개인정보처리방침](https://dive.makeup/ko/privacy) · [Apache-2.0](LICENSE)

[보안 정책](./SECURITY.md)

</details>

## 모델은 원하는 대로

- **클라우드 실시간 음성**: Qwen, Gemini, OpenAI, Doubao, MOSS 등. OpenRouter나 OpenCode Go는 키 하나로 여러 모델을 씁니다.
- **로컬, 무료**: 내장 `llama-server`, Ollama, LM Studio, Lemonade, oMLX.
- **이미 쓰는 구독**: Codex, OpenCode, Claude Code 같은 CLI를 연결(안내만 하고 조작하지 않음).
- **다른 에이전트용**: `stdio` 또는 HTTP 방식의 MCP 2.0 서버.

<details>
<summary><strong>실측: Windows 11 실기의 Skydive-Arena 벤치마크</strong></summary>

격리된 실제 **Windows 11 LTSC 2024(`26100.1742`)** 데스크톱에서 순수 스크린샷, 네이티브 `SendInput`, `SafetyBroker`만으로 측정했습니다(**DOM/CDP 주입 0건**, 업스트림 `MiG-NJU/MiniSkydive` @ `ff8065f`):

<p align="center">
  <img src="./docs/assets/readme/en/benchmark.svg" width="100%" alt="Dive Makeup v0.10.0 Skydive-Arena Windows 11 Core 5 벤치마크" />
</p>

| 실행 / 참조 기준선 | 채널 · 모드 | Core 5 평균 | `20.0` 대비 | KV-Cache 적중률 |
| :--- | :--- | :---: | :---: | :---: |
| **`GLM-5.4`** (`Sys12`) | OpenCode Go · `prefix_cache` (`64프레임`) | **`443.0`** | **`22.15×`** | `53.7%` |
| **`DeepSeek-V4.1-Flash`** (`Sys12`, 최고치) | OpenCode Go · `prefix_cache` (`64프레임`) | **`416.6`** (2회 평균 `342.1`) | **`20.83×`** | `61.1%` |
| **`MiniMax-M4`** (`Sys12`) | OpenCode Go · `prefix_cache` (`64프레임`) | **`319.2`** | **`15.96×`** | **`67.8%`** |
| `Baseline CUA` (*논문 Core 5 참조*) | `arXiv:2612.35593` 멀티모달 기준 | `618.8` | — | — |
| `v0.9.3 초기 기준선` | `deepseek-v4.1-flash` · `single_turn + off` | `20.0` | `1.00×` | — |

<sub>단일 스트림 이산 시각(`0.1–0.5 Hz`) 환경에서 Core 5 기준 논문 참조 `Open-Skydive`(`292.0`) 및 `Freefall`(`335.2`)을 상회했습니다. 전체 결과·스크린샷·재현 명령: **[`docs/SKYDIVE_ARENA_BENCHMARK.md`](./docs/SKYDIVE_ARENA_BENCHMARK.md)**.</sub>

</details>

## 다운로드

**[GitHub Releases](https://github.com/web-casa/divemakeup/releases/latest)** 또는 **[dive.makeup/ko](https://dive.makeup/ko)** 에서 설치 파일을 받으세요.

| 플랫폼 | 아키텍처 | 패키지 | 비고 |
| :--- | :--- | :--- | :--- |
| **macOS 14+** | `arm64`, `amd64` | `.dmg`, `.app.tar.gz` | Apple Developer ID 서명 및 공증 |
| **Windows 10/11** | `amd64`, `arm64` | `-portable.zip`, `.msix` | DXGI, HDR 톤매핑, UIA 지원 ([서명 정책](docs/CODE_SIGNING_POLICY.md)) |
| **Linux** | `amd64`, `arm64` | `.deb`, `.rpm`, `.pkg.tar.zst`, `.tar.gz`, AUR `divemakeup-bin` | Wayland Portal/PipeWire &amp; X11 (`purego`, `CGO_ENABLED=0`) |

버전별 변경 사항: [CHANGELOG](./CHANGELOG.md) · [Releases](https://github.com/web-casa/divemakeup/releases)

## 빠른 시작

**Go 1.27.5** (`GOTOOLCHAIN=local`)가 필요하며 항상 `dive-launcher`로 실행합니다:

```bash
go build -o bin/ ./cmd/...
./bin/dive-launcher --lang ko

# MCP 2.0 설정 출력 (antigravity | claude | cursor | codex | opencode | all)
./bin/dive-launcher --print-mcp-config --mcp-host claude
```

<details>
<summary><strong>개발자 검증 게이트, 진단 및 로컬 패키징</strong></summary>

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
  <sub><a href="LICENSE">Apache-2.0</a> 오픈소스 · OpenAI 및 Skydive와 무관한 독립 프로젝트입니다.</sub>
</p>
