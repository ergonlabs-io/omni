import type { Glyph } from '@ergonlabs/omni-client'

// One set, drawn for this app on a 16px grid with a 1.4 stroke. Nothing here is text, so
// every use that means something needs a label beside it.
const PATHS = {
  plus: 'M8 3v10M3 8h10',
  file: 'M4.5 2h4.8L12.5 5.2V13a1 1 0 0 1-1 1h-7a1 1 0 0 1-1-1V3a1 1 0 0 1 1-1zM9 2.2V5.5h3.3',
  search: 'M7 12A5 5 0 1 0 7 2a5 5 0 0 0 0 10ZM13.5 13.5 10.6 10.6',
  chevronRight: 'M6 3.5 10.5 8 6 12.5',
  chevronDown: 'M3.5 6 8 10.5 12.5 6',
  chevronUp: 'M3.5 10 8 5.5 12.5 10',
  panelLeft: 'M3.5 2.5h9a1.5 1.5 0 0 1 1.5 1.5v8a1.5 1.5 0 0 1-1.5 1.5h-9A1.5 1.5 0 0 1 2 12V4a1.5 1.5 0 0 1 1.5-1.5ZM6.5 2.5v11',
  panelRight: 'M3.5 2.5h9a1.5 1.5 0 0 1 1.5 1.5v8a1.5 1.5 0 0 1-1.5 1.5h-9A1.5 1.5 0 0 1 2 12V4a1.5 1.5 0 0 1 1.5-1.5ZM9.5 2.5v11',
  sun: 'M8 11a3 3 0 1 0 0-6 3 3 0 0 0 0 6ZM8 1.5v1.5M8 13v1.5M1.5 8H3M13 8h1.5M3.4 3.4l1 1M11.6 11.6l1 1M3.4 12.6l1-1M11.6 4.4l1-1',
  moon: 'M13.5 9.5A5.5 5.5 0 0 1 6.5 2.5a5.5 5.5 0 1 0 7 7Z',
  read: 'M4 2h5.5L12.5 5v9h-8.5A.5.5 0 0 1 3.5 13.5v-11A.5.5 0 0 1 4 2ZM9.5 2v3h3',
  edit: 'M10.5 3 13 5.5 5.5 13H3v-2.5L10.5 3Z',
  trash: 'M3 4.5h10M6 4.5V3h4v1.5M4.5 4.5l.5 9h6l.5-9',
  undo: 'M5.5 6.5h5a3 3 0 0 1 0 6H7M5.5 6.5 8 4M5.5 6.5 8 9',
  move: 'M2.5 8h11M9.5 4l4 4-4 4',
  terminal: 'M2.5 3h11a1 1 0 0 1 1 1v8a1 1 0 0 1-1 1h-11a1 1 0 0 1-1-1V4a1 1 0 0 1 1-1ZM4.5 6l2 2-2 2M8.5 10.5h3',
  globe: 'M8 14A6 6 0 1 0 8 2a6 6 0 0 0 0 12ZM2 8h12M8 2c1.7 1.7 2.5 3.7 2.5 6S9.7 12.3 8 14C6.3 12.3 5.5 10.3 5.5 8S6.3 3.7 8 2Z',
  think: 'M8 2.5v2M8 11.5v2M2.5 8h2M11.5 8h2M4.2 4.2l1.4 1.4M10.4 10.4l1.4 1.4M4.2 11.8l1.4-1.4M10.4 5.6l1.4-1.4',
  tool: 'M13.2 4.6a3.3 3.3 0 0 1-4.4 4.2L4.6 13a1.2 1.2 0 0 1-1.7-1.7l4.2-4.2a3.3 3.3 0 0 1 4.2-4.4L9.2 4.8l.3 1.6 1.6.3 2.1-2.1Z',
  arrowUp: 'M8 13V3M3.5 7.5 8 3l4.5 4.5',
  arrowDown: 'M8 3v10M3.5 8.5 8 13l4.5-4.5',
  x: 'M4 4l8 8M12 4l-8 8',
  check: 'M3 8.5 6.5 12 13 4.5',
  copy: 'M6 5.5h7a.5.5 0 0 1 .5.5v7.5a.5.5 0 0 1-.5.5H6a.5.5 0 0 1-.5-.5V6a.5.5 0 0 1 .5-.5ZM3 10.5H2.5V2.5h8V3',
  project: 'M8 1.8 13.5 4.8v6.4L8 14.2l-5.5-3V4.8L8 1.8ZM2.5 4.8 8 8l5.5-3.2M8 8v6.2',
  home: 'M2.5 7.8 8 2.8l5.5 5M4 6.9V13h8V6.9M6.5 13V9.5h3V13',
  clock: 'M8 14A6 6 0 1 0 8 2a6 6 0 0 0 0 12ZM8 4.8V8l2.2 1.6',
  folder: 'M2 4a1 1 0 0 1 1-1h3.5l1.5 2h5a1 1 0 0 1 1 1v6a1 1 0 0 1-1 1H3a1 1 0 0 1-1-1V4Z',
  model: 'M4.5 4.5h7v7h-7zM6.5 2v2.5M9.5 2v2.5M6.5 11.5V14M9.5 11.5V14M2 6.5h2.5M2 9.5h2.5M11.5 6.5H14M11.5 9.5H14',
  shield: 'M8 1.8 13 3.5v4.2c0 3-2.2 5.1-5 6.5-2.8-1.4-5-3.5-5-6.5V3.5l5-1.7Z',
  shieldOff: 'M8 1.8 13 3.5v4.2c0 3-2.2 5.1-5 6.5-2.8-1.4-5-3.5-5-6.5V3.5l5-1.7ZM8 5v3.5M8 10.8v.1',
  info: 'M8 14A6 6 0 1 0 8 2a6 6 0 0 0 0 12ZM8 7.5V11M8 5v.1',
  alert: 'M8 2.5 14.5 13.5h-13L8 2.5ZM8 6.5v3.5M8 11.8v.1',
  plug: 'M5.5 2v3M10.5 2v3M3.5 5h9v2.5a4.5 4.5 0 0 1-9 0V5ZM8 12v2.5',
  diff: 'M5 2.5v11M2.5 5.5h5M2.5 11h5M11 2.5v5M8.5 5h5M8.5 11h5',
  sliders: 'M2.5 4.5h6M12 4.5h1.5M2.5 11.5H4M7.5 11.5h6M10 6.5a2 2 0 1 0 0-4 2 2 0 0 0 0 4ZM5.5 13.5a2 2 0 1 0 0-4 2 2 0 0 0 0 4Z',
  bell: 'M4 6.5a4 4 0 0 1 8 0c0 3 1.5 4.5 1.5 4.5h-11S4 9.5 4 6.5ZM6.5 13.5a1.6 1.6 0 0 0 3 0',
  list: 'M5.5 4h8M5.5 8h8M5.5 12h8M2.5 4h.1M2.5 8h.1M2.5 12h.1',
  session: 'M3 3.5h10a1 1 0 0 1 1 1v6a1 1 0 0 1-1 1H7l-3 2.5v-2.5H3a1 1 0 0 1-1-1v-6a1 1 0 0 1 1-1Z',
  arrowLeft: 'M13 8H3M7.5 3.5 3 8l4.5 4.5',
  arrowRight: 'M3 8h10M8.5 3.5 13 8l-4.5 4.5',
  reload: 'M13 8a5 5 0 1 1-1.6-3.7M13 2.8v2.7h-2.7',
  popOut: 'M9 2.5h4.5V7M13.5 2.5 7.5 8.5M12 9.5v3a1 1 0 0 1-1 1H3.5a1 1 0 0 1-1-1V5a1 1 0 0 1 1-1h3',
  hand: 'M5.5 8V3.6a1 1 0 0 1 2 0V7.5M7.5 7V2.6a1 1 0 0 1 2 0V7.5M9.5 7.5V4.1a1 1 0 0 1 2 0V9c0 2.6-1.7 4.5-4.2 4.5-1.8 0-2.8-.9-3.6-2.3L2.6 9.3a1 1 0 0 1 1.7-1L5.5 10',
  agent: 'M8 2.5 9.2 6l3.3 1.2-3.3 1.3L8 12 6.8 8.5 3.5 7.2 6.8 6 8 2.5ZM12.5 11.5l.5 1.3 1.2.5-1.2.4-.5 1.3-.5-1.3-1.2-.4 1.2-.5.5-1.3Z',
  stop: '',
  more: '',
} as const

