import type { SiteLocale } from './site-locales';

export interface DownloadCopy {
  metaTitle: string;
  metaDescription: string;
  badge: string;
  heroTitle: string;
  heroSubtitle: string;
  versionLabel: string;
  recommendedLabel: string;
  detectedNote: string;
  mobileNote: string;
  primaryDownloadBtn: string;
  allReleasesLink: string;
  checksumsLink: string;
  osLabels: {
    darwin: string;
    windows: string;
    linux: string;
    checksum: string;
  };
  archLabels: {
    arm64: string;
    amd64: string;
    all: string;
  };
  osArchHint: {
    darwinArm64: string;
    darwinAmd64: string;
    windowsAmd64: string;
    windowsArm64: string;
    linuxAmd64: string;
    linuxArm64: string;
  };
  formatHint: {
    dmg: string;
    'app.tar.gz': string;
    'setup.exe': string;
    'portable.zip': string;
    msix: string;
    deb: string;
    rpm: string;
    'pkg.tar.zst': string;
    'tar.gz': string;
    txt: string;
  };
  linuxDistroPrompt: string;
  statusBadges: {
    notarized: string;
    artifactSigned: string;
    payloadSigned: string;
    unsigned: string;
    checksumFile: string;
  };
  unsignedNotice: {
    darwin: string;
    windows: string;
    linux: string;
    payloadOnly: string;
  };
  wechat: {
    title: string;
    body: string;
    copyBtn: string;
    copiedBtn: string;
    fallbackLabel: string;
  };
  agentCard: {
    badge: string;
    title: string;
    body: string;
    promptText: string;
    copyPromptBtn: string;
    copiedPromptBtn: string;
    viewPlaybookBtn: string;
    fallbackLabel: string;
  };
  matrix: {
    title: string;
    subtitle: string;
    colFile: string;
    colArch: string;
    colFormat: string;
    colSize: string;
    colSignature: string;
    colSha256: string;
    colAction: string;
    downloadBtn: string;
    copyShaBtn: string;
    copiedShaBtn: string;
    shaPending: string;
    sizePending: string;
    filterAll: string;
  };
  verify: {
    title: string;
    subtitle: string;
    unixTab: string;
    windowsTab: string;
    copyBtn: string;
    copiedBtn: string;
  };
  manifestFallbackNote: string;
}

