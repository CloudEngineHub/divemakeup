<div align="center">

<p>
  <a href="./README.md">English</a> ·
  <a href="./README.zh-CN.md">简体中文</a> ·
  <a href="./README.zh-TW.md">繁體中文</a> ·
  <a href="./README.ja.md">日本語</a> ·
  <a href="./README.ko.md">한국어</a> ·
  <a href="./README.de.md">Deutsch</a> ·
  <strong>Español</strong> ·
  <a href="./README.fr.md">Français</a>
</p>

<img src="./packaging/assets/logo.svg" width="68" height="68" alt="Logo de Dive Makeup" />

<h1>Dive Makeup</h1>

<p>
  <strong>Dilo una vez y mira cómo sucede.</strong><br />
  Un compañero de IA de código abierto para tu escritorio. Ve tu pantalla y te indica el camino o lo hace por ti.<br />
  <sub>macOS · Windows · Linux · nativo en Go puro, unos 30 MB de RAM, sin Electron</sub>
</p>

<p>
  <a href="https://dive.makeup/es"><img src="https://img.shields.io/badge/Sitio%20web-dive.makeup-121418?style=flat-square&labelColor=f6f5f2" alt="Sitio web" /></a>
  <a href="https://github.com/web-casa/divemakeup/releases"><img src="https://img.shields.io/github/v/release/web-casa/divemakeup?style=flat-square&label=Versi%C3%B3n&labelColor=f6f5f2&color=121418" alt="Última versión" /></a>
  <a href="https://github.com/web-casa/divemakeup/actions/workflows/ci.yml"><img src="https://img.shields.io/github/actions/workflow/status/web-casa/divemakeup/ci.yml?branch=main&style=flat-square&label=CI&labelColor=f6f5f2" alt="Estado de CI" /></a>
  <a href="LICENSE"><img src="https://img.shields.io/badge/License-Apache_2.0-121418?style=flat-square&labelColor=f6f5f2" alt="Licencia Apache-2.0" /></a>
</p>

<p>
  <a href="#basta-con-decirlo">Basta con decirlo</a> ·
  <a href="#dos-formas-de-ayudar">Dos formas de ayudar</a> ·
  <a href="#descargas">Descargas</a> ·
  <a href="#inicio-rápido">Inicio rápido</a> ·
  <a href="https://dive.makeup/es">Sitio web</a> ·
  <a href="https://dive.makeup/es/skills">Skills</a>
</p>

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="./docs/assets/readme/es/hero-dark.webp" />
  <img src="./docs/assets/readme/es/hero-light.webp" width="100%" alt="La isla flotante escuchando, pensando y actuando, junto a los ajustes rápidos" />
</picture>

</div>