export type IconName = keyof typeof PATHS

export function Icon({ name, size = 16 }: { name: IconName; size?: number }) {
  return (
    <svg className="icon" width={size} height={size} viewBox="0 0 16 16" aria-hidden="true" fill="none">
      {name === 'stop' ? (
        <rect x="3.5" y="3.5" width="9" height="9" rx="1.5" fill="currentColor" />
      ) : name === 'more' ? (
        <path d="M3.5 8h.1M8 8h.1M12.5 8h.1" stroke="currentColor" strokeWidth="2" strokeLinecap="round" />
      ) : (
        <path d={PATHS[name]} stroke="currentColor" strokeWidth="1.4" strokeLinecap="round" strokeLinejoin="round" />
      )}
    </svg>
  )
}

export function Spinner({ size = 14 }: { size?: number }) {
  return (
    <svg className="spin" width={size} height={size} viewBox="0 0 16 16" aria-hidden="true" fill="none">
      <circle cx="8" cy="8" r="5.5" stroke="currentColor" strokeOpacity=".22" strokeWidth="1.6" />
      <path d="M8 2.5a5.5 5.5 0 0 1 5.5 5.5" stroke="currentColor" strokeWidth="1.6" strokeLinecap="round" />
    </svg>
  )
}

type Mark = Pick<Glyph, 'glyph' | 'word' | 'tone'>

