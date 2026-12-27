import Link from 'next/link';
import {
  ArrowRightUpIcon,
  CheckCircleIcon,
  CpuBoltIcon,
  DatabaseIcon,
  FolderSecurityIcon,
  LockKeyholeIcon,
  ServerSquareIcon,
  ShieldCheckIcon,
  ShieldKeyholeIcon,
} from '@/components/icons/solar';
import { ComplianceShell } from './compliance-shell';
import { PRIVACY_POLICY_COPY } from '@/lib/privacy-content';
import { COMPLIANCE_SHELL_COPY } from '@/lib/compliance-shell-i18n';
import {
  issuesUrl,
  latestVersion,
  policyLastUpdated,
  securityAdvisoryUrl,
  supportEmail,
} from '@/lib/shared';
import { SITE_LOCALE_META, type SiteLocale } from '@/lib/site-locales';

export function PrivacyPageView({ locale }: { locale: SiteLocale }) {
  const copy = PRIVACY_POLICY_COPY[locale];
  const shell = COMPLIANCE_SHELL_COPY[locale];
  const meta = SITE_LOCALE_META[locale];

  return (
    <ComplianceShell locale={locale} activePage="privacy">
      {/* Ceramic Hero Band */}
      <section className="ceramic-hero-surface border-b border-[#e5e3dd] px-5 pt-12 pb-12 sm:px-6 sm:pt-16 sm:pb-14 dark:border-[#2c3037]">
        <div className="mx-auto max-w-[1040px]">
          <div className="flex flex-wrap items-center gap-2.5">
            <span className="inline-flex items-center gap-1.5 rounded-full bg-[#e4f1f3] px-3 py-1 text-[12px] font-semibold text-[#0b6b7d] dark:bg-[#22252a] dark:text-[#6ecfdd]">
              <ShieldCheckIcon size={15} />
              <span>{copy.badge}</span>
            </span>
            <span className="inline-flex items-center rounded-full border border-[#e5e3dd] bg-[#ffffff]/90 px-3 py-1 font-mono text-[11.5px] font-medium text-[#474d57] tabular-nums dark:border-[#2c3037] dark:bg-[#191b1f]/90 dark:text-[#b3b8c0]">
              {shell.lastUpdatedLabel}: {policyLastUpdated} · v{latestVersion}
            </span>
          </div>

          <h1 className="mt-5 text-[clamp(2.2rem,5vw,3.5rem)] leading-[1.08] font-semibold tracking-[-0.035em] text-[#15181d] dark:text-[#ffffff]">
            {copy.title}
          </h1>

          <p className="mt-4 max-w-3xl text-[16.5px] leading-[1.7] text-[#474d57] dark:text-[#b3b8c0]">
            {copy.subtitle}
          </p>

          {copy.localeNotice && (
            <div className="ceramic-card mt-5 rounded-2xl px-4 py-3 text-[13.5px] leading-relaxed text-[#474d57] dark:text-[#b3b8c0]">
              {copy.localeNotice}
            </div>
          )}

          {/* Quick Jump Pills */}
          <div className="mt-7 flex flex-wrap gap-2">
            {copy.toc.map((item) => (
              <a
                key={item.id}
                href={`#${item.id}`}
                className="rounded-full border border-[#d6d3cb] bg-[#ffffff] px-3.5 py-1.5 text-[12.5px] font-medium text-[#474d57] transition hover:border-[#0b6b7d]/45 hover:bg-[#ffffff] hover:text-[#0b6b7d] dark:border-[#383d45] dark:bg-[#191b1f] dark:text-[#b3b8c0] dark:hover:border-[#6ecfdd]/60 dark:hover:bg-[#22252a] dark:hover:text-[#6ecfdd]"
              >
                {item.label}
              </a>
            ))}
          </div>

          {/* 3 Executive Summary Ceramic Cards */}
          <div className="mt-8 grid gap-4 md:grid-cols-3">
            {copy.summaryCards.map((card, idx) => (
              <div
                key={card.label}
                className={`rounded-3xl border p-5 sm:p-6 ${
                  idx === 0
                    ? 'ceramic-card'
                    : idx === 1
                      ? 'border-[#e5e3dd] bg-[#f7f6f3]/95 dark:border-[#2c3037] dark:bg-[#1f2227]'
                      : 'border-[#d6d3cb] bg-[#f7f6f3]/95 dark:border-[#383d45] dark:bg-[#1d2330]'
                }`}
              >
                <span className="inline-flex items-center gap-1.5 font-mono text-[11px] font-semibold tracking-wide text-[#0b6b7d] uppercase dark:text-[#6ecfdd]">
                  {idx === 0 && <ShieldKeyholeIcon size={14} />}
                  {idx === 1 && <LockKeyholeIcon size={14} />}
                  {idx === 2 && <CpuBoltIcon size={14} />}
                  <span>{card.label}</span>
                </span>
                <h2 className="mt-2.5 text-[17px] font-semibold tracking-tight text-[#15181d] dark:text-[#ffffff]">
                  {card.title}
                </h2>
                <p className="mt-2 text-[13.5px] leading-[1.65] text-[#474d57] dark:text-[#b3b8c0]">
                  {card.body}
                </p>
              </div>
            ))}
          </div>
        </div>
      </section>

      {/* Main Policy Body */}
      <div className="mx-auto max-w-[1040px] space-y-14 px-5 py-14 sm:px-6 sm:py-16">
        {/* 1. Zero Telemetry */}
        <section id="zero-telemetry" className="scroll-mt-24">
          <h2 className="text-[24px] font-semibold tracking-[-0.025em] text-[#15181d] sm:text-[28px] dark:text-[#ffffff]">
            {copy.sections.zeroTelemetry.heading}
          </h2>
          <p className="mt-3 max-w-3xl text-[15.5px] leading-[1.7] text-[#474d57] dark:text-[#b3b8c0]">
            {copy.sections.zeroTelemetry.intro}
          </p>
          <ul className="ceramic-card mt-5 space-y-3 rounded-3xl p-6">
            {copy.sections.zeroTelemetry.bullets.map((bullet) => (
              <li
                key={bullet}
                className="flex items-start gap-3 text-[14.5px] leading-[1.65] text-[#474d57] dark:text-[#b3b8c0]"
              >
                <CheckCircleIcon
                  size={18}
                  className="mt-0.5 shrink-0 text-[#0b6b7d] dark:text-[#6ecfdd]"
                />
                <span>{bullet}</span>
              </li>
            ))}
          </ul>
        </section>

        {/* 2. BYOK Third-Party AI Providers */}
        <section id="byok-providers" className="scroll-mt-24">
          <h2 className="text-[24px] font-semibold tracking-[-0.025em] text-[#15181d] sm:text-[28px] dark:text-[#ffffff]">
            {copy.sections.byok.heading}
          </h2>
          <p className="mt-3 max-w-3xl text-[15.5px] leading-[1.7] text-[#474d57] dark:text-[#b3b8c0]">
            {copy.sections.byok.intro}
          </p>

          <div className="mt-5 rounded-3xl border border-[#0b6b7d]/25 bg-[#e4f1f3]/70 p-5 sm:p-6 dark:border-[#6ecfdd]/30 dark:bg-[#22252a]/70">
            <div className="flex items-center gap-2 text-[15px] font-semibold text-[#085564] dark:text-[#a9e6ee]">
              <ShieldCheckIcon
                size={19}
                className="shrink-0 text-[#0b6b7d] dark:text-[#6ecfdd]"
              />
              <span>{copy.sections.byok.consentCalloutTitle}</span>
            </div>
            <p className="mt-2 text-[14px] leading-[1.7] text-[#1e315c] dark:text-[#d7e5ff]">
              {copy.sections.byok.consentCalloutBody}
            </p>
          </div>

          <div className="ceramic-card mt-6 overflow-x-auto rounded-[24px]">
            <table className="w-full min-w-[760px] border-collapse text-left text-[13.5px]">
              <thead>
                <tr className="border-b border-[#e5e3dd] bg-[#f2f1ed] dark:border-[#2c3037] dark:bg-[#0c0d0f]">
                  <th className="px-4 py-3.5 font-semibold text-[#15181d] dark:text-[#ffffff]">
                    {copy.sections.byok.columns.provider}
                  </th>
                  <th className="px-4 py-3.5 font-semibold text-[#474d57] dark:text-[#b3b8c0]">
                    {copy.sections.byok.columns.models}
                  </th>
                  <th className="px-4 py-3.5 font-semibold text-[#474d57] dark:text-[#b3b8c0]">
                    {copy.sections.byok.columns.endpoint}
                  </th>
                  <th className="px-4 py-3.5 font-semibold text-[#474d57] dark:text-[#b3b8c0]">
                    {copy.sections.byok.columns.dataSent}
                  </th>
                  <th className="px-4 py-3.5 font-semibold text-[#0b6b7d] dark:text-[#6ecfdd]">
                    {copy.sections.byok.columns.consent}
                  </th>
                </tr>
              </thead>
              <tbody className="divide-y divide-[#e5e3dd]/70 dark:divide-[#2c3037]">
                {copy.sections.byok.providers.map((row) => (
                  <tr
                    key={row.provider}
                    className="align-top transition hover:bg-[#f7f6f3]/70 dark:hover:bg-[#22252a]/70"
                  >
                    <td className="px-4 py-3.5 font-semibold text-[#15181d] dark:text-[#ffffff]">
                      {row.provider}
                    </td>
                    <td className="px-4 py-3.5 text-[#474d57] dark:text-[#b3b8c0]">
                      {row.models}
                    </td>
                    <td className="px-4 py-3.5 font-mono text-[12px] text-[#474d57] dark:text-[#b3b8c0]">
                      {row.endpoint}
                    </td>
                    <td className="px-4 py-3.5 text-[#15181d]/85 dark:text-[#d6d9de]">
                      {row.dataSent}
                    </td>
                    <td className="px-4 py-3.5 font-medium text-[#0b6b7d] dark:text-[#6ecfdd]">
                      {row.consentNote}
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        </section>

        {/* 3. 100% Local Private Mode */}
        <section id="local-private-mode" className="scroll-mt-24">
          <h2 className="text-[24px] font-semibold tracking-[-0.025em] text-[#15181d] sm:text-[28px] dark:text-[#ffffff]">
            {copy.sections.localMode.heading}
          </h2>
          <p className="mt-3 max-w-3xl text-[15.5px] leading-[1.7] text-[#474d57] dark:text-[#b3b8c0]">
            {copy.sections.localMode.intro}
          </p>

          <div className="mt-5 flex items-start gap-3 rounded-2xl border border-emerald-300/80 bg-[#e6f4ec] px-5 py-4 text-[14px] font-medium text-[#104730] dark:border-emerald-800/70 dark:bg-[#122b22] dark:text-[#a7f3d0]">
            <ServerSquareIcon size={20} className="mt-0.5 shrink-0 text-emerald-700 dark:text-emerald-400" />
            <span>{copy.sections.localMode.zeroCloudCallout}</span>
          </div>

          <div className="mt-6 grid gap-4 sm:grid-cols-2 lg:grid-cols-3">
            {copy.sections.localMode.engines.map((engine) => (
              <div
                key={engine.name}
                className="ceramic-card rounded-3xl p-5 transition hover:border-[#0b6b7d]/40 dark:hover:border-[#6ecfdd]/50"
              >
                <div className="font-mono text-[11.5px] font-semibold text-[#0b6b7d] tabular-nums dark:text-[#6ecfdd]">
                  {engine.address}
                </div>
                <h3 className="mt-1.5 text-[16.5px] font-semibold text-[#15181d] dark:text-[#ffffff]">
                  {engine.name}
                </h3>
                <p className="mt-2 text-[13.5px] leading-[1.65] text-[#474d57] dark:text-[#b3b8c0]">
                  {engine.detail}
                </p>
              </div>
            ))}
          </div>
        </section>

        {/* 4. Local Storage, Hard Privacy Floors & One-Click Deletion */}
        <section id="local-storage" className="scroll-mt-24">
          <h2 className="text-[24px] font-semibold tracking-[-0.025em] text-[#15181d] sm:text-[28px] dark:text-[#ffffff]">
            {copy.sections.localStorage.heading}
          </h2>
          <p className="mt-3 max-w-3xl text-[15.5px] leading-[1.7] text-[#474d57] dark:text-[#b3b8c0]">
            {copy.sections.localStorage.intro}
          </p>

          <div className="mt-6 grid gap-4 md:grid-cols-3">
            {copy.sections.localStorage.storageItems.map((item, idx) => (
              <div
                key={item.title}
                className="ceramic-card rounded-3xl p-5 sm:p-6"
              >
                <div className="flex items-center justify-between gap-2">
                  <span className="inline-flex rounded-full bg-[#e4f1f3] px-2.5 py-0.5 font-mono text-[11px] font-semibold text-[#0b6b7d] dark:bg-[#22252a] dark:text-[#6ecfdd]">
                    {item.badge}
                  </span>
                  {idx === 0 && (
                    <LockKeyholeIcon size={18} className="text-[#0b6b7d] dark:text-[#6ecfdd]" />
                  )}
                  {idx === 1 && (
                    <FolderSecurityIcon size={18} className="text-[#0b6b7d] dark:text-[#6ecfdd]" />
                  )}
                  {idx === 2 && (
                    <DatabaseIcon size={18} className="text-[#0b6b7d] dark:text-[#6ecfdd]" />
                  )}
                </div>
                <h3 className="mt-3 text-[16.5px] font-semibold text-[#15181d] dark:text-[#ffffff]">
                  {item.title}
                </h3>
                <p className="mt-2 text-[13.5px] leading-[1.65] text-[#474d57] dark:text-[#b3b8c0]">
                  {item.body}
                </p>
              </div>
            ))}
          </div>

          <div className="ceramic-card mt-6 rounded-3xl p-6 sm:p-7">
            <h3 className="text-[18px] font-semibold text-[#15181d] dark:text-[#ffffff]">
              {copy.sections.localStorage.hardFloorTitle}
            </h3>
            <p className="mt-1.5 text-[14.5px] text-[#474d57] dark:text-[#b3b8c0]">
              {copy.sections.localStorage.hardFloorIntro}
            </p>
            <ul className="mt-4 space-y-2.5">
              {copy.sections.localStorage.hardFloorBullets.map((item) => (
                <li
                  key={item}
                  className="flex items-start gap-2.5 text-[14px] leading-[1.65] text-[#474d57] dark:text-[#b3b8c0]"
                >
                  <ShieldCheckIcon
                    size={17}
                    className="mt-0.5 shrink-0 text-[#0b6b7d] dark:text-[#6ecfdd]"
                  />
                  <span>{item}</span>
                </li>
              ))}
            </ul>

            <div className="mt-6 border-t border-[#e5e3dd] pt-5 dark:border-[#2c3037]">
              <h4 className="text-[16px] font-semibold text-[#15181d] dark:text-[#ffffff]">
                {copy.sections.localStorage.deletionTitle}
              </h4>
              <p className="mt-1.5 text-[14px] leading-[1.7] text-[#474d57] dark:text-[#b3b8c0]">
                {copy.sections.localStorage.deletionBody}
              </p>
            </div>
          </div>
        </section>

        {/* 5. Store-Specific Disclosures */}
        <section id="store-disclosures" className="scroll-mt-24">
          <h2 className="text-[24px] font-semibold tracking-[-0.025em] text-[#15181d] sm:text-[28px] dark:text-[#ffffff]">
            {copy.sections.stores.heading}
          </h2>
          <p className="mt-3 max-w-3xl text-[15.5px] leading-[1.7] text-[#474d57] dark:text-[#b3b8c0]">
            {copy.sections.stores.intro}
          </p>

          <div className="mt-6 grid gap-5 md:grid-cols-2">
            <div className="rounded-3xl border border-[#0b6b7d]/25 bg-[#e4f1f3]/55 p-6 sm:p-7 dark:border-[#6ecfdd]/30 dark:bg-[#22252a]/50">
              <span className="inline-flex rounded-full bg-[#0b6b7d] px-3 py-1 font-mono text-[11px] font-semibold text-white dark:bg-[#10788a]">
                {copy.sections.stores.macAppStore.badge}
              </span>
              <h3 className="mt-3.5 text-[19px] font-semibold text-[#15181d] dark:text-[#ffffff]">
                {copy.sections.stores.macAppStore.title}
              </h3>
              <ul className="mt-4 space-y-2.5">
                {copy.sections.stores.macAppStore.bullets.map((b) => (
                  <li
                    key={b}
                    className="flex items-start gap-2.5 text-[14px] leading-[1.65] text-[#15181d]/85 dark:text-[#d6d9de]"
                  >
                    <CheckCircleIcon
                      size={16}
                      className="mt-0.5 shrink-0 text-[#0b6b7d] dark:text-[#6ecfdd]"
                    />
                    <span>{b}</span>
                  </li>
                ))}
              </ul>
            </div>

            <div className="ceramic-card rounded-3xl p-6 sm:p-7">
              <span className="inline-flex rounded-full bg-[#15181d] px-3 py-1 font-mono text-[11px] font-semibold text-[#ffffff] dark:bg-[#ffffff] dark:text-[#101113]">
                {copy.sections.stores.microsoftStore.badge}
              </span>
              <h3 className="mt-3.5 text-[19px] font-semibold text-[#15181d] dark:text-[#ffffff]">
                {copy.sections.stores.microsoftStore.title}
              </h3>
              <ul className="mt-4 space-y-2.5">
                {copy.sections.stores.microsoftStore.bullets.map((b) => (
                  <li
                    key={b}
                    className="flex items-start gap-2.5 text-[14px] leading-[1.65] text-[#474d57] dark:text-[#b3b8c0]"
                  >
                    <CheckCircleIcon
                      size={16}
                      className="mt-0.5 shrink-0 text-[#0b6b7d] dark:text-[#6ecfdd]"
                    />
                    <span>{b}</span>
                  </li>
                ))}
              </ul>
            </div>
          </div>
        </section>

        {/* 6. Contact & Revision Notice */}
        <section id="contact" className="scroll-mt-24">
          <div className="ceramic-tray rounded-[28px] p-6 sm:p-8">
            <h2 className="text-[22px] font-semibold tracking-[-0.025em] text-[#15181d] sm:text-[26px] dark:text-[#ffffff]">
              {copy.sections.contact.heading}
            </h2>
            <p className="mt-2.5 max-w-3xl text-[15px] leading-[1.7] text-[#474d57] dark:text-[#b3b8c0]">
              {copy.sections.contact.intro}
            </p>

            <div className="mt-6 grid gap-3.5 sm:grid-cols-3">
              <a
                href={`mailto:${supportEmail}`}
                className="ceramic-card flex flex-col justify-between rounded-2xl p-4 transition hover:border-[#0b6b7d]/45 dark:hover:border-[#6ecfdd]/60"
              >
                <span className="text-[12px] font-medium text-[#5d636d] dark:text-[#969ba5]">
                  {copy.sections.contact.emailLabel}
                </span>
                <span className="mt-2 inline-flex items-center gap-1.5 font-mono text-[13.5px] font-semibold text-[#0b6b7d] dark:text-[#6ecfdd]">
                  <span>{supportEmail}</span>
                  <ArrowRightUpIcon size={14} />
                </span>
              </a>

              <a
                href={issuesUrl}
                target="_blank"
                rel="noreferrer"
                className="ceramic-card flex flex-col justify-between rounded-2xl p-4 transition hover:border-[#0b6b7d]/45 dark:hover:border-[#6ecfdd]/60"
              >
                <span className="text-[12px] font-medium text-[#5d636d] dark:text-[#969ba5]">
                  {copy.sections.contact.githubLabel}
                </span>
                <span className="mt-2 inline-flex items-center gap-1.5 text-[13.5px] font-semibold text-[#15181d] dark:text-[#ffffff]">
                  <span>github.com/web-casa/divemakeup/issues</span>
                  <ArrowRightUpIcon
                    size={14}
                    className="shrink-0 text-[#0b6b7d] dark:text-[#6ecfdd]"
                  />
                </span>
              </a>

              <a
                href={securityAdvisoryUrl}
                target="_blank"
                rel="noreferrer"
                className="ceramic-card flex flex-col justify-between rounded-2xl p-4 transition hover:border-[#0b6b7d]/45 dark:hover:border-[#6ecfdd]/60"
              >
                <span className="text-[12px] font-medium text-[#5d636d] dark:text-[#969ba5]">
                  {copy.sections.contact.securityLabel}
                </span>
                <span className="mt-2 inline-flex items-center gap-1.5 text-[13.5px] font-semibold text-[#15181d] dark:text-[#ffffff]">
                  <span>GitHub Security Advisories</span>
                  <ArrowRightUpIcon
                    size={14}
                    className="shrink-0 text-[#0b6b7d] dark:text-[#6ecfdd]"
                  />
                </span>
              </a>
            </div>

            <div className="mt-6 flex flex-wrap items-center justify-between gap-4 border-t border-[#e5e3dd] pt-5 dark:border-[#2c3037]">
              <p className="max-w-2xl text-[13px] leading-relaxed text-[#5d636d] dark:text-[#969ba5]">
                {copy.sections.contact.effectiveNote}
              </p>
              <Link
                href={meta.supportHref}
                className="inline-flex shrink-0 items-center gap-1.5 rounded-full bg-[#15181d] px-4 py-2 text-[13px] font-semibold text-[#ffffff] transition hover:bg-[#262d3c] dark:bg-[#ffffff] dark:text-[#101113] dark:hover:bg-white"
              >
                <span>{copy.sections.contact.supportLinkLabel}</span>
                <ArrowRightUpIcon size={13} />
              </Link>
            </div>
          </div>
        </section>
      </div>
    </ComplianceShell>
  );
}
