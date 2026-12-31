import { ComplianceShell } from '@/components/compliance/compliance-shell';
import { DownloadPageClient } from './download-page-client';
import { DOWNLOAD_COPY } from '@/lib/download-i18n';
import { DownloadMinimalisticIcon } from '@/components/icons/solar';
import { latestVersion } from '@/lib/shared';
import type { SiteLocale } from '@/lib/site-locales';

export function DownloadPageView({ locale }: { locale: SiteLocale }) {
  const copy = DOWNLOAD_COPY[locale];

  return (
    <ComplianceShell locale={locale} activePage="download">
      <section className="ceramic-hero-surface border-b border-[#e5e3dd] px-5 pt-12 pb-10 sm:px-6 sm:pt-16 sm:pb-12 dark:border-[#2c3037]">
        <div className="mx-auto max-w-[1080px] text-center">
          <div className="flex flex-wrap items-center justify-center gap-2.5">
            <span className="inline-flex items-center gap-1.5 rounded-full bg-[#e4f1f3] px-3 py-1 text-[12px] font-semibold text-[#0b6b7d] dark:bg-[#22252a] dark:text-[#6ecfdd]">
              <DownloadMinimalisticIcon size={14} />
              <span>{copy.badge}</span>
            </span>
            <span className="inline-flex items-center rounded-full border border-[#e5e3dd] bg-white/90 px-3 py-1 font-mono text-[11.5px] font-medium text-[#474d57] tabular-nums dark:border-[#2c3037] dark:bg-[#191b1f]/90 dark:text-[#b3b8c0]">
              Dive Makeup v{latestVersion}
            </span>
          </div>

          <h1 className="mt-5 text-balance text-[clamp(2.25rem,5vw,3.75rem)] leading-[1.08] font-semibold tracking-[-0.035em] text-[#15181d] dark:text-white">
            {copy.heroTitle}
          </h1>

          <p className="mx-auto mt-4 max-w-2xl text-balance text-[16.5px] leading-[1.68] text-[#474d57] dark:text-[#b3b8c0]">
            {copy.heroSubtitle}
          </p>
        </div>
      </section>

      <DownloadPageClient copy={copy} />
    </ComplianceShell>
  );
}
