import Link from 'next/link';
import { ComplianceShell } from '@/components/compliance/compliance-shell';
import { SkillsCatalogClient } from './skills-catalog-client';
import { SkillsVerifyAccordion } from './skills-verify-accordion';
import { ArrowRightUpIcon, CodeFileIcon } from '@/components/icons/solar';
import { latestReleaseUrl, repoUrl } from '@/lib/shared';
import {
  REGISTRY_KEY_ID,
  REGISTRY_PUBLIC_KEY_HEX,
  SKILLS_UI_COPY,
  getLocalizedSkillCardItems,
  loadSkillsCatalog,
} from '@/lib/skills-registry';
import { SITE_LOCALE_META, type SiteLocale } from '@/lib/site-locales';

export function SkillsPageView({ locale }: { locale: SiteLocale }) {
  const copy = SKILLS_UI_COPY[locale];
  const meta = SITE_LOCALE_META[locale];
  const { release } = loadSkillsCatalog();
  const cards = getLocalizedSkillCardItems(locale);

  const total = cards.length;
  const starterCount = cards.filter((item) => item.sourceKind === 'starter').length;
  const catalogCount = total - starterCount;

  const authoringDocsHref = `${meta.docsHref}/guides/m1-read-only-tutor`;
  const catalogGithubUrl = `${repoUrl}/tree/main/catalog/skills`;

  return (
    <ComplianceShell locale={locale} activePage="skills">
      {/* Section 1 — Sculpted Ceramic Hero */}
      <section className="ceramic-hero-surface border-b border-[#bddfe4] px-5 pt-14 pb-10 sm:px-6 sm:pt-20 sm:pb-12 dark:border-[#1c5469]">
        <div className="mx-auto max-w-5xl text-center">
          <h1 className="text-balance text-[clamp(2.35rem,5.4vw,4.35rem)] leading-[1.08] font-semibold tracking-[-0.035em] text-[#063a50] dark:text-[#ffffff]">
            {copy.heroLine1}
            <br />
            <span className="text-[#075a70] dark:text-[#a4ebef]">{copy.heroLine2}</span>
          </h1>

          <p className="mx-auto mt-5 max-w-2xl text-balance text-[16.5px] leading-[1.65] text-[#2a5566] sm:text-[17.5px] dark:text-[#b9dae1]">
            {copy.subtitle}
          </p>

          <p className="mt-5 text-[14px] font-medium text-[#3f6a78] dark:text-[#9cc3cc]">
            {copy.heroMeta(total, starterCount, catalogCount)}
          </p>
        </div>
      </section>

      {/* Section 2 — Multi-Dimensional Filter + Interactive Localized Cards */}
      <section className="mx-auto max-w-[1120px] px-5 pt-10 pb-20 sm:px-6">
        <SkillsCatalogClient
          skills={cards}
          labels={{
            searchPlaceholder: copy.searchPlaceholder,
            allOsLabel: copy.allOsLabel,
            clearSearchLabel: copy.clearSearchLabel,
            allCategoriesLabel: copy.allCategoriesLabel,
            categoryLabels: copy.categoryLabels,
            sourceAllLabel: copy.sourceAllLabel,
            sourceStarterLabel: copy.sourceStarterLabel,
            sourceCatalogLabel: copy.sourceCatalogLabel,
            sourceStarterBadge: copy.sourceStarterBadge,
            sourceCatalogBadge: copy.sourceCatalogBadge,
            emptyTitle: copy.emptyTitle,
            emptyBody: copy.emptyBody,
            resetLabel: copy.resetLabel,
            viewDetailsLabel: copy.viewDetailsLabel,
            stepsTemplate: copy.stepsCount(999111).replace('999111', '{n}'),
            showingTemplate: copy
              .resultsCount(999111, 999222)
              .replace('999111', '{shown}')
              .replace('999222', '{total}'),
          }}
        />
      </section>

      {/* Section 3 — 2-Step Install Rounded Band + Author Community Skill Card */}
      <section className="px-5 py-14 sm:px-6">
        <div className="mx-auto max-w-[1120px] space-y-6">
          <div className="ceramic-tray rounded-[36px] p-8 sm:p-12">
            <div className="text-center">
              <h2 className="text-[clamp(1.85rem,3.8vw,2.75rem)] leading-[1.1] font-semibold tracking-[-0.03em] text-[#063a50] dark:text-[#ffffff]">
                {copy.installTitle}
              </h2>
              <p className="mx-auto mt-3 max-w-xl text-[15.5px] leading-[1.65] text-[#2a5566] dark:text-[#b9dae1]">
                {copy.installSubtitle}
              </p>
            </div>

            <div className="mt-9 grid gap-6 md:grid-cols-2">
              <div className="ceramic-card rounded-[24px] p-7">
                <div className="flex h-8 w-8 items-center justify-center rounded-full bg-[#075a70] text-[14px] font-semibold text-white dark:bg-[#157a8c]">
                  1
                </div>
                <h3 className="mt-4 text-[18.5px] font-semibold text-[#063a50] dark:text-[#ffffff]">
                  {copy.installStep1Title}
                </h3>
                <p className="mt-2 text-[15px] leading-[1.7] text-[#2a5566] dark:text-[#b9dae1]">
                  {copy.installStep1Body}
                </p>
              </div>

              <div className="ceramic-card rounded-[24px] p-7">
                <div className="flex h-8 w-8 items-center justify-center rounded-full bg-[#063a50] text-[14px] font-semibold text-[#f4fcfd] dark:bg-[#ffffff] dark:text-[#063a50]">
                  2
                </div>
                <h3 className="mt-4 text-[18.5px] font-semibold text-[#063a50] dark:text-[#ffffff]">
                  {copy.installStep2Title}
                </h3>
                <p className="mt-2 text-[15px] leading-[1.7] text-[#2a5566] dark:text-[#b9dae1]">
                  {copy.installStep2Body}
                </p>
              </div>
            </div>

            <div className="mt-9 flex flex-wrap items-center justify-center gap-3">
              <a
                href={latestReleaseUrl}
                target="_blank"
                rel="noreferrer"
                className="rounded-full bg-[#075a70] px-7 py-3 text-[14.5px] font-semibold text-white transition hover:bg-[#064b5e] dark:bg-[#157a8c] dark:hover:bg-[#1b8a9e]"
              >
                {copy.getAppLabel}
              </a>
              <Link
                href={meta.docsHref}
                className="rounded-full border border-[#a9d3da] bg-[#f4fcfd] px-7 py-3 text-[14.5px] font-semibold text-[#063a50] transition hover:border-[#075a70]/45 hover:bg-[#fafeff] dark:border-[#24637a] dark:bg-[#17566c] dark:text-[#ffffff] dark:hover:border-[#a4ebef]/60"
              >
                {copy.docsLabel}
              </Link>
            </div>
          </div>

          {/* Author & Submit Community Skill Card */}
          <div className="ceramic-card flex flex-col gap-6 rounded-[28px] p-7 sm:p-9 lg:flex-row lg:items-center lg:justify-between">
            <div className="max-w-2xl">
              <div className="inline-flex items-center gap-2 text-[14px] font-semibold text-[#075a70] dark:text-[#a4ebef]">
                <CodeFileIcon size={18} />
                <span>SKILL.md · Apache-2.0</span>
              </div>
              <h3 className="mt-2.5 text-[22px] leading-[1.25] font-semibold tracking-[-0.025em] text-[#063a50] dark:text-[#ffffff]">
                {copy.contributeTitle}
              </h3>
              <p className="mt-2.5 text-[15px] leading-[1.7] text-[#2a5566] dark:text-[#b9dae1]">
                {copy.contributeBody}
              </p>
            </div>

            <div className="flex shrink-0 flex-wrap items-center gap-3">
              <Link
                href={authoringDocsHref}
                className="inline-flex items-center rounded-full bg-[#063a50] px-6 py-2.5 text-[14px] font-semibold text-[#f4fcfd] transition hover:bg-[#262d3c] dark:bg-[#ffffff] dark:text-[#063a50] dark:hover:bg-white"
              >
                {copy.contributeDocsLabel}
              </Link>
              <a
                href={catalogGithubUrl}
                target="_blank"
                rel="noreferrer"
                className="inline-flex items-center gap-1.5 rounded-full border border-[#a9d3da] bg-[#f4fcfd] px-6 py-2.5 text-[14px] font-semibold text-[#063a50] transition hover:border-[#075a70]/45 hover:bg-[#fafeff] dark:border-[#24637a] dark:bg-[#17566c] dark:text-[#ffffff] dark:hover:border-[#a4ebef]/60"
              >
                <span>{copy.contributeGithubLabel}</span>
                <ArrowRightUpIcon size={14} />
              </a>
            </div>
          </div>
        </div>
      </section>

      {/* Section 4 — Verification & Registry Details Accordion */}
      <section className="px-5 py-16 sm:px-6">
        <div className="mx-auto max-w-[820px]">
          <h2 className="text-center text-[clamp(1.75rem,3.4vw,2.45rem)] font-semibold tracking-[-0.03em] text-[#063a50] dark:text-[#ffffff]">
            {copy.verifySectionTitle}
          </h2>
          <p className="mt-3 text-center text-[15.5px] leading-[1.65] text-[#2a5566] dark:text-[#b9dae1]">
            {copy.verifySectionSubtitle}
          </p>

          <SkillsVerifyAccordion
            keyId={release.key_id || REGISTRY_KEY_ID}
            releaseSeq={release.release_seq}
            generatedAtUtc={release.generated_at_utc}
            expiresAtUtc={release.expires_at_utc}
            publicKeyHex={REGISTRY_PUBLIC_KEY_HEX}
            privacyHref={meta.privacyHref}
            labels={{
              verifyItem1Title: copy.verifyItem1Title,
              verifyItem1Intro: copy.verifyItem1Intro,
              keyIdLabel: copy.keyIdLabel,
              seqLabel: copy.seqLabel,
              generatedLabel: copy.generatedLabel,
              expiresLabel: copy.expiresLabel,
              publicKeyLabel: copy.publicKeyLabel,
              registryFilesLabel: copy.registryFilesLabel,
              verifyItem2Title: copy.verifyItem2Title,
              verifyItem2Body: copy.verifyItem2Body,
              privacyLinkLabel: copy.privacyLinkLabel,
            }}
          />
        </div>
      </section>
    </ComplianceShell>
  );
}
