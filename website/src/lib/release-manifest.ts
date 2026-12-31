import {
  ALLOWED_RELEASE_URL_PREFIX,
  isSafeReleaseAssetUrl,
  latestReleaseUrl,
  latestVersion,
  releasesUrl,
} from './shared';

export type ReleaseAssetOS = 'darwin' | 'windows' | 'linux' | 'checksum';
export type ReleaseAssetArch = 'arm64' | 'amd64' | 'all';

export interface ReleaseAsset {
  name: string;
  os: ReleaseAssetOS;
  arch: ReleaseAssetArch;
  format: string;
  url: string;
  sha256: string;
  size_bytes: number;
  artifact_signed: boolean;
  payload_signed: boolean;
  notarized: boolean;
  primary: boolean;
}

export interface ReleaseManifest {
  schema_version: 1;
  version: string;
  tag: string;
  published_at: string;
  release_url: string;
  checksums_url: string;
  assets: ReleaseAsset[];
}

const VALID_OS = new Set<ReleaseAssetOS>(['darwin', 'windows', 'linux', 'checksum']);
const VALID_ARCH = new Set<ReleaseAssetArch>(['arm64', 'amd64', 'all']);
const SEMVER_RE = /^[0-9]+\.[0-9]+\.[0-9]+(?:-[0-9A-Za-z.]+)?$/;
const SHA256_RE = /^[0-9a-fA-F]{64}$/;
const SAFE_NAME_RE = /^[A-Za-z0-9][A-Za-z0-9._+-]*$/;
const SAFE_RELEASE_PAGE_PATH_RE =
  /^\/web-casa\/divemakeup\/releases\/tag\/v[0-9]+\.[0-9]+\.[0-9]+(?:-[0-9A-Za-z.]+)?$/;

const FORMAT_NORMALIZATION: Record<string, string> = {
  dmg: 'dmg',
  'app-tar-gz': 'app.tar.gz',
  'app.tar.gz': 'app.tar.gz',
  'setup-exe': 'setup.exe',
  'setup.exe': 'setup.exe',
  'portable-zip': 'portable.zip',
  'portable.zip': 'portable.zip',
  msix: 'msix',
  deb: 'deb',
  rpm: 'rpm',
  'arch-pkg': 'pkg.tar.zst',
  'pkg.tar.zst': 'pkg.tar.zst',
  'tar-gz': 'tar.gz',
  'tar.gz': 'tar.gz',
  txt: 'txt',
};

const VALID_FORMATS_BY_OS: Record<ReleaseAssetOS, ReadonlySet<string>> = {
  darwin: new Set(['dmg', 'app.tar.gz']),
  windows: new Set(['setup.exe', 'portable.zip', 'msix']),
  linux: new Set(['deb', 'rpm', 'pkg.tar.zst', 'tar.gz']),
  checksum: new Set(['txt']),
};

function makeBaselineAsset(
  name: string,
  os: ReleaseAssetOS,
  arch: ReleaseAssetArch,
  format: string,
  primary: boolean,
): ReleaseAsset {
  return {
    name,
    os,
    arch,
    format,
    url: `${ALLOWED_RELEASE_URL_PREFIX}${latestVersion}/${name}`,
    sha256: '',
    size_bytes: 0,
    artifact_signed: false,
    payload_signed: false,
    notarized: false,
    primary,
  };
}

