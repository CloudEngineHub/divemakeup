'use client';

import type { ReactNode } from 'react';
import { SiteHeader } from '@/components/layout/site-header';
import { SiteFooter } from '@/components/layout/site-footer';
import type { SiteLocale } from '@/lib/site-locales';
import { getDefaultLocaleHref } from '@/lib/site-nav-i18n';

interface ComplianceShellProps {
  locale: SiteLocale;
  activePage: 'privacy' | 'support' | 'skills';
  localeHrefBuilder?: (code: SiteLocale) => string;
  localeHrefs?: Partial<Record<SiteLocale, string>>;
  children: ReactNode;
}

export function ComplianceShell({
  locale,
  activePage,
  localeHrefBuilder,
  localeHrefs,
  children,
}: ComplianceShellProps) {
  const resolvedLocaleHrefBuilder =
    localeHrefBuilder ??
    (localeHrefs
      ? (code: SiteLocale) => localeHrefs[code] ?? getDefaultLocaleHref(code, activePage)
      : undefined);

  return (
    <div className="flex min-h-screen flex-col bg-[#e6f5f7] text-[#063a50] selection:bg-[#075a70]/18 selection:text-[#063a50] dark:bg-[#063a50] dark:text-[#ffffff] dark:selection:bg-[#a4ebef]/30 dark:selection:text-white">
      <SiteHeader
        locale={locale}
        activePage={activePage}
        localeHrefBuilder={resolvedLocaleHrefBuilder}
      />

      <main className="flex-1">{children}</main>

      <SiteFooter
        locale={locale}
        activePage={activePage}
        localeHrefBuilder={resolvedLocaleHrefBuilder}
      />
    </div>
  );
}