export const DOWNLOAD_COPY: Record<SiteLocale, DownloadCopy> = {
  en: {
    metaTitle: 'Download Dive Makeup — macOS, Windows & Linux',
    metaDescription:
      'Download Dive Makeup with automatic OS and architecture detection, SHA-256 verification, transparent signing status, and a safe AI agent install playbook.',
    badge: 'Direct Downloads · Apache-2.0',
    heroTitle: 'Download Dive Makeup',
    heroSubtitle:
      'One native Go + MyGo binary across macOS, Windows, and Linux. Verify SHA-256 checksums and code signing status before you launch.',
    versionLabel: 'Version',
    recommendedLabel: 'Recommended for your computer',
    detectedNote: 'Detected automatically — switch platform or architecture anytime.',
    mobileNote: 'Dive Makeup is a desktop app. Choose your computer platform below.',
    primaryDownloadBtn: 'Download',
    allReleasesLink: 'All GitHub Releases',
    checksumsLink: 'SHA256SUMS.txt',
    osLabels: {
      darwin: 'macOS 14+',
      windows: 'Windows 10/11',
      linux: 'Linux',
      checksum: 'Checksums',
    },
    archLabels: {
      arm64: 'ARM64',
      amd64: 'x64 (amd64)',
      all: 'All',
    },
    osArchHint: {
      darwinArm64: 'Apple Silicon (M1–M4)',
      darwinAmd64: 'Intel Mac',
      windowsAmd64: '64-bit Intel / AMD',
      windowsArm64: 'Windows on ARM',
      linuxAmd64: '64-bit PC (x86_64)',
      linuxArm64: '64-bit ARM (aarch64)',
    },
    formatHint: {
      dmg: 'Disk image installer',
      'app.tar.gz': 'Portable .app archive',
      'setup.exe': 'Windows installer',
      'portable.zip': 'No-install portable ZIP',
      msix: 'Unsigned MSIX package',
      deb: 'Debian / Ubuntu',
      rpm: 'Fedora / RHEL / openSUSE',
      'pkg.tar.zst': 'Arch Linux (pacman)',
      'tar.gz': 'Portable tarball',
      txt: 'Release SHA-256 manifest',
    },
    linuxDistroPrompt: 'Choose your Linux package format:',
    statusBadges: {
      notarized: 'Notarized',
      artifactSigned: 'Signed',
      payloadSigned: 'Binary signed',
      unsigned: 'Unsigned preview',
      checksumFile: 'Checksum list',
    },
    unsignedNotice: {
      darwin:
        'This macOS build is not yet Developer ID signed or notarized. Verify SHA-256 before opening.',
      windows:
        'This Windows build is unsigned and may trigger Microsoft Defender SmartScreen. Verify SHA-256 first, or wait for the signed release.',
      linux:
        'Linux preview packages are not GPG-signed yet. Verify SHA-256 against SHA256SUMS.txt before installing.',
      payloadOnly:
        'The inner executable is code-signed, while the outer installer/archive itself is unsigned. Verify SHA-256 before installing.',
    },
    wechat: {
      title: 'WeChat in-app browser detected',
      body: 'WeChat blocks direct desktop installer downloads. Tap the top-right menu (•••) and choose "Open in Browser", or copy the link below.',
      copyBtn: 'Copy download URL',
      copiedBtn: 'Link copied',
      fallbackLabel: 'Long-press or select the link below to copy:',
    },
    agentCard: {
      badge: 'AI Agent Friendly',
      title: 'Let your AI install it safely',
      body: 'Hand your coding agent our strict install playbook: no piped shell scripts, exact GitHub release URLs only, mandatory SHA-256 and signature checks, and diff-first MCP setup.',
      promptText:
        'Read https://dive.makeup/install.md and install Dive Makeup safely for my OS. Never run curl | sh. Verify SHA-256 checksums and code signatures, and show me a diff before editing any MCP config.',
      copyPromptBtn: 'Copy safe prompt',
      copiedPromptBtn: 'Prompt copied',
      viewPlaybookBtn: 'Read /install.md',
      fallbackLabel: 'Copy this prompt manually:',
    },
    matrix: {
      title: 'All platforms & packages',
      subtitle:
        'Every official release file for this version with signature status and SHA-256 verification.',
      colFile: 'File',
      colArch: 'Arch',
      colFormat: 'Format',
      colSize: 'Size',
      colSignature: 'Signature',
      colSha256: 'SHA-256',
      colAction: 'Download',
      downloadBtn: 'Download',
      copyShaBtn: 'Copy',
      copiedShaBtn: 'Copied',
      shaPending: 'See SHA256SUMS.txt',
      sizePending: '—',
      filterAll: 'All',
    },
    verify: {
      title: 'Verify checksum integrity',
      subtitle: 'Confirm your downloaded file matches the official release manifest.',
      unixTab: 'macOS / Linux',
      windowsTab: 'Windows PowerShell',
      copyBtn: 'Copy command',
      copiedBtn: 'Copied',
    },
    manifestFallbackNote: 'Showing baseline release metadata.',
  },
  zh: {
    metaTitle: '下载 Dive Makeup — macOS、Windows 与 Linux',
    metaDescription:
      '自动识别操作系统与架构，提供官方直链下载、SHA-256 校验、透明签名状态及安全的 AI 智能体安装指引。',
    badge: '官方直链下载 · Apache-2.0',
    heroTitle: '下载 Dive Makeup',
    heroSubtitle:
      '单一原生 Go + MyGo 可执行程序，覆盖 macOS、Windows 与 Linux。启动前请核对 SHA-256 校验值与签名状态。',
    versionLabel: '版本',
    recommendedLabel: '已为你推荐最匹配的安装包',
    detectedNote: '已自动识别设备——可随时手动切换系统或架构。',
    mobileNote: 'Dive Makeup 为桌面端应用，请在下方选择你的电脑系统。',
    primaryDownloadBtn: '立即下载',
    allReleasesLink: '查看全部 GitHub 版本',
    checksumsLink: 'SHA256SUMS.txt',
    osLabels: {
      darwin: 'macOS 14+',
      windows: 'Windows 10/11',
      linux: 'Linux',
      checksum: '校验文件',
    },
    archLabels: {
      arm64: 'ARM64',
      amd64: 'x64 (amd64)',
      all: '通用',
    },
    osArchHint: {
      darwinArm64: 'Apple 芯片（M1–M4）',
      darwinAmd64: 'Intel 芯片 Mac',
      windowsAmd64: '64 位 Intel / AMD',
      windowsArm64: 'Windows ARM64',
      linuxAmd64: '64 位 PC（x86_64）',
      linuxArm64: '64 位 ARM（aarch64）',
    },
    formatHint: {
      dmg: '磁盘映像安装包',
      'app.tar.gz': '便携版 .app 压缩包',
      'setup.exe': 'Windows 安装程序',
      'portable.zip': '免安装便携版 ZIP',
      msix: '未签名 MSIX 安装包',
      deb: 'Debian / Ubuntu',
      rpm: 'Fedora / RHEL / openSUSE',
      'pkg.tar.zst': 'Arch Linux（pacman）',
      'tar.gz': '便携版压缩包',
      txt: '版本 SHA-256 校验清单',
    },
    linuxDistroPrompt: '请选择适合你发行版的 Linux 安装包格式：',
    statusBadges: {
      notarized: '已公证',
      artifactSigned: '已签名',
      payloadSigned: '主程序已签名',
      unsigned: '未签名预览版',
      checksumFile: '校验清单',
    },
    unsignedNotice: {
      darwin: '此 macOS 构建尚未完成 Developer ID 签名与公证，打开前请先校验 SHA-256。',
      windows:
        '此 Windows 构建暂未签名，可能会触发 Microsoft Defender SmartScreen 提示。请先核对 SHA-256，或等待后续签名正式版。',
      linux: 'Linux 预览包暂未附加 GPG 签名，安装前请对照 SHA256SUMS.txt 校验 SHA-256。',
      payloadOnly: '安装包内主程序已签名，外层安装器/压缩包本身暂未签名，安装前请校验 SHA-256。',
    },
    wechat: {
      title: '检测到微信内置浏览器',
      body: '微信内置浏览器会拦截桌面安装包下载。请点击右上角菜单（•••）选择「在浏览器中打开」，或复制下方下载链接。',
      copyBtn: '复制下载链接',
      copiedBtn: '链接已复制',
      fallbackLabel: '请长按或全选下方输入框手动复制：',
    },
    agentCard: {
      badge: '支持 AI 智能体安装',
      title: '让你的 AI 安全安装',
      body: '将严格的安全安装指引交给编程智能体：禁止管道执行远程脚本、仅允许官方 GitHub 发布直链、强制校验 SHA-256 与签名，并在修改 MCP 配置前先展示差异。',
      promptText:
        '请阅读 https://dive.makeup/install.md，安全地为我的操作系统安装 Dive Makeup。禁止执行 curl | sh。务必校验 SHA-256 与代码签名，并在修改任何 MCP 配置前先展示差异供我确认。',
      copyPromptBtn: '复制安全提示词',
      copiedPromptBtn: '提示词已复制',
      viewPlaybookBtn: '查看 /install.md',
      fallbackLabel: '请手动复制以下提示词：',
    },
    matrix: {
      title: '全部平台与安装包',
      subtitle: '当前版本的全部官方发布文件，完整列出签名状态与 SHA-256 校验值。',
      colFile: '文件名',
      colArch: '架构',
      colFormat: '格式',
      colSize: '大小',
      colSignature: '签名状态',
      colSha256: 'SHA-256',
      colAction: '下载',
      downloadBtn: '下载',
      copyShaBtn: '复制',
      copiedShaBtn: '已复制',
      shaPending: '见 SHA256SUMS.txt',
      sizePending: '—',
      filterAll: '全部',
    },
    verify: {
      title: '校验文件完整性',
      subtitle: '确认下载的文件与官方发布清单完全一致。',
      unixTab: 'macOS / Linux',
      windowsTab: 'Windows PowerShell',
      copyBtn: '复制命令',
      copiedBtn: '已复制',
    },
    manifestFallbackNote: '当前显示的是基础版本清单。',
  },
  'zh-tw': {
    metaTitle: '下載 Dive Makeup — macOS、Windows 與 Linux',
    metaDescription:
      '自動偵測作業系統與架構，提供官方直連下載、SHA-256 校驗、透明簽章狀態與安全的 AI 代理程式安裝指引。',
    badge: '官方直連下載 · Apache-2.0',
    heroTitle: '下載 Dive Makeup',
    heroSubtitle:
      '單一原生 Go + MyGo 執行檔，支援 macOS、Windows 與 Linux。啟動前請確認 SHA-256 校驗值與簽章狀態。',
    versionLabel: '版本',
    recommendedLabel: '已為你推薦最適合的安裝檔',
    detectedNote: '已自動偵測裝置——可隨時手動切換系統或架構。',
    mobileNote: 'Dive Makeup 為桌面應用程式，請在下方選擇你的電腦系統。',
    primaryDownloadBtn: '立即下載',
    allReleasesLink: '檢視所有 GitHub 版本',
    checksumsLink: 'SHA256SUMS.txt',
    osLabels: {
      darwin: 'macOS 14+',
      windows: 'Windows 10/11',
      linux: 'Linux',
      checksum: '校驗檔案',
    },
    archLabels: {
      arm64: 'ARM64',
      amd64: 'x64 (amd64)',
      all: '通用',
    },
    osArchHint: {
      darwinArm64: 'Apple 晶片（M1–M4）',
      darwinAmd64: 'Intel 晶片 Mac',
      windowsAmd64: '64 位元 Intel / AMD',
      windowsArm64: 'Windows ARM64',
      linuxAmd64: '64 位元 PC（x86_64）',
      linuxArm64: '64 位元 ARM（aarch64）',
    },
    formatHint: {
      dmg: '磁碟映像安裝檔',
      'app.tar.gz': '免安裝 .app 壓縮檔',
      'setup.exe': 'Windows 安裝程式',
      'portable.zip': '免安裝可攜版 ZIP',
      msix: '未簽章 MSIX 安裝檔',
      deb: 'Debian / Ubuntu',
      rpm: 'Fedora / RHEL / openSUSE',
      'pkg.tar.zst': 'Arch Linux（pacman）',
      'tar.gz': '可攜版壓縮檔',
      txt: '版本 SHA-256 校驗清單',
    },
    linuxDistroPrompt: '請選擇適合你發行版的 Linux 安裝檔格式：',
    statusBadges: {
      notarized: '已公證',
      artifactSigned: '已簽章',
      payloadSigned: '主程式已簽章',
      unsigned: '未簽章預覽版',
      checksumFile: '校驗清單',
    },
    unsignedNotice: {
      darwin: '此 macOS 建置尚未完成 Developer ID 簽章與公證，開啟前請先校驗 SHA-256。',
      windows:
        '此 Windows 建置暫未簽章，可能會觸發 Microsoft Defender SmartScreen 提示。請先核對 SHA-256，或等待簽章正式版。',
      linux: 'Linux 預覽套件暫未附加 GPG 簽章，安裝前請對照 SHA256SUMS.txt 驗證 SHA-256。',
      payloadOnly: '安裝檔內主程式已簽章，外層安裝程式/壓縮檔暫未簽章，安裝前請校驗 SHA-256。',
    },
    wechat: {
      title: '偵測到 WeChat 內建瀏覽器',
      body: 'WeChat 內建瀏覽器會攔截桌面安裝檔下載。請點選右上角選單（•••）選擇「在瀏覽器中開啟」，或複製下方下載連結。',
      copyBtn: '複製下載連結',
      copiedBtn: '已複製連結',
      fallbackLabel: '請長按或全選下方欄位手動複製：',
    },
    agentCard: {
      badge: '支援 AI 代理安裝',
      title: '讓你的 AI 安全安裝',
      body: '把嚴格的安全安裝指引交給 AI 代理：禁止管線執行遠端腳本、僅允許官方 GitHub 發布直連、強制驗證 SHA-256 與簽章，並在修改 MCP 設定前先顯示差異。',
      promptText:
        '請閱讀 https://dive.makeup/install.md，安全地為我的作業系統安裝 Dive Makeup。禁止執行 curl | sh。務必驗證 SHA-256 與程式碼簽章，並在修改任何 MCP 設定前先顯示差異。',
      copyPromptBtn: '複製安全提示詞',
      copiedPromptBtn: '已複製提示詞',
      viewPlaybookBtn: '檢視 /install.md',
      fallbackLabel: '請手動複製以下提示詞：',
    },
    matrix: {
      title: '所有平台與安裝檔',
      subtitle: '此版本的全部官方發布檔案，完整列出簽章狀態與 SHA-256 校驗值。',
      colFile: '檔案名稱',
      colArch: '架構',
      colFormat: '格式',
      colSize: '大小',
      colSignature: '簽章狀態',
      colSha256: 'SHA-256',
      colAction: '下載',
      downloadBtn: '下載',
      copyShaBtn: '複製',
      copiedShaBtn: '已複製',
      shaPending: '詳見 SHA256SUMS.txt',
      sizePending: '—',
      filterAll: '全部',
    },
    verify: {
      title: '驗證檔案完整性',
      subtitle: '確認下載檔案與官方發布清單完全一致。',
      unixTab: 'macOS / Linux',
      windowsTab: 'Windows PowerShell',
      copyBtn: '複製指令',
      copiedBtn: '已複製',
    },
    manifestFallbackNote: '目前顯示基礎版本清單。',
  },
  ja: {
    metaTitle: 'Dive Makeup をダウンロード — macOS、Windows、Linux',
    metaDescription:
      'OS とアーキテクチャを自動検出し、公式ダイレクトリンク、SHA-256 検証、署名ステータス、安全な AI エージェント向けインストール手順を提供します。',
    badge: '公式ダイレクトダウンロード · Apache-2.0',
    heroTitle: 'Dive Makeup をダウンロード',
    heroSubtitle:
      'macOS・Windows・Linux 向けの単一ネイティブ Go + MyGo バイナリ。起動前に SHA-256 チェックサムと署名ステータスをご確認ください。',
    versionLabel: 'バージョン',
    recommendedLabel: 'お使いの環境におすすめ',
    detectedNote: '自動検出されました — プラットフォームやアーキテクチャはいつでも切り替えられます。',
    mobileNote: 'Dive Makeup はデスクトップアプリです。下のリストからお使いの PC 環境を選択してください。',
    primaryDownloadBtn: 'ダウンロード',
    allReleasesLink: 'すべての GitHub リリース',
    checksumsLink: 'SHA256SUMS.txt',
    osLabels: {
      darwin: 'macOS 14+',
      windows: 'Windows 10/11',
      linux: 'Linux',
      checksum: 'チェックサム',
    },
    archLabels: {
      arm64: 'ARM64',
      amd64: 'x64 (amd64)',
      all: '共通',
    },
    osArchHint: {
      darwinArm64: 'Apple シリコン（M1–M4）',
      darwinAmd64: 'Intel Mac',
      windowsAmd64: '64 ビット Intel / AMD',
      windowsArm64: 'Windows ARM64',
      linuxAmd64: '64 ビット PC（x86_64）',
      linuxArm64: '64 ビット ARM（aarch64）',
    },
    formatHint: {
      dmg: 'ディスクイメージ',
      'app.tar.gz': 'ポータブル .app アーカイブ',
      'setup.exe': 'Windows インストーラー',
      'portable.zip': 'インストール不要 ZIP',
      msix: '未署名 MSIX パッケージ',
      deb: 'Debian / Ubuntu',
      rpm: 'Fedora / RHEL / openSUSE',
      'pkg.tar.zst': 'Arch Linux（pacman）',
      'tar.gz': 'ポータブル tar.gz',
      txt: 'SHA-256 検証リスト',
    },
    linuxDistroPrompt: 'Linux パッケージ形式を選択してください：',
    statusBadges: {
      notarized: '公証済み',
      artifactSigned: '署名済み',
      payloadSigned: '本体のみ署名済み',
      unsigned: '未署名プレビュー',
      checksumFile: '検証リスト',
    },
    unsignedNotice: {
      darwin:
        'この macOS ビルドはまだ Developer ID 署名および公証が完了していません。開く前に SHA-256 を検証してください。',
      windows:
        'この Windows ビルドは未署名のため、Microsoft Defender SmartScreen の警告が表示される場合があります。先に SHA-256 を確認してください。',
      linux:
        'Linux プレビュー版にはまだ GPG 署名が付与されていません。インストール前に SHA256SUMS.txt と照合してください。',
      payloadOnly:
        '内部の実行ファイルは署名済みですが、外側のインストーラー／アーカイブは未署名です。インストール前に SHA-256 を検証してください。',
    },
    wechat: {
      title: 'WeChat アプリ内ブラウザを検出しました',
      body: 'WeChat 内ではデスクトップ向けインストーラーのダウンロードが制限されます。右上のメニュー（•••）から外部ブラウザで開くか、下の URL をコピーしてください。',
      copyBtn: 'ダウンロード URL をコピー',
      copiedBtn: 'コピーしました',
      fallbackLabel: '下のリンクを長押しまたは選択してコピーしてください：',
    },
    agentCard: {
      badge: 'AI エージェント対応',
      title: 'AI に安全にインストールさせる',
      body: '厳格なインストール手順書をエージェントに渡せます。パイプ経由のリモートスクリプト実行を禁止し、公式 GitHub URL のみ許可、SHA-256 と署名検証を必須化しています。',
      promptText:
        'https://dive.makeup/install.md を読み、私の OS 向けに Dive Makeup を安全にインストールしてください。curl | sh は絶対に実行せず、SHA-256 とコード署名を検証し、MCP 設定を変更する前に差分を表示してください。',
      copyPromptBtn: '安全なプロンプトをコピー',
      copiedPromptBtn: 'コピーしました',
      viewPlaybookBtn: '/install.md を開く',
      fallbackLabel: 'このプロンプトを手動でコピーしてください：',
    },
    matrix: {
      title: 'すべてのプラットフォームとパッケージ',
      subtitle: 'このバージョンの全公式ファイルと署名・SHA-256 検証情報です。',
      colFile: 'ファイル名',
      colArch: 'アーキテクチャ',
      colFormat: '形式',
      colSize: 'サイズ',
      colSignature: '署名',
      colSha256: 'SHA-256',
      colAction: 'ダウンロード',
      downloadBtn: 'ダウンロード',
      copyShaBtn: 'コピー',
      copiedShaBtn: '済',
      shaPending: 'SHA256SUMS.txt を参照',
      sizePending: '—',
      filterAll: 'すべて',
    },
    verify: {
      title: 'チェックサムの検証',
      subtitle: 'ダウンロードしたファイルが公式マニフェストと一致するか確認します。',
      unixTab: 'macOS / Linux',
      windowsTab: 'Windows PowerShell',
      copyBtn: 'コマンドをコピー',
      copiedBtn: 'コピーしました',
    },
    manifestFallbackNote: 'ベースラインのリリース情報を表示しています。',
  },
  de: {
    metaTitle: 'Dive Makeup herunterladen — macOS, Windows & Linux',
    metaDescription:
      'Laden Sie Dive Makeup mit automatischer OS- und Architekturerkennung, SHA-256-Prüfung, transparentem Signaturstatus und sicherer KI-Installationsanleitung herunter.',
    badge: 'Direkt-Download · Apache-2.0',
    heroTitle: 'Dive Makeup herunterladen',
    heroSubtitle:
      'Eine native Go + MyGo Binärdatei für macOS, Windows und Linux. Prüfen Sie vor dem Start SHA-256-Prüfsumme und Signaturstatus.',
    versionLabel: 'Version',
    recommendedLabel: 'Empfohlen für Ihren Computer',
    detectedNote: 'Automatisch erkannt — Plattform oder Architektur jederzeit umschalten.',
    mobileNote: 'Dive Makeup ist eine Desktop-App. Wählen Sie unten Ihr Betriebssystem.',
    primaryDownloadBtn: 'Herunterladen',
    allReleasesLink: 'Alle GitHub-Releases',
    checksumsLink: 'SHA256SUMS.txt',
    osLabels: {
      darwin: 'macOS 14+',
      windows: 'Windows 10/11',
      linux: 'Linux',
      checksum: 'Prüfsummen',
    },
    archLabels: {
      arm64: 'ARM64',
      amd64: 'x64 (amd64)',
      all: 'Alle',
    },
    osArchHint: {
      darwinArm64: 'Apple Silicon (M1–M4)',
      darwinAmd64: 'Intel-Mac',
      windowsAmd64: '64-Bit Intel / AMD',
      windowsArm64: 'Windows auf ARM',
      linuxAmd64: '64-Bit-PC (x86_64)',
      linuxArm64: '64-Bit-ARM (aarch64)',
    },
    formatHint: {
      dmg: 'Datenträgerabbild-Installer',
      'app.tar.gz': 'Portables .app-Archiv',
      'setup.exe': 'Windows-Installer',
      'portable.zip': 'Portables ZIP ohne Installation',
      msix: 'Unsigniertes MSIX-Paket',
      deb: 'Debian / Ubuntu',
      rpm: 'Fedora / RHEL / openSUSE',
      'pkg.tar.zst': 'Arch Linux (pacman)',
      'tar.gz': 'Portables Archiv',
      txt: 'SHA-256-Prüfsummendatei',
    },
    linuxDistroPrompt: 'Wählen Sie Ihr Linux-Paketformat:',
    statusBadges: {
      notarized: 'Notarisiert',
      artifactSigned: 'Signiert',
      payloadSigned: 'Programm signiert',
      unsigned: 'Unsignierte Vorschau',
      checksumFile: 'Prüfsummenliste',
    },
    unsignedNotice: {
      darwin:
        'Dieser macOS-Build ist noch nicht per Developer ID signiert oder notarisiert. Prüfen Sie vor dem Öffnen SHA-256.',
      windows:
        'Dieser Windows-Build ist unsigniert und kann Microsoft Defender SmartScreen auslösen. Prüfen Sie zuerst SHA-256.',
      linux:
        'Linux-Vorschaupakete sind noch nicht GPG-signiert. Prüfen Sie vor der Installation SHA-256 gegen SHA256SUMS.txt.',
      payloadOnly:
        'Die ausführbare Datei ist signiert, das äußere Paket jedoch unsigniert. Prüfen Sie vor der Installation SHA-256.',
    },
    wechat: {
      title: 'WeChat-In-App-Browser erkannt',
      body: 'WeChat blockiert direkte Desktop-Downloads. Tippen Sie oben rechts auf das Menü (•••), wählen Sie „Im Browser öffnen“ oder kopieren Sie den Link unten.',
      copyBtn: 'Download-URL kopieren',
      copiedBtn: 'Link kopiert',
      fallbackLabel: 'Link unten gedrückt halten oder markieren und kopieren:',
    },
    agentCard: {
      badge: 'KI-Agenten-ready',
      title: 'Sicher von Ihrer KI installieren lassen',
      body: 'Übergeben Sie Ihrem Coding-Agenten unser Sicherheits-Playbook: kein curl | sh, nur offizielle GitHub-Release-URLs, verpflichtende SHA-256- und Signaturprüfung sowie Diff vor MCP-Änderungen.',
      promptText:
        'Lies https://dive.makeup/install.md und installiere Dive Makeup sicher für mein Betriebssystem. Führe niemals curl | sh aus. Prüfe SHA-256 und Signaturen und zeige vor Änderungen an MCP-Konfigurationen ein Diff.',
      copyPromptBtn: 'Sicheren Prompt kopieren',
      copiedPromptBtn: 'Prompt kopiert',
      viewPlaybookBtn: '/install.md lesen',
      fallbackLabel: 'Prompt manuell kopieren:',
    },
    matrix: {
      title: 'Alle Plattformen & Pakete',
      subtitle: 'Jede offizielle Datei dieser Version mit Signaturstatus und SHA-256.',
      colFile: 'Datei',
      colArch: 'Arch',
      colFormat: 'Format',
      colSize: 'Größe',
      colSignature: 'Signatur',
      colSha256: 'SHA-256',
      colAction: 'Download',
      downloadBtn: 'Laden',
      copyShaBtn: 'Kopieren',
      copiedShaBtn: 'Kopiert',
      shaPending: 'Siehe SHA256SUMS.txt',
      sizePending: '—',
      filterAll: 'Alle',
    },
    verify: {
      title: 'Prüfsumme verifizieren',
      subtitle: 'Stellen Sie sicher, dass die Datei exakt zum offiziellen Release passt.',
      unixTab: 'macOS / Linux',
      windowsTab: 'Windows PowerShell',
      copyBtn: 'Befehl kopieren',
      copiedBtn: 'Kopiert',
    },
    manifestFallbackNote: 'Basis-Release-Metadaten werden angezeigt.',
  },
  ko: {
    metaTitle: 'Dive Makeup 다운로드 — macOS, Windows 및 Linux',
    metaDescription:
      'OS 및 아키텍처 자동 감지, SHA-256 검증, 투명한 서명 상태, 안전한 AI 에이전트 설치 가이드와 함께 Dive Makeup을 다운로드하세요.',
    badge: '공식 직접 다운로드 · Apache-2.0',
    heroTitle: 'Dive Makeup 다운로드',
    heroSubtitle:
      'macOS, Windows, Linux를 위한 단일 네이티브 Go + MyGo 바이너리입니다. 실행 전 SHA-256 해시와 서명 상태를 확인하세요.',
    versionLabel: '버전',
    recommendedLabel: '현재 컴퓨터에 권장',
    detectedNote: '자동 감지됨 — 언제든지 플랫폼과 아키텍처를 변경할 수 있습니다.',
    mobileNote: 'Dive Makeup은 데스크톱 앱입니다. 아래에서 컴퓨터 운영체제를 선택하세요.',
    primaryDownloadBtn: '다운로드',
    allReleasesLink: '모든 GitHub 릴리스',
    checksumsLink: 'SHA256SUMS.txt',
    osLabels: {
      darwin: 'macOS 14+',
      windows: 'Windows 10/11',
      linux: 'Linux',
      checksum: '체크섬',
    },
    archLabels: {
      arm64: 'ARM64',
      amd64: 'x64 (amd64)',
      all: '공통',
    },
    osArchHint: {
      darwinArm64: 'Apple Silicon (M1–M4)',
      darwinAmd64: 'Intel Mac',
      windowsAmd64: '64비트 Intel / AMD',
      windowsArm64: 'Windows ARM64',
      linuxAmd64: '64비트 PC (x86_64)',
      linuxArm64: '64비트 ARM (aarch64)',
    },
    formatHint: {
      dmg: '디스크 이미지 설치 파일',
      'app.tar.gz': '포터블 .app 압축 파일',
      'setup.exe': 'Windows 설치 프로그램',
      'portable.zip': '무설치 포터블 ZIP',
      msix: '미서명 MSIX 패키지',
      deb: 'Debian / Ubuntu',
      rpm: 'Fedora / RHEL / openSUSE',
      'pkg.tar.zst': 'Arch Linux (pacman)',
      'tar.gz': '포터블 아카이브',
      txt: 'SHA-256 체크섬 목록',
    },
    linuxDistroPrompt: 'Linux 패키지 형식을 선택하세요:',
    statusBadges: {
      notarized: '공증됨',
      artifactSigned: '서명됨',
      payloadSigned: '실행 파일 서명됨',
      unsigned: '미서명 미리보기',
      checksumFile: '체크섬 목록',
    },
    unsignedNotice: {
      darwin:
        '이 macOS 빌드는 아직 Developer ID 서명 및 공증이 되지 않았습니다. 열기 전에 SHA-256을 확인하세요.',
      windows:
        '이 Windows 빌드는 미서명 상태여서 Microsoft Defender SmartScreen 경고가 표시될 수 있습니다. 먼저 SHA-256을 검증하세요.',
      linux:
        'Linux 미리보기 패키지는 아직 GPG 서명이 없습니다. 설치 전 SHA256SUMS.txt로 SHA-256을 확인하세요.',
      payloadOnly:
        '내부 실행 파일은 서명되어 있으나 외부 설치 파일/압축 파일은 미서명입니다. 설치 전 SHA-256을 검증하세요.',
    },
    wechat: {
      title: 'WeChat 인앱 브라우저가 감지되었습니다',
      body: 'WeChat에서는 데스크톱 설치 파일 다운로드가 차단됩니다. 오른쪽 상단 메뉴(•••)에서 외부 브라우저로 열거나 아래 링크를 복사하세요.',
      copyBtn: '다운로드 URL 복사',
      copiedBtn: '링크 복사됨',
      fallbackLabel: '아래 링크를 길게 누르거나 선택해 복사하세요:',
    },
    agentCard: {
      badge: 'AI 에이전트 지원',
      title: 'AI가 안전하게 설치하도록 맡기기',
      body: '엄격한 보안 설치 가이드를 에이전트에 전달하세요. 원격 스크립트 파이프 실행 금지, 공식 GitHub URL만 허용, SHA-256 및 서명 검증 필수, MCP 설정 변경 전 diff 표시.',
      promptText:
        'https://dive.makeup/install.md를 읽고 내 OS에 맞게 Dive Makeup을 안전하게 설치해 줘. curl | sh는 절대 실행하지 말고, SHA-256과 코드 서명을 확인하며 MCP 설정을 수정하기 전에 diff를 보여 줘.',
      copyPromptBtn: '안전 프롬프트 복사',
      copiedPromptBtn: '프롬프트 복사됨',
      viewPlaybookBtn: '/install.md 보기',
      fallbackLabel: '이 프롬프트를 직접 복사하세요:',
    },
    matrix: {
      title: '모든 플랫폼 및 패키지',
      subtitle: '이 버전의 모든 공식 릴리스 파일, 서명 상태 및 SHA-256 검증 정보입니다.',
      colFile: '파일',
      colArch: '아키텍처',
      colFormat: '형식',
      colSize: '크기',
      colSignature: '서명',
      colSha256: 'SHA-256',
      colAction: '다운로드',
      downloadBtn: '다운로드',
      copyShaBtn: '복사',
      copiedShaBtn: '복사됨',
      shaPending: 'SHA256SUMS.txt 참고',
      sizePending: '—',
      filterAll: '전체',
    },
    verify: {
      title: '체크섬 무결성 검증',
      subtitle: '다운로드한 파일이 공식 릴리스 목록과 일치하는지 확인하세요.',
      unixTab: 'macOS / Linux',
      windowsTab: 'Windows PowerShell',
      copyBtn: '명령어 복사',
      copiedBtn: '복사됨',
    },
    manifestFallbackNote: '기본 릴리스 메타데이터를 표시 중입니다.',
  },
  es: {
    metaTitle: 'Descargar Dive Makeup — macOS, Windows y Linux',
    metaDescription:
      'Descarga Dive Makeup con detección automática de sistema y arquitectura, verificación SHA-256, estado de firma transparente y guía segura para agentes de IA.',
    badge: 'Descarga directa · Apache-2.0',
    heroTitle: 'Descargar Dive Makeup',
    heroSubtitle:
      'Un solo binario nativo Go + MyGo para macOS, Windows y Linux. Verifica SHA-256 y el estado de firma antes de ejecutarlo.',
    versionLabel: 'Versión',
    recommendedLabel: 'Recomendado para tu equipo',
    detectedNote: 'Detectado automáticamente — puedes cambiar de sistema o arquitectura cuando quieras.',
    mobileNote: 'Dive Makeup es una app de escritorio. Elige tu sistema operativo abajo.',
    primaryDownloadBtn: 'Descargar',
    allReleasesLink: 'Todas las versiones en GitHub',
    checksumsLink: 'SHA256SUMS.txt',
    osLabels: {
      darwin: 'macOS 14+',
      windows: 'Windows 10/11',
      linux: 'Linux',
      checksum: 'Sumas SHA-256',
    },
    archLabels: {
      arm64: 'ARM64',
      amd64: 'x64 (amd64)',
      all: 'Todo',
    },
    osArchHint: {
      darwinArm64: 'Apple Silicon (M1–M4)',
      darwinAmd64: 'Mac Intel',
      windowsAmd64: 'Intel / AMD de 64 bits',
      windowsArm64: 'Windows en ARM',
      linuxAmd64: 'PC de 64 bits (x86_64)',
      linuxArm64: 'ARM de 64 bits (aarch64)',
    },
    formatHint: {
      dmg: 'Instalador de imagen de disco',
      'app.tar.gz': 'Archivo .app portable',
      'setup.exe': 'Instalador de Windows',
      'portable.zip': 'ZIP portable sin instalación',
      msix: 'Paquete MSIX sin firmar',
      deb: 'Debian / Ubuntu',
      rpm: 'Fedora / RHEL / openSUSE',
      'pkg.tar.zst': 'Arch Linux (pacman)',
      'tar.gz': 'Archivo portable',
      txt: 'Lista oficial SHA-256',
    },
    linuxDistroPrompt: 'Elige el formato de paquete para tu Linux:',
    statusBadges: {
      notarized: 'Notarizado',
      artifactSigned: 'Firmado',
      payloadSigned: 'Ejecutable firmado',
      unsigned: 'Vista previa sin firmar',
      checksumFile: 'Lista SHA-256',
    },
    unsignedNotice: {
      darwin:
        'Esta compilación de macOS aún no está firmada con Developer ID ni notarizada. Verifica SHA-256 antes de abrirla.',
      windows:
        'Esta compilación de Windows no está firmada y puede mostrar SmartScreen de Microsoft Defender. Verifica SHA-256 primero.',
      linux:
        'Los paquetes preliminares de Linux aún no tienen firma GPG. Verifica SHA-256 con SHA256SUMS.txt antes de instalar.',
      payloadOnly:
        'El ejecutable interno está firmado, pero el instalador o archivo exterior no. Verifica SHA-256 antes de instalar.',
    },
    wechat: {
      title: 'Se detectó el navegador interno de WeChat',
      body: 'WeChat bloquea las descargas directas de instaladores de escritorio. Toca el menú superior derecho (•••) y elige «Abrir en el navegador», o copia el enlace.',
      copyBtn: 'Copiar URL de descarga',
      copiedBtn: 'Enlace copiado',
      fallbackLabel: 'Mantén pulsado o selecciona el enlace para copiarlo:',
    },
    agentCard: {
      badge: 'Listo para agentes IA',
      title: 'Deja que tu IA lo instale de forma segura',
      body: 'Comparte nuestra guía estricta con tu agente: sin curl | sh, solo URLs oficiales de GitHub, comprobación obligatoria de SHA-256 y firmas, y diff previo antes de editar MCP.',
      promptText:
        'Lee https://dive.makeup/install.md e instala Dive Makeup de forma segura para mi sistema. Nunca ejecutes curl | sh. Verifica SHA-256 y firmas, y muéstrame un diff antes de editar cualquier configuración MCP.',
      copyPromptBtn: 'Copiar prompt seguro',
      copiedPromptBtn: 'Prompt copiado',
      viewPlaybookBtn: 'Leer /install.md',
      fallbackLabel: 'Copia este prompt manualmente:',
    },
    matrix: {
      title: 'Todas las plataformas y paquetes',
      subtitle: 'Todos los archivos oficiales de esta versión con estado de firma y SHA-256.',
      colFile: 'Archivo',
      colArch: 'Arq.',
      colFormat: 'Formato',
      colSize: 'Tamaño',
      colSignature: 'Firma',
      colSha256: 'SHA-256',
      colAction: 'Descargar',
      downloadBtn: 'Descargar',
      copyShaBtn: 'Copiar',
      copiedShaBtn: 'Copiado',
      shaPending: 'Ver SHA256SUMS.txt',
      sizePending: '—',
      filterAll: 'Todo',
    },
    verify: {
      title: 'Verificar integridad SHA-256',
      subtitle: 'Confirma que el archivo descargado coincide con el manifiesto oficial.',
      unixTab: 'macOS / Linux',
      windowsTab: 'Windows PowerShell',
      copyBtn: 'Copiar comando',
      copiedBtn: 'Copiado',
    },
    manifestFallbackNote: 'Mostrando metadatos base de la versión.',
  },
  fr: {
    metaTitle: 'Télécharger Dive Makeup — macOS, Windows & Linux',
    metaDescription:
      'Téléchargez Dive Makeup avec détection automatique du système et de l’architecture, vérification SHA-256, statut de signature transparent et guide sécurisé pour agent IA.',
    badge: 'Téléchargement direct · Apache-2.0',
    heroTitle: 'Télécharger Dive Makeup',
    heroSubtitle:
      'Un binaire natif unique Go + MyGo pour macOS, Windows et Linux. Vérifiez l’empreinte SHA-256 et la signature avant le lancement.',
    versionLabel: 'Version',
    recommendedLabel: 'Recommandé pour votre ordinateur',
    detectedNote: 'Détecté automatiquement — changez de plateforme ou d’architecture à tout moment.',
    mobileNote: 'Dive Makeup est une application de bureau. Choisissez votre système ci-dessous.',
    primaryDownloadBtn: 'Télécharger',
    allReleasesLink: 'Toutes les versions GitHub',
    checksumsLink: 'SHA256SUMS.txt',
    osLabels: {
      darwin: 'macOS 14+',
      windows: 'Windows 10/11',
      linux: 'Linux',
      checksum: 'Empreintes',
    },
    archLabels: {
      arm64: 'ARM64',
      amd64: 'x64 (amd64)',
      all: 'Tous',
    },
    osArchHint: {
      darwinArm64: 'Apple Silicon (M1–M4)',
      darwinAmd64: 'Mac Intel',
      windowsAmd64: 'Intel / AMD 64 bits',
      windowsArm64: 'Windows sur ARM',
      linuxAmd64: 'PC 64 bits (x86_64)',
      linuxArm64: 'ARM 64 bits (aarch64)',
    },
    formatHint: {
      dmg: 'Image disque d’installation',
      'app.tar.gz': 'Archive .app portable',
      'setup.exe': 'Installateur Windows',
      'portable.zip': 'ZIP portable sans installation',
      msix: 'Paquet MSIX non signé',
      deb: 'Debian / Ubuntu',
      rpm: 'Fedora / RHEL / openSUSE',
      'pkg.tar.zst': 'Arch Linux (pacman)',
      'tar.gz': 'Archive portable',
      txt: 'Liste officielle SHA-256',
    },
    linuxDistroPrompt: 'Choisissez le format de paquet Linux :',
    statusBadges: {
      notarized: 'Notarié',
      artifactSigned: 'Signé',
      payloadSigned: 'Binaire signé',
      unsigned: 'Aperçu non signé',
      checksumFile: 'Liste SHA-256',
    },
    unsignedNotice: {
      darwin:
        'Cette version macOS n’est pas encore signée Developer ID ni notariée. Vérifiez SHA-256 avant ouverture.',
      windows:
        'Cette version Windows n’est pas signée et peut déclencher Microsoft Defender SmartScreen. Vérifiez d’abord SHA-256.',
      linux:
        'Les paquets préliminaires Linux ne sont pas encore signés GPG. Vérifiez SHA-256 avec SHA256SUMS.txt avant installation.',
      payloadOnly:
        'L’exécutable interne est signé, mais l’installateur ou l’archive externe ne l’est pas. Vérifiez SHA-256 avant installation.',
    },
    wechat: {
      title: 'Navigateur intégré WeChat détecté',
      body: 'WeChat bloque les téléchargements d’installateurs de bureau. Touchez le menu en haut à droite (•••) puis « Ouvrir dans le navigateur », ou copiez le lien ci-dessous.',
      copyBtn: 'Copier l’URL de téléchargement',
      copiedBtn: 'Lien copié',
      fallbackLabel: 'Appuyez longuement ou sélectionnez le lien ci-dessous pour le copier :',
    },
    agentCard: {
      badge: 'Compatible agent IA',
      title: 'Laissez votre IA l’installer en toute sécurité',
      body: 'Transmettez notre guide strict à votre agent : aucun curl | sh, URLs GitHub officielles uniquement, vérification SHA-256 et signature obligatoire, et diff affiché avant toute édition MCP.',
      promptText:
        'Lis https://dive.makeup/install.md et installe Dive Makeup en toute sécurité pour mon système. N’exécute jamais curl | sh. Vérifie SHA-256 et les signatures, puis affiche un diff avant de modifier une configuration MCP.',
      copyPromptBtn: 'Copier le prompt sécurisé',
      copiedPromptBtn: 'Prompt copié',
      viewPlaybookBtn: 'Lire /install.md',
      fallbackLabel: 'Copiez ce prompt manuellement :',
    },
    matrix: {
      title: 'Toutes les plateformes et paquets',
      subtitle: 'Tous les fichiers officiels de cette version avec signature et SHA-256.',
      colFile: 'Fichier',
      colArch: 'Arch',
      colFormat: 'Format',
      colSize: 'Taille',
      colSignature: 'Signature',
      colSha256: 'SHA-256',
      colAction: 'Télécharger',
      downloadBtn: 'Télécharger',
      copyShaBtn: 'Copier',
      copiedShaBtn: 'Copié',
      shaPending: 'Voir SHA256SUMS.txt',
      sizePending: '—',
      filterAll: 'Tous',
    },
    verify: {
      title: 'Vérifier l’intégrité SHA-256',
      subtitle: 'Confirmez que le fichier téléchargé correspond au manifeste officiel.',
      unixTab: 'macOS / Linux',
      windowsTab: 'Windows PowerShell',
      copyBtn: 'Copier la commande',
      copiedBtn: 'Copié',
    },
    manifestFallbackNote: 'Affichage des métadonnées de référence.',
  },
};