> [!NOTE]
> **Solo canales oficiales**: **[dive.makeup](https://dive.makeup)** y **[github.com/web-casa/divemakeup](https://github.com/web-casa/divemakeup)** son las únicas fuentes oficiales. Dominios como `divemakeup.cn` o `divemakeup.com` **no** están afiliados. Verifica siempre `SHA256SUMS.txt`.

## Basta con decirlo

| Tú dices | Él hace |
| :--- | :--- |
| «Dile a Lucía que el martes a las 10 me va bien» | Abre el correo y redacta la respuesta. Enviarla es cosa tuya. |
| «Busca un vídeo para trasplantar una monstera» | Abre el navegador, lo busca y lo reproduce |
| «Reserva fisio el jueves a las 15:30» | Elige la hora, rellena los datos y **pregunta antes de pagar** |
| «Mete los recibos de Descargas en una carpeta» | Crea la carpeta y los mueve |
| «La letra es muy pequeña. ¿Cómo la agrando?» | Rodea el control en pantalla. Lo arrastras tú. |
| «Borra las capturas antiguas de Descargas» | Las busca y selecciona, y **pregunta antes de borrar** |

<sub>Ejemplos en el modo «IA Auto», el predeterminado en las descargas directas. El resultado depende del modelo y de lo que haya en pantalla.</sub>

## Dos formas de ayudar

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="./docs/assets/readme/es/ways-dark.webp" />
  <img src="./docs/assets/readme/es/ways-light.webp" width="100%" alt="La elección del primer arranque junto al modo guía marcando errores en un cartel de práctica" />
</picture>

- **Hazlo por mí**: hace clic y escribe por ti. Salvo en «Auto total», pregunta antes en órdenes de terminal, pagos y borrados.
- **Solo muéstrame**: rodea el punto y explica cada paso; el ratón y el teclado siguen en tus manos. 13 skills de escritorio firmadas para practicar.

## Para delegar con tranquilidad

- **Solo ve la pantalla que autorizas.** Las claves API se guardan en el almacén de credenciales del sistema.
- **Cuatro modos de seguridad:** Auto total (no pregunta nunca; pensado para máquinas virtuales), IA Auto, Aprobación y Solo lectura. Las aprobaciones salen en una ventana de un proceso aparte.
- **Para cuando quieras:** pulsa `Esc`, una tecla o haz clic y recuperas el control en menos de 15 ms.
- **Deshacer y repetir:** las acciones reversibles se deshacen con un clic sin llamar a un modelo, y la última tarea se puede reproducir paso a paso.

<details>
<summary><strong>Arquitectura de seguridad y registros de diseño</strong></summary>

<p align="center">
  <img src="./docs/assets/readme/en/architecture.svg" width="100%" alt="Arquitectura multiproceso de defensa en profundidad" />
</p>

- [Benchmark Skydive-Arena](docs/SKYDIVE_ARENA_BENCHMARK.md) · [Sistema de diseño](docs/DESIGN.md) · [Changelog](CHANGELOG.md) · [Hoja de ruta](docs/ROADMAP.md) · [QA y E2E](qa/README.md)
- [ADR-0001](docs/adr/0001-architecture-baseline.md) · [ADR-0002](docs/adr/0002-m1-readonly-boundaries.md) · [ADR-0003](docs/adr/0003-m15-controlled-execution.md) · [ADR-0004](docs/adr/0004-unified-launcher-roleui-ipc.md) · [ADR-0005](docs/adr/0005-m15-optional-accessibility-boundaries.md) · [ADR-0006](docs/adr/0006-cli-subscription-bridge-trust-boundary.md)
- [Privacidad](https://dive.makeup/es/privacy) · [Apache-2.0](LICENSE)

[Política de seguridad](./SECURITY.md)

</details>

## Elige tu modelo

- **En la nube, con voz en directo:** Qwen, Gemini, OpenAI, Doubao, MOSS y otros. Plataformas como OpenRouter u OpenCode Go dan varios modelos con una sola clave.
- **Local y gratis:** el `llama-server` integrado, u Ollama, LM Studio, Lemonade y oMLX.
- **Suscripciones que ya tienes:** conecta CLI como Codex, OpenCode o Claude Code (solo guía, sin acciones).
- **Para otros agentes:** un servidor MCP 2.0 por `stdio` o HTTP.

<details>
<summary><strong>Medido en Windows 11 real: el benchmark Skydive-Arena</strong></summary>

Evaluado de extremo a extremo en un escritorio real **Windows 11 LTSC 2024 (`26100.1742`)** mediante capturas puras, `SendInput` nativo y `SafetyBroker` (**cero inyección DOM/CDP**, upstream `MiG-NJU/MiniSkydive` @ `ff8065f`):

<p align="center">
  <img src="./docs/assets/readme/en/benchmark.svg" width="100%" alt="Benchmark Dive Makeup v0.10.0 Skydive-Arena en Windows 11 Core 5" />
</p>

| Ejecución / Referencia | Canal y modo | Media Core 5 | vs `20.0` | Aciertos KV-Cache |
| :--- | :--- | :---: | :---: | :---: |
| **`GLM-5.4`** (`Sys12`) | OpenCode Go · `prefix_cache` (`64f`) | **`443.0`** | **`22.15×`** | `53.7%` |
| **`DeepSeek-V4.1-Flash`** (`Sys12`, pico) | OpenCode Go · `prefix_cache` (`64f`) | **`416.6`** (media de 2 ejecuciones `342.1`) | **`20.83×`** | `61.1%` |
| **`MiniMax-M4`** (`Sys12`) | OpenCode Go · `prefix_cache` (`64f`) | **`319.2`** | **`15.96×`** | **`67.8%`** |
| `Baseline CUA` *(Paper Core 5)* | Referencia multimodal `arXiv:2612.35593` | `618.8` | — | — |
| `v0.9.3 Baseline inicial` | `deepseek-v4.1-flash` · `single_turn + off` | `20.0` | `1.00×` | — |

<sub>En visión discreta (`0.1–0.5 Hz`), supera en Core 5 a los CUAs en tiempo real `Open-Skydive` (`292.0`) y `Freefall` (`335.2`). Informe completo, capturas y reproducción con `dive-eval`: **[`docs/SKYDIVE_ARENA_BENCHMARK.md`](./docs/SKYDIVE_ARENA_BENCHMARK.md)**.</sub>

</details>

## Descargas

Descarga instaladores verificados en **[GitHub Releases](https://github.com/web-casa/divemakeup/releases/latest)** o **[dive.makeup/es](https://dive.makeup/es)**:

| Plataforma | Arquitecturas | Paquetes | Notas |
| :--- | :--- | :--- | :--- |
| **macOS 14+** | `arm64`, `amd64` | `.dmg`, `.app.tar.gz` | Firmado y notarizado con Apple Developer ID |
| **Windows 10/11** | `amd64`, `arm64` | `-portable.zip`, `.msix` | DXGI, mapeo HDR y UIA ([política de firma](docs/CODE_SIGNING_POLICY.md)) |
| **Linux** | `amd64`, `arm64` | `.deb`, `.rpm`, `.pkg.tar.zst`, `.tar.gz`, AUR `divemakeup-bin` | Wayland Portal/PipeWire y X11 (`purego`, `CGO_ENABLED=0`) |

Cambios de cada versión: [CHANGELOG](./CHANGELOG.md) · [Releases](https://github.com/web-casa/divemakeup/releases)

## Inicio rápido

Requiere **Go 1.27.5** (`GOTOOLCHAIN=local`). Inicia siempre mediante `dive-launcher`:

```bash
go build -o bin/ ./cmd/...
./bin/dive-launcher --lang es

# Generar configuración MCP 2.0 (antigravity | claude | cursor | codex | opencode | all)
./bin/dive-launcher --print-mcp-config --mcp-host claude
```

<details>
<summary><strong>Verificación para desarrolladores, diagnósticos y empaquetado local</strong></summary>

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
  <sub>Código abierto <a href="LICENSE">Apache-2.0</a> · Proyecto independiente, sin afiliación con OpenAI ni Skydive.</sub>
</p>
