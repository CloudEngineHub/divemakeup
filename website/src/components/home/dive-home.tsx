'use client';

import { useEffect, useState, type ReactNode } from 'react';
import Link from 'next/link';
import { SiteHeader } from '@/components/layout/site-header';
import { SiteFooter } from '@/components/layout/site-footer';
import { latestReleaseUrl, latestVersion, repoUrl } from '@/lib/shared';
import { SITE_LOCALE_META, type SiteLocale } from '@/lib/site-locales';
import { getHomeCopy } from '@/lib/home-i18n';
import { getDiveCopy } from '@/lib/dive-copy';
import type { DiveCopy } from '@/lib/dive-copy-types';
import { IslandDemo } from './island-demo';
import { Mascot, Waves } from './mascot';

const MCP_SNIPPET = `{
  "mcpServers": {
    "dive-makeup": {
      "command": "dive-launcher",
      "args": ["--mcp-stdio"]
    }
  }
}`;

// Where each card of the feature map dives to.
const GROUP_TARGETS = ['island', 'ways', 'safety', 'models', 'privacy', 'extend'];

const PLATFORMS = [
  'Alibaba Bailian', 'OpenRouter', 'OpenCode Go', 'Gemini', 'OpenAI', 'Doubao', 'DeepSeek', 'MOSS',
  'SiliconFlow', 'ModelScope', 'BigModel', 'Ollama', 'LM Studio', 'Lemonade', 'oMLX', 'llama.cpp',
];

// Screenshot sizes in CSS pixels; the files are rendered at twice that.
const SHOT_SIZE = {
  welcome: [680, 600], guide: [860, 580], 'quick-settings': [368, 658], 'your-ai': [368, 602],
  models: [920, 640], privacy: [920, 640], screen: [920, 640],
  'island-idle': [288, 56], 'island-listening': [288, 56], 'island-thinking': [288, 56], 'island-working': [288, 56], 'island-reply': [520, 118],
} as const;

type ShotName = keyof typeof SHOT_SIZE;

const ISLAND_STATES: ShotName[] = ['island-idle', 'island-listening', 'island-thinking', 'island-working', 'island-reply'];

