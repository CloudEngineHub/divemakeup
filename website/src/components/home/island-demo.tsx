'use client';

import { useCallback, useEffect, useRef, useState } from 'react';
import type { DiveCopy } from '@/lib/dive-copy-types';
import { Mascot, type Mood } from './mascot';

/*
 * A scripted walk through one request: the island listens, thinks, works through three steps on a
 * mock window and reports. Nothing here calls a model.
 */
type Phase = 'idle' | 'listening' | 'thinking' | 'step' | 'confirm' | 'done' | 'denied';

type State = { phase: Phase; step: number; typed: number };

const IDLE: State = { phase: 'idle', step: 0, typed: 0 };

// Where the AI pointer rests for each scenario and step, in percent of the mock window.
const POINTER: [number, number][][] = [
  [[86, 9], [80, 33], [56, 78]],
  [[62, 45], [82, 45], [50, 77]],
  [[30, 34], [30, 58], [40, 52]],
];

export function IslandDemo({ demo, stopLabel }: { demo: DiveCopy['demo']; stopLabel: string }) {
  const [scene, setScene] = useState(0);
  const [state, setState] = useState<State>(IDLE);
  const timers = useRef<number[]>([]);
  const root = useRef<HTMLDivElement>(null);
  const played = useRef(false);
  const script = demo.scenarios[scene];

  const clear = useCallback(() => {
    timers.current.forEach((id) => window.clearTimeout(id));
    timers.current = [];
  }, []);

  const later = useCallback((ms: number, next: State) => {
    timers.current.push(window.setTimeout(() => setState(next), ms));
  }, []);

  const play = useCallback(
    (index: number) => {
      played.current = true;
      clear();
      setScene(index);
      const said = demo.scenarios[index].said;
      const length = Array.from(said).length;
      // Deleting files stops to ask; the other two run straight through.
      const asks = index === 2;
      if (window.matchMedia('(prefers-reduced-motion: reduce)').matches) {
        setState({ phase: asks ? 'confirm' : 'done', step: 2, typed: length });
        return;
      }
      setState({ phase: 'listening', step: 0, typed: 0 });
      let at = 250;
      for (let i = 1; i <= length; i++) later((at += 55), { phase: 'listening', step: 0, typed: i });
      later((at += 600), { phase: 'thinking', step: 0, typed: length });
      later((at += 900), { phase: 'step', step: 0, typed: length });
      later((at += 1300), { phase: 'step', step: 1, typed: length });
      later((at += 1300), { phase: 'step', step: 2, typed: length });
      later((at += 1300), { phase: asks ? 'confirm' : 'done', step: 2, typed: length });
    },
    [clear, demo.scenarios, later],
  );

  // Play the first scenario once, when the stage is on screen.
  useEffect(() => {
    const node = root.current;
    if (!node) return;
    const seen = new IntersectionObserver(
      ([entry]) => {
        if (entry.isIntersecting) {
          seen.disconnect();
          // A visitor who already picked a scenario keeps it.
          if (!played.current) play(0);
        }
      },
      { threshold: 0.45 },
    );
    seen.observe(node);
    return () => {
      seen.disconnect();
      clear();
    };
  }, [play, clear]);

  const { phase, step } = state;
  const mood: Mood = phase === 'listening' ? 'listening' : phase === 'thinking' ? 'thinking' : phase === 'step' || phase === 'confirm' ? 'working' : phase === 'done' ? 'done' : 'idle';
  const heard = Array.from(script.said).slice(0, state.typed).join('');
  const islandText =
    phase === 'idle' ? demo.idle
    : phase === 'listening' ? heard || demo.listening
    : phase === 'thinking' ? demo.thinking
    : phase === 'done' ? script.result
    : phase === 'denied' ? demo.denied
    : script.steps[step];
  const working = phase === 'step' || phase === 'confirm';
  const running = working || phase === 'thinking' || phase === 'listening';
  // A refused deletion stops at the third step, which was never carried out.
  const reached = working ? step : phase === 'done' ? 3 : phase === 'denied' ? 2 : -1;
  const stop = () => {
    clear();
    setState(IDLE);
  };
  const pointer = working ? POINTER[scene][step] : null;

  return (
    <div ref={root}>
      <div className="flex flex-wrap items-center justify-center gap-2" role="group" aria-label={demo.title}>
        {demo.scenarios.map((item, index) => (
          <button
            key={item.chip}
            type="button"
            aria-pressed={index === scene}
            onClick={() => play(index)}
            className={`dm-chip ${index === scene ? 'dm-chip-on' : ''}`}
          >
            {item.chip}
          </button>
        ))}
      </div>

      <div className="dm-stage relative mt-5 overflow-hidden rounded-[28px] px-3 pt-4 pb-5 sm:px-8">
        {/* The island, as it floats over the desktop. */}
        <div className="relative mx-auto max-w-[520px] pt-3" aria-live="polite">
          <div className={`dm-island ${phase === 'listening' ? 'dm-island-high' : ''} ${phase === 'thinking' || working ? 'dm-island-busy' : ''}`}>
            <span className="dm-island-water" aria-hidden="true" />
            <Mascot mood={mood} className="dm-island-diver" />
            <span className="relative min-w-0 flex-1 truncate text-[14px] font-semibold">{islandText}</span>
            {working && (
              <span className="relative shrink-0 text-[12px] font-medium text-dm-muted tabular-nums">
                {demo.step.replace('{n}', String(step + 1))}
              </span>
            )}
            <button
              type="button"
              aria-label={running ? stopLabel : demo.replay}
              onClick={() => (running ? stop() : play(scene))}
              className="relative flex h-8 w-8 shrink-0 items-center justify-center rounded-full bg-dm-cta text-dm-on-cta"
            >
              {working || phase === 'thinking' || phase === 'listening' ? (
                <span className="h-2.5 w-2.5 rounded-[3px] bg-current" />
              ) : (
                <svg viewBox="0 0 24 24" className="h-4 w-4" fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round">
                  <rect x="9" y="3" width="6" height="11" rx="3" />
                  <path d="M6 11a6 6 0 0 0 12 0M12 17v4" />
                </svg>
              )}
            </button>
          </div>
        </div>

        <div className="mt-4 grid gap-4 lg:grid-cols-[1fr_230px]">
          <div className="dm-window relative min-h-[270px]">
            <div className="dm-window-bar">
              <span className="flex gap-1.5" aria-hidden="true">
                <i className="h-2.5 w-2.5 rounded-full bg-[#ff6f61]" />
                <i className="h-2.5 w-2.5 rounded-full bg-[#ffc14d]" />
                <i className="h-2.5 w-2.5 rounded-full bg-[#4ccf8a]" />
              </span>
              <span className="text-[12px] font-semibold">
                {scene === 0 ? demo.photo.app : scene === 1 ? demo.sheet.app : demo.files.app}
              </span>
              <span
                className={`ml-auto rounded-lg px-2.5 py-1 text-[11.5px] font-semibold ${
                  scene === 0 && working ? 'dm-mark bg-dm-subtle' : scene === 0 ? 'bg-dm-subtle' : 'invisible'
                }`}
              >
                {demo.photo.export}
              </span>
            </div>

            {scene === 0 && <PhotoScene demo={demo} step={reached} />}
            {scene === 1 && <SheetScene demo={demo} step={reached} />}
            {scene === 2 && <FileScene demo={demo} step={phase === 'denied' ? -1 : reached} done={phase === 'done'} />}

            {phase === 'confirm' && (
              <div className="dm-approval absolute inset-x-6 bottom-4 sm:inset-x-auto sm:right-4 sm:w-[290px]">
                <p className="text-[13.5px] font-semibold">{demo.confirmTitle}</p>
                <div className="mt-3 flex justify-end gap-2">
                  <button type="button" className="rounded-lg border border-white/25 px-3 py-1.5 text-[12px] font-semibold" onClick={() => setState({ ...state, phase: 'denied' })}>
                    {demo.confirmDeny}
                  </button>
                  <button type="button" className="rounded-lg bg-[#ffb020] px-3 py-1.5 text-[12px] font-semibold text-[#1c1f26]" onClick={() => setState({ ...state, phase: 'done' })}>
                    {demo.confirmAllow}
                  </button>
                </div>
              </div>
            )}

            {pointer && (
              <svg viewBox="0 0 24 24" className="dm-pointer" style={{ left: `${pointer[0]}%`, top: `${pointer[1]}%` }} aria-hidden="true">
                <path d="M4 3l16 7.5-7 2.2-3 7.3L4 3Z" fill="var(--dm-cta)" stroke="var(--dm-surface)" strokeWidth="1.5" strokeLinejoin="round" />
              </svg>
            )}
          </div>

          <ol className="flex flex-col justify-center gap-2">
            {script.steps.map((label, index) => (
              <li key={label} className={`dm-step ${index < reached || phase === 'done' ? 'dm-step-done' : index === reached && working ? 'dm-step-now' : ''}`}>
                <span className="dm-step-dot">{index < reached || phase === 'done' ? '✓' : index + 1}</span>
                <span className="min-w-0 text-[13px] font-medium">{label}</span>
              </li>
            ))}
            <li className={`px-1 pt-1 text-[13px] font-semibold ${phase === 'done' || phase === 'denied' ? '' : 'invisible'}`}>
              {phase === 'denied' ? demo.denied : `${demo.done} · ${script.result}`}
            </li>
          </ol>
        </div>
      </div>
      <p className="mt-3 text-center text-[12.5px] text-dm-muted">{demo.note}</p>
    </div>
  );
}

