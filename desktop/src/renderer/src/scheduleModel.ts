// What the Schedules screen says and sends, apart from how it looks.
import type { CreateScheduleParams, Run, Schedule } from '@ergonlabs/omni-client'
import { cronWords, type Parsed, timeWords } from './scheduleText'

// How much the AI may read and write in one run, in the daemon's unit.
export const SPEND = [
  { value: '200000', label: 'A little (a short task)' },
  { value: '1000000', label: 'A normal amount' },
  { value: '3000000', label: 'A lot (many large files)' },
] as const

// How long a run can go, waiting for an approval included.
export const LIMITS = [
  { value: '15m', label: '15 minutes' },
  { value: '1h', label: '1 hour' },
  { value: '4h', label: '4 hours' },
  { value: '24h', label: '24 hours' },
] as const

// A repeating schedule ends, and 30 days is the longest the daemon gives at once.
export const LASTS_DAYS = 30
const DAY_MS = 24 * 60 * 60 * 1000
// A monthly total has room for a run a day, and no more.
const RUNS_IN_TOTAL = 30

export type Choices = { folder: string; spend: string; limit: string; missed: 'run' | 'skip' }

export const defaults: Choices = { folder: '', spend: '1000000', limit: '1h', missed: 'run' }

export const tokenWords = (n: number) => (n >= 1_000_000 ? `${+(n / 1_000_000).toFixed(1)} million` : `${Math.round(n / 1000)} thousand`)

export function createRequest(parsed: Parsed, choices: Choices, clientMsgId: string): CreateScheduleParams {
  const { when, prompt } = parsed
  const perRun = Number(choices.spend)
  return {
    clientMsgId,
    path: choices.folder,
    newSession: true,
    spec: {
      prompt,
      ...(when.kind === 'repeat'
        ? { cron: when.cron, expiresIn: `${when.lastsHours ?? LASTS_DAYS * 24}h` }
        : { at: new Date(when.atMs).toISOString().replace(/\.\d{3}Z$/, 'Z') }),
      onMissed: choices.missed,
      timeLimit: choices.limit,
      maxTokensPerFiring: perRun,
      maxTokensTotal: perRun * (when.kind === 'repeat' ? RUNS_IN_TOTAL : 1),
    },
  }
}

export function dateWords(ms: number, now: number = Date.now()): string {
  const at = new Date(ms)
  const time = timeWords({ hour: at.getHours(), minute: at.getMinutes() })
  const day = new Date(at.getFullYear(), at.getMonth(), at.getDate()).getTime()
  const today = new Date(now)
  const diff = Math.round((day - new Date(today.getFullYear(), today.getMonth(), today.getDate()).getTime()) / DAY_MS)
  if (diff === 0) return `today at ${time}`
  if (diff === 1) return `tomorrow at ${time}`
  if (diff === -1) return `yesterday at ${time}`
  return `${at.getDate()} ${at.toLocaleString('en-US', { month: 'short' })} at ${time}`
}

export const folderName = (path: string) => path.replace(/\/+$/, '').split('/').at(-1) || path

export function whenWords(s: Schedule): string {
  if (s.cron) return cronWords(s.cron)
  const at = s.nextAtMs || s.lastAtMs || s.createdAtMs
  return `Once, ${dateWords(at)}`
}

export type Tone = 'good' | 'bad' | 'wait' | 'quiet'

export function stateWords(s: Schedule): { word: string; tone: Tone } {
  switch (s.state) {
    case 'active':
      return { word: 'On', tone: 'good' }
    case 'held':
      return { word: 'Waiting for you to turn it on again', tone: 'wait' }
    case 'paused':
      return { word: 'Paused', tone: 'quiet' }
    case 'expired':
      return { word: 'Ended', tone: 'quiet' }
    case 'done':
      return { word: 'Finished', tone: 'quiet' }
    default:
      return { word: s.state, tone: 'quiet' }
  }
}

// Why a schedule isn't running, in the app's words. The daemon's own reason names a
// client by its ID when a person paused it, which means nothing to them.
export function reasonWords(s: Schedule): string | undefined {
  if (s.state === 'held') return 'omni restarted. Turn it on to approve it again.'
  if (!s.reason) return undefined
  if (s.reason.startsWith('paused by ')) return undefined
  return capital(s.reason)
}

const capital = (s: string) => s.charAt(0).toUpperCase() + s.slice(1)

export function runWords(run: Run): { word: string; tone: Tone; detail?: string } {
  const detail = run.detail ? capital(run.detail) : undefined
  switch (run.status) {
    case 'running':
      return { word: 'Running now', tone: 'quiet', detail }
    case 'needs_input':
      return { word: 'Needs your input', tone: 'wait', detail: 'It is waiting for your approval.' }
    case 'done':
      return { word: 'Done', tone: 'good', detail: run.lateMs ? 'It ran late.' : detail }
    case 'failed':
      return { word: 'Failed', tone: 'bad', detail }
    case 'blocked':
      return { word: 'A safety check blocked a step', tone: 'bad', detail }
    case 'missed':
      return { word: (run.times ?? 1) > 1 ? `Didn’t run (${run.times} times)` : 'Didn’t run', tone: 'wait', detail }
    case 'timed_out':
      return { word: 'Timed out', tone: 'bad', detail }
    case 'stopped':
      return { word: 'Stopped', tone: 'quiet', detail }
    default:
      return { word: run.status, tone: 'quiet', detail }
  }
}

export type Action = 'pause' | 'resume' | 'extend' | 'delete'

export function actionsFor(s: Schedule, now: number = Date.now()): { action: Action; label: string }[] {
  const out: { action: Action; label: string }[] = []
  if (s.state === 'active') out.push({ action: 'pause', label: 'Pause' })
  if (s.state === 'held' || s.state === 'paused') out.push({ action: 'resume', label: 'Turn on' })
  // Offered in its last week, so it isn't a button that does next to nothing.
  const ending = !!s.cron && !!s.expiresAtMs && s.expiresAtMs - now < 7 * DAY_MS
  if (ending && s.state !== 'done') out.push({ action: 'extend', label: s.state === 'expired' ? 'Renew for 30 days' : 'Keep running' })
  out.push({ action: 'delete', label: 'Delete' })
  return out
}

// How much longer to give it: up to 30 days from now, in whole hours.
export function extendBy(s: Schedule, now: number = Date.now()): string {
  const from = Math.max(s.expiresAtMs ?? 0, now)
  return `${Math.max(1, Math.floor((now + LASTS_DAYS * DAY_MS - from) / (60 * 60 * 1000)))}h`
}

export const newest = (runs: Run[] | null | undefined) => [...(runs ?? [])].reverse()

// Which runs want a person, for the note at the top.
export const waiting = (list: Schedule[]) => list.filter((s) => s.state === 'held' || s.runs?.some((r) => r.status === 'needs_input'))
