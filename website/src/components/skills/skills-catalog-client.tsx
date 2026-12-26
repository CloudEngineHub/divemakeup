'use client';

import { useMemo, useState } from 'react';
import Link from 'next/link';
import {
  ArrowRightIcon,
  CloseCircleIcon,
  MagnifierIcon,
} from '@/components/icons/solar';
import type {
  SkillCategory,
  SkillSourceKind,
} from '@/lib/skills-i18n-types';
import type { LocalizedSkillCardItem } from '@/lib/skills-registry';

const OS_ORDER = ['darwin', 'windows', 'linux'] as const;

const OS_LABELS: Record<string, string> = {
  darwin: 'macOS',
  windows: 'Windows',
  linux: 'Linux',
};

const OS_FILTERS = ['all', 'darwin', 'windows', 'linux'] as const;
type OsFilter = (typeof OS_FILTERS)[number];

const CATEGORY_FILTERS: readonly ('all' | SkillCategory)[] = [
  'all',
  'design-media',
  'dev-ops',
  'productivity',
] as const;
type CategoryFilter = (typeof CATEGORY_FILTERS)[number];

const SOURCE_FILTERS: readonly ('all' | SkillSourceKind)[] = [
  'all',
  'starter',
  'catalog',
] as const;
type SourceFilter = (typeof SOURCE_FILTERS)[number];

export interface SkillsCatalogClientLabels {
  searchPlaceholder: string;
  allOsLabel: string;
  clearSearchLabel: string;
  allCategoriesLabel: string;
  categoryLabels: Record<SkillCategory, string>;
  sourceAllLabel: string;
  sourceStarterLabel: string;
  sourceCatalogLabel: string;
  sourceStarterBadge: string;
  sourceCatalogBadge: string;
  emptyTitle: string;
  emptyBody: string;
  resetLabel: string;
  viewDetailsLabel: string;
  stepsTemplate: string;
  showingTemplate: string;
}

interface SkillsCatalogClientProps {
  skills: LocalizedSkillCardItem[];
  labels: SkillsCatalogClientLabels;
}

function formatOsList(osList: string[]): string {
  const sorted = [...osList].sort((a, b) => {
    const ia = OS_ORDER.indexOf(a as (typeof OS_ORDER)[number]);
    const ib = OS_ORDER.indexOf(b as (typeof OS_ORDER)[number]);
    return (ia === -1 ? 99 : ia) - (ib === -1 ? 99 : ib);
  });
  return sorted.map((code) => OS_LABELS[code] ?? code).join(' · ');
}

