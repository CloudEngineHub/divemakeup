'use client';

import { useEffect, useMemo, useRef, useState } from 'react';
import {
  ArrowRightUpIcon,
  CheckCircleIcon,
  CopyCheckIcon,
  CopyIcon,
  DownloadMinimalisticIcon,
  LaptopMinimalisticIcon,
  ShieldCheckIcon,
  VerifiedCheckIcon,
} from '@/components/icons/solar';
import type { DownloadCopy } from '@/lib/download-i18n';
import {
  BASELINE_RELEASE_MANIFEST,
  isSafeReleasePageUrl,
  pickRecommendedAsset,
  validateReleaseManifest,
  type ReleaseAsset,
  type ReleaseManifest,
} from '@/lib/release-manifest';
import { isSafeReleaseAssetUrl, releasesUrl } from '@/lib/shared';

type DesktopOS = 'darwin' | 'windows' | 'linux';
type DesktopArch = 'arm64' | 'amd64';
type LinuxFormat = 'deb' | 'rpm' | 'pkg.tar.zst' | 'tar.gz';

interface UADataValues {
  architecture?: string;
  bitness?: string;
  platform?: string;
}

interface NavigatorWithUAData extends Navigator {
  userAgentData?: {
    platform?: string;
    mobile?: boolean;
    getHighEntropyValues?: (hints: string[]) => Promise<UADataValues>;
  };
}

function detectWebGLAppleSilicon(): 'arm64' | 'amd64' | null {
  try {
    const canvas = document.createElement('canvas');
    const gl =
      (canvas.getContext('webgl') as WebGLRenderingContext | null) ??
      (canvas.getContext('experimental-webgl') as WebGLRenderingContext | null);
    if (!gl) return null;
    const dbg = gl.getExtension('WEBGL_debug_renderer_info');
    if (!dbg) return null;
    const renderer = String(gl.getParameter(dbg.UNMASKED_RENDERER_WEBGL) ?? '');
    if (/Apple\s*(?:M\d|GPU)/i.test(renderer)) return 'arm64';
    if (/Intel|AMD|Radeon/i.test(renderer)) return 'amd64';
    return null;
  } catch {
    return null;
  }
}

async function detectClientPlatform(): Promise<{
  os: DesktopOS;
  arch: DesktopArch;
  isMobile: boolean;
}> {
  const nav = navigator as NavigatorWithUAData;
  const ua = nav.userAgent || '';
  const rawPlatform = nav.platform || '';
  const isMobile =
    Boolean(nav.userAgentData?.mobile) || /Android|iPhone|iPad|iPod|Mobile/i.test(ua);

  let os: DesktopOS = 'darwin';
  let arch: DesktopArch = 'arm64';

  let highEntropy: UADataValues = {};
  if (nav.userAgentData?.getHighEntropyValues) {
    try {
      highEntropy = await nav.userAgentData.getHighEntropyValues([
        'architecture',
        'bitness',
        'platform',
      ]);
    } catch {
      highEntropy = {};
    }
  }

  const platformHint = `${highEntropy.platform || ''} ${nav.userAgentData?.platform || ''} ${rawPlatform} ${ua}`;
  const archHint = `${highEntropy.architecture || ''} ${ua} ${rawPlatform}`.toLowerCase();

  if (/win/i.test(platformHint) && !/darwin/i.test(platformHint)) {
    os = 'windows';
    arch = /arm64|aarch64|\barm\b/.test(archHint) ? 'arm64' : 'amd64';
  } else if (/linux|x11|cros/i.test(platformHint) && !/android/i.test(ua)) {
    os = 'linux';
    arch = /arm64|aarch64|\barm\b/.test(archHint) ? 'arm64' : 'amd64';
  } else if (/macintosh|mac os x|macintel|macarm|macos/i.test(platformHint) && !/iphone|ipad/i.test(ua)) {
    os = 'darwin';
    if (highEntropy.architecture) {
      arch = highEntropy.architecture.toLowerCase().includes('arm') ? 'arm64' : 'amd64';
    } else {
      const glGuess = detectWebGLAppleSilicon();
      arch = glGuess ?? 'arm64';
    }
  }

  return { os, arch, isMobile };
}

function formatBytes(bytes: number): string {
  if (!Number.isFinite(bytes) || bytes <= 0) return '';
  const mb = bytes / (1024 * 1024);
  if (mb >= 1) return `${mb.toFixed(1)} MB`;
  return `${Math.max(1, Math.round(bytes / 1024))} KB`;
}

async function safeCopyText(text: string): Promise<boolean> {
  if (typeof navigator !== 'undefined' && navigator.clipboard?.writeText) {
    try {
      await navigator.clipboard.writeText(text);
      return true;
    } catch {
      return false;
    }
  }
  return false;
}

