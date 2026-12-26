import Link from 'next/link';
import {
  ArrowRightUpIcon,
  BookBookmarkIcon,
  BugMinimalisticIcon,
  CheckCircleIcon,
  CpuBoltIcon,
  DevicesIcon,
  GlobalIcon,
  ShieldCheckIcon,
  ShieldKeyholeIcon,
} from '@/components/icons/solar';
import { ComplianceShell } from './compliance-shell';
import { SUPPORT_PAGE_COPY } from '@/lib/support-content';
import {
  discussionsUrl,
  issuesUrl,
  latestVersion,
  securityAdvisoryUrl,
  securityEmail,
  supportEmail,
} from '@/lib/shared';
import { SITE_LOCALE_META, type SiteLocale } from '@/lib/site-locales';

export function SupportPageView({ locale }: { locale: SiteLocale }) {
  const copy = SUPPORT_PAGE_COPY[locale];
  const meta = SITE_LOCALE_META[locale];

  return (
    <ComplianceShell locale={locale} activePage="support">
      {/* Ceramic Hero Band */}
      <section className="ceramic-hero-surface border-b border-[#e5e3dd] px-5 pt-12 pb-12 sm:px-6 sm:pt-16 sm:pb-14 dark:border-[#2c3037]">
        <div className="mx-auto max-w-[1040px]">
          <div className="flex flex-wrap items-center gap-2.5">
            <span className="inline-flex items-center gap-1.5 rounded-full bg-[#e4f1f3] px-3 py-1 text-[12px] font-semibold text-[#0b6b7d] dark:bg-[#22252a] dark:text-[#6ecfdd]">
              <DevicesIcon size={15} />
              <span>{copy.badge}</span>
            </span>
            <span className="inline-flex items-center rounded-full border border-[#e5e3dd] bg-[#ffffff]/90 px-3 py-1 font-mono text-[11.5px] font-medium text-[#474d57] tabular-nums dark:border-[#2c3037] dark:bg-[#191b1f]/90 dark:text-[#b3b8c0]">
              Dive Makeup v{latestVersion} · Apache-2.0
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

          {/* 4 Support Channel Cards */}
          <div className="mt-8 grid gap-4 sm:grid-cols-2 lg:grid-cols-4">
            <a
              href={issuesUrl}
              target="_blank"
              rel="noreferrer"
              className="ceramic-card group flex flex-col justify-between rounded-3xl p-5 transition hover:border-[#0b6b7d]/45 dark:hover:border-[#6ecfdd]/60"
            >
              <div>
                <div className="flex items-center justify-between">
                  <span className="font-mono text-[11px] font-semibold text-[#0b6b7d] dark:text-[#6ecfdd]">
                    {copy.channels.issues.badge}
                  </span>
                  <BugMinimalisticIcon
                    size={18}
                    className="text-[#0b6b7d] dark:text-[#6ecfdd]"
                  />
                </div>
                <h2 className="mt-2.5 text-[16.5px] font-semibold text-[#15181d] dark:text-[#ffffff]">
                  {copy.channels.issues.title}
                </h2>
                <p className="mt-1.5 text-[13px] leading-[1.6] text-[#474d57] dark:text-[#b3b8c0]">
                  {copy.channels.issues.body}
                </p>
              </div>
              <span className="mt-4 inline-flex items-center gap-1 text-[13px] font-semibold text-[#0b6b7d] dark:text-[#6ecfdd]">
                <span>{copy.channels.issues.cta}</span>
                <ArrowRightUpIcon
                  size={13}
                  className="transition-transform group-hover:translate-x-0.5 group-hover:-translate-y-0.5"
                />
              </span>
            </a>

            <a
              href={discussionsUrl}
              target="_blank"
              rel="noreferrer"
              className="ceramic-card group flex flex-col justify-between rounded-3xl p-5 transition hover:border-[#0b6b7d]/45 dark:hover:border-[#6ecfdd]/60"
            >
              <div>
                <div className="flex items-center justify-between">
                  <span className="font-mono text-[11px] font-semibold text-[#5d636d] dark:text-[#969ba5]">
                    {copy.channels.discussions.badge}
                  </span>
                  <GlobalIcon size={18} className="text-[#0b6b7d] dark:text-[#6ecfdd]" />
                </div>
                <h2 className="mt-2.5 text-[16.5px] font-semibold text-[#15181d] dark:text-[#ffffff]">
                  {copy.channels.discussions.title}
                </h2>
                <p className="mt-1.5 text-[13px] leading-[1.6] text-[#474d57] dark:text-[#b3b8c0]">
                  {copy.channels.discussions.body}
                </p>
              </div>
              <span className="mt-4 inline-flex items-center gap-1 text-[13px] font-semibold text-[#15181d] group-hover:text-[#0b6b7d] dark:text-[#ffffff] dark:group-hover:text-[#6ecfdd]">
                <span>{copy.channels.discussions.cta}</span>
                <ArrowRightUpIcon size={13} />
              </span>
            </a>

            <Link
              href={meta.docsHref}
              className="ceramic-card group flex flex-col justify-between rounded-3xl p-5 transition hover:border-[#0b6b7d]/45 dark:hover:border-[#6ecfdd]/60"
            >
              <div>
                <div className="flex items-center justify-between">
                  <span className="font-mono text-[11px] font-semibold text-[#5d636d] dark:text-[#969ba5]">
                    {copy.channels.docs.badge}
                  </span>
                  <BookBookmarkIcon
                    size={18}
                    className="text-[#0b6b7d] dark:text-[#6ecfdd]"
                  />
                </div>
                <h2 className="mt-2.5 text-[16.5px] font-semibold text-[#15181d] dark:text-[#ffffff]">
                  {copy.channels.docs.title}
                </h2>
                <p className="mt-1.5 text-[13px] leading-[1.6] text-[#474d57] dark:text-[#b3b8c0]">
                  {copy.channels.docs.body}
                </p>
              </div>
              <span className="mt-4 inline-flex items-center gap-1 text-[13px] font-semibold text-[#15181d] group-hover:text-[#0b6b7d] dark:text-[#ffffff] dark:group-hover:text-[#6ecfdd]">
                <span>{copy.channels.docs.cta}</span>
                <ArrowRightUpIcon size={13} />
              </span>
            </Link>

            <a
              href={`mailto:${supportEmail}`}
              className="group flex flex-col justify-between rounded-3xl border border-[#d6d3cb] bg-[#f7f6f3] p-5 transition hover:border-[#0b6b7d]/45 dark:border-[#383d45] dark:bg-[#1f2227] dark:hover:border-[#6ecfdd]/60"
            >
              <div>
                <div className="flex items-center justify-between">
                  <span className="font-mono text-[11px] font-semibold text-[#474d57] dark:text-[#b3b8c0]">
                    {copy.channels.email.badge}
                  </span>
                  <ShieldCheckIcon
                    size={18}
                    className="text-[#15181d] dark:text-[#ffffff]"
                  />
                </div>
                <h2 className="mt-2.5 text-[16.5px] font-semibold text-[#15181d] dark:text-[#ffffff]">
                  {copy.channels.email.title}
                </h2>
                <p className="mt-1.5 text-[13px] leading-[1.6] text-[#474d57] dark:text-[#b3b8c0]">
                  {copy.channels.email.body}
                </p>
              </div>
              <span className="mt-4 inline-flex items-center gap-1 font-mono text-[12.5px] font-semibold text-[#15181d] group-hover:text-[#0b6b7d] dark:text-[#ffffff] dark:group-hover:text-[#6ecfdd]">
                <span>{copy.channels.email.cta}</span>
                <ArrowRightUpIcon size={13} />
              </span>
            </a>
          </div>
        </div>
      </section>

      {/* Main Support Content */}
      <div className="mx-auto max-w-[1040px] space-y-14 px-5 py-14 sm:px-6 sm:py-16">
        {/* Quick Troubleshooting by OS */}
        <section id="troubleshooting" className="scroll-mt-24">
          <h2 className="text-[24px] font-semibold tracking-[-0.025em] text-[#15181d] sm:text-[28px] dark:text-[#ffffff]">
            {copy.troubleshootingHeading}
          </h2>
          <p className="mt-2.5 max-w-3xl text-[15.5px] leading-[1.7] text-[#474d57] dark:text-[#b3b8c0]">
            {copy.troubleshootingSubtitle}
          </p>

          <div className="mt-6 space-y-5">
            {copy.troubleshootCards.map((card) => (
              <div
                key={card.id}
                id={card.id}
                className="ceramic-card rounded-3xl p-6 sm:p-7"
              >
                <span className="inline-flex rounded-full bg-[#e4f1f3] px-3 py-1 font-mono text-[11.5px] font-semibold text-[#0b6b7d] dark:bg-[#22252a] dark:text-[#6ecfdd]">
                  {card.badge}
                </span>
                <h3 className="mt-3 text-[19px] font-semibold tracking-tight text-[#15181d] dark:text-[#ffffff]">
                  {card.title}
                </h3>
                <ol className="mt-4 space-y-2.5">
                  {card.steps.map((step, idx) => (
                    <li
                      key={step}
                      className="flex items-start gap-3 text-[14.5px] leading-[1.65] text-[#474d57] dark:text-[#b3b8c0]"
                    >
                      <span className="mt-0.5 flex h-5 w-5 shrink-0 items-center justify-center rounded-full bg-[#e4f1f3] font-mono text-[11px] font-semibold text-[#0b6b7d] tabular-nums dark:bg-[#22252a] dark:text-[#6ecfdd]">
                        {idx + 1}
                      </span>
                      <span>{step}</span>
                    </li>
                  ))}
                </ol>
                <div className="mt-4 rounded-2xl bg-[#f7f6f3] px-4 py-3 text-[13.5px] leading-relaxed text-[#474d57] dark:bg-[#0c0d0f] dark:text-[#b3b8c0]">
                  {card.tip}
                </div>
              </div>
            ))}
          </div>
        </section>

        {/* Local LLM Engine Ports */}
        <section id="local-engines" className="scroll-mt-24">
          <div className="flex items-center gap-2.5">
            <CpuBoltIcon size={24} className="text-[#0b6b7d] dark:text-[#6ecfdd]" />
            <h2 className="text-[24px] font-semibold tracking-[-0.025em] text-[#15181d] sm:text-[28px] dark:text-[#ffffff]">
              {copy.localPorts.heading}
            </h2>
          </div>
          <p className="mt-2.5 max-w-3xl text-[15.5px] leading-[1.7] text-[#474d57] dark:text-[#b3b8c0]">
            {copy.localPorts.intro}
          </p>

          <div className="ceramic-card mt-6 overflow-x-auto rounded-[24px]">
            <table className="w-full min-w-[720px] border-collapse text-left text-[13.5px]">
              <thead>
                <tr className="border-b border-[#e5e3dd] bg-[#f2f1ed] dark:border-[#2c3037] dark:bg-[#0c0d0f]">
                  <th className="px-4 py-3.5 font-semibold text-[#15181d] dark:text-[#ffffff]">
                    {copy.localPorts.columns.backend}
                  </th>
                  <th className="px-4 py-3.5 font-semibold text-[#0b6b7d] dark:text-[#6ecfdd]">
                    {copy.localPorts.columns.port}
                  </th>
                  <th className="px-4 py-3.5 font-semibold text-[#474d57] dark:text-[#b3b8c0]">
                    {copy.localPorts.columns.verify}
                  </th>
                  <th className="px-4 py-3.5 font-semibold text-[#474d57] dark:text-[#b3b8c0]">
                    {copy.localPorts.columns.notes}
                  </th>
                </tr>
              </thead>
              <tbody className="divide-y divide-[#e5e3dd]/70 dark:divide-[#2c3037]">
                {copy.localPorts.rows.map((row) => (
                  <tr
                    key={row.backend}
                    className="align-top transition hover:bg-[#f7f6f3]/70 dark:hover:bg-[#22252a]/70"
                  >
                    <td className="px-4 py-3.5 font-semibold text-[#15181d] dark:text-[#ffffff]">
                      {row.backend}
                    </td>
                    <td className="px-4 py-3.5 font-mono text-[12.5px] font-medium text-[#0b6b7d] tabular-nums dark:text-[#6ecfdd]">
                      {row.port}
                    </td>
                    <td className="px-4 py-3.5 font-mono text-[12px] text-[#15181d]/85 dark:text-[#d6d9de]">
                      {row.verifyCmd}
                    </td>
                    <td className="px-4 py-3.5 text-[#474d57] dark:text-[#b3b8c0]">
                      {row.notes}
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        </section>

        {/* Security Vulnerability Disclosure */}
        <section id="security-disclosure" className="scroll-mt-24">
          <div className="rounded-[28px] border border-amber-300/80 bg-[#faf5e8] p-6 sm:p-8 dark:border-amber-800/60 dark:bg-[#261f14]">
            <div className="flex flex-wrap items-center gap-2">
              <span className="inline-flex items-center gap-1.5 rounded-full bg-amber-200/75 px-3 py-1 font-mono text-[11.5px] font-semibold text-amber-950 dark:bg-amber-900/50 dark:text-amber-100">
                <ShieldKeyholeIcon size={14} />
                <span>{copy.security.badge}</span>
              </span>
            </div>

            <h2 className="mt-3.5 text-[22px] font-semibold tracking-[-0.025em] text-[#15181d] sm:text-[26px] dark:text-amber-100">
              {copy.security.heading}
            </h2>
            <p className="mt-2.5 max-w-3xl text-[14.5px] leading-[1.7] text-[#474d57] dark:text-[#d6d9de]">
              {copy.security.body}
            </p>

            <ul className="mt-4 space-y-2.5">
              {copy.security.bullets.map((bullet) => (
                <li
                  key={bullet}
                  className="flex items-start gap-2.5 text-[14px] leading-[1.65] text-[#474d57] dark:text-[#d6d9de]"
                >
                  <CheckCircleIcon
                    size={16}
                    className="mt-0.5 shrink-0 text-amber-700 dark:text-amber-300"
                  />
                  <span>{bullet}</span>
                </li>
              ))}
            </ul>

            <div className="mt-6 flex flex-wrap gap-3">
              <a
                href={securityAdvisoryUrl}
                target="_blank"
                rel="noreferrer"
                className="inline-flex items-center gap-2 rounded-full bg-[#15181d] px-5 py-2.5 text-[13.5px] font-semibold text-[#ffffff] transition hover:bg-[#262d3c] dark:bg-[#ffffff] dark:text-[#101113] dark:hover:bg-white"
              >
                <span>{copy.security.advisoryCta}</span>
                <ArrowRightUpIcon size={14} />
              </a>
              <a
                href={`mailto:${securityEmail}`}
                className="inline-flex items-center gap-2 rounded-full border border-[#d6d3cb] bg-[#ffffff] px-5 py-2.5 font-mono text-[13px] font-semibold text-[#15181d] transition hover:border-[#0b6b7d]/45 hover:bg-[#ffffff] dark:border-[#383d45] dark:bg-[#22252a] dark:text-[#ffffff] dark:hover:border-[#6ecfdd]/60"
              >
                <span>{copy.security.emailCta}</span>
                <ArrowRightUpIcon size={14} />
              </a>
            </div>
          </div>
        </section>

        {/* Version & Platform Support Matrix */}
        <section id="platform-matrix" className="scroll-mt-24">
          <h2 className="text-[24px] font-semibold tracking-[-0.025em] text-[#15181d] sm:text-[28px] dark:text-[#ffffff]">
            {copy.matrix.heading}
          </h2>
          <p className="mt-2.5 max-w-3xl text-[15px] leading-[1.7] text-[#474d57] dark:text-[#b3b8c0]">
            {copy.matrix.intro}
          </p>

          <div className="ceramic-card mt-6 overflow-x-auto rounded-[24px]">
            <table className="w-full min-w-[740px] border-collapse text-left text-[13.5px]">
              <thead>
                <tr className="border-b border-[#e5e3dd] bg-[#f2f1ed] dark:border-[#2c3037] dark:bg-[#0c0d0f]">
                  <th className="px-4 py-3.5 font-semibold text-[#15181d] dark:text-[#ffffff]">
                    {copy.matrix.columns.platform}
                  </th>
                  <th className="px-4 py-3.5 font-semibold text-[#474d57] dark:text-[#b3b8c0]">
                    {copy.matrix.columns.arch}
                  </th>
                  <th className="px-4 py-3.5 font-semibold text-[#474d57] dark:text-[#b3b8c0]">
                    {copy.matrix.columns.channels}
                  </th>
                  <th className="px-4 py-3.5 font-semibold text-[#0b6b7d] dark:text-[#6ecfdd]">
                    {copy.matrix.columns.status}
                  </th>
                  <th className="px-4 py-3.5 font-semibold text-[#474d57] dark:text-[#b3b8c0]">
                    {copy.matrix.columns.permissions}
                  </th>
                </tr>
              </thead>
              <tbody className="divide-y divide-[#e5e3dd]/70 dark:divide-[#2c3037]">
                {copy.matrix.rows.map((row) => (
                  <tr key={row.platform} className="align-top">
                    <td className="px-4 py-3.5 font-semibold text-[#15181d] dark:text-[#ffffff]">
                      {row.platform}
                    </td>
                    <td className="px-4 py-3.5 font-mono text-[12px] text-[#474d57] dark:text-[#b3b8c0]">
                      {row.arch}
                    </td>
                    <td className="px-4 py-3.5 text-[#15181d]/85 dark:text-[#d6d9de]">
                      {row.channels}
                    </td>
                    <td className="px-4 py-3.5 font-semibold text-[#0b6b7d] dark:text-[#6ecfdd]">
                      {row.status}
                    </td>
                    <td className="px-4 py-3.5 text-[#474d57] dark:text-[#b3b8c0]">
                      {row.permissions}
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>

          <p className="ceramic-tray mt-4 rounded-2xl px-4 py-3 text-[13px] leading-relaxed text-[#474d57] dark:text-[#b3b8c0]">
            {copy.matrix.footprintFootnote}
          </p>
        </section>

        {/* Privacy Cross-Link Banner */}
        <section>
          <div className="flex flex-col items-start justify-between gap-5 rounded-[28px] bg-[#0b6b7d] p-6 text-white sm:flex-row sm:items-center sm:p-8 dark:bg-[#0d6373]">
            <div className="max-w-2xl">
              <h2 className="text-[20px] font-semibold tracking-tight text-white sm:text-[22px]">
                {copy.privacyBanner.title}
              </h2>
              <p className="mt-2 text-[14.5px] leading-relaxed text-blue-100">
                {copy.privacyBanner.body}
              </p>
            </div>
            <Link
              href={meta.privacyHref}
              className="inline-flex shrink-0 items-center gap-2 rounded-full bg-[#ffffff] px-5 py-2.5 text-[13.5px] font-semibold text-[#15181d] transition hover:bg-white"
            >
              <span>{copy.privacyBanner.cta}</span>
              <ArrowRightUpIcon size={14} />
            </Link>
          </div>
        </section>
      </div>
    </ComplianceShell>
  );
}
