'use client';

import type { ReactNode } from 'react';
import { SiteHeader } from '@/components/layout/site-header';
import { SiteFooter } from '@/components/layout/site-footer';
import type { SiteLocale } from '@/lib/site-locales';
import { getDefaultLocaleHref } from '@/lib/site-nav-i18n';

interface ComplianceShellProps {
  locale: SiteLocale;
  activePage: 'download' | 'privacy' | 'support' | 'skills';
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
    <div className="flex min-h-screen flex-col bg-[#fafaf8] text-[#15181d] selection:bg-[#0b6b7d]/18 selection:text-[#15181d] dark:bg-[#101113] dark:text-[#ffffff] dark:selection:bg-[#6ecfdd]/30 dark:selection:text-white">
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
