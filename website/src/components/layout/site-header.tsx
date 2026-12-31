'use client';

import { useEffect, useRef, useState } from 'react';
import Link from 'next/link';
import { BrandLogo } from '@/components/brand-logo';
import { SiteThemeToggle } from '@/components/layout/theme-toggle';
import {
  AltArrowDownIcon,
  ArrowRightUpIcon,
  CloseCircleIcon,
  GlobalIcon,
  HamburgerMenuIcon,
} from '@/components/icons/solar';
import { repoUrl } from '@/lib/shared';
import {
  SITE_LOCALES,
  SITE_LOCALE_META,
  type SiteLocale,
} from '@/lib/site-locales';
import {
  SITE_NAV_COPY,
  getDefaultLocaleHref,
  type SiteActivePage,
} from '@/lib/site-nav-i18n';

export type { SiteActivePage };

export interface SiteHeaderProps {
  locale: SiteLocale;
  activePage: SiteActivePage;
  localeHrefBuilder?: (code: SiteLocale) => string;
}

export function SiteHeader({ locale, activePage, localeHrefBuilder }: SiteHeaderProps) {
  const meta = SITE_LOCALE_META[locale];
  const copy = SITE_NAV_COPY[locale];

  const [langMenuOpen, setLangMenuOpen] = useState(false);
  const [mobileOpen, setMobileOpen] = useState(false);
  const langMenuRef = useRef<HTMLDivElement>(null);

  useEffect(() => {
    const onPointerDown = (e: MouseEvent) => {
      if (langMenuRef.current && !langMenuRef.current.contains(e.target as Node)) {
        setLangMenuOpen(false);
      }
    };
    const onKeyDown = (e: KeyboardEvent) => {
      if (e.key === 'Escape') {
        setLangMenuOpen(false);
        setMobileOpen(false);
      }
    };
    document.addEventListener('mousedown', onPointerDown);
    document.addEventListener('keydown', onKeyDown);
    return () => {
      document.removeEventListener('mousedown', onPointerDown);
      document.removeEventListener('keydown', onKeyDown);
    };
  }, []);

  const targetHrefForLocale = (code: SiteLocale) =>
    localeHrefBuilder ? localeHrefBuilder(code) : getDefaultLocaleHref(code, activePage);

  const sectionHref = (hash: string) =>
    activePage === 'home' ? hash : `${meta.href}${hash}`;

  const closeMobile = () => setMobileOpen(false);

  const desktopSectionItems = [
    { key: 'live-demo', label: copy.nav.liveDemo, hash: '#live-demo' },
    { key: 'how', label: copy.nav.howItWorks, hash: '#how' },
    { key: 'compare', label: copy.nav.compare, hash: '#compare' },
  ] as const;

  return (
    <header className="sticky top-0 z-40 border-b border-[#e5e3dd]/85 bg-[#fafaf8]/88 backdrop-blur-xl dark:border-[#2c3037]/90 dark:bg-[#101113]/88">
      <div className="mx-auto flex h-17 max-w-[1160px] items-center justify-between gap-4 px-5 sm:px-6">
        <Link
          href={meta.href}
          onClick={closeMobile}
          className="flex shrink-0 items-center gap-2.5 whitespace-nowrap"
        >
          <BrandLogo className="h-9 w-9 shrink-0 drop-shadow-[0_4px_10px_rgba(11,107,125,0.16)]" />
          <span className="text-[17px] font-semibold tracking-tight text-[#15181d] dark:text-[#ffffff]">
            Dive Makeup
          </span>
        </Link>

        <nav
          aria-label={copy.navigationLabel}
          className="hidden items-center gap-6 text-[14px] font-medium text-[#4d535d] lg:flex dark:text-[#b3b8c0]"
        >
          {desktopSectionItems.map((item) =>
            activePage === 'home' ? (
              <a
                key={item.key}
                href={item.hash}
                className="whitespace-nowrap transition hover:text-[#15181d] dark:hover:text-[#ffffff]"
              >
                {item.label}
              </a>
            ) : (
              <Link
                key={item.key}
                href={sectionHref(item.hash)}
                className="whitespace-nowrap transition hover:text-[#15181d] dark:hover:text-[#ffffff]"
              >
                {item.label}
              </Link>
            ),
          )}
          <Link
            href={meta.downloadHref}
            className={
              activePage === 'download'
                ? 'whitespace-nowrap font-semibold text-[#0b6b7d] dark:text-[#6ecfdd]'
                : 'whitespace-nowrap transition hover:text-[#15181d] dark:hover:text-[#ffffff]'
            }
          >
            {copy.nav.downloads}
          </Link>
          <Link
            href={meta.skillsHref}
            className={
              activePage === 'skills'
                ? 'whitespace-nowrap font-semibold text-[#0b6b7d] dark:text-[#6ecfdd]'
                : 'whitespace-nowrap transition hover:text-[#15181d] dark:hover:text-[#ffffff]'
            }
          >
            {copy.nav.skills}
          </Link>
          <Link
            href={meta.docsHref}
            className="whitespace-nowrap transition hover:text-[#15181d] dark:hover:text-[#ffffff]"
          >
            {copy.nav.docs}
          </Link>
        </nav>

        <div className="flex shrink-0 items-center gap-2 sm:gap-2.5">
          {/* Light Limestone / Dark Obsidian Ceramic Toggle */}
          <SiteThemeToggle
            toDarkLabel={copy.themeToDarkLabel}
            toLightLabel={copy.themeToLightLabel}
          />

          {/* 8-Language Dropdown Switcher */}
          <div ref={langMenuRef} className="relative">
            <button
              type="button"
              onClick={() => setLangMenuOpen((prev) => !prev)}
              aria-expanded={langMenuOpen}
              aria-label={copy.languageLabel}
              className="inline-flex h-9 shrink-0 items-center gap-1.5 whitespace-nowrap rounded-full border border-[#e5e3dd] bg-[#ffffff] px-2.5 text-[13px] font-medium text-[#343a43] shadow-[inset_0_1px_0_rgba(255,255,255,0.92)] transition hover:border-[#0b6b7d]/45 hover:text-[#15181d] sm:px-3 dark:border-[#383d45] dark:bg-[#191b1f] dark:text-[#d6d9de] dark:shadow-[inset_0_1px_0_rgba(255,255,255,0.06)] dark:hover:border-[#6ecfdd]/60 dark:hover:text-white"
            >
              <GlobalIcon size={15} className="text-[#0b6b7d] dark:text-[#6ecfdd]" />
              <span>{meta.shortLabel}</span>
              <AltArrowDownIcon
                size={13}
                className={`text-[#5d636d] transition-transform dark:text-[#969ba5] ${langMenuOpen ? 'rotate-180' : ''}`}
              />
            </button>

            {langMenuOpen && (
              <div className="absolute right-0 mt-2 w-44 overflow-hidden rounded-2xl border border-[#e5e3dd] bg-[#ffffff]/98 p-1.5 shadow-[0_22px_50px_-16px_rgba(21,24,29,0.22)] backdrop-blur-xl dark:border-[#383d45] dark:bg-[#191b1f]/98 dark:shadow-[0_24px_54px_-14px_rgba(0,0,0,0.7)]">
                {SITE_LOCALES.map((code) => {
                  const item = SITE_LOCALE_META[code];
                  const active = code === locale;
                  return (
                    <Link
                      key={code}
                      href={targetHrefForLocale(code)}
                      onClick={() => {
                        setLangMenuOpen(false);
                        setMobileOpen(false);
                      }}
                      className={`flex items-center justify-between rounded-xl px-3 py-2 text-[13px] transition ${
                        active
                          ? 'bg-[#e4f1f3] font-semibold text-[#0b6b7d] dark:bg-[#22252a] dark:text-[#6ecfdd]'
                          : 'text-[#343a43] hover:bg-[#fafaf8] hover:text-[#15181d] dark:text-[#b3b8c0] dark:hover:bg-[#22252a] dark:hover:text-white'
                      }`}
                    >
                      <span>{item.nativeLabel}</span>
                      <span className="font-mono text-[10.5px] opacity-60">{item.shortLabel}</span>
                    </Link>
                  );
                })}
              </div>
            )}
          </div>

          <Link
            href={meta.downloadHref}
            className="hidden h-9 shrink-0 items-center gap-2 whitespace-nowrap rounded-full bg-[#0b6b7d] px-3.5 text-[13px] font-semibold text-white shadow-[0_8px_20px_-8px_rgba(11,107,125,0.55)] transition hover:bg-[#085564] sm:inline-flex sm:px-4 dark:bg-[#10788a] dark:hover:bg-[#13889c]"
          >
            <span>{copy.nav.getApp}</span>
            <span className="hidden h-5 w-5 items-center justify-center rounded-full bg-white/18 sm:flex">
              <ArrowRightUpIcon size={12} />
            </span>
          </Link>

          <button
            type="button"
            onClick={() => {
              setLangMenuOpen(false);
              setMobileOpen((prev) => !prev);
            }}
            aria-expanded={mobileOpen}
            aria-controls="site-mobile-nav"
            aria-label={mobileOpen ? copy.closeMenuLabel : copy.openMenuLabel}
            className="inline-flex h-9 w-9 shrink-0 items-center justify-center rounded-full border border-[#e5e3dd] bg-[#ffffff] text-[#343a43] transition hover:border-[#0b6b7d]/45 hover:text-[#15181d] lg:hidden dark:border-[#383d45] dark:bg-[#191b1f] dark:text-[#d6d9de] dark:hover:text-white"
          >
            {mobileOpen ? <CloseCircleIcon size={19} /> : <HamburgerMenuIcon size={18} />}
          </button>
        </div>
      </div>

      {/* Mobile Navigation Drawer */}
      {mobileOpen && (
        <nav
          id="site-mobile-nav"
          aria-label={copy.navigationLabel}
          className="border-t border-[#e5e3dd] bg-[#ffffff]/98 px-5 pt-4 pb-6 shadow-[0_24px_48px_-24px_rgba(21,24,29,0.2)] backdrop-blur-xl lg:hidden dark:border-[#2c3037] dark:bg-[#101113]/98"
        >
          <div className="flex flex-col">
            {desktopSectionItems.map((item) =>
              activePage === 'home' ? (
                <a
                  key={item.key}
                  href={item.hash}
                  onClick={closeMobile}
                  className="block rounded-xl px-2 py-2.5 text-[15.5px] font-medium text-[#15181d] transition hover:bg-[#fafaf8] dark:text-[#ffffff] dark:hover:bg-[#22252a]"
                >
                  {item.label}
                </a>
              ) : (
                <Link
                  key={item.key}
                  href={sectionHref(item.hash)}
                  onClick={closeMobile}
                  className="block rounded-xl px-2 py-2.5 text-[15.5px] font-medium text-[#15181d] transition hover:bg-[#fafaf8] dark:text-[#ffffff] dark:hover:bg-[#22252a]"
                >
                  {item.label}
                </Link>
              ),
            )}
            <Link
              href={meta.downloadHref}
              onClick={closeMobile}
              className={`block rounded-xl px-2 py-2.5 text-[15.5px] font-medium transition hover:bg-[#fafaf8] dark:hover:bg-[#22252a] ${
                activePage === 'download'
                  ? 'font-semibold text-[#0b6b7d] dark:text-[#6ecfdd]'
                  : 'text-[#15181d] dark:text-[#ffffff]'
              }`}
            >
              {copy.nav.downloads}
            </Link>
            <Link
              href={meta.skillsHref}
              onClick={closeMobile}
              className={`block rounded-xl px-2 py-2.5 text-[15.5px] font-medium transition hover:bg-[#fafaf8] dark:hover:bg-[#22252a] ${
                activePage === 'skills'
                  ? 'font-semibold text-[#0b6b7d] dark:text-[#6ecfdd]'
                  : 'text-[#15181d] dark:text-[#ffffff]'
              }`}
            >
              {copy.nav.skills}
            </Link>
            <Link
              href={meta.docsHref}
              onClick={closeMobile}
              className="block rounded-xl px-2 py-2.5 text-[15.5px] font-medium text-[#15181d] transition hover:bg-[#fafaf8] dark:text-[#ffffff] dark:hover:bg-[#22252a]"
            >
              {copy.nav.docs}
            </Link>
          </div>

          <div className="my-3 border-t border-[#e5e3dd] dark:border-[#2c3037]" />

          <div className="flex flex-col gap-0.5 text-[14px] text-[#4d535d] dark:text-[#b3b8c0]">
            <Link
              href={meta.privacyHref}
              onClick={closeMobile}
              className={`block rounded-xl px-2 py-2 transition hover:bg-[#fafaf8] hover:text-[#15181d] dark:hover:bg-[#22252a] dark:hover:text-white ${
                activePage === 'privacy' ? 'font-semibold text-[#0b6b7d] dark:text-[#6ecfdd]' : ''
              }`}
            >
              {copy.footer.privacy}
            </Link>
            <Link
              href={meta.supportHref}
              onClick={closeMobile}
              className={`block rounded-xl px-2 py-2 transition hover:bg-[#fafaf8] hover:text-[#15181d] dark:hover:bg-[#22252a] dark:hover:text-white ${
                activePage === 'support' ? 'font-semibold text-[#0b6b7d] dark:text-[#6ecfdd]' : ''
              }`}
            >
              {copy.footer.support}
            </Link>
            <a
              href={repoUrl}
              target="_blank"
              rel="noreferrer"
              onClick={closeMobile}
              className="block rounded-xl px-2 py-2 transition hover:bg-[#fafaf8] hover:text-[#15181d] dark:hover:bg-[#22252a] dark:hover:text-white"
            >
              GitHub
            </a>
          </div>

          <Link
            href={meta.downloadHref}
            onClick={closeMobile}
            className="mt-4 inline-flex h-11 w-full items-center justify-center gap-2 rounded-full bg-[#0b6b7d] px-4 text-[14px] font-semibold text-white transition hover:bg-[#085564] sm:hidden"
          >
            <span>{copy.nav.getApp}</span>
            <ArrowRightUpIcon size={14} />
          </Link>
        </nav>
      )}
    </header>
  );
}
