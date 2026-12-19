// Made-up schedules for the browser preview (#screen=schedules) and for tests.
import type { ListSchedulesResult, Schedule } from '@ergonlabs/omni-client'

const at = (day: number, hour: number) => new Date(2026, 11, day, hour, 0).getTime()

const base = {
  author: { kind: 'person' },
  createdAtMs: at(1, 9),
  limits: { firingTokens: 1_000_000, totalTokens: 30_000_000 },
  onMissed: 'run',
  projectId: 'prj_demo',
  spent: {},
  newSession: true,
  folder: '/Users/sam/Documents/Invoices',
}

export const demoSchedules: Schedule[] = [
  {
    ...base,
    id: 'sch_weekly',
    title: 'Weekly invoices',
    prompt: 'Summarise last week’s invoices in this folder',
    cron: '0 9 * * 1',
    state: 'active',
    nextAtMs: at(14, 9),
    expiresAtMs: at(30, 9),
    runs: [
      { id: 'r1', slotMs: at(7, 9), status: 'done', sessionId: 'ses_a', answer: '**Summary**\n\n- 12 invoices, 8,420 in all\n- Two are unpaid', log: [{ text: 'Ran a command' }, { text: 'Ran a command' }, { text: 'Ran a command' }, { text: 'Ran a command' }, { text: 'Ran a command' }, { text: 'Changed summary.docx' }] },
      { id: 'r2', slotMs: at(9, 9), status: 'missed', times: 2, detail: 'your Mac was asleep, omni wasn’t running, or the schedule was off' },
      { id: 'r3', slotMs: at(10, 9), status: 'blocked', detail: 'it finished, but a safety check blocked a step', sessionId: 'ses_b', log: [{ text: 'A safety check blocked a step: Ran a command' }] },
      { id: 'r4', slotMs: at(11, 9), status: 'timed_out', detail: 'waiting for your approval timed out', sessionId: 'ses_c' },
      { id: 'r5', slotMs: at(12, 9), status: 'needs_input', sessionId: 'ses_d', log: [{ text: 'Asked for your approval: Send the summary' }] },
    ],
  },
  {
    ...base,
    id: 'sch_daily',
    prompt: 'List the files added since yesterday',
    cron: '30 17 * * 1-5',
    state: 'held',
    nextAtMs: at(11, 17),
    expiresAtMs: at(16, 9),
    runs: [{ id: 'held:1', slotMs: at(11, 17), status: 'missed', times: 1, detail: 'it is waiting for you to turn it on again' }],
  },
]

export const demoList: ListSchedulesResult = { schedules: demoSchedules, note: '' }

export function fixtureSchedules(state?: string) {
  if (state === 'confirm')
    return { list: { schedules: [], note: '' }, sentence: 'every Monday at 9, summarise last week’s invoices in this folder', confirm: true, choices: { folder: '/Users/sam/Documents/Invoices' } }
  if (state === 'empty') return { list: { schedules: [], note: '' } }
  return { list: demoList, open: state === 'runs' ? 'sch_weekly' : undefined }
}