export const BASELINE_RELEASE_MANIFEST: ReleaseManifest = {
  schema_version: 1,
  version: latestVersion,
  tag: `v${latestVersion}`,
  published_at: '',
  release_url: latestReleaseUrl,
  checksums_url: `${ALLOWED_RELEASE_URL_PREFIX}${latestVersion}/SHA256SUMS.txt`,
  assets: [
    makeBaselineAsset(`DiveMakeup-${latestVersion}-darwin-arm64.dmg`, 'darwin', 'arm64', 'dmg', true),
    makeBaselineAsset(`DiveMakeup-${latestVersion}-darwin-arm64.app.tar.gz`, 'darwin', 'arm64', 'app.tar.gz', false),
    makeBaselineAsset(`DiveMakeup-${latestVersion}-darwin-amd64.dmg`, 'darwin', 'amd64', 'dmg', true),
    makeBaselineAsset(`DiveMakeup-${latestVersion}-darwin-amd64.app.tar.gz`, 'darwin', 'amd64', 'app.tar.gz', false),
    makeBaselineAsset(`DiveMakeup-${latestVersion}-windows-amd64-setup.exe`, 'windows', 'amd64', 'setup.exe', true),
    makeBaselineAsset(`DiveMakeup-${latestVersion}-windows-amd64-portable.zip`, 'windows', 'amd64', 'portable.zip', false),
    makeBaselineAsset(`DiveMakeup-${latestVersion}-windows-amd64-unsigned.msix`, 'windows', 'amd64', 'msix', false),
    makeBaselineAsset(`DiveMakeup-${latestVersion}-windows-arm64-setup.exe`, 'windows', 'arm64', 'setup.exe', true),
    makeBaselineAsset(`DiveMakeup-${latestVersion}-windows-arm64-portable.zip`, 'windows', 'arm64', 'portable.zip', false),
    makeBaselineAsset(`DiveMakeup-${latestVersion}-windows-arm64-unsigned.msix`, 'windows', 'arm64', 'msix', false),
    makeBaselineAsset(`DiveMakeup-${latestVersion}-linux-amd64-preview.deb`, 'linux', 'amd64', 'deb', true),
    makeBaselineAsset(`DiveMakeup-${latestVersion}-linux-amd64-preview.rpm`, 'linux', 'amd64', 'rpm', false),
    makeBaselineAsset(`DiveMakeup-${latestVersion}-linux-amd64-preview.pkg.tar.zst`, 'linux', 'amd64', 'pkg.tar.zst', false),
    makeBaselineAsset(`DiveMakeup-${latestVersion}-linux-amd64-preview.tar.gz`, 'linux', 'amd64', 'tar.gz', false),
    makeBaselineAsset(`DiveMakeup-${latestVersion}-linux-arm64-preview.deb`, 'linux', 'arm64', 'deb', true),
    makeBaselineAsset(`DiveMakeup-${latestVersion}-linux-arm64-preview.rpm`, 'linux', 'arm64', 'rpm', false),
    makeBaselineAsset(`DiveMakeup-${latestVersion}-linux-arm64-preview.pkg.tar.zst`, 'linux', 'arm64', 'pkg.tar.zst', false),
    makeBaselineAsset(`DiveMakeup-${latestVersion}-linux-arm64-preview.tar.gz`, 'linux', 'arm64', 'tar.gz', false),
    makeBaselineAsset('SHA256SUMS.txt', 'checksum', 'all', 'txt', false),
  ],
};

export function isSafeReleasePageUrl(raw: string): boolean {
  if (typeof raw !== 'string' || raw.length === 0) return false;
  if (raw === releasesUrl) return true;
  if (/[\s\x00-\x1f\x7f\\]/.test(raw)) return false;
  if (raw.includes('..') || /%2e|%2f|%5c/i.test(raw)) return false;

  let parsed: URL;
  try {
    parsed = new URL(raw);
  } catch {
    return false;
  }

  if (parsed.protocol !== 'https:') return false;
  if (parsed.hostname !== 'github.com') return false;
  if (parsed.username !== '' || parsed.password !== '') return false;
  if (parsed.port !== '') return false;
  if (parsed.search !== '' || parsed.hash !== '') return false;
  if (!SAFE_RELEASE_PAGE_PATH_RE.test(parsed.pathname)) return false;
  if (parsed.pathname.includes('..')) return false;

  return parsed.toString() === raw;
}

