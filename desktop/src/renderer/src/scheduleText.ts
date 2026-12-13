// Turns a sentence such as "every Monday at 9, summarise last week's invoices" into
// when to run and what to do. It is a plain reader of a few forms, not a model, and it
// doesn't guess: what it can't read it says, and what it did read is shown for the
// person to confirm before anything is saved.

export type When =
  | { kind: 'repeat'; cron: string; words: string }
  | { kind: 'once'; atMs: number; words: string }

export type Parsed = { when: When; prompt: string }
export type ParseResult = { ok: true; parsed: Parsed } | { ok: false; problem: string }

const DAYS = ['sunday', 'monday', 'tuesday', 'wednesday', 'thursday', 'friday', 'saturday']
const dayName = (d: number) => DAYS[d]![0]!.toUpperCase() + DAYS[d]!.slice(1)

const DAY = '(?:sun|mon|tues?|wed(?:nes)?|thur?s?|fri|satur|sat)(?:day)?s?'
const dayNumber = (word: string) => DAYS.findIndex((d) => d.startsWith(word.toLowerCase().slice(0, 3)))

const TIME = "(?:noon|midday|midnight|\\d{1,2}(?:[:.]\\d{2})?\\s*(?:a\\.?m\\.?|p\\.?m\\.?|o['’]clock)?)"

type Time = { hour: number; minute: number }