function PhotoScene({ demo, step }: { demo: DiveCopy['demo']; step: number }) {
  return (
    <div className="relative p-4">
      <svg viewBox="0 0 400 180" className="w-full rounded-xl" preserveAspectRatio="xMidYMid slice" aria-hidden="true">
        <rect width="400" height="180" fill="#bfe9ee" />
        <circle cx="316" cy="46" r="22" fill="#ffc14d" />
        <path d="M0 108 q50 -26 100 0 t100 0 t100 0 t100 0 V180 H0Z" fill="#38b0c6" />
        <path d="M0 140 q50 -18 100 0 t100 0 t100 0 t100 0 V180 H0Z" fill="#167a96" />
        <path d="M150 104 h66 l-14 20 h-40Z" fill="#063a50" />
        <path d="M182 100 V56 l28 40Z" fill="#ff8a1f" />
      </svg>
      {step >= 0 && step < 3 && (
        <div className="dm-menu absolute top-1 right-4 w-[150px]">
          {['PNG', 'JPEG', 'PDF'].map((format) => (
            <span key={format} className={`block rounded-md px-2.5 py-1 ${format === 'PNG' && step >= 1 ? 'dm-mark bg-dm-subtle' : ''}`}>
              {format}
            </span>
          ))}
          <span className={`mt-1 block rounded-md bg-dm-cta px-2.5 py-1 text-center text-dm-on-cta ${step >= 2 ? 'dm-mark' : ''}`}>{demo.photo.save}</span>
        </div>
      )}
    </div>
  );
}