export function DiveHome({ locale }: { locale: SiteLocale }) {
  const copy = getHomeCopy(locale);
  const dive = getDiveCopy(locale);
  const meta = SITE_LOCALE_META[locale];

  const shot = (name: ShotName, alt: string, options: { deep?: boolean; className?: string } = {}) => {
    const [width, height] = SHOT_SIZE[name];
    const image = (mode: 'light' | 'dark', visibility: string) => (
      <img
        src={`/shots/${locale}/${name}-${mode}.webp`}
        alt={alt}
        width={width}
        height={height}
        loading="lazy"
        className={`h-auto max-w-full ${visibility} ${options.className ?? ''}`}
      />
    );
    // Deep sections are dark in both themes, so they always take the dark capture.
    return options.deep ? image('dark', 'block') : (
      <>
        {image('light', 'block dark:hidden')}
        {image('dark', 'hidden dark:block')}
      </>
    );
  };

  return (
    <div className="dm-page min-h-screen bg-dm-canvas text-dm-ink">
      <SiteHeader locale={locale} activePage="home" />
      <DepthGauge labels={dive.depth} />

      {/* Surface: the promise and a demo to try. */}
      <section id="surface" className="dm-sky relative overflow-hidden px-5 pt-14 sm:px-6 sm:pt-20">
        <div className="relative z-10 mx-auto max-w-[900px] text-center">
          <Mascot mood="done" className="dm-float mx-auto h-20 w-auto sm:h-24" />
          <h1 className="mt-5 text-balance text-[clamp(2.6rem,7vw,5.2rem)] leading-[1.04] font-semibold tracking-[-0.035em]">
            {dive.hero.title}
            <br />
            <span className="text-dm-accent">{dive.hero.titleAccent}</span>
          </h1>
          <p className="mx-auto mt-6 max-w-2xl text-balance text-[17px] leading-[1.7] text-dm-ink-2">{dive.hero.sub}</p>
          <div className="mt-8 flex flex-wrap items-center justify-center gap-3">
            <DownloadButton label={dive.hero.download} />
            <a href={repoUrl} target="_blank" rel="noreferrer" className="dm-button-quiet">
              {dive.hero.github}
            </a>
          </div>
          <p className="mt-4 text-[13px] font-medium text-dm-muted">
            {dive.hero.meta} · v{latestVersion}
          </p>
        </div>

        <div id="live-demo" className="relative z-10 mx-auto mt-14 max-w-[880px] scroll-mt-24">
          <h2 className="mb-4 text-center text-[13px] font-semibold text-dm-muted">{dive.demo.title}</h2>
          <IslandDemo demo={dive.demo} stopLabel={copy.interactive.liveBarStop} />
        </div>
        <Waves className="dm-waves-to-shallow relative mt-6 -mx-6 h-24" />
      </section>

      {/* Feature map: everything on one page. */}
      <Section id="how" tone="shallow" title={dive.map.title} sub={dive.map.sub}>
        <div className="mt-10 grid gap-4 sm:grid-cols-2 lg:grid-cols-3">
          {dive.map.groups.map((group, index) => (
            <a key={group.name} href={`#${GROUP_TARGETS[index]}`} className="dm-card dm-card-link group flex flex-col p-6">
              <span className="flex items-center justify-between">
                <span className="text-[19px] font-semibold tracking-tight">{group.name}</span>
                <span className="text-dm-accent transition-transform group-hover:translate-y-1" aria-hidden="true">↓</span>
              </span>
              <ul className="mt-4 space-y-3">
                {group.items.map((item) => (
                  <li key={item.t} className="flex gap-2.5">
                    <span className="dm-bubble" aria-hidden="true" />
                    <span>
                      <span className="block text-[14px] font-semibold">{item.t}</span>
                      <span className="block text-[13px] leading-relaxed text-dm-muted">{item.d}</span>
                    </span>
                  </li>
                ))}
              </ul>
            </a>
          ))}
        </div>
      </Section>

      <Section id="ways" tone="shallow" title={dive.ways.title} sub={dive.ways.sub}>
        <div className="mt-10 grid gap-6 lg:grid-cols-2">
          <figure className="dm-card overflow-hidden p-5 sm:p-7">
            <figcaption>
              <h3 className="text-[21px] font-semibold tracking-tight">{dive.ways.doTitle}</h3>
              <p className="mt-2 text-[14.5px] leading-relaxed text-dm-ink-2">{dive.ways.doBody}</p>
            </figcaption>
            <div className="dm-frame mt-5">{shot('welcome', dive.ways.doTitle, { className: 'w-full' })}</div>
          </figure>
          <figure className="dm-card overflow-hidden p-5 sm:p-7">
            <figcaption>
              <h3 className="text-[21px] font-semibold tracking-tight">{dive.ways.showTitle}</h3>
              <p className="mt-2 text-[14.5px] leading-relaxed text-dm-ink-2">{dive.ways.showBody}</p>
            </figcaption>
            <div className="dm-frame mt-5">{shot('guide', dive.ways.showTitle, { className: 'w-full' })}</div>
          </figure>
        </div>
      </Section>

      <Section id="island" tone="mid" title={dive.island.title} sub={dive.island.sub}>
        <IslandStates dive={dive} renderShot={(name, alt) => shot(name, alt)} />
      </Section>

      <Section id="safety" tone="deep" title={dive.safety.title} sub={dive.safety.sub}>
        <div className="mt-10 grid items-start gap-6 lg:grid-cols-[1fr_368px]">
          <div className="space-y-6">
            <SafetyModes safety={dive.safety} />
            <ApprovalTry card={copy.interactive.approvalCard} />
          </div>
          <div className="mx-auto w-full max-w-[368px]">{shot('quick-settings', dive.safety.title, { deep: true, className: 'w-full' })}</div>
        </div>
      </Section>

      <Section id="models" tone="shallow" title={dive.models.title} sub={dive.models.sub}>
        <div className="mt-10 grid items-start gap-6 lg:grid-cols-[1fr_368px]">
          <div className="space-y-6">
            <div className="grid gap-4 sm:grid-cols-2">
              {dive.models.points.map((point) => (
                <div key={point.t} className="dm-card p-5">
                  <h3 className="text-[15.5px] font-semibold">{point.t}</h3>
                  <p className="mt-1.5 text-[13.5px] leading-relaxed text-dm-muted">{point.d}</p>
                </div>
              ))}
            </div>
            <div className="dm-frame">{shot('models', dive.models.title, { className: 'w-full' })}</div>
          </div>
          <div className="mx-auto w-full max-w-[368px]">{shot('your-ai', dive.models.title, { className: 'w-full' })}</div>
        </div>
        <ul className="mt-8 flex flex-wrap justify-center gap-2" aria-label={copy.ecosystemLabel}>
          {PLATFORMS.map((name) => (
            <li key={name} className="rounded-full border border-dm-border bg-dm-surface px-3.5 py-1.5 text-[13px] font-semibold text-dm-ink-2">
              {name}
            </li>
          ))}
        </ul>
      </Section>

      <Section id="privacy" tone="deep" title={dive.privacy.title} sub={dive.privacy.sub}>
        <div className="mt-10 grid items-start gap-6 lg:grid-cols-[360px_1fr]">
          <ul className="space-y-3">
            {dive.privacy.points.map((point) => (
              <li key={point.t} className="dm-card p-4">
                <h3 className="text-[15px] font-semibold">{point.t}</h3>
                <p className="mt-1 text-[13.5px] leading-relaxed text-dm-muted">{point.d}</p>
              </li>
            ))}
          </ul>
          <div className="space-y-4">
            <div className="dm-frame">{shot('screen', dive.privacy.points[0].t, { deep: true, className: 'w-full' })}</div>
            <div className="dm-frame">{shot('privacy', dive.privacy.title, { deep: true, className: 'w-full' })}</div>
          </div>
        </div>
      </Section>

      <Section id="extend" tone="mid" title={dive.extend.title} sub={dive.extend.sub}>
        <div className="mt-10 grid gap-4 lg:grid-cols-3">
          <div className="dm-card flex flex-col p-6">
            <h3 className="text-[18px] font-semibold">{dive.extend.skills.t}</h3>
            <p className="mt-2 text-[14px] leading-relaxed text-dm-ink-2">{dive.extend.skills.d}</p>
            <Link href={meta.skillsHref} className="mt-auto pt-4 text-[14px] font-semibold text-dm-accent">
              {dive.extend.skillsLink} →
            </Link>
          </div>
          <McpCard title={dive.extend.mcp.t} body={dive.extend.mcp.d} copyLabel={copy.downloads.copyBtn} copiedLabel={copy.downloads.copiedBtn} />
          <div className="dm-card flex flex-col p-6">
            <h3 className="text-[18px] font-semibold">{dive.extend.replay.t}</h3>
            <p className="mt-2 text-[14px] leading-relaxed text-dm-ink-2">{dive.extend.replay.d}</p>
            <ol className="mt-4 space-y-1.5" aria-hidden="true">
              {dive.demo.scenarios[0].steps.map((label, index) => (
                <li key={label} className="dm-step dm-step-done bg-dm-subtle">
                  <span className="dm-step-dot">{index + 1}</span>
                  <span className="min-w-0 flex-1 text-[13px] font-medium">{label}</span>
                  <span className="text-[14px] text-dm-accent">↩</span>
                </li>
              ))}
            </ol>
          </div>
        </div>
      </Section>

      <Section id="compare" tone="shallow" title={copy.compare.title} sub={copy.compare.subtitle}>
        <div className="dm-card mt-10 overflow-x-auto">
          <table className="w-full min-w-[640px] border-collapse text-left text-[14px]">
            <thead>
              <tr className="border-b border-dm-border bg-dm-subtle">
                <th className="px-5 py-4 font-semibold text-dm-muted">{copy.compare.colDim}</th>
                <th className="px-5 py-4 font-semibold text-dm-muted">{copy.compare.colClosed}</th>
                <th className="px-5 py-4 font-semibold text-dm-accent">{copy.compare.colDive}</th>
              </tr>
            </thead>
            <tbody>
              {copy.compare.rows.map(([dimension, closed, open]) => (
                <tr key={dimension} className="border-b border-dm-border last:border-0">
                  <td className="px-5 py-3.5 font-semibold">{dimension}</td>
                  <td className="px-5 py-3.5 text-dm-muted">{closed}</td>
                  <td className="px-5 py-3.5 font-medium">{open}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      </Section>

      <Downloads copy={copy.downloads} docsHref={meta.docsHref} />

      <Section id="faq" tone="abyss" title={copy.faq.title}>
        <div className="mx-auto mt-8 max-w-[760px] divide-y divide-dm-border border-y border-dm-border">
          {copy.faq.items.map((item, index) => (
            <details key={item.q} open={index === 0} className="group py-4">
              <summary className="flex cursor-pointer list-none items-center justify-between gap-4 text-[16px] font-semibold">
                {item.q}
                <span className="text-dm-muted transition-transform group-open:rotate-45" aria-hidden="true">+</span>
              </summary>
              <p className="mt-2.5 text-[14.5px] leading-[1.75] text-dm-ink-2">{item.a}</p>
            </details>
          ))}
        </div>
      </Section>

      <SiteFooter locale={locale} activePage="home" />
    </div>
  );
}

function Section({ id, tone, title, sub, children }: { id: string; tone: 'shallow' | 'mid' | 'deep' | 'abyss'; title: string; sub?: string; children: ReactNode }) {
  return (
    <section id={id} className={`dm-tone-${tone} scroll-mt-16 bg-dm-canvas px-5 py-18 text-dm-ink sm:px-6 sm:py-24`}>
      <div className="mx-auto max-w-[1080px]">
        <header className="mx-auto max-w-2xl text-center">
          <h2 className="text-balance text-[clamp(1.9rem,4.2vw,3rem)] leading-[1.12] font-semibold tracking-[-0.03em]">{title}</h2>
          {sub && <p className="mt-3 text-balance text-[15.5px] leading-[1.7] text-dm-ink-2">{sub}</p>}
        </header>
        {children}
      </div>
    </section>
  );
}

function DownloadButton({ label }: { label: string }) {
  const [os, setOs] = useState('');
  useEffect(() => {
    const agent = navigator.userAgent;
    setOs(/Mac OS X|Macintosh/.test(agent) && !/iPhone|iPad/.test(agent) ? 'macOS' : /Windows/.test(agent) ? 'Windows' : /Linux/.test(agent) && !/Android/.test(agent) ? 'Linux' : '');
  }, []);
  return (
    <a href={latestReleaseUrl} target="_blank" rel="noreferrer" className="dm-button">
      {label}
      {os && <span className="opacity-75">· {os}</span>}
    </a>
  );
}

/** A diver's depth gauge down the left edge: where you are, and a way to jump. */
function DepthGauge({ labels }: { labels: DiveCopy['depth'] }) {
  const stops = [
    ['surface', labels.surface], ['how', labels.map], ['ways', labels.ways], ['island', labels.island], ['safety', labels.safety],
    ['models', labels.models], ['privacy', labels.privacy], ['extend', labels.extend], ['platforms', labels.download],
  ] as const;
  const [active, setActive] = useState('surface');

  useEffect(() => {
    // The stop whose section crosses the middle of the screen is the current one.
    const observer = new IntersectionObserver(
      (entries) => entries.forEach((entry) => entry.isIntersecting && setActive(entry.target.id)),
      { rootMargin: '-48% 0px -48% 0px' },
    );
    document.querySelectorAll('.dm-page section[id]').forEach((node) => observer.observe(node));
    return () => observer.disconnect();
  }, []);

  return (
    <nav className="dm-gauge" aria-label={labels.surface}>
      {stops.map(([id, label], index) => (
        <a key={id} href={`#${id}`} className={active === id ? 'dm-gauge-on' : ''} aria-current={active === id ? 'location' : undefined}>
          <span className="dm-gauge-depth">{index * 5} m</span>
          <span className="dm-gauge-dot" aria-hidden="true" />
          <span className="dm-gauge-label">{label}</span>
        </a>
      ))}
    </nav>
  );
}

function IslandStates({ dive, renderShot }: { dive: DiveCopy; renderShot: (name: ShotName, alt: string) => ReactNode }) {
  const [selected, setSelected] = useState(1);
  const state = dive.island.states[selected];
  return (
    <div className="mt-10">
      <div className="flex flex-wrap justify-center gap-2" role="group" aria-label={dive.island.title}>
        {dive.island.states.map((item, index) => (
          <button key={item.t} type="button" aria-pressed={index === selected} onClick={() => setSelected(index)} className={`dm-chip ${index === selected ? 'dm-chip-on' : ''}`}>
            {item.t}
          </button>
        ))}
      </div>
      <div className="dm-pool relative mt-6 flex min-h-[230px] flex-col items-center justify-center gap-6 overflow-hidden rounded-[32px] px-6 py-10">
        <div className="relative z-10 flex min-h-[118px] items-center justify-center">{renderShot(ISLAND_STATES[selected], state.t)}</div>
        <p className="relative z-10 max-w-md text-balance text-center text-[15px] font-medium text-dm-ink-2" aria-live="polite">{state.d}</p>
        <Waves className="absolute inset-x-0 bottom-0 h-20 opacity-70" />
      </div>
    </div>
  );
}

function SafetyModes({ safety }: { safety: DiveCopy['safety'] }) {
  const [mode, setMode] = useState(1);
  // Per mode: what happens to searching, form filling, deleting and paying.
  const verdicts = [['go', 'go', 'go', 'go'], ['go', 'go', 'ask', 'ask'], ['ask', 'ask', 'ask', 'ask'], ['no', 'no', 'no', 'no']] as const;
  return (
    <div className="dm-card p-5 sm:p-6">
      <div className="grid grid-cols-2 gap-1 rounded-2xl bg-dm-subtle p-1 sm:grid-cols-4" role="group" aria-label={safety.title}>
        {safety.modes.map((label, index) => (
          <button
            key={label}
            type="button"
            aria-pressed={index === mode}
            onClick={() => setMode(index)}
            className={`rounded-xl px-2 py-2.5 text-[13.5px] font-semibold transition ${index === mode ? (index === 0 ? 'bg-[#b42318] text-white' : 'bg-dm-cta text-dm-on-cta') : 'text-dm-ink-2 hover:bg-dm-surface'}`}
          >
            {label}
          </button>
        ))}
      </div>
      <p className="mt-3 min-h-[3.2em] text-[14px] leading-relaxed text-dm-ink-2">{safety.modeDesc[mode]}</p>
      <ul className="mt-3 divide-y divide-dm-border" aria-live="polite">
        {safety.actions.map((action, index) => {
          const verdict = verdicts[mode][index];
          return (
            <li key={action} className="flex items-center justify-between gap-3 py-2.5">
              <span className="text-[14px] font-medium">{action}</span>
              <span className={`dm-verdict dm-verdict-${verdict}`}>{safety[verdict]}</span>
            </li>
          );
        })}
      </ul>
      <p className="mt-3 border-t border-dm-border pt-3 text-[12.5px] leading-relaxed text-dm-muted">{safety.floor}</p>
    </div>
  );
}

type ApprovalCopy = ReturnType<typeof getHomeCopy>['interactive']['approvalCard'];

/** The separate approval window: it accepts only a press held long enough. */
function ApprovalTry({ card }: { card: ApprovalCopy }) {
  const [state, setState] = useState<'idle' | 'arming' | 'approved'>('idle');
  return (
    <div className="dm-approval p-5 sm:p-6">
      <h3 className="text-[15.5px] font-semibold">{card.title}</h3>
      <div className="mt-3 rounded-xl bg-white/8 p-3.5">
        <p className="text-[14.5px] font-semibold">{card.action}</p>
        <p className="mt-1 font-mono text-[11.5px] opacity-75">{card.target}</p>
      </div>
      <button
        type="button"
        onClick={() => {
          if (state === 'approved') return setState('idle');
          if (state === 'arming') return;
          setState('arming');
          window.setTimeout(() => setState('approved'), 350);
        }}
        className={`mt-4 rounded-lg px-4 py-2.5 text-[13.5px] font-semibold transition ${state === 'approved' ? 'bg-[#4ccf8a] text-[#0c2a1c]' : 'bg-[#ffb020] text-[#1c1f26]'}`}
      >
        {state === 'idle' ? card.idleBtn : state === 'arming' ? card.armingBtn : card.approvedBtn}
      </button>
      <p className="mt-3 text-[12.5px] opacity-70">{card.stopNotice}</p>
    </div>
  );
}

function McpCard({ title, body, copyLabel, copiedLabel }: { title: string; body: string; copyLabel: string; copiedLabel: string }) {
  const [copied, setCopied] = useState(false);
  return (
    <div className="dm-card flex flex-col p-6">
      <div className="flex items-center justify-between gap-2">
        <h3 className="text-[18px] font-semibold">{title}</h3>
        <button
          type="button"
          onClick={() => {
            navigator.clipboard?.writeText(MCP_SNIPPET).catch(() => {});
            setCopied(true);
            window.setTimeout(() => setCopied(false), 1800);
          }}
          className="rounded-full bg-dm-subtle px-3 py-1 text-[12px] font-semibold text-dm-accent"
        >
          {copied ? copiedLabel : copyLabel}
        </button>
      </div>
      <p className="mt-2 text-[14px] leading-relaxed text-dm-ink-2">{body}</p>
      <pre className="mt-4 overflow-x-auto rounded-xl bg-dm-subtle p-3 font-mono text-[11.5px] leading-relaxed">
        <code>{MCP_SNIPPET}</code>
      </pre>
    </div>
  );
}

type DownloadCopy = ReturnType<typeof getHomeCopy>['downloads'];

function Downloads({ copy, docsHref }: { copy: DownloadCopy; docsHref: string }) {
  const systems = [['macos', 'macOS 14+'], ['windows', 'Windows 10/11'], ['linux', 'Linux']] as const;
  return (
    <section id="platforms" className="dm-tone-abyss relative scroll-mt-16 overflow-hidden bg-dm-canvas px-5 pt-24 pb-10 text-dm-ink sm:px-6">
      <div className="mx-auto max-w-[1080px] text-center">
        <Mascot mood="listening" className="dm-float mx-auto h-16 w-auto" />
        <h2 className="mt-4 text-balance text-[clamp(1.9rem,4.2vw,3rem)] font-semibold tracking-[-0.03em]">{copy.title}</h2>
        <p className="mx-auto mt-3 max-w-xl text-[15px] text-dm-ink-2">{copy.subtitle}</p>
        <div className="mt-10 grid gap-4 text-left md:grid-cols-3">
          {systems.map(([key, label]) => (
            <a key={key} href={latestReleaseUrl} target="_blank" rel="noreferrer" className="dm-card dm-card-link flex flex-col p-6">
              <span className="text-[19px] font-semibold">{label}</span>
              <span className="mt-2 text-[13.5px] leading-relaxed text-dm-muted">{copy.osDesc[key]}</span>
              <span className="mt-auto pt-4 text-[14px] font-semibold text-dm-accent">{copy.downloadBtn} →</span>
            </a>
          ))}
        </div>
        <Link href={docsHref} className="dm-button-quiet mt-8 inline-flex">
          {copy.docsBtn}
        </Link>
      </div>
    </section>
  );
}
