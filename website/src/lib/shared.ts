import type { Locale } from './i18n';

export const appName = 'Dive Makeup';
export const siteDomain = 'dive.makeup';
export const siteUrl = 'https://dive.makeup';
export const latestVersion = '0.12.0';
export const policyLastUpdated = '2026-12-27';
export const msStoreProductId = '9NDRJ6LKX5BK';
export const supportEmail = 'support@dive.makeup';
export const securityEmail = 'security@dive.makeup';
export const docsRoute = '/docs';
export const docsImageRoute = '/og/docs';

export const gitConfig = {
  user: 'web-casa',
  repo: 'divemakeup',
  branch: 'main',
};

export const repoUrl = `https://github.com/${gitConfig.user}/${gitConfig.repo}`;
export const releasesUrl = `${repoUrl}/releases`;
export const latestReleaseUrl = `${repoUrl}/releases/tag/v${latestVersion}`;
export const ALLOWED_RELEASE_URL_PREFIX = `${repoUrl}/releases/download/v`;

const SAFE_RELEASE_PATH_RE =
  /^\/web-casa\/divemakeup\/releases\/download\/v[0-9]+\.[0-9]+\.[0-9]+(?:-[0-9A-Za-z.]+)?\/[A-Za-z0-9][A-Za-z0-9._+-]*$/;

export function isSafeReleaseAssetUrl(raw: string): boolean {
  if (typeof raw !== 'string' || raw.length === 0) return false;
  if (/[\s\x00-\x1f\x7f\\]/.test(raw)) return false;
  if (!raw.startsWith(ALLOWED_RELEASE_URL_PREFIX)) return false;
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
  if (!SAFE_RELEASE_PATH_RE.test(parsed.pathname)) return false;
  if (parsed.pathname.includes('..')) return false;

  return parsed.toString() === raw;
}
export const issuesUrl = `${repoUrl}/issues`;
export const discussionsUrl = `${repoUrl}/discussions`;
export const securityAdvisoryUrl = `${repoUrl}/security/advisories/new`;

export function getLocalizedPath(locale: Locale | string, path: string): string {
  const normalized = path.startsWith('/') ? path : `/${path}`;
  if (locale === 'zh') {
    return normalized === '/' ? '/zh' : `/zh${normalized}`;
  }
  return normalized;
}

export function getPageImageUrl(page: { slugs: string[]; locale?: string }) {
  const locale = page.locale ?? 'en';
  const segments = [...page.slugs, 'image.png'];
  const encoded = segments.map((s) => encodeURIComponent(s)).join('/');

  return {
    locale,
    segments,
    url: `${docsImageRoute}/${locale}/${encoded}`,
  };
}