function SheetScene({ demo, step }: { demo: DiveCopy['demo']; step: number }) {
  const amounts = [['1,280', '1,500'], ['620', '800'], ['920', '600']];
  return (
    <div className="p-4">
      <table className="w-full text-left text-[13px] tabular-nums">
        <thead className="text-dm-muted">
          <tr>
            <th className="py-2 font-medium">{demo.sheet.item}</th>
            <th className={`py-2 font-medium ${step === 0 ? 'dm-mark' : ''}`}>{demo.sheet.spent}</th>
            <th className={`py-2 font-medium ${step === 1 ? 'dm-mark' : ''}`}>{demo.sheet.limit}</th>
          </tr>
        </thead>
        <tbody>
          {demo.sheet.rows.map((row, index) => (
            <tr key={row} className={`border-t border-dm-border ${index === 2 && step >= 2 ? 'dm-mark bg-dm-subtle font-semibold' : ''}`}>
              <td className="py-2.5 pl-1">{row}</td>
              <td className="py-2.5">{amounts[index][0]}</td>
              <td className="py-2.5">{amounts[index][1]}</td>
            </tr>
          ))}
        </tbody>
      </table>
    </div>
  );
}

function FileScene({ demo, step, done }: { demo: DiveCopy['demo']; step: number; done: boolean }) {
  return (
    <div className="grid grid-cols-4 gap-2.5 p-4">
      {Array.from({ length: 12 }, (_, index) => (
        <span
          key={index}
          className={`flex flex-col items-center gap-1 rounded-lg p-1.5 text-center transition-opacity duration-500 ${
            done ? 'opacity-15' : ''
          } ${step >= 1 && !done ? 'bg-dm-subtle outline outline-1 outline-dm-accent' : step === 0 ? 'dm-mark' : ''}`}
        >
          <span className="h-7 w-10 rounded-[5px] bg-linear-to-br from-[#bfe9ee] to-[#38b0c6]" aria-hidden="true" />
          <span className="w-full truncate text-[10px] text-dm-muted">
            {demo.files.prefix} {index + 1}
          </span>
        </span>
      ))}
    </div>
  );
}
