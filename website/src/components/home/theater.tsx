'use client';

import { useCallback, useEffect, useLayoutEffect, useRef, useState, type ReactNode } from 'react';
import type { Scene, TheaterCopy } from '@/lib/dive-scenarios';
import { Mascot, type Mood } from './mascot';

/*
 * A list of things you can say, and a desktop that acts each one out: the island listens, thinks and
 * works through three steps in a mock app while the AI pointer moves to what it is using. Nothing
 * here calls a model. `data-aim="0|1|2|3"` marks where the pointer rests at each step.
 */
type Phase = 'idle' | 'listening' | 'thinking' | 'step' | 'confirm' | 'done' | 'denied';

type State = { phase: Phase; step: number; typed: number };

const IDLE: State = { phase: 'idle', step: 0, typed: 0 };

// Paying and deleting stop for a confirmation; the settings scene only points.
const ASKS = new Set([2, 6]);
const GUIDE = 5;

const STEP_MS = 1500;
const REST_MS = 3200;
// A confirmation waits longer before the theater moves on.
const ASK_REST_MS = 6000;

export function Theater({ copy, stopLabel, locale }: { copy: TheaterCopy; stopLabel: string; locale: string }) {
  const [scene, setScene] = useState(0);
  const [state, setState] = useState<State>(IDLE);
  const [aim, setAim] = useState<{ x: number; y: number } | null>(null);
  const timers = useRef<number[]>([]);
  const root = useRef<HTMLDivElement>(null);
  const screen = useRef<HTMLDivElement>(null);
  const touched = useRef(false);
  const current = useRef(0);
  const script = copy.scenes[scene];

  const clear = useCallback(() => {
    timers.current.forEach((id) => window.clearTimeout(id));
    timers.current = [];
  }, []);

  const later = useCallback((ms: number, run: () => void) => {
    timers.current.push(window.setTimeout(run, ms));
  }, []);

  const play = useCallback(
    (index: number) => {
      clear();
      current.current = index;
      setScene(index);
      const said = Array.from(copy.scenes[index].said).length;
      const end: Phase = ASKS.has(index) ? 'confirm' : 'done';
      if (window.matchMedia('(prefers-reduced-motion: reduce)').matches) {
        setState({ phase: end, step: 2, typed: said });
        return;
      }
      setState({ phase: 'listening', step: 0, typed: 0 });
      let at = 300;
      for (let i = 1; i <= said; i++) later((at += 45), () => setState({ phase: 'listening', step: 0, typed: i }));
      later((at += 500), () => setState({ phase: 'thinking', step: 0, typed: said }));
      at += 800;
      for (let step = 0; step < 3; step++) {
        later(at, () => setState({ phase: 'step', step, typed: said }));
        at += STEP_MS;
      }
      later(at, () => setState({ phase: end, step: 2, typed: said }));
      // Until the visitor picks something, move on to the next request by itself, but never
      // while the pointer or keyboard focus is on the stage.
      const advance = () => {
        const node = screen.current;
        if (touched.current) return;
        if (node && (node.matches(':hover') || node.contains(document.activeElement))) return later(1000, advance);
        play((index + 1) % copy.scenes.length);
      };
      later(at + (ASKS.has(index) ? ASK_REST_MS : REST_MS), advance);
    },
    [clear, copy.scenes, later],
  );

  const pick = (index: number) => {
    touched.current = true;
    play(index);
  };

  // Run only while the stage is on screen.
  useEffect(() => {
    const node = root.current;
    if (!node) return;
    let shown = false;
    const watch = new IntersectionObserver(
      ([entry]) => {
        if (entry.isIntersecting && !shown) {
          shown = true;
          if (!touched.current) play(current.current);
        } else if (!entry.isIntersecting && shown && !touched.current) {
          shown = false;
          clear();
        }
      },
      { threshold: 0.3 },
    );
    watch.observe(node);
    return () => {
      watch.disconnect();
      clear();
    };
  }, [play, clear]);

  const { phase, step } = state;
  const working = phase === 'step' || phase === 'confirm';
  const running = phase === 'listening' || phase === 'thinking' || working;
  // -1 before anything happens, 0..2 while working, 3 once carried out.
  const progress = working ? step : phase === 'done' ? 3 : phase === 'denied' ? 2 : -1;
  const guide = scene === GUIDE;

  useLayoutEffect(() => {
    const place = () => {
      const box = screen.current;
      const target = box?.querySelector<HTMLElement>(`[data-aim="${progress}"]`);
      if (!box || !target || guide) return setAim(null);
      const a = box.getBoundingClientRect();
      const b = target.getBoundingClientRect();
      setAim({ x: b.left - a.left + Math.min(b.width * 0.6, b.width - 6), y: b.top - a.top + b.height * 0.6 });
    };
    place();
    window.addEventListener('resize', place);
    return () => window.removeEventListener('resize', place);
  }, [scene, progress, phase, guide]);

  const mood: Mood = phase === 'listening' ? 'listening' : phase === 'thinking' ? 'thinking' : working ? 'working' : phase === 'done' ? 'done' : 'idle';
  const heard = Array.from(script.said).slice(0, state.typed).join('');
  const islandText =
    phase === 'idle' ? copy.idle
    : phase === 'listening' ? heard || copy.listening
    : phase === 'thinking' ? copy.thinking
    : phase === 'done' ? script.result
    : phase === 'denied' ? copy.denied
    : phase === 'confirm' ? copy.waiting
    : script.steps[step];

  return (
    <div ref={root} className="grid gap-4 lg:grid-cols-[300px_minmax(0,1fr)] lg:gap-6">
      <ul className="dm-scenes" aria-label={copy.title}>
        {copy.scenes.map((item, index) => {
          const active = index === scene;
          return (
            <li key={item.chip}>
              <button type="button" aria-pressed={active} onClick={() => pick(index)} className={`dm-scene ${active ? 'dm-scene-on' : ''}`}>
                <span className="dm-scene-name">{item.chip}</span>
                <span className="dm-scene-said">“{item.said}”</span>
              </button>
            </li>
          );
        })}
      </ul>

      <div className="min-w-0">
        <div className="dm-desktop" ref={screen}>
          <div className="dm-island-wrap" aria-live="polite">
            <div className={`dm-island ${phase === 'listening' ? 'dm-island-high' : ''} ${phase === 'thinking' || working ? 'dm-island-busy' : ''}`}>
              <span className="dm-island-water" aria-hidden="true" />
              <Mascot mood={mood} className="dm-island-diver" />
              <span className="relative min-w-0 flex-1 truncate text-[14px] font-semibold">{islandText}</span>
              {working && <span className="relative shrink-0 text-[12px] font-medium tabular-nums opacity-70">{copy.step.replace('{n}', String(step + 1))}</span>}
              <button
                type="button"
                aria-label={running ? stopLabel : copy.replay}
                onClick={() => {
                  touched.current = true;
                  if (running) {
                    clear();
                    setState(IDLE);
                  } else {
                    play(scene);
                  }
                }}
                className="dm-island-button"
              >
                {running ? (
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

          <MockWindow key={scene} scene={scene} script={script} progress={progress} locale={locale} onTouch={() => (touched.current = true)} />

          {phase === 'confirm' && (
            <div className="dm-approval dm-confirm">
              <p className="text-[14px] font-semibold">{script.ui[script.ui.length - 1]}</p>
              <div className="mt-3 flex justify-end gap-2">
                <button
                  type="button"
                  className="rounded-lg border border-white/25 px-3 py-1.5 text-[12.5px] font-semibold"
                  onClick={() => {
                    touched.current = true;
                    clear();
                    setState({ ...state, phase: 'denied' });
                  }}
                >
                  {copy.deny}
                </button>
                <button
                  type="button"
                  className="rounded-lg bg-[#ffb020] px-3 py-1.5 text-[12.5px] font-semibold text-[#1c1f26]"
                  onClick={() => {
                    touched.current = true;
                    clear();
                    setState({ ...state, phase: 'done' });
                  }}
                >
                  {copy.allow}
                </button>
              </div>
            </div>
          )}

          {aim && (
            <svg viewBox="0 0 24 24" className="dm-pointer" style={{ transform: `translate(${aim.x}px, ${aim.y}px)` }} aria-hidden="true">
              <path d="M4 3l16 7.5-7 2.2-3 7.3L4 3Z" fill="#ff7a1a" stroke="#ffffff" strokeWidth="1.6" strokeLinejoin="round" />
            </svg>
          )}
        </div>

        <ol className="dm-steps">
          {script.steps.map((label, index) => {
            const done = index < progress;
            const now = index === progress && working;
            return (
              <li key={label} className={`dm-step ${done ? 'dm-step-done' : now ? 'dm-step-now' : ''}`}>
                <span className="dm-step-dot">{done ? '✓' : index + 1}</span>
                <span className="min-w-0 text-[13px] font-medium">{label}</span>
              </li>
            );
          })}
        </ol>
        <p className="mt-3 text-center text-[12.5px] text-dm-muted">{copy.note}</p>
      </div>
    </div>
  );
}

/** Text that writes itself out, one character at a time. */
function Typed({ text }: { text: string }) {
  const [count, setCount] = useState(0);
  useEffect(() => {
    const length = Array.from(text).length;
    if (window.matchMedia('(prefers-reduced-motion: reduce)').matches) {
      setCount(length);
      return;
    }
    setCount(0);
    let shown = 0;
    const id = window.setInterval(() => {
      setCount(++shown);
      if (shown >= length) window.clearInterval(id);
    }, 45);
    return () => window.clearInterval(id);
  }, [text]);
  return <>{Array.from(text).slice(0, count).join('')}</>;
}

function Frame({ title, children }: { title: string; children: ReactNode }) {
  return (
    <div className="dm-window">
      <div className="dm-window-bar">
        <span className="flex gap-1.5" aria-hidden="true">
          <i className="h-2.5 w-2.5 rounded-full bg-[#ff5f57]" />
          <i className="h-2.5 w-2.5 rounded-full bg-[#febc2e]" />
          <i className="h-2.5 w-2.5 rounded-full bg-[#28c840]" />
        </span>
        <span className="truncate text-[12.5px] font-semibold">{title}</span>
      </div>
      <div className="dm-window-body">{children}</div>
    </div>
  );
}

function MockWindow({ scene, script, progress, locale, onTouch }: { scene: number; script: Scene; progress: number; locale: string; onTouch: () => void }) {
  const ui = script.ui;
  if (scene === 0) return <Mail ui={ui} progress={progress} />;
  if (scene === 1) return <Video ui={ui} progress={progress} />;
  if (scene === 2) return <Booking ui={ui} progress={progress} />;
  if (scene === 3) return <Calendar ui={ui} progress={progress} />;
  if (scene === 4) return <Receipts ui={ui} progress={progress} />;
  if (scene === 5) return <Settings ui={ui} progress={progress} onTouch={onTouch} />;
  return <Screenshots ui={ui} progress={progress} locale={locale} />;
}

type AppProps = { ui: string[]; progress: number };

function Mail({ ui, progress }: AppProps) {
  const [title, inbox, sender, subject, body, other, otherSubject, reply, draft, send] = ui;
  const opened = progress >= 1;
  return (
    <Frame title={title}>
      <div className="grid h-full grid-cols-[minmax(0,2fr)_minmax(0,3fr)] text-[13px]">
        <div className="border-r border-[#ececef]">
          <p className="px-3 py-2 text-[11.5px] font-semibold text-[#8a8f98]">{inbox}</p>
          <div data-aim="0" className={`flex gap-2.5 px-3 py-2.5 ${progress >= 0 ? 'bg-[#eaf2ff]' : ''}`}>
            <img src="/scenes/avatar-friend.webp" alt="" width={32} height={32} className="h-8 w-8 shrink-0 rounded-full" />
            <div className="min-w-0">
              <p className="truncate font-semibold">{sender}</p>
              <p className="truncate text-[#5b616b]">{subject}</p>
            </div>
          </div>
          <div className="flex gap-2.5 border-t border-[#ececef] px-3 py-2.5">
            <span className="flex h-8 w-8 shrink-0 items-center justify-center rounded-full bg-[#e8e2d6] font-semibold text-[#6b5b3e]" aria-hidden="true">
              {Array.from(other)[0]}
            </span>
            <div className="min-w-0">
              <p className="truncate font-semibold">{other}</p>
              <p className="truncate text-[#5b616b]">{otherSubject}</p>
            </div>
          </div>
        </div>
        <div className="flex min-w-0 flex-col p-3">
          {progress >= 0 && (
            <>
              <p className="font-semibold">{subject}</p>
              <p className="mt-1.5 text-[#40454d]">{body}</p>
              <span data-aim="1" className="mt-3 self-start rounded-full border border-[#d9dbe0] px-3 py-1 text-[12px] font-semibold">
                {reply}
              </span>
            </>
          )}
          {opened && progress >= 2 && (
            <div data-aim="2" className="mt-3 rounded-xl border border-[#d9dbe0] p-3">
              <p className="min-h-10">
                <Typed text={draft} />
              </p>
              <span data-aim="3" className={`mt-2 inline-block rounded-full bg-[#1f2328] px-3 py-1 text-[12px] font-semibold text-white ${progress >= 3 ? 'dm-mark' : ''}`}>
                {send}
              </span>
            </div>
          )}
        </div>
      </div>
    </Frame>
  );
}

function Video({ ui, progress }: AppProps) {
  const [title, query, first, second, third, playing] = ui;
  return (
    <Frame title={title}>
      <div className="p-3">
        <div data-aim="1" className="flex h-9 items-center rounded-full border border-[#d9dbe0] px-4 text-[13px]">
          {progress >= 1 ? <Typed text={query} /> : <span data-aim="0" className="text-[#9aa0a8]">⌕</span>}
        </div>
        {progress >= 3 ? (
          <div data-aim="3" className="relative mt-3 overflow-hidden rounded-xl">
            <Thumb seed={0} tall />
            <span className="absolute bottom-3 left-2 rounded-md bg-black/70 px-2 py-1 text-[11.5px] font-semibold text-white">▶ {playing}</span>
            <span className="absolute inset-x-0 bottom-0 h-1 bg-white/40" aria-hidden="true">
              <span className="dm-playhead block h-full bg-[#ff3b30]" />
            </span>
          </div>
        ) : (
          progress >= 1 && (
            <div className="mt-3 grid grid-cols-3 gap-3">
              {[first, second, third].map((name, index) => (
                <div key={name} data-aim={index === 0 ? '2' : undefined} className={index === 0 && progress === 2 ? 'dm-mark rounded-lg' : ''}>
                  <Thumb seed={index} />
                  <p className="mt-1.5 line-clamp-2 text-[12px] font-medium">{name}</p>
                </div>
              ))}
            </div>
          )
        )}
      </div>
    </Frame>
  );
}

const VIDEOS = ['video-repot', 'video-care', 'video-roots'];

function Thumb({ seed, tall = false }: { seed: number; tall?: boolean }) {
  return <img src={`/scenes/${VIDEOS[seed]}.webp`} alt="" loading="lazy" decoding="async" className={`w-full rounded-lg object-cover ${tall ? 'h-[222px]' : 'aspect-[16/10]'}`} />;
}
function Booking({ ui, progress }: AppProps) {
  const [title, heading, thu, fri, sat, nameLabel, name, phoneLabel, phone, pay] = ui;
  return (
    <Frame title={title}>
      <div className="grid h-full text-[13px] sm:grid-cols-[minmax(0,2fr)_minmax(0,3fr)]">
        <img src="/scenes/clinic.webp" alt="" className="hidden h-full min-h-0 w-full object-cover sm:block" />
        <div className="grid content-start gap-3 p-4">
        <p className="text-[16px] font-semibold">{heading}</p>
        <div className="grid grid-cols-3 gap-2">
          {[thu, fri, sat].map((day, index) => (
            <span key={day} data-aim={index === 0 ? '0' : undefined} className={`rounded-lg border px-1 py-1.5 text-center text-[12px] font-semibold ${index === 0 && progress >= 0 ? 'border-[#1f2328] bg-[#1f2328] text-white' : 'border-[#d9dbe0]'}`}>
              {day} 15:30
            </span>
          ))}
        </div>
        {[
          [nameLabel, name],
          [phoneLabel, phone],
        ].map(([label, value], index) => (
          <label key={label} className="grid gap-1">
            <span className="text-[11.5px] font-semibold text-[#8a8f98]">{label}</span>
            <span data-aim={index === 0 ? '1' : undefined} className="flex h-8 items-center rounded-lg border border-[#d9dbe0] px-3">
              {progress >= 1 && <Typed text={value} />}
            </span>
          </label>
        ))}
        <span data-aim="2" className={`rounded-lg px-3 py-2 text-center font-semibold text-white ${progress >= 3 ? 'bg-[#1f8a4c]' : 'bg-[#1f2328]'}`}>
          {progress >= 3 ? `✓ ${pay}` : pay}
        </span>
        </div>
      </div>
    </Frame>
  );
}

function Calendar({ ui, progress }: AppProps) {
  const [title, month, mon, tue, wed, thu, fri, event, weekly, parcel] = ui;
  return (
    <Frame title={title}>
      <div className="p-3 text-[12px]">
        <p className="mb-2 text-[15px] font-semibold">{month}</p>
        <div className="grid grid-cols-5 overflow-hidden rounded-lg border border-[#ececef]">
          {[mon, tue, wed, thu, fri].map((day, index) => (
            <div key={day} className={index < 4 ? 'border-r border-[#ececef]' : ''}>
              <p className="border-b border-[#ececef] bg-[#f7f7f8] px-2 py-1 font-semibold text-[#8a8f98]">
                {day} {14 + index}
              </p>
              <div data-aim={index === 3 ? '1' : index === 0 ? '0' : undefined} className={`h-[170px] p-1.5 ${index === 3 && progress >= 1 ? 'bg-[#fff6ec]' : ''}`}>
                {index === 0 && <p className="rounded-md bg-[#eef0f3] px-1.5 py-1 font-medium">{weekly}</p>}
                {index === 2 && <p className="mt-10 rounded-md bg-[#eef0f3] px-1.5 py-1 font-medium">{parcel}</p>}
                {index === 3 && progress >= 2 && (
                  <p data-aim="2" className="mt-14 rounded-md bg-[#ff7a1a] px-1.5 py-1.5 font-semibold text-white">
                    <Typed text={event} />
                  </p>
                )}
              </div>
            </div>
          ))}
        </div>
      </div>
    </Frame>
  );
}

function FileIcon({ label, tone, photo, selected = false }: { label: string; tone: string; photo?: string; selected?: boolean }) {
  return (
    <span className={`flex min-w-0 flex-col items-center gap-1.5 rounded-lg p-2 ${selected ? 'bg-[#e3efff]' : ''}`}>
      {photo ? (
        <img src={`/scenes/${photo}.webp`} alt="" loading="lazy" decoding="async" className="h-11 w-11 rounded-md object-cover shadow-sm" />
      ) : (
      <svg viewBox="0 0 32 40" className="h-11 w-9" aria-hidden="true">
        <path d="M2 4a3 3 0 0 1 3-3h15l10 10v25a3 3 0 0 1-3 3H5a3 3 0 0 1-3-3Z" fill="#fff" stroke="#d4d7dd" />
        <path d="M20 1v8a2 2 0 0 0 2 2h8" fill="none" stroke="#d4d7dd" />
        <rect x="7" y="24" width="18" height="9" rx="2" fill={tone} />
      </svg>
      )}
      <span className="w-full truncate text-center text-[11.5px]">{label}</span>
    </span>
  );
}

function Folder({ label }: { label: string }) {
  return (
    <span className="flex min-w-0 flex-col items-center gap-1.5 rounded-lg p-2">
      <svg viewBox="0 0 40 32" className="h-11 w-13" aria-hidden="true">
        <path d="M2 6a4 4 0 0 1 4-4h9l4 4h15a4 4 0 0 1 4 4v16a4 4 0 0 1-4 4H6a4 4 0 0 1-4-4Z" fill="#6bb7f0" />
        <path d="M2 11h36v15a4 4 0 0 1-4 4H6a4 4 0 0 1-4-4Z" fill="#8ccaf7" />
      </svg>
      <span className="w-full truncate text-center text-[11.5px] font-medium">{label}</span>
    </span>
  );
}

function Receipts({ ui, progress }: AppProps) {
  const [title, folder, ...files] = ui;
  const tones = ['#e5484d', '#e5484d', '#f5a524', '#3a9df0', '#8b8f98'];
  const moved = progress >= 3;
  return (
    <Frame title={title}>
      <div className="grid grid-cols-3 content-start gap-2 p-3 sm:grid-cols-4">
        {progress >= 0 && (
          <span data-aim="0" className={moved ? 'dm-mark rounded-lg' : ''}>
            <span data-aim="2" className="block">
              <Folder label={moved ? `${folder} (3)` : folder} />
            </span>
          </span>
        )}
        {files.map((name, index) =>
          moved && index < 3 ? null : (
            <span key={name} data-aim={index === 1 ? '1' : undefined} className="min-w-0">
              <FileIcon label={name} tone={tones[index]} photo={index === 2 ? 'photo-meal' : index === 3 ? 'photo-trip' : undefined} selected={index < 3 && progress >= 1} />
            </span>
          ),
        )}
        {progress < 0 && <span data-aim="0" />}
      </div>
    </Frame>
  );
}

function Settings({ ui, progress, onTouch }: AppProps & { onTouch: () => void }) {
  const [title, general, display, sound, network, textSize, small, large, sample] = ui;
  const [size, setSize] = useState(22);
  return (
    <Frame title={title}>
      <div className="grid h-full grid-cols-[130px_minmax(0,1fr)] text-[13px]">
        <div className="space-y-1 border-r border-[#ececef] bg-[#f7f7f8] p-2">
          {[general, display, sound, network].map((name, index) => (
            <p key={name} className={`rounded-md px-2 py-1.5 font-medium ${index === 1 ? 'bg-[#e4e6ea]' : ''} ${index === 1 && progress === 0 ? 'dm-circle' : ''}`}>
              {name}
            </p>
          ))}
        </div>
        <div className="p-4">
          <p className={`inline-block font-semibold ${progress === 1 ? 'dm-circle' : ''}`}>{textSize}</p>
          <div className={`mt-4 flex items-center gap-3 rounded-lg px-2 py-2 ${progress >= 2 ? 'dm-circle' : ''}`}>
            <span className="text-[11px] text-[#8a8f98]">{small}</span>
            <input
              type="range"
              min={0}
              max={100}
              value={size}
              aria-label={textSize}
              onChange={(event) => {
                onTouch();
                setSize(Number(event.target.value));
              }}
              className="min-w-0 flex-1 cursor-pointer accent-[#ff7a1a]"
            />
            <span className="text-[15px] text-[#8a8f98]">{large}</span>
          </div>
          {progress >= 2 && size < 50 && <p className="mt-1 text-right text-[20px] font-bold text-[#ff7a1a]" aria-hidden="true">→</p>}
          <p className="mt-6 rounded-xl border border-[#ececef] p-3" style={{ fontSize: 11 + size * 0.11 }}>
            {sample}
          </p>
        </div>
      </div>
    </Frame>
  );
}

const CAPTURES = ['welcome-light', 'guide-light', 'models-light', 'screen-light', 'privacy-light', 'welcome-dark', 'models-dark', 'guide-dark'];

function Screenshots({ ui, progress, locale }: AppProps & { locale: string }) {
  const [title, prefix] = ui;
  return (
    <Frame title={title}>
      <div className="grid grid-cols-4 content-start gap-2.5 p-3">
        {Array.from({ length: 8 }, (_, index) => (
          <span
            key={index}
            data-aim={index === 0 ? '0' : index === 5 ? '1' : index === 6 ? '2' : undefined}
            className={`flex min-w-0 flex-col items-center gap-1 rounded-lg p-1.5 transition-opacity duration-500 ${progress >= 1 && progress < 3 ? 'bg-[#e3efff]' : ''} ${progress >= 3 ? 'opacity-0' : ''}`}
          >
            <img src={`/shots/${locale}/${CAPTURES[index]}.webp`} alt="" loading="lazy" decoding="async" className="h-14 w-full max-w-[96px] rounded-md border border-[#e1e3e8] object-cover object-top" />
            <span className="w-full truncate text-center text-[11px]">
              {prefix} {index + 1}
            </span>
          </span>
        ))}
      </div>
    </Frame>
  );
}
