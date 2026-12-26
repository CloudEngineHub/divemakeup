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
      <section className="ceramic-hero-surface border-b border-[#bddfe4] px-5 pt-12 pb-12 sm:px-6 sm:pt-16 sm:pb-14 dark:border-[#1c5469]">
        <div className="mx-auto max-w-[1040px]">
          <div className="flex flex-wrap items-center gap-2.5">
            <span className="inline-flex items-center gap-1.5 rounded-full bg-[#d3eff2] px-3 py-1 text-[12px] font-semibold text-[#075a70] dark:bg-[#17566c] dark:text-[#a4ebef]">
              <DevicesIcon size={15} />
              <span>{copy.badge}</span>
            </span>
            <span className="inline-flex items-center rounded-full border border-[#bddfe4] bg-[#f4fcfd]/90 px-3 py-1 font-mono text-[11.5px] font-medium text-[#2a5566] tabular-nums dark:border-[#1c5469] dark:bg-[#0b4a61]/90 dark:text-[#b9dae1]">
              Dive Makeup v{latestVersion} · Apache-2.0
            </span>
          </div>

          <h1 className="mt-5 text-[clamp(2.2rem,5vw,3.5rem)] leading-[1.08] font-semibold tracking-[-0.035em] text-[#063a50] dark:text-[#ffffff]">
            {copy.title}
          </h1>

          <p className="mt-4 max-w-3xl text-[16.5px] leading-[1.7] text-[#2a5566] dark:text-[#b9dae1]">
            {copy.subtitle}
          </p>

          {copy.localeNotice && (
            <div className="ceramic-card mt-5 rounded-2xl px-4 py-3 text-[13.5px] leading-relaxed text-[#2a5566] dark:text-[#b9dae1]">
              {copy.localeNotice}
            </div>
          )}

          {/* 4 Support Channel Cards */}
          <div className="mt-8 grid gap-4 sm:grid-cols-2 lg:grid-cols-4">
            <a
              href={issuesUrl}
              target="_blank"
              rel="noreferrer"
              className="ceramic-card group flex flex-col justify-between rounded-3xl p-5 transition hover:border-[#075a70]/45 dark:hover:border-[#a4ebef]/60"
            >
              <div>
                <div className="flex items-center justify-between">
                  <span className="font-mono text-[11px] font-semibold text-[#075a70] dark:text-[#a4ebef]">
                    {copy.channels.issues.badge}
                  </span>
                  <BugMinimalisticIcon
                    size={18}
                    className="text-[#075a70] dark:text-[#a4ebef]"
                  />
                </div>
                <h2 className="mt-2.5 text-[16.5px] font-semibold text-[#063a50] dark:text-[#ffffff]">
                  {copy.channels.issues.title}
                </h2>
                <p className="mt-1.5 text-[13px] leading-[1.6] text-[#2a5566] dark:text-[#b9dae1]">
                  {copy.channels.issues.body}
                </p>
              </div>
              <span className="mt-4 inline-flex items-center gap-1 text-[13px] font-semibold text-[#075a70] dark:text-[#a4ebef]">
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
              className="ceramic-card group flex flex-col justify-between rounded-3xl p-5 transition hover:border-[#075a70]/45 dark:hover:border-[#a4ebef]/60"
            >
              <div>
                <div className="flex items-center justify-between">
                  <span className="font-mono text-[11px] font-semibold text-[#3f6a78] dark:text-[#9cc3cc]">
                    {copy.channels.discussions.badge}
                  </span>
                  <GlobalIcon size={18} className="text-[#075a70] dark:text-[#a4ebef]" />
                </div>
                <h2 className="mt-2.5 text-[16.5px] font-semibold text-[#063a50] dark:text-[#ffffff]">
                  {copy.channels.discussions.title}
                </h2>
                <p className="mt-1.5 text-[13px] leading-[1.6] text-[#2a5566] dark:text-[#b9dae1]">
                  {copy.channels.discussions.body}
                </p>
              </div>
              <span className="mt-4 inline-flex items-center gap-1 text-[13px] font-semibold text-[#063a50] group-hover:text-[#075a70] dark:text-[#ffffff] dark:group-hover:text-[#a4ebef]">
                <span>{copy.channels.discussions.cta}</span>
                <ArrowRightUpIcon size={13} />
              </span>
            </a>

            <Link
              href={meta.docsHref}
              className="ceramic-card group flex flex-col justify-between rounded-3xl p-5 transition hover:border-[#075a70]/45 dark:hover:border-[#a4ebef]/60"
            >
              <div>
                <div className="flex items-center justify-between">
                  <span className="font-mono text-[11px] font-semibold text-[#3f6a78] dark:text-[#9cc3cc]">
                    {copy.channels.docs.badge}
                  </span>
                  <BookBookmarkIcon
                    size={18}
                    className="text-[#075a70] dark:text-[#a4ebef]"
                  />
                </div>
                <h2 className="mt-2.5 text-[16.5px] font-semibold text-[#063a50] dark:text-[#ffffff]">
                  {copy.channels.docs.title}
                </h2>
                <p className="mt-1.5 text-[13px] leading-[1.6] text-[#2a5566] dark:text-[#b9dae1]">
                  {copy.channels.docs.body}
                </p>
              </div>
              <span className="mt-4 inline-flex items-center gap-1 text-[13px] font-semibold text-[#063a50] group-hover:text-[#075a70] dark:text-[#ffffff] dark:group-hover:text-[#a4ebef]">
                <span>{copy.channels.docs.cta}</span>
                <ArrowRightUpIcon size={13} />
              </span>
            </Link>

            <a
              href={`mailto:${supportEmail}`}
              className="group flex flex-col justify-between rounded-3xl border border-[#a9d3da] bg-[#eef9fa] p-5 transition hover:border-[#075a70]/45 dark:border-[#24637a] dark:bg-[#125069] dark:hover:border-[#a4ebef]/60"
            >
              <div>
                <div className="flex items-center justify-between">
                  <span className="font-mono text-[11px] font-semibold text-[#2a5566] dark:text-[#b9dae1]">
                    {copy.channels.email.badge}
                  </span>
                  <ShieldCheckIcon
                    size={18}
                    className="text-[#063a50] dark:text-[#ffffff]"
                  />
                </div>
                <h2 className="mt-2.5 text-[16.5px] font-semibold text-[#063a50] dark:text-[#ffffff]">
                  {copy.channels.email.title}
                </h2>
                <p className="mt-1.5 text-[13px] leading-[1.6] text-[#2a5566] dark:text-[#b9dae1]">
                  {copy.channels.email.body}
                </p>
              </div>
              <span className="mt-4 inline-flex items-center gap-1 font-mono text-[12.5px] font-semibold text-[#063a50] group-hover:text-[#075a70] dark:text-[#ffffff] dark:group-hover:text-[#a4ebef]">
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
          <h2 className="text-[24px] font-semibold tracking-[-0.025em] text-[#063a50] sm:text-[28px] dark:text-[#ffffff]">
            {copy.troubleshootingHeading}
          </h2>
          <p className="mt-2.5 max-w-3xl text-[15.5px] leading-[1.7] text-[#2a5566] dark:text-[#b9dae1]">
            {copy.troubleshootingSubtitle}
          </p>

          <div className="mt-6 space-y-5">
            {copy.troubleshootCards.map((card) => (
              <div
                key={card.id}
                id={card.id}
                className="ceramic-card rounded-3xl p-6 sm:p-7"
              >
                <span className="inline-flex rounded-full bg-[#d3eff2] px-3 py-1 font-mono text-[11.5px] font-semibold text-[#075a70] dark:bg-[#17566c] dark:text-[#a4ebef]">
                  {card.badge}
                </span>
                <h3 className="mt-3 text-[19px] font-semibold tracking-tight text-[#063a50] dark:text-[#ffffff]">
                  {card.title}
                </h3>
                <ol className="mt-4 space-y-2.5">
                  {card.steps.map((step, idx) => (
                    <li
                      key={step}
                      className="flex items-start gap-3 text-[14.5px] leading-[1.65] text-[#2a5566] dark:text-[#b9dae1]"
                    >
                      <span className="mt-0.5 flex h-5 w-5 shrink-0 items-center justify-center rounded-full bg-[#d3eff2] font-mono text-[11px] font-semibold text-[#075a70] tabular-nums dark:bg-[#17566c] dark:text-[#a4ebef]">
                        {idx + 1}
                      </span>
                      <span>{step}</span>
                    </li>
                  ))}
                </ol>
                <div className="mt-4 rounded-2xl bg-[#eaf7f9] px-4 py-3 text-[13.5px] leading-relaxed text-[#2a5566] dark:bg-[#052f42] dark:text-[#b9dae1]">
                  {card.tip}
                </div>
              </div>
            ))}
          </div>
        </section>

        {/* Local LLM Engine Ports */}
        <section id="local-engines" className="scroll-mt-24">
          <div className="flex items-center gap-2.5">
            <CpuBoltIcon size={24} className="text-[#075a70] dark:text-[#a4ebef]" />
            <h2 className="text-[24px] font-semibold tracking-[-0.025em] text-[#063a50] sm:text-[28px] dark:text-[#ffffff]">
              {copy.localPorts.heading}
            </h2>
          </div>
          <p className="mt-2.5 max-w-3xl text-[15.5px] leading-[1.7] text-[#2a5566] dark:text-[#b9dae1]">
            {copy.localPorts.intro}
          </p>

          <div className="ceramic-card mt-6 overflow-x-auto rounded-[24px]">
            <table className="w-full min-w-[720px] border-collapse text-left text-[13.5px]">
              <thead>
                <tr className="border-b border-[#bddfe4] bg-[#dff2f5] dark:border-[#1c5469] dark:bg-[#052f42]">
                  <th className="px-4 py-3.5 font-semibold text-[#063a50] dark:text-[#ffffff]">
                    {copy.localPorts.columns.backend}
                  </th>
                  <th className="px-4 py-3.5 font-semibold text-[#075a70] dark:text-[#a4ebef]">
                    {copy.localPorts.columns.port}
                  </th>
                  <th className="px-4 py-3.5 font-semibold text-[#2a5566] dark:text-[#b9dae1]">
                    {copy.localPorts.columns.verify}
                  </th>
                  <th className="px-4 py-3.5 font-semibold text-[#2a5566] dark:text-[#b9dae1]">
                    {copy.localPorts.columns.notes}
                  </th>
                </tr>
              </thead>
              <tbody className="divide-y divide-[#bddfe4]/70 dark:divide-[#1c5469]">
                {copy.localPorts.rows.map((row) => (
                  <tr
                    key={row.backend}
                    className="align-top transition hover:bg-[#eaf7f9]/70 dark:hover:bg-[#17566c]/70"
                  >
                    <td className="px-4 py-3.5 font-semibold text-[#063a50] dark:text-[#ffffff]">
                      {row.backend}
                    </td>
                    <td className="px-4 py-3.5 font-mono text-[12.5px] font-medium text-[#075a70] tabular-nums dark:text-[#a4ebef]">
                      {row.port}
                    </td>
                    <td className="px-4 py-3.5 font-mono text-[12px] text-[#063a50]/85 dark:text-[#d3eff2]">
                      {row.verifyCmd}
                    </td>
                    <td className="px-4 py-3.5 text-[#2a5566] dark:text-[#b9dae1]">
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

            <h2 className="mt-3.5 text-[22px] font-semibold tracking-[-0.025em] text-[#063a50] sm:text-[26px] dark:text-amber-100">
              {copy.security.heading}
            </h2>
            <p className="mt-2.5 max-w-3xl text-[14.5px] leading-[1.7] text-[#2a5566] dark:text-[#d3eff2]">
              {copy.security.body}
            </p>

            <ul className="mt-4 space-y-2.5">
              {copy.security.bullets.map((bullet) => (
                <li
                  key={bullet}
                  className="flex items-start gap-2.5 text-[14px] leading-[1.65] text-[#2a5566] dark:text-[#d3eff2]"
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
                className="inline-flex items-center gap-2 rounded-full bg-[#063a50] px-5 py-2.5 text-[13.5px] font-semibold text-[#f4fcfd] transition hover:bg-[#262d3c] dark:bg-[#ffffff] dark:text-[#063a50] dark:hover:bg-white"
              >
                <span>{copy.security.advisoryCta}</span>
                <ArrowRightUpIcon size={14} />
              </a>
              <a
                href={`mailto:${securityEmail}`}
                className="inline-flex items-center gap-2 rounded-full border border-[#a9d3da] bg-[#f4fcfd] px-5 py-2.5 font-mono text-[13px] font-semibold text-[#063a50] transition hover:border-[#075a70]/45 hover:bg-[#fafeff] dark:border-[#24637a] dark:bg-[#17566c] dark:text-[#ffffff] dark:hover:border-[#a4ebef]/60"
              >
                <span>{copy.security.emailCta}</span>
                <ArrowRightUpIcon size={14} />
              </a>
            </div>
          </div>
        </section>

        {/* Version & Platform Support Matrix */}
        <section id="platform-matrix" className="scroll-mt-24">
          <h2 className="text-[24px] font-semibold tracking-[-0.025em] text-[#063a50] sm:text-[28px] dark:text-[#ffffff]">
            {copy.matrix.heading}
          </h2>
          <p className="mt-2.5 max-w-3xl text-[15px] leading-[1.7] text-[#2a5566] dark:text-[#b9dae1]">
            {copy.matrix.intro}
          </p>

          <div className="ceramic-card mt-6 overflow-x-auto rounded-[24px]">
            <table className="w-full min-w-[740px] border-collapse text-left text-[13.5px]">
              <thead>
                <tr className="border-b border-[#bddfe4] bg-[#dff2f5] dark:border-[#1c5469] dark:bg-[#052f42]">
                  <th className="px-4 py-3.5 font-semibold text-[#063a50] dark:text-[#ffffff]">
                    {copy.matrix.columns.platform}
                  </th>
                  <th className="px-4 py-3.5 font-semibold text-[#2a5566] dark:text-[#b9dae1]">
                    {copy.matrix.columns.arch}
                  </th>
                  <th className="px-4 py-3.5 font-semibold text-[#2a5566] dark:text-[#b9dae1]">
                    {copy.matrix.columns.channels}
                  </th>
                  <th className="px-4 py-3.5 font-semibold text-[#075a70] dark:text-[#a4ebef]">
                    {copy.matrix.columns.status}
                  </th>
                  <th className="px-4 py-3.5 font-semibold text-[#2a5566] dark:text-[#b9dae1]">
                    {copy.matrix.columns.permissions}
                  </th>
                </tr>
              </thead>
              <tbody className="divide-y divide-[#bddfe4]/70 dark:divide-[#1c5469]">
                {copy.matrix.rows.map((row) => (
                  <tr key={row.platform} className="align-top">
                    <td className="px-4 py-3.5 font-semibold text-[#063a50] dark:text-[#ffffff]">
                      {row.platform}
                    </td>
                    <td className="px-4 py-3.5 font-mono text-[12px] text-[#2a5566] dark:text-[#b9dae1]">
                      {row.arch}
                    </td>
                    <td className="px-4 py-3.5 text-[#063a50]/85 dark:text-[#d3eff2]">
                      {row.channels}
                    </td>
                    <td className="px-4 py-3.5 font-semibold text-[#075a70] dark:text-[#a4ebef]">
                      {row.status}
                    </td>
                    <td className="px-4 py-3.5 text-[#2a5566] dark:text-[#b9dae1]">
                      {row.permissions}
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>

          <p className="ceramic-tray mt-4 rounded-2xl px-4 py-3 text-[13px] leading-relaxed text-[#2a5566] dark:text-[#b9dae1]">
            {copy.matrix.footprintFootnote}
          </p>
        </section>

        {/* Privacy Cross-Link Banner */}
        <section>
          <div className="flex flex-col items-start justify-between gap-5 rounded-[28px] bg-[#075a70] p-6 text-white sm:flex-row sm:items-center sm:p-8 dark:bg-[#0f6d82]">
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
              className="inline-flex shrink-0 items-center gap-2 rounded-full bg-[#f4fcfd] px-5 py-2.5 text-[13.5px] font-semibold text-[#063a50] transition hover:bg-white"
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
