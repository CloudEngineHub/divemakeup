/** Xiaoqian, the diver from the app, with one face per state (same shapes as packaging/assets/logo.svg). */
export type Mood = 'idle' | 'listening' | 'thinking' | 'working' | 'done';

const INK = '#10264D';

function Eyes({ mood }: { mood: Mood }) {
  if (mood === 'idle' || mood === 'done') {
    return (
      <g stroke={INK} strokeWidth="4.4" strokeLinecap="round" fill="none">
        <path d={mood === 'done' ? 'M38 52 q6 -8 12 0' : 'M38 50 q6 6 12 0'} />
        <path d={mood === 'done' ? 'M62 52 q6 -8 12 0' : 'M62 50 q6 6 12 0'} />
      </g>
    );
  }
  const dy = mood === 'thinking' ? -4 : mood === 'working' ? 2 : 0;
  const r = mood === 'listening' ? 6.4 : 5.2;
  return (
    <g>
      {[44, 68].map((x) => (
        <g key={x}>
          <circle cx={x} cy={50 + dy} r={r} fill={INK} />
          <circle cx={x + 1.8} cy={48 + dy} r="1.7" fill="#fff" />
        </g>
      ))}
    </g>
  );
}

export function Mascot({ mood = 'idle', className }: { mood?: Mood; className?: string }) {
  return (
    <svg viewBox="4 2 106 112" className={className} aria-hidden="true">
      <path d="M98 60 V18 Q98 10 90 10" stroke="#FF8A1F" strokeWidth="9.6" strokeLinecap="round" fill="none" />
      <circle cx="56" cy="62" r="48" fill="#4A94FF" />
      <path d="M18 88 C27 102 41 110 56 110 C72 110 87 102 96 89 Q58 105 18 88 Z" fill="#2F75E6" />
      <path d="M10 50 H20 M92 50 H102" stroke="#FF8A1F" strokeWidth="8" strokeLinecap="round" />
      <rect x="19" y="29" width="74" height="42" rx="20" fill="#FF8A1F" />
      <rect x="25" y="35" width="62" height="30" rx="14" fill="#EAFAFF" />
      <Eyes mood={mood} />
      {mood === 'listening' ? (
        <ellipse cx="56" cy="83" rx="5" ry="6" fill={INK} />
      ) : (
        <path d="M49 80 Q56 88 63 80" stroke={INK} strokeWidth="4.8" strokeLinecap="round" fill="none" />
      )}
    </svg>
  );
}

/** Two seamless swells; the parent sets the height and colors via the `--dm-wave-*` variables. */
export function Waves({ className }: { className?: string }) {
  const swell = 'M0 30 Q 90 6 180 30 T 360 30 T 540 30 T 720 30 T 900 30 T 1080 30 T 1260 30 T 1440 30 T 1620 30 T 1800 30 V 80 H 0 Z';
  return (
    <div className={`pointer-events-none overflow-hidden ${className ?? ''}`} aria-hidden="true">
      <svg viewBox="0 0 1440 80" preserveAspectRatio="none" className="dm-swell dm-swell-back absolute inset-x-0 bottom-0 h-full w-[125%]">
        <path d={swell} fill="var(--dm-wave-back)" transform="translate(-90 -18)" />
      </svg>
      <svg viewBox="0 0 1440 80" preserveAspectRatio="none" className="dm-swell absolute inset-x-0 bottom-0 h-full w-[125%]">
        <path d={swell} fill="var(--dm-wave-front)" />
      </svg>
    </div>
  );
}