export function pickRecommendedAsset(
  manifest: ReleaseManifest,
  os: 'darwin' | 'windows' | 'linux',
  arch: 'arm64' | 'amd64',
  linuxFormat: 'deb' | 'rpm' | 'pkg.tar.zst' | 'tar.gz' = 'deb',
): ReleaseAsset | null {
  const candidates = manifest.assets.filter((a) => a.os === os && a.arch === arch);
  if (candidates.length === 0) return null;
  if (os === 'linux') {
    return (
      candidates.find((a) => a.format === linuxFormat) ??
      candidates.find((a) => a.primary) ??
      candidates[0]
    );
  }

  const preferredFormat = os === 'windows' ? 'setup.exe' : 'dmg';
  const score = (a: ReleaseAsset): number =>
    (a.primary ? 8 : 0) +
    (a.format === preferredFormat ? 4 : 0) +
    (a.notarized ? 2 : 0) +
    (a.artifact_signed ? 1 : 0);

  return [...candidates].sort((a, b) => score(b) - score(a))[0];
}

export function validateReleaseManifest(input: unknown): ReleaseManifest | null {
  if (!input || typeof input !== 'object') return null;
  const obj = input as Record<string, unknown>;
  if (obj.schema_version !== 1) return null;
  if (typeof obj.version !== 'string' || !SEMVER_RE.test(obj.version) || obj.version.includes('..')) {
    return null;
  }
  const expectedTag = `v${obj.version}`;
  if (obj.tag !== expectedTag) return null;
  const publishedAt = typeof obj.published_at === 'string' ? obj.published_at : '';
  const releaseUrl =
    typeof obj.release_url === 'string' && isSafeReleasePageUrl(obj.release_url)
      ? obj.release_url
      : `${releasesUrl}/tag/${expectedTag}`;
  const checksumsUrl =
    typeof obj.checksums_url === 'string' &&
    (obj.checksums_url === '' ||
      (isSafeReleaseAssetUrl(obj.checksums_url) &&
        obj.checksums_url === `${ALLOWED_RELEASE_URL_PREFIX}${obj.version}/SHA256SUMS.txt`))
      ? obj.checksums_url
      : '';

  if (!Array.isArray(obj.assets) || obj.assets.length === 0) return null;

  const validAssets: ReleaseAsset[] = [];
  for (const rawAsset of obj.assets) {
    if (!rawAsset || typeof rawAsset !== 'object') continue;
    const a = rawAsset as Record<string, unknown>;
    if (typeof a.name !== 'string' || !SAFE_NAME_RE.test(a.name) || a.name.includes('..')) continue;
    if (typeof a.os !== 'string' || !VALID_OS.has(a.os as ReleaseAssetOS)) continue;
    if (typeof a.arch !== 'string' || !VALID_ARCH.has(a.arch as ReleaseAssetArch)) continue;
    if (typeof a.format !== 'string') continue;
    const normalizedFormat = FORMAT_NORMALIZATION[a.format.trim()];
    if (!normalizedFormat || !VALID_FORMATS_BY_OS[a.os as ReleaseAssetOS].has(normalizedFormat)) {
      continue;
    }
    const expectedAssetUrl = `${ALLOWED_RELEASE_URL_PREFIX}${obj.version}/${a.name}`;
    if (typeof a.url !== 'string' || !isSafeReleaseAssetUrl(a.url) || a.url !== expectedAssetUrl) {
      continue;
    }

    const sha256 =
      typeof a.sha256 === 'string' && SHA256_RE.test(a.sha256)
        ? a.sha256.toLowerCase()
        : '';
    const sizeBytes =
      typeof a.size_bytes === 'number' && Number.isFinite(a.size_bytes) && a.size_bytes >= 0
        ? Math.floor(a.size_bytes)
        : 0;

    validAssets.push({
      name: a.name,
      os: a.os as ReleaseAssetOS,
      arch: a.arch as ReleaseAssetArch,
      format: normalizedFormat,
      url: a.url,
      sha256,
      size_bytes: sizeBytes,
      artifact_signed: a.artifact_signed === true,
      payload_signed: a.payload_signed === true,
      notarized: a.notarized === true,
      primary: a.primary === true,
    });
  }

  if (validAssets.length === 0) return null;

  return {
    schema_version: 1,
    version: obj.version,
    tag: expectedTag,
    published_at: publishedAt,
    release_url: releaseUrl,
    checksums_url: checksumsUrl,
    assets: validAssets,
  };
}