// StateMark draws what the client says a state is. The word stays the accessible name,
// so state never rests on colour alone.
export function StateMark({ state }: { state: Mark }) {
  const { glyph, word, tone } = state
  const shape =
    glyph === '◐' && tone === 'run' ? (
      <Spinner />
    ) : (
      <svg width="14" height="14" viewBox="0 0 14 14" aria-hidden="true" fill="none">
        {glyph === '●' && tone === 'danger' && (
          <>
            <circle cx="7" cy="7" r="5.5" fill="currentColor" />
            <path d="M7 4v3.5M7 9.8v.1" stroke="var(--canvas)" strokeWidth="1.5" strokeLinecap="round" />
          </>
        )}
        {glyph === '●' && tone !== 'danger' && (
          <>
            <circle cx="7" cy="7" r="6" fill="currentColor" fillOpacity=".2" />
            <circle cx="7" cy="7" r="3.5" fill="currentColor" />
          </>
        )}
        {glyph === '◐' && <path d="M7 2.5a4.5 4.5 0 0 1 0 9V2.5Z" fill="currentColor" />}
        {glyph === '◐' && <circle cx="7" cy="7" r="4.5" stroke="currentColor" strokeWidth="1.3" />}
        {glyph === '○' && <circle cx="7" cy="7" r="3" stroke="currentColor" strokeOpacity=".7" strokeWidth="1.2" />}
        {glyph === '✓' && <path d="M3 7.5 6 10.5 11 4" stroke="currentColor" strokeWidth="1.4" strokeLinecap="round" strokeLinejoin="round" />}
        {glyph === '?' && <circle cx="7" cy="7" r="4.5" stroke="currentColor" strokeWidth="1.3" strokeDasharray="2 2.2" />}
        {glyph === '!' && <path d="M7 2.5 12.5 11.5h-11L7 2.5ZM7 6v2.5M7 10v.1" stroke="currentColor" strokeWidth="1.3" strokeLinecap="round" strokeLinejoin="round" />}
        {!['●', '◐', '○', '✓', '?', '!'].includes(glyph) && <circle cx="7" cy="7" r="1.5" fill="currentColor" />}
      </svg>
    )
  return (
    <span className={`mark ${tone}`} role="img" aria-label={word} title={word}>
      {shape}
    </span>
  )
}

export const FAILED: Mark = { glyph: '●', word: 'Failed', tone: 'danger' }