function readTime(text: string): Time | undefined {
  const t = text.trim().toLowerCase()
  if (t === 'noon' || t === 'midday') return { hour: 12, minute: 0 }
  if (t === 'midnight') return { hour: 0, minute: 0 }
  const m = /^(\d{1,2})(?:[:.](\d{2}))?\s*(a\.?m\.?|p\.?m\.?|o['’]clock)?$/.exec(t)
  if (!m) return undefined
  let hour = Number(m[1])
  const minute = Number(m[2] ?? 0)
  const half = m[3]?.startsWith('a') ? 'am' : m[3]?.startsWith('p') ? 'pm' : undefined
  if (half) {
    if (hour < 1 || hour > 12) return undefined
    hour = (hour % 12) + (half === 'pm' ? 12 : 0)
  }
  if (hour > 23 || minute > 59) return undefined
  return { hour, minute }
}

export function timeWords({ hour, minute }: Time): string {
  const h = hour % 12 === 0 ? 12 : hour % 12
  return `${h}:${String(minute).padStart(2, '0')} ${hour < 12 ? 'AM' : 'PM'}`
}

const ordinal = (n: number) => `${n}${n % 10 === 1 && n !== 11 ? 'st' : n % 10 === 2 && n !== 12 ? 'nd' : n % 10 === 3 && n !== 13 ? 'rd' : 'th'}`

const listWords = (words: string[]) => (words.length < 2 ? (words[0] ?? '') : `${words.slice(0, -1).join(', ')} and ${words.at(-1)}`)

class Problem extends Error {}

const AT = `(?:\\s+at\\s+(${TIME}))`
const NEED_TIME = 'Say what time, such as “every Monday at 9am”.'

const need = (time: string | undefined): Time => {
  if (time === undefined) throw new Problem(NEED_TIME)
  const t = readTime(time)
  if (!t) throw new Problem(`“${time.trim()}” isn’t a time. Try 9am, 17:30 or noon.`)
  return t
}

type Rule = { pattern: string; read: (m: RegExpExecArray, now: Date) => When }

const repeat = (cron: string, words: string): When => ({ kind: 'repeat', cron, words })

function once(at: Date, now: Date, words: string): When {
  if (at.getTime() <= now.getTime() + 60_000) throw new Problem('That time has already passed. Pick one at least a minute from now.')
  return { kind: 'once', atMs: at.getTime(), words }
}

const dayOffset = (now: Date, days: number, t: Time) => new Date(now.getFullYear(), now.getMonth(), now.getDate() + days, t.hour, t.minute)

const onDate = (at: Date) => `${dayName(at.getDay())} ${at.getDate()} ${at.toLocaleString('en-US', { month: 'long' })}`

function everyMinutes(n: number): When {
  if (![5, 10, 15, 20, 30].includes(n)) throw new Problem('It can repeat every 5, 10, 15, 20 or 30 minutes.')
  return repeat(`*/${n} * * * *`, `Every ${n} minutes`)
}

function everyHours(n: number): When {
  if (n === 1) return repeat('0 * * * *', 'Every hour, on the hour')
  if (![2, 3, 4, 6, 8, 12].includes(n)) throw new Problem('It can repeat every 1, 2, 3, 4, 6, 8 or 12 hours.')
  return repeat(`0 */${n} * * *`, `Every ${n} hours, on the hour`)
}

function monthly(day: string, time: string | undefined): When {
  const d = Number(day)
  if (d < 1 || d > 28) throw new Problem('Pick a day of the month from 1 to 28, so that no month is skipped.')
  const t = need(time)
  return repeat(`${t.minute} ${t.hour} ${d} * *`, `On the ${ordinal(d)} of every month at ${timeWords(t)}`)
}

// The first that matches wins, so the more particular forms come first.
const RULES: Rule[] = [
  { pattern: `every\\s+(\\d+)\\s+minutes?`, read: (m) => everyMinutes(Number(m[1])) },
  { pattern: `every\\s+(\\d+)\\s+hours?`, read: (m) => everyHours(Number(m[1])) },
  { pattern: `(?:every\\s+hour|hourly)`, read: () => everyHours(1) },
  { pattern: `(?:every\\s+month|monthly)\\s+on\\s+the\\s+(\\d{1,2})(?:st|nd|rd|th)?${AT}?`, read: (m) => monthly(m[1]!, m[2]) },
  { pattern: `on\\s+the\\s+(\\d{1,2})(?:st|nd|rd|th)?\\s+of\\s+(?:every|each)\\s+month${AT}?`, read: (m) => monthly(m[1]!, m[2]) },
  {
    pattern: `(?:every\\s+(?:weekday|working\\s+day)|(?:on\\s+)?weekdays)${AT}?`,
    read: (m) => {
      const t = need(m[1])
      return repeat(`${t.minute} ${t.hour} * * 1-5`, `Every weekday (Monday to Friday) at ${timeWords(t)}`)
    },
  },
  {
    pattern: `(?:every\\s+weekend|(?:on\\s+)?weekends)${AT}?`,
    read: (m) => {
      const t = need(m[1])
      return repeat(`${t.minute} ${t.hour} * * 0,6`, `Every Saturday and Sunday at ${timeWords(t)}`)
    },
  },
  {
    pattern: `(?:every\\s+day|daily|each\\s+day|every\\s+morning)${AT}?`,
    read: (m) => {
      const t = need(m[1])
      return repeat(`${t.minute} ${t.hour} * * *`, `Every day at ${timeWords(t)}`)
    },
  },
  {
    pattern: `(?:every|each|weekly\\s+on|every\\s+week\\s+on)\\s+(${DAY}(?:\\s*(?:,|and|&)\\s*${DAY})*)${AT}?`,
    read: (m) => {
      const days = [...new Set(m[1]!.split(/\s*(?:,|\band\b|&)\s*/).filter(Boolean).map(dayNumber))].sort((a, b) => a - b)
      const t = need(m[2])
      return repeat(`${t.minute} ${t.hour} * * ${days.join(',')}`, `Every ${listWords(days.map(dayName))} at ${timeWords(t)}`)
    },
  },
  {
    pattern: `in\\s+(\\d+)\\s+(minutes?|hours?)`,
    read: (m, now) => {
      const unit = m[2]!.startsWith('h') ? 60 : 1
      const at = new Date(now.getTime() + Number(m[1]) * unit * 60_000)
      return once(at, now, `Once, ${onDate(at)} at ${timeWords({ hour: at.getHours(), minute: at.getMinutes() })}`)
    },
  },
  {
    pattern: `(today|tonight|tomorrow)${AT}?`,
    read: (m, now) => {
      const t = need(m[2])
      const at = dayOffset(now, m[1]!.toLowerCase() === 'tomorrow' ? 1 : 0, t)
      return once(at, now, `Once, ${onDate(at)} at ${timeWords(t)}`)
    },
  },
  {
    pattern: `(?:on|next)\\s+(${DAY})${AT}?`,
    read: (m, now) => {
      const t = need(m[2])
      const ahead = (dayNumber(m[1]!) - now.getDay() + 7) % 7
      let at = dayOffset(now, ahead, t)
      if (at.getTime() <= now.getTime() + 60_000) at = dayOffset(now, ahead + 7, t)
      return once(at, now, `Once, ${onDate(at)} at ${timeWords(t)}`)
    },
  },
]

const EXAMPLES_HINT = 'Start or end with when, such as “every Monday at 9am, …”, “every day at 5pm, …” or “tomorrow at noon, …”.'

// parseSchedule looks for when at the start of the sentence, and then at its end. The
// rest is what to do.
export function parseSchedule(sentence: string, now: Date = new Date()): ParseResult {
  const text = sentence.trim().replace(/\s+/g, ' ')
  if (!text) return { ok: false, problem: EXAMPLES_HINT }
  for (const end of [false, true]) {
    for (const rule of RULES) {
      const re = new RegExp(end ? `(?:^|[\\s,])${rule.pattern}[.!]?$` : `^${rule.pattern}(?=[\\s,:.]|$)`, 'i')
      const m = re.exec(text)
      if (!m) continue
      try {
        const when = rule.read(m, now)
        const rest = end ? text.slice(0, m.index) : text.slice(m[0].length)
        const prompt = rest.replace(/^[\s,:;.–—-]+(?:(?:please|then)\s+)?/i, '').replace(/[\s,:;–—-]+$/, '')
        if (!prompt) return { ok: false, problem: 'Now say what it should do, such as “summarise last week’s invoices in this folder”.' }
        return { ok: true, parsed: { when, prompt: prompt[0]!.toUpperCase() + prompt.slice(1) } }
      } catch (e) {
        if (e instanceof Problem) return { ok: false, problem: e.message }
        throw e
      }
    }
  }
  return { ok: false, problem: `I couldn’t tell when to run it. ${EXAMPLES_HINT}` }
}

// cronWords is when a saved schedule runs, for the forms this app makes. Anything else
// says only that it is a custom time.
export function cronWords(cron: string): string {
  const [min, hour, dom, month, dow] = cron.trim().split(/\s+/)
  if (dow === undefined || month !== '*') return `On a custom timetable (${cron})`
  const every = /^\*\/(\d+)$/
  if (hour === '*' && dom === '*' && dow === '*') {
    if (every.test(min!)) return `Every ${every.exec(min!)![1]} minutes`
    if (min === '0') return 'Every hour, on the hour'
  }
  if (min === '0' && every.test(hour!) && dom === '*' && dow === '*') return `Every ${every.exec(hour!)![1]} hours, on the hour`
  if (!/^\d+$/.test(min!) || !/^\d+$/.test(hour!)) return `On a custom timetable (${cron})`
  const at = `at ${timeWords({ hour: Number(hour), minute: Number(min) })}`
  if (/^\d+$/.test(dom!) && dow === '*') return `On the ${ordinal(Number(dom))} of every month ${at}`
  if (dom !== '*') return `On a custom timetable (${cron})`
  if (dow === '*') return `Every day ${at}`
  if (dow === '1-5') return `Every weekday (Monday to Friday) ${at}`
  if (dow === '0,6') return `Every Saturday and Sunday ${at}`
  if (/^[0-6](,[0-6])*$/.test(dow)) return `Every ${listWords(dow.split(',').map((d) => dayName(Number(d))))} ${at}`
  return `On a custom timetable (${cron})`
}