function parseOsParam(raw: string | null): DesktopOS | null {
  if (!raw) return null;
  const v = raw.toLowerCase();
  if (v === 'macos' || v === 'darwin' || v === 'mac') return 'darwin';
  if (v === 'windows' || v === 'win') return 'windows';
  if (v === 'linux') return 'linux';
  return null;
}

function safeDownloadHref(asset: ReleaseAsset | null, manifest: ReleaseManifest): string {
  if (asset && isSafeReleaseAssetUrl(asset.url)) return asset.url;
  return isSafeReleasePageUrl(manifest.release_url) ? manifest.release_url : releasesUrl;
}

function SignaturePill({
  asset,
  copy,
}: {
  asset: ReleaseAsset;
  copy: DownloadCopy;
}) {
  if (asset.os === 'checksum') {
    return (
      <span className="inline-flex items-center gap-1 rounded-full bg-[#e4f1f3] px-2.5 py-1 text-[11.5px] font-semibold whitespace-nowrap text-[#0b6b7d] dark:bg-[#22252a] dark:text-[#6ecfdd]">
        <ShieldCheckIcon size={13} />
        <span>{copy.statusBadges.checksumFile}</span>
      </span>
    );
  }
  if (asset.notarized) {
    return (
      <span className="inline-flex items-center gap-1 rounded-full bg-[#dcf3e6] px-2.5 py-1 text-[11.5px] font-semibold whitespace-nowrap text-[#11603f] dark:bg-[#163425] dark:text-[#8ff0c4]">
        <VerifiedCheckIcon size={13} />
        <span>{copy.statusBadges.notarized}</span>
      </span>
    );
  }
  if (asset.artifact_signed) {
    return (
      <span className="inline-flex items-center gap-1 rounded-full bg-[#dcf3e6] px-2.5 py-1 text-[11.5px] font-semibold whitespace-nowrap text-[#11603f] dark:bg-[#163425] dark:text-[#8ff0c4]">
        <CheckCircleIcon size={13} />
        <span>{copy.statusBadges.artifactSigned}</span>
      </span>
    );
  }
  if (asset.payload_signed) {
    return (
      <span className="inline-flex items-center gap-1 rounded-full bg-[#fdf0d5] px-2.5 py-1 text-[11.5px] font-semibold whitespace-nowrap text-[#7a4a00] dark:bg-[#3a2a12] dark:text-[#ffd08a]">
        <ShieldCheckIcon size={13} />
        <span>{copy.statusBadges.payloadSigned}</span>
      </span>
    );
  }
  return (
    <span className="inline-flex items-center gap-1 rounded-full bg-[#fdf0d5] px-2.5 py-1 text-[11.5px] font-semibold whitespace-nowrap text-[#7a4a00] dark:bg-[#3a2a12] dark:text-[#ffd08a]">
      <span>{copy.statusBadges.unsigned}</span>
    </span>
  );
}