export function SkillsCatalogClient({ skills, labels }: SkillsCatalogClientProps) {
  const [query, setQuery] = useState('');
  const [osFilter, setOsFilter] = useState<OsFilter>('all');
  const [categoryFilter, setCategoryFilter] = useState<CategoryFilter>('all');
  const [sourceFilter, setSourceFilter] = useState<SourceFilter>('all');

  const hasActiveFilter =
    query.trim().length > 0 ||
    osFilter !== 'all' ||
    categoryFilter !== 'all' ||
    sourceFilter !== 'all';

  const resetFilters = () => {
    setQuery('');
    setOsFilter('all');
    setCategoryFilter('all');
    setSourceFilter('all');
  };

  const filtered = useMemo(() => {
    const q = query.trim().toLowerCase();
    return skills.filter((skill) => {
      if (osFilter !== 'all' && !skill.os.includes(osFilter)) {
        return false;
      }
      if (categoryFilter !== 'all' && skill.category !== categoryFilter) {
        return false;
      }
      if (sourceFilter !== 'all' && skill.sourceKind !== sourceFilter) {
        return false;
      }
      if (!q) {
        return true;
      }
      return skill.searchTokens.includes(q);
    });
  }, [skills, query, osFilter, categoryFilter, sourceFilter]);

  const countText = labels.showingTemplate
    .replace('{shown}', String(filtered.length))
    .replace('{total}', String(skills.length));

  const sourceOptionLabel = (code: 'all' | SkillSourceKind) => {
    if (code === 'starter') return labels.sourceStarterLabel;
    if (code === 'catalog') return labels.sourceCatalogLabel;
    return labels.sourceAllLabel;
  };

  return (
    <div>
      {/* Two-tier calm filter bar */}
      <div className="space-y-4">
        {/* Row 1: Pill search + Homepage-style segmented OS tabs */}
        <div className="flex flex-col gap-4 md:flex-row md:items-center md:justify-between">
          <div className="relative w-full md:max-w-md">
            <MagnifierIcon
              size={18}
              className="pointer-events-none absolute top-1/2 left-4 -translate-y-1/2 text-[#5d636d] dark:text-[#969ba5]"
            />
            <input
              type="search"
              value={query}
              onChange={(e) => setQuery(e.target.value)}
              placeholder={labels.searchPlaceholder}
              aria-label={labels.searchPlaceholder}
              className="h-12 w-full rounded-full border border-[#e5e3dd] bg-[#ffffff] pr-10 pl-11 text-[15px] text-[#15181d] placeholder:text-[#5d636d] transition focus:border-[#0b6b7d] focus:bg-[#ffffff] focus:outline-none dark:border-[#2c3037] dark:bg-[#191b1f] dark:text-[#ffffff] dark:placeholder:text-[#969ba5] dark:focus:border-[#6ecfdd] dark:focus:bg-[#22252a]"
            />
            {query && (
              <button
                type="button"
                onClick={() => setQuery('')}
                aria-label={labels.clearSearchLabel}
                className="absolute top-1/2 right-3.5 -translate-y-1/2 text-[#5d636d] transition hover:text-[#15181d] dark:text-[#969ba5] dark:hover:text-[#ffffff]"
              >
                <CloseCircleIcon size={18} />
              </button>
            )}
          </div>

          <div
            className="ceramic-tray inline-flex w-fit max-w-full flex-wrap rounded-full p-1"
            role="group"
            aria-label={labels.allOsLabel}
          >
            {OS_FILTERS.map((code) => {
              const active = osFilter === code;
              const text = code === 'all' ? labels.allOsLabel : (OS_LABELS[code] ?? code);
              return (
                <button
                  key={code}
                  type="button"
                  onClick={() => setOsFilter(code)}
                  aria-pressed={active}
                  className={`rounded-full px-3.5 py-2 text-[14px] font-semibold transition sm:px-4 ${
                    active
                      ? 'bg-[#0b6b7d] text-white shadow-xs dark:bg-[#10788a]'
                      : 'text-[#474d57] hover:text-[#15181d] dark:text-[#b3b8c0] dark:hover:text-[#ffffff]'
                  }`}
                >
                  {text}
                </button>
              );
            })}
          </div>
        </div>

        {/* Row 2: Category pills left + subtle Source toggle right */}
        <div className="flex flex-col gap-3 lg:flex-row lg:items-center lg:justify-between">
          <div
            className="flex flex-wrap items-center gap-2"
            role="group"
            aria-label={labels.allCategoriesLabel}
          >
            {CATEGORY_FILTERS.map((cat) => {
              const active = categoryFilter === cat;
              const text =
                cat === 'all' ? labels.allCategoriesLabel : labels.categoryLabels[cat];
              return (
                <button
                  key={cat}
                  type="button"
                  onClick={() => setCategoryFilter(cat)}
                  aria-pressed={active}
                  className={`rounded-full px-4 py-1.5 text-[14px] font-medium transition ${
                    active
                      ? 'bg-[#15181d] text-[#ffffff] dark:bg-[#ffffff] dark:text-[#101113]'
                      : 'border border-[#e5e3dd] bg-[#ffffff] text-[#474d57] hover:border-[#0b6b7d]/45 hover:bg-[#ffffff] hover:text-[#15181d] dark:border-[#2c3037] dark:bg-[#191b1f] dark:text-[#b3b8c0] dark:hover:border-[#6ecfdd]/60 dark:hover:text-[#ffffff]'
                  }`}
                >
                  {text}
                </button>
              );
            })}
          </div>

          <div
            className="flex flex-wrap items-center gap-1.5"
            role="group"
            aria-label={labels.sourceAllLabel}
          >
            {SOURCE_FILTERS.map((src) => {
              const active = sourceFilter === src;
              return (
                <button
                  key={src}
                  type="button"
                  onClick={() => setSourceFilter(src)}
                  aria-pressed={active}
                  className={`rounded-full px-3.5 py-1.5 text-[14px] font-medium transition ${
                    active
                      ? 'bg-[#15181d] text-[#ffffff] dark:bg-[#ffffff] dark:text-[#101113]'
                      : 'text-[#474d57] hover:bg-[#f2f1ed] hover:text-[#15181d] dark:text-[#b3b8c0] dark:hover:bg-[#191b1f] dark:hover:text-[#ffffff]'
                  }`}
                >
                  {sourceOptionLabel(src)}
                </button>
              );
            })}
          </div>
        </div>
      </div>

      {/* Calm count bar */}
      <div className="mt-6 flex flex-wrap items-center justify-between gap-3 text-[14px] text-[#5d636d] dark:text-[#969ba5]">
        <span className="tabular-nums">{countText}</span>
        {hasActiveFilter && (
          <button
            type="button"
            onClick={resetFilters}
            className="font-semibold text-[#0b6b7d] transition hover:underline dark:text-[#6ecfdd]"
          >
            {labels.resetLabel}
          </button>
        )}
      </div>

      {/* Spacious 2-column editorial card grid */}
      {filtered.length === 0 ? (
        <div className="mt-6 rounded-[28px] border border-dashed border-[#d6d3cb] bg-[#ffffff] px-6 py-16 text-center dark:border-[#383d45] dark:bg-[#191b1f]">
          <p className="text-[18px] font-semibold text-[#15181d] dark:text-[#ffffff]">
            {labels.emptyTitle}
          </p>
          <p className="mt-2 text-[15px] leading-[1.65] text-[#474d57] dark:text-[#b3b8c0]">
            {labels.emptyBody}
          </p>
          <button
            type="button"
            onClick={resetFilters}
            className="mt-6 inline-flex items-center rounded-full bg-[#15181d] px-6 py-2.5 text-[14px] font-semibold text-[#ffffff] transition hover:bg-[#262d3c] dark:bg-[#ffffff] dark:text-[#101113] dark:hover:bg-white"
          >
            {labels.resetLabel}
          </button>
        </div>
      ) : (
        <div className="mt-6 grid gap-6 md:grid-cols-2">
          {filtered.map((skill) => {
            const isStarter = skill.sourceKind === 'starter';
            const sourceText = isStarter ? labels.sourceStarterBadge : labels.sourceCatalogBadge;
            const stepsText =
              skill.stepCount > 0
                ? labels.stepsTemplate.replace('{n}', String(skill.stepCount))
                : '';

            return (
              <Link
                key={`${skill.name}@${skill.version}`}
                href={skill.detailHref}
                className="ceramic-card group flex flex-col justify-between rounded-[28px] p-7 transition duration-200 hover:border-[#0b6b7d]/45 hover:bg-[#ffffff] hover:shadow-[0_20px_50px_-28px_rgba(11,107,125,0.22)] sm:p-8 dark:hover:border-[#6ecfdd]/60 dark:hover:bg-[#22252a]"
              >
                <div>
                  {/* 1. Eyebrow row */}
                  <div className="flex flex-wrap items-baseline justify-between gap-x-3 gap-y-1 text-[13.5px]">
                    <span className="font-semibold text-[#0b6b7d] dark:text-[#6ecfdd]">
                      {skill.appLabel}
                    </span>
                    <span className="shrink-0 font-medium text-[#5d636d] dark:text-[#969ba5]">
                      {formatOsList(skill.os)}
                    </span>
                  </div>

                  {/* 2. Localized human title */}
                  <h3 className="mt-3 text-[20px] leading-[1.3] font-semibold tracking-[-0.02em] text-[#15181d] transition group-hover:text-[#0b6b7d] sm:text-[21px] dark:text-[#ffffff] dark:group-hover:text-[#6ecfdd]">
                    {skill.title}
                  </h3>

                  {/* 3. Localized summary */}
                  <p className="mt-3 text-[15px] leading-[1.7] text-[#474d57] dark:text-[#b3b8c0]">
                    {skill.summary}
                  </p>
                </div>

                {/* 4. Clean 1-line footer */}
                <div className="mt-7 flex flex-wrap items-center justify-between gap-x-4 gap-y-2 border-t border-[#e5e3dd] pt-5 dark:border-[#2c3037]">
                  <span className="inline-flex flex-wrap items-center gap-x-2 gap-y-1 text-[13.5px] font-medium text-[#5d636d] tabular-nums dark:text-[#969ba5]">
                    <span
                      aria-hidden="true"
                      className={`h-2 w-2 shrink-0 rounded-full ${
                        isStarter
                          ? 'bg-emerald-500 dark:bg-emerald-400'
                          : 'bg-[#0b6b7d] dark:bg-[#6ecfdd]'
                      }`}
                    />
                    <span>{sourceText}</span>
                    {stepsText && (
                      <>
                        <span aria-hidden="true" className="text-[#c5c0b6] dark:text-[#3a4354]">
                          ·
                        </span>
                        <span>{stepsText}</span>
                      </>
                    )}
                    <span aria-hidden="true" className="text-[#c5c0b6] dark:text-[#3a4354]">
                      ·
                    </span>
                    <span>v{skill.version}</span>
                  </span>

                  <span className="inline-flex shrink-0 items-center gap-1 text-[14px] font-semibold text-[#15181d] transition group-hover:text-[#0b6b7d] dark:text-[#ffffff] dark:group-hover:text-[#6ecfdd]">
                    <span>{labels.viewDetailsLabel}</span>
                    <ArrowRightIcon
                      size={15}
                      className="transition-transform group-hover:translate-x-0.5"
                    />
                  </span>
                </div>
              </Link>
            );
          })}
        </div>
      )}
    </div>
  );
}