export function DownloadPageClient({ copy }: { copy: DownloadCopy }) {
  const [manifest, setManifest] = useState<ReleaseManifest>(BASELINE_RELEASE_MANIFEST);
  const [usingFallback, setUsingFallback] = useState(false);

  const [os, setOs] = useState<DesktopOS>('darwin');
  const [arch, setArch] = useState<DesktopArch>('arm64');
  const [linuxFormat, setLinuxFormat] = useState<LinuxFormat>('deb');
  const [isMobile, setIsMobile] = useState(false);
  const [isWeChat, setIsWeChat] = useState(false);

  const [matrixFilter, setMatrixFilter] = useState<'all' | DesktopOS>('all');
  const [verifyTab, setVerifyTab] = useState<'unix' | 'windows'>('unix');

  const [copiedShaName, setCopiedShaName] = useState<string | null>(null);
  const [copiedPrompt, setCopiedPrompt] = useState(false);
  const [showPromptFallback, setShowPromptFallback] = useState(false);
  const [copiedWeChatUrl, setCopiedWeChatUrl] = useState(false);
  const [showWeChatFallback, setShowWeChatFallback] = useState(false);
  const [copiedVerifyCmd, setCopiedVerifyCmd] = useState(false);

  const wechatInputRef = useRef<HTMLInputElement>(null);
  const promptInputRef = useRef<HTMLInputElement>(null);

  useEffect(() => {
    let active = true;

    const ua = navigator.userAgent || '';
    if (/MicroMessenger/i.test(ua)) {
      setIsWeChat(true);
    }

    const queryOs = parseOsParam(new URLSearchParams(window.location.search).get('os'));

    detectClientPlatform().then((detected) => {
      if (!active) return;
      setIsMobile(detected.isMobile);
      const nextOs = queryOs ?? detected.os;
      setOs(nextOs);
      setArch(nextOs === 'windows' && detected.os !== 'windows' ? 'amd64' : nextOs === 'linux' && detected.os !== 'linux' ? 'amd64' : detected.arch);
      if (nextOs === 'windows') setVerifyTab('windows');
    });

    fetch('/releases/latest.json', { cache: 'no-store' })
      .then((res) => (res.ok ? res.json() : Promise.reject(new Error(`HTTP ${res.status}`))))
      .then((data) => {
        if (!active) return;
        const validated = validateReleaseManifest(data);
        if (validated) {
          setManifest(validated);
          setUsingFallback(false);
        } else {
          setUsingFallback(true);
        }
      })
      .catch(() => {
        if (!active) return;
        setUsingFallback(true);
      });

    return () => {
      active = false;
    };
  }, []);

  const primaryAsset = useMemo(
    () => pickRecommendedAsset(manifest, os, arch, linuxFormat),
    [manifest, os, arch, linuxFormat],
  );
  const primaryHref = safeDownloadHref(primaryAsset, manifest);

  const otherFormatsForCurrent = useMemo(() => {
    if (!primaryAsset) return [];
    return manifest.assets.filter(
      (a) => a.os === os && a.arch === arch && a.name !== primaryAsset.name,
    );
  }, [manifest, os, arch, primaryAsset]);

  const filteredAssets = useMemo(() => {
    if (matrixFilter === 'all') return manifest.assets;
    return manifest.assets.filter((a) => a.os === matrixFilter || a.os === 'checksum');
  }, [manifest, matrixFilter]);

  const safeReleasePageHref = isSafeReleasePageUrl(manifest.release_url)
    ? manifest.release_url
    : releasesUrl;
  const checksumsHref =
    manifest.checksums_url && isSafeReleaseAssetUrl(manifest.checksums_url)
      ? manifest.checksums_url
      : safeReleasePageHref;

  const verifyFileName =
    primaryAsset?.name || `DiveMakeup-${manifest.version}-${os}-${arch}.dmg`;
  const unixVerifyCmd = `curl -fSL "${checksumsHref}" -o SHA256SUMS.txt\ngrep " ${verifyFileName}$" SHA256SUMS.txt | sha256sum -c -`;
  const windowsVerifyCmd = `Invoke-WebRequest -Uri "${checksumsHref}" -OutFile SHA256SUMS.txt\nGet-FileHash -Algorithm SHA256 ".\\${verifyFileName}"`;
  const activeVerifyCmd = verifyTab === 'unix' ? unixVerifyCmd : windowsVerifyCmd;

  const osArchKey =
    os === 'darwin'
      ? arch === 'arm64'
        ? 'darwinArm64'
        : 'darwinAmd64'
      : os === 'windows'
        ? arch === 'arm64'
          ? 'windowsArm64'
          : 'windowsAmd64'
        : arch === 'arm64'
          ? 'linuxArm64'
          : 'linuxAmd64';

  const unsignedNoticeText = primaryAsset
    ? primaryAsset.notarized || primaryAsset.artifact_signed
      ? null
      : primaryAsset.payload_signed
        ? copy.unsignedNotice.payloadOnly
        : copy.unsignedNotice[os]
    : null;

  const formatHintText = (format: string) => {
    const key = format as keyof DownloadCopy['formatHint'];
    return copy.formatHint[key] ?? format;
  };

  const handleOsSelect = (nextOs: DesktopOS) => {
    setOs(nextOs);
    if (nextOs === 'windows') {
      setArch('amd64');
      setVerifyTab('windows');
    } else if (nextOs === 'linux') {
      setArch('amd64');
      setVerifyTab('unix');
    } else {
      setArch('arm64');
      setVerifyTab('unix');
    }
  };

  const handleWeChatCopy = async () => {
    const ok = await safeCopyText(primaryHref);
    if (ok) {
      setCopiedWeChatUrl(true);
      window.setTimeout(() => setCopiedWeChatUrl(false), 2000);
    } else {
      setShowWeChatFallback(true);
      window.setTimeout(() => wechatInputRef.current?.select(), 20);
    }
  };

  const handlePromptCopy = async () => {
    const ok = await safeCopyText(copy.agentCard.promptText);
    if (ok) {
      setCopiedPrompt(true);
      window.setTimeout(() => setCopiedPrompt(false), 2200);
    } else {
      setShowPromptFallback(true);
      window.setTimeout(() => promptInputRef.current?.select(), 20);
    }
  };

  const handleShaCopy = async (asset: ReleaseAsset) => {
    if (!asset.sha256) return;
    const ok = await safeCopyText(asset.sha256);
    if (ok) {
      setCopiedShaName(asset.name);
      window.setTimeout(() => setCopiedShaName((prev) => (prev === asset.name ? null : prev)), 1800);
    }
  };

  const handleVerifyCopy = async () => {
    const ok = await safeCopyText(activeVerifyCmd);
    if (ok) {
      setCopiedVerifyCmd(true);
      window.setTimeout(() => setCopiedVerifyCmd(false), 1800);
    }
  };

  return (
    <div className="mx-auto max-w-[1080px] space-y-12 px-5 pt-10 pb-20 sm:px-6 sm:pt-14">
      {/* WeChat In-App Browser Guard */}
      {isWeChat && (
        <div
          role="alert"
          className="rounded-[24px] border border-amber-400/80 bg-[#fff6df] p-5 text-[#3b2905] shadow-[0_12px_30px_-18px_rgba(122,74,0,0.3)] sm:p-6 dark:border-amber-600/70 dark:bg-[#2a200f] dark:text-[#ffe5b2]"
        >
          <div className="flex flex-col gap-4 sm:flex-row sm:items-center sm:justify-between">
            <div className="max-w-2xl">
              <h2 className="text-[16.5px] font-semibold">{copy.wechat.title}</h2>
              <p className="mt-1 text-[14px] leading-relaxed opacity-90">{copy.wechat.body}</p>
            </div>
            <button
              type="button"
              onClick={handleWeChatCopy}
              className="inline-flex shrink-0 items-center justify-center gap-2 rounded-full bg-[#15181d] px-5 py-2.5 text-[13.5px] font-semibold text-white transition hover:bg-[#2a313d] dark:bg-amber-300 dark:text-[#1c1506] dark:hover:bg-amber-200"
            >
              {copiedWeChatUrl ? <CopyCheckIcon size={16} /> : <CopyIcon size={16} />}
              <span>{copiedWeChatUrl ? copy.wechat.copiedBtn : copy.wechat.copyBtn}</span>
            </button>
          </div>
          {showWeChatFallback && (
            <div className="mt-4">
              <label className="block text-[12.5px] font-medium opacity-85">
                {copy.wechat.fallbackLabel}
              </label>
              <input
                ref={wechatInputRef}
                type="text"
                readOnly
                value={primaryHref}
                onFocus={(e) => e.currentTarget.select()}
                className="mt-1.5 w-full rounded-xl border border-amber-400/70 bg-white px-3.5 py-2.5 font-mono text-[12.5px] text-[#15181d] dark:border-amber-700 dark:bg-[#141619] dark:text-[#f3f4f6]"
              />
            </div>
          )}
        </div>
      )}

      {/* Hero Recommendation Card */}
      <section className="ceramic-card rounded-[32px] p-6 sm:p-9">
        <div className="flex flex-col gap-8 lg:flex-row lg:items-start lg:justify-between">
          <div className="min-w-0 flex-1">
            <div className="flex flex-wrap items-center gap-2.5">
              <span className="inline-flex items-center gap-1.5 rounded-full bg-[#e4f1f3] px-3 py-1 text-[12px] font-semibold text-[#0b6b7d] dark:bg-[#22252a] dark:text-[#6ecfdd]">
                <LaptopMinimalisticIcon size={14} />
                <span>{copy.recommendedLabel}</span>
              </span>
              <span className="inline-flex items-center rounded-full border border-[#e5e3dd] bg-[#f7f6f3] px-3 py-1 font-mono text-[11.5px] font-medium text-[#474d57] tabular-nums dark:border-[#383d45] dark:bg-[#0c0d0f] dark:text-[#b3b8c0]">
                {copy.versionLabel} v{manifest.version}
              </span>
              {primaryAsset && <SignaturePill asset={primaryAsset} copy={copy} />}
            </div>

            <p className="mt-3 text-[13.5px] text-[#5d636d] dark:text-[#969ba5]">
              {isMobile ? copy.mobileNote : copy.detectedNote}
              {usingFallback ? ` · ${copy.manifestFallbackNote}` : ''}
            </p>

            {/* OS Selector Tabs */}
            <div
              role="group"
              aria-label={copy.recommendedLabel}
              className="mt-5 inline-flex flex-wrap gap-1.5 rounded-2xl bg-[#f2f1ed] p-1.5 dark:bg-[#0c0d0f]"
            >
              {(['darwin', 'windows', 'linux'] as const).map((key) => {
                const active = os === key;
                return (
                  <button
                    key={key}
                    type="button"
                    aria-pressed={active}
                    onClick={() => handleOsSelect(key)}
                    className={`rounded-xl px-4 py-2 text-[13.5px] font-semibold transition ${
                      active
                        ? 'bg-[#15181d] text-white shadow-sm dark:bg-white dark:text-[#101113]'
                        : 'text-[#474d57] hover:bg-white/70 hover:text-[#15181d] dark:text-[#b3b8c0] dark:hover:bg-[#191b1f] dark:hover:text-white'
                    }`}
                  >
                    {copy.osLabels[key]}
                  </button>
                );
              })}
            </div>

            {/* Architecture Toggle */}
            <div className="mt-4 flex flex-wrap items-center gap-2">
              {(['arm64', 'amd64'] as const).map((key) => {
                const active = arch === key;
                return (
                  <button
                    key={key}
                    type="button"
                    aria-pressed={active}
                    onClick={() => setArch(key)}
                    className={`rounded-full border px-3.5 py-1.5 text-[12.5px] font-semibold transition ${
                      active
                        ? 'border-[#0b6b7d] bg-[#e4f1f3] text-[#0b6b7d] dark:border-[#6ecfdd] dark:bg-[#163138] dark:text-[#6ecfdd]'
                        : 'border-[#e5e3dd] bg-white text-[#474d57] hover:border-[#0b6b7d]/40 dark:border-[#383d45] dark:bg-[#191b1f] dark:text-[#b3b8c0]'
                    }`}
                  >
                    {copy.archLabels[key]}
                  </button>
                );
              })}
              <span className="ml-1 text-[13px] text-[#5d636d] dark:text-[#969ba5]">
                {copy.osArchHint[osArchKey]}
              </span>
            </div>

            {/* Linux Format Toggle (UA cannot distinguish distro) */}
            {os === 'linux' && (
              <div className="mt-4">
                <p className="text-[12.5px] font-medium text-[#5d636d] dark:text-[#969ba5]">
                  {copy.linuxDistroPrompt}
                </p>
                <div className="mt-2 flex flex-wrap gap-2">
                  {(['deb', 'rpm', 'pkg.tar.zst', 'tar.gz'] as const).map((fmt) => {
                    const active = linuxFormat === fmt;
                    return (
                      <button
                        key={fmt}
                        type="button"
                        aria-pressed={active}
                        onClick={() => setLinuxFormat(fmt)}
                        className={`rounded-xl border px-3.5 py-1.5 font-mono text-[12.5px] font-semibold transition ${
                          active
                            ? 'border-[#0b6b7d] bg-[#0b6b7d] text-white dark:border-[#6ecfdd] dark:bg-[#10788a]'
                            : 'border-[#e5e3dd] bg-white text-[#343a43] hover:border-[#0b6b7d]/40 dark:border-[#383d45] dark:bg-[#191b1f] dark:text-[#d6d9de]'
                        }`}
                      >
                        .{fmt}
                      </button>
                    );
                  })}
                </div>
              </div>
            )}

            {/* Primary Asset Filename + Unsigned Notice */}
            {primaryAsset && (
              <div className="mt-5 rounded-2xl border border-[#e5e3dd] bg-[#f7f6f3] px-4 py-3 dark:border-[#2c3037] dark:bg-[#0c0d0f]">
                <div className="flex flex-wrap items-center justify-between gap-2">
                  <span className="font-mono text-[13px] font-medium break-all text-[#15181d] dark:text-white">
                    {primaryAsset.name}
                  </span>
                  <span className="text-[12.5px] text-[#5d636d] tabular-nums dark:text-[#969ba5]">
                    {formatHintText(primaryAsset.format)}
                    {primaryAsset.size_bytes > 0 ? ` · ${formatBytes(primaryAsset.size_bytes)}` : ''}
                  </span>
                </div>
              </div>
            )}

            {unsignedNoticeText && (
              <p className="mt-3 rounded-2xl border border-amber-300/80 bg-[#fff8e8] px-4 py-2.5 text-[13px] leading-relaxed text-[#6b4200] dark:border-amber-800/70 dark:bg-[#261e10] dark:text-[#ffd996]">
                {unsignedNoticeText}
              </p>
            )}
          </div>

          {/* Primary Download CTA Column */}
          <div className="flex w-full shrink-0 flex-col gap-3 lg:w-[290px]">
            <a
              href={primaryHref}
              className="inline-flex min-h-[54px] w-full items-center justify-center gap-2.5 rounded-full bg-[#0b6b7d] px-6 text-[15.5px] font-semibold text-white shadow-[0_14px_28px_-14px_rgba(11,107,125,0.65)] transition hover:-translate-y-0.5 hover:bg-[#085564] dark:bg-[#10788a] dark:hover:bg-[#13889c]"
            >
              <DownloadMinimalisticIcon size={19} />
              <span>
                {copy.primaryDownloadBtn}{' '}
                {primaryAsset ? `.${primaryAsset.format}` : ''}
              </span>
            </a>

            {otherFormatsForCurrent.length > 0 && (
              <div className="flex flex-wrap gap-2">
                {otherFormatsForCurrent.map((alt) => (
                  <a
                    key={alt.name}
                    href={safeDownloadHref(alt, manifest)}
                    className="inline-flex flex-1 items-center justify-center rounded-full border border-[#d6d3cb] bg-white px-3.5 py-2 font-mono text-[12px] font-semibold whitespace-nowrap text-[#343a43] transition hover:border-[#0b6b7d]/50 hover:text-[#15181d] dark:border-[#383d45] dark:bg-[#191b1f] dark:text-[#d6d9de] dark:hover:border-[#6ecfdd]/60 dark:hover:text-white"
                  >
                    .{alt.format}
                  </a>
                ))}
              </div>
            )}

            <div className="flex flex-wrap items-center justify-center gap-x-4 gap-y-1 pt-1 text-[13px] font-medium text-[#4d535d] dark:text-[#b3b8c0]">
              <a
                href={checksumsHref}
                className="inline-flex items-center gap-1 transition hover:text-[#0b6b7d] dark:hover:text-[#6ecfdd]"
              >
                <span>{copy.checksumsLink}</span>
                <ArrowRightUpIcon size={12} />
              </a>
              <a
                href={safeReleasePageHref}
                target="_blank"
                rel="noreferrer"
                className="inline-flex items-center gap-1 transition hover:text-[#0b6b7d] dark:hover:text-[#6ecfdd]"
              >
                <span>{copy.allReleasesLink}</span>
                <ArrowRightUpIcon size={12} />
              </a>
            </div>
          </div>
        </div>
      </section>

      {/* "Let your AI install it" Card */}
      <section className="ceramic-tray rounded-[28px] p-6 sm:p-8">
        <div className="flex flex-col gap-5 lg:flex-row lg:items-center lg:justify-between">
          <div className="max-w-2xl">
            <span className="inline-flex items-center gap-1.5 rounded-full bg-[#e4f1f3] px-3 py-1 text-[11.5px] font-semibold text-[#0b6b7d] dark:bg-[#22252a] dark:text-[#6ecfdd]">
              <ShieldCheckIcon size={14} />
              <span>{copy.agentCard.badge}</span>
            </span>
            <h2 className="mt-3 text-[21px] font-semibold tracking-[-0.025em] text-[#15181d] sm:text-[23px] dark:text-white">
              {copy.agentCard.title}
            </h2>
            <p className="mt-2 text-[14.5px] leading-[1.68] text-[#474d57] dark:text-[#b3b8c0]">
              {copy.agentCard.body}
            </p>
          </div>

          <div className="flex shrink-0 flex-wrap gap-2.5">
            <button
              type="button"
              onClick={handlePromptCopy}
              className="inline-flex items-center gap-2 rounded-full bg-[#15181d] px-5 py-2.5 text-[13.5px] font-semibold text-white transition hover:bg-[#28303d] dark:bg-white dark:text-[#101113] dark:hover:bg-[#f2f3f5]"
            >
              {copiedPrompt ? <CopyCheckIcon size={16} /> : <CopyIcon size={16} />}
              <span>
                {copiedPrompt ? copy.agentCard.copiedPromptBtn : copy.agentCard.copyPromptBtn}
              </span>
            </button>
            <a
              href="/install.md"
              className="inline-flex items-center gap-1.5 rounded-full border border-[#d6d3cb] bg-white px-5 py-2.5 text-[13.5px] font-semibold text-[#15181d] transition hover:border-[#0b6b7d]/50 dark:border-[#383d45] dark:bg-[#191b1f] dark:text-white dark:hover:border-[#6ecfdd]/60"
            >
              <span>{copy.agentCard.viewPlaybookBtn}</span>
              <ArrowRightUpIcon size={13} />
            </a>
          </div>
        </div>

        <pre className="mt-5 overflow-x-auto rounded-2xl border border-[#e5e3dd] bg-white px-4 py-3.5 font-mono text-[12.5px] leading-relaxed whitespace-pre-wrap text-[#343a43] dark:border-[#2c3037] dark:bg-[#141619] dark:text-[#d6d9de]">
          <code>{copy.agentCard.promptText}</code>
        </pre>

        {showPromptFallback && (
          <div className="mt-3">
            <label className="block text-[12px] font-medium text-[#5d636d] dark:text-[#969ba5]">
              {copy.agentCard.fallbackLabel}
            </label>
            <input
              ref={promptInputRef}
              type="text"
              readOnly
              value={copy.agentCard.promptText}
              onFocus={(e) => e.currentTarget.select()}
              className="mt-1 w-full rounded-xl border border-[#d6d3cb] bg-white px-3.5 py-2 font-mono text-[12px] text-[#15181d] dark:border-[#383d45] dark:bg-[#141619] dark:text-white"
            />
          </div>
        )}
      </section>

      {/* All-Platforms Matrix Table */}
      <section id="all-platforms" className="scroll-mt-24">
        <div className="flex flex-col gap-4 sm:flex-row sm:items-end sm:justify-between">
          <div>
            <h2 className="text-[24px] font-semibold tracking-[-0.025em] text-[#15181d] sm:text-[28px] dark:text-white">
              {copy.matrix.title}
            </h2>
            <p className="mt-1.5 text-[15px] text-[#474d57] dark:text-[#b3b8c0]">
              {copy.matrix.subtitle}
            </p>
          </div>

          <div className="inline-flex flex-wrap gap-1.5 rounded-2xl bg-[#f2f1ed] p-1 dark:bg-[#0c0d0f]">
            {(['all', 'darwin', 'windows', 'linux'] as const).map((key) => {
              const active = matrixFilter === key;
              return (
                <button
                  key={key}
                  type="button"
                  aria-pressed={active}
                  onClick={() => setMatrixFilter(key)}
                  className={`rounded-xl px-3 py-1.5 text-[12.5px] font-semibold transition ${
                    active
                      ? 'bg-white text-[#15181d] shadow-sm dark:bg-[#22252a] dark:text-white'
                      : 'text-[#5d636d] hover:text-[#15181d] dark:text-[#969ba5] dark:hover:text-white'
                  }`}
                >
                  {key === 'all' ? copy.matrix.filterAll : copy.osLabels[key]}
                </button>
              );
            })}
          </div>
        </div>

        <div className="ceramic-card mt-5 overflow-x-auto rounded-[24px]">
          <table className="w-full min-w-[820px] border-collapse text-left text-[13.5px]">
            <thead>
              <tr className="border-b border-[#e5e3dd] bg-[#f2f1ed] dark:border-[#2c3037] dark:bg-[#0c0d0f]">
                <th className="px-4 py-3.5 font-semibold text-[#15181d] dark:text-white">
                  {copy.matrix.colFile}
                </th>
                <th className="px-3 py-3.5 font-semibold text-[#474d57] dark:text-[#b3b8c0]">
                  {copy.matrix.colArch}
                </th>
                <th className="px-3 py-3.5 font-semibold text-[#474d57] dark:text-[#b3b8c0]">
                  {copy.matrix.colFormat}
                </th>
                <th className="px-3 py-3.5 font-semibold text-[#474d57] dark:text-[#b3b8c0]">
                  {copy.matrix.colSize}
                </th>
                <th className="px-3 py-3.5 font-semibold text-[#474d57] dark:text-[#b3b8c0]">
                  {copy.matrix.colSignature}
                </th>
                <th className="px-3 py-3.5 font-semibold text-[#474d57] dark:text-[#b3b8c0]">
                  {copy.matrix.colSha256}
                </th>
                <th className="px-4 py-3.5 text-right font-semibold text-[#15181d] dark:text-white">
                  {copy.matrix.colAction}
                </th>
              </tr>
            </thead>
            <tbody className="divide-y divide-[#e5e3dd]/70 dark:divide-[#2c3037]">
              {filteredAssets.map((asset) => {
                const isCopied = copiedShaName === asset.name;
                return (
                  <tr
                    key={asset.name}
                    className="transition hover:bg-[#f7f6f3]/75 dark:hover:bg-[#22252a]/50"
                  >
                    <td className="px-4 py-3">
                      <div className="font-mono text-[12.5px] font-medium text-[#15181d] dark:text-white">
                        {asset.name}
                      </div>
                      <div className="mt-0.5 text-[11.5px] text-[#5d636d] dark:text-[#969ba5]">
                        {copy.osLabels[asset.os]} · {formatHintText(asset.format)}
                      </div>
                    </td>
                    <td className="px-3 py-3 font-mono text-[12px] whitespace-nowrap text-[#474d57] dark:text-[#b3b8c0]">
                      {copy.archLabels[asset.arch]}
                    </td>
                    <td className="px-3 py-3 font-mono text-[12px] whitespace-nowrap text-[#474d57] dark:text-[#b3b8c0]">
                      {asset.format}
                    </td>
                    <td className="px-3 py-3 text-[12.5px] whitespace-nowrap text-[#5d636d] tabular-nums dark:text-[#969ba5]">
                      {asset.size_bytes > 0 ? formatBytes(asset.size_bytes) : copy.matrix.sizePending}
                    </td>
                    <td className="px-3 py-3">
                      <SignaturePill asset={asset} copy={copy} />
                    </td>
                    <td className="px-3 py-3 whitespace-nowrap">
                      {asset.sha256 ? (
                        <div className="inline-flex items-center gap-1.5">
                          <code className="font-mono text-[12px] text-[#343a43] dark:text-[#d6d9de]">
                            {asset.sha256.slice(0, 12)}…
                          </code>
                          <button
                            type="button"
                            onClick={() => handleShaCopy(asset)}
                            className="inline-flex items-center gap-1 rounded-full border border-[#e5e3dd] bg-white px-2 py-0.5 text-[11px] font-semibold text-[#474d57] transition hover:border-[#0b6b7d]/50 hover:text-[#15181d] dark:border-[#383d45] dark:bg-[#191b1f] dark:text-[#b3b8c0] dark:hover:text-white"
                          >
                            {isCopied ? <CopyCheckIcon size={12} /> : <CopyIcon size={12} />}
                            <span>{isCopied ? copy.matrix.copiedShaBtn : copy.matrix.copyShaBtn}</span>
                          </button>
                        </div>
                      ) : (
                        <span className="text-[12px] text-[#5d636d] dark:text-[#969ba5]">
                          {copy.matrix.shaPending}
                        </span>
                      )}
                    </td>
                    <td className="px-4 py-3 text-right whitespace-nowrap">
                      <a
                        href={safeDownloadHref(asset, manifest)}
                        className="inline-flex items-center gap-1.5 rounded-full bg-[#15181d] px-3.5 py-1.5 text-[12.5px] font-semibold text-white transition hover:bg-[#0b6b7d] dark:bg-white dark:text-[#101113] dark:hover:bg-[#6ecfdd]"
                      >
                        <DownloadMinimalisticIcon size={13} />
                        <span>{copy.matrix.downloadBtn}</span>
                      </a>
                    </td>
                  </tr>
                );
              })}
            </tbody>
          </table>
        </div>
      </section>

      {/* Checksum Verification Snippet */}
      <section className="ceramic-card rounded-[28px] p-6 sm:p-8">
        <div className="flex flex-col gap-4 sm:flex-row sm:items-center sm:justify-between">
          <div>
            <h2 className="text-[20px] font-semibold tracking-[-0.025em] text-[#15181d] sm:text-[22px] dark:text-white">
              {copy.verify.title}
            </h2>
            <p className="mt-1 text-[14px] text-[#474d57] dark:text-[#b3b8c0]">
              {copy.verify.subtitle}
            </p>
          </div>
          <div className="inline-flex gap-1.5 rounded-2xl bg-[#f2f1ed] p-1 dark:bg-[#0c0d0f]">
            <button
              type="button"
              aria-pressed={verifyTab === 'unix'}
              onClick={() => setVerifyTab('unix')}
              className={`rounded-xl px-3.5 py-1.5 text-[12.5px] font-semibold transition ${
                verifyTab === 'unix'
                  ? 'bg-white text-[#15181d] shadow-sm dark:bg-[#22252a] dark:text-white'
                  : 'text-[#5d636d] dark:text-[#969ba5]'
              }`}
            >
              {copy.verify.unixTab}
            </button>
            <button
              type="button"
              aria-pressed={verifyTab === 'windows'}
              onClick={() => setVerifyTab('windows')}
              className={`rounded-xl px-3.5 py-1.5 text-[12.5px] font-semibold transition ${
                verifyTab === 'windows'
                  ? 'bg-white text-[#15181d] shadow-sm dark:bg-[#22252a] dark:text-white'
                  : 'text-[#5d636d] dark:text-[#969ba5]'
              }`}
            >
              {copy.verify.windowsTab}
            </button>
          </div>
        </div>

        <div className="relative mt-4">
          <pre className="overflow-x-auto rounded-2xl border border-[#e5e3dd] bg-[#f7f6f3] px-4 py-4 pr-28 font-mono text-[12.5px] leading-relaxed text-[#15181d] dark:border-[#2c3037] dark:bg-[#0c0d0f] dark:text-[#d6d9de]">
            <code>{activeVerifyCmd}</code>
          </pre>
          <button
            type="button"
            onClick={handleVerifyCopy}
            className="absolute top-3 right-3 inline-flex items-center gap-1.5 rounded-full border border-[#d6d3cb] bg-white px-3 py-1.5 text-[12px] font-semibold text-[#15181d] transition hover:border-[#0b6b7d]/50 dark:border-[#383d45] dark:bg-[#191b1f] dark:text-white"
          >
            {copiedVerifyCmd ? <CopyCheckIcon size={13} /> : <CopyIcon size={13} />}
            <span>{copiedVerifyCmd ? copy.verify.copiedBtn : copy.verify.copyBtn}</span>
          </button>
        </div>
      </section>
    </div>
  );
}
