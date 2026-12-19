import { renderToStaticMarkup } from 'react-dom/server'
import { describe, expect, it } from 'vitest'
import type { Schedule } from '@ergonlabs/omni-client'
import { demoList, demoSchedules, fixtureSchedules } from '../../fixtures/schedules'
import { actionsFor, createRequest, defaults, extendBy, reasonWords, runWords, stateWords, whenWords } from './scheduleModel'
import { cronWords, parseSchedule } from './scheduleText'
import { runAction, type ScheduleApi, Schedules, stepsSentence } from './Schedules'
import { Sidebar } from './Sidebar'

// Saturday 12 December 2026, mid-morning, in whatever zone the tests run.
const now = new Date(2026, 11, 12, 10, 30)
const none = () => {}

const when = (sentence: string) => {
  const r = parseSchedule(sentence, now)
  if (!r.ok) throw new Error(r.problem)
  return r.parsed
}

describe('reading a sentence', () => {
  it.each([
    ['every Monday at 9, summarise last week’s invoices in this folder', '0 9 * * 1', 'Summarise last week’s invoices in this folder'],
    ['Summarise the invoices every Monday at 9am.', '0 9 * * 1', 'Summarise the invoices'],
    ['every day at 5:30pm tidy the downloads', '30 17 * * *', 'Tidy the downloads'],
    ['daily at noon, list new files', '0 12 * * *', 'List new files'],
    ['every weekday at 8 check the reports', '0 8 * * 1-5', 'Check the reports'],
    ['every Thursday and Tuesday at 14:00 back up the notes', '0 14 * * 2,4', 'Back up the notes'],
    ['on the 1st of every month at 9, total the receipts', '0 9 1 * *', 'Total the receipts'],
    ['every 30 minutes, look for new files', '*/30 * * * *', 'Look for new files'],
    ['every 2 hours look for new files', '0 */2 * * *', 'Look for new files'],
  ])('%s', (sentence, cron, prompt) => {
    const got = when(sentence)
    expect(got.when).toMatchObject({ kind: 'repeat', cron })
    expect(got.prompt).toBe(prompt)
  })

  it('reads one time only', () => {
    expect(when('tomorrow at 3pm send me a summary').when).toMatchObject({ kind: 'once', atMs: new Date(2026, 11, 13, 15, 0).getTime() })
    expect(when('in 20 minutes check the folder').when).toMatchObject({ atMs: now.getTime() + 20 * 60_000 })
    expect(when('on Monday at 9 check the folder').when).toMatchObject({ atMs: new Date(2026, 11, 14, 9, 0).getTime() })
    // Saturday at 9 has gone by today, so it is next week's.
    expect(when('on Saturday at 9 check the folder').when).toMatchObject({ atMs: new Date(2026, 11, 19, 9, 0).getTime() })
  })

  it.each([
    ['every Monday summarise the invoices', 'what time'],
    ['summarise the invoices', 'couldn’t tell when'],
    ['every Monday at 9', 'what it should do'],
    ['every 7 minutes look', '5, 10, 15, 20 or 30'],
    ['today at 9 look', 'already passed'],
    ['on the 31st of every month at 9 total', '1 to 28'],
    ['every day at 25 look', 'isn’t a time'],
  ])('doesn’t guess: %s', (sentence, says) => {
    const r = parseSchedule(sentence, now)
    expect(r.ok).toBe(false)
    expect(!r.ok && r.problem).toContain(says)
  })

  it('says a saved timetable back in words', () => {
    expect(cronWords('0 9 * * 1')).toBe('Every Monday at 9:00 AM')
    expect(cronWords('30 17 * * 1-5')).toBe('Every weekday (Monday to Friday) at 5:30 PM')
    expect(cronWords('0 9 1 * *')).toBe('On the 1st of every month at 9:00 AM')
    expect(cronWords('*/15 * * * *')).toBe('Every 15 minutes')
    expect(cronWords('0 9 * 2 *')).toContain('custom timetable')
  })
})

describe('how long a repeating schedule lasts', () => {
  const lasts = (sentence: string) => {
    const got = when(sentence)
    return { when: got.when as { lastsHours?: number; endsWords?: string }, prompt: got.prompt }
  }
  const hoursTo = (y: number, m: number, d: number) => Math.ceil((new Date(y, m, d, 23, 59).getTime() - now.getTime()) / 3_600_000)

  it('ends when the person said, if the daemon allows it', () => {
    const a = lasts('Every Monday at 9am until the end of December, summarise the invoices')
    expect(a.prompt).toBe('Summarise the invoices')
    expect(a.when.endsWords).toBe('31 Dec. You can keep it going.')
    expect(a.when.lastsHours).toBe(hoursTo(2026, 11, 31))
    expect(lasts('every Monday at 9 summarise the invoices until 20 December').when.endsWords).toBe('20 Dec. You can keep it going.')
    expect(lasts('every Monday at 9 summarise the invoices until Dec 24th.').when.endsWords).toBe('24 Dec. You can keep it going.')
    expect(lasts('every Monday at 9am for 3 weeks, summarise').when).toMatchObject({ lastsHours: 21 * 24, endsWords: '2 Jan. You can keep it going.' })
    expect(lasts('Every Monday at 9am for a month summarise').when).toMatchObject({ lastsHours: 30 * 24, endsWords: '11 Jan. You can keep it going.' })
  })

  it('says so when what was asked is beyond the limit', () => {
    const a = lasts('Every Monday at 9am until the end of January, summarise the invoices')
    expect(a.when).toMatchObject({ lastsHours: 720, endsWords: 'Schedules end after 30 days at most, so this one ends 11 Jan. You can keep it going.' })
    expect(lasts('every Monday at 9 summarise for 3 months').when.lastsHours).toBe(720)
  })

  it('lasts the most the daemon gives when no end was asked', () => {
    const req = createRequest(when('every Monday at 9 summarise'), { ...defaults, folder: '/tmp/x' }, 'm')
    expect(req.spec.expiresIn).toBe('720h')
  })

  it('sends what was asked', () => {
    const req = createRequest(when('every Monday at 9 until 20 December summarise'), { ...defaults, folder: '/tmp/x' }, 'm')
    expect(req.spec.expiresIn).toBe(`${hoursTo(2026, 11, 20)}h`)
  })

  it('doesn’t take an end for a single time, or one that has gone by', () => {
    for (const [s, says] of [
      ['tomorrow at 9 look until 20 December', 'only goes with a schedule that repeats'],
      ['every Monday at 9 look until 1 December 2026', 'already passed'],
    ] as const) {
      const r = parseSchedule(s, now)
      expect(r.ok).toBe(false)
      expect(!r.ok && r.problem).toContain(says)
    }
  })
})

describe('what is saved', () => {
  it('is a new session in the folder each time, with a limit on each run', () => {
    const req = createRequest(when('every Monday at 9 summarise'), { ...defaults, folder: '/tmp/inv', limit: '15m', missed: 'skip' }, 'm1')
    expect(req).toEqual({
      clientMsgId: 'm1',
      path: '/tmp/inv',
      newSession: true,
      spec: { prompt: 'Summarise', cron: '0 9 * * 1', expiresIn: '720h', onMissed: 'skip', timeLimit: '15m', maxTokensPerFiring: 1_000_000, maxTokensTotal: 30_000_000 },
    })
  })

  it('has no expiry and no more than one run’s spending for a single time', () => {
    const req = createRequest(when('tomorrow at 9 look'), { ...defaults, folder: '/tmp/inv' }, 'm2')
    expect(req.spec.at).toMatch(/^2026-12-1\dT\d\d:00:00Z$/)
    expect(req.spec.cron).toBeUndefined()
    expect(req.spec.expiresIn).toBeUndefined()
    expect(req.spec.maxTokensTotal).toBe(1_000_000)
  })
})

describe('what each run says', () => {
  it.each([
    [{ status: 'done' }, 'Done'],
    [{ status: 'failed', detail: 'the model is down' }, 'Failed'],
    [{ status: 'needs_input' }, 'Needs your input'],
    [{ status: 'missed', times: 1 }, 'Didn’t run'],
    [{ status: 'missed', times: 3 }, 'Didn’t run (3 times)'],
    [{ status: 'blocked' }, 'A safety check blocked a step'],
    [{ status: 'timed_out', detail: 'waiting for your approval timed out' }, 'Timed out'],
    [{ status: 'stopped' }, 'Stopped'],
    [{ status: 'running' }, 'Running now'],
  ])('%j', (run, word) => {
    expect(runWords({ id: 'r', slotMs: 0, ...run }).word).toBe(word)
  })

  it('keeps the daemon’s reason, as a sentence', () => {
    expect(runWords({ id: 'r', slotMs: 0, status: 'timed_out', detail: 'waiting for your approval timed out' }).detail).toBe('Waiting for your approval timed out')
  })

  it('says a held schedule is waiting for the person, and not the client that paused one', () => {
    const [weekly, daily] = demoSchedules as [Schedule, Schedule]
    expect(stateWords(daily).word).toContain('turn it on')
    expect(reasonWords({ ...weekly, state: 'paused', reason: 'paused by 3:app:9f' })).toBeUndefined()
    expect(reasonWords({ ...weekly, state: 'paused', reason: 'its session is gone' })).toBe('Its session is gone')
    expect(whenWords(weekly)).toBe('Every Monday at 9:00 AM')
  })
})

describe('the buttons', () => {
  const [weekly, daily] = demoSchedules as [Schedule, Schedule]
  const at = now.getTime()
  const labels = (s: Schedule) => actionsFor(s, at).map((a) => a.action)

  it('pause what is on, turn on what is paused or held, and always delete', () => {
    expect(labels(weekly)).toEqual(['pause', 'delete'])
    expect(labels({ ...weekly, state: 'paused' })).toEqual(['resume', 'delete'])
    expect(labels(daily)).toEqual(['resume', 'extend', 'delete'])
    expect(labels({ ...weekly, state: 'done', cron: undefined })).toEqual(['delete'])
  })

  const calls = () => {
    const made: string[] = []
    const api: ScheduleApi = {
      list: async () => demoList,
      create: async () => {},
      update: async (id, action, by) => void made.push(`${action} ${id}${by ? ` ${by}` : ''}`),
      remove: async (id) => void made.push(`delete ${id}`),
      pickFolder: async () => undefined,
    }
    return { api, made }
  }

  it('do what they say', async () => {
    const { api, made } = calls()
    await runAction(api, weekly, 'pause', at)
    await runAction(api, weekly, 'resume', at)
    await runAction(api, weekly, 'delete', at)
    expect(made).toEqual(['pause sch_weekly', 'resume sch_weekly', 'delete sch_weekly'])
  })

  it('keep a schedule running for up to 30 days from now, and turn an ended one back on', async () => {
    const { api, made } = calls()
    const ending = { ...weekly, expiresAtMs: at + 24 * 3600_000 }
    expect(extendBy(ending, at)).toBe('696h')
    await runAction(api, { ...ending, state: 'expired', expiresAtMs: at - 1000 }, 'extend', at)
    expect(made).toEqual(['extend sch_weekly 720h', 'resume sch_weekly'])
  })
})

describe('the screen', () => {
  const draw = (state?: string, extra: object = {}) =>
    renderToStaticMarkup(<Schedules api={undefined} onOpen={none} now={now.getTime()} start={{ ...fixtureSchedules(state), ...extra }} />)

  it('shows what was understood, to be confirmed before anything is saved', () => {
    const html = draw('confirm')
    expect(html).toContain('Is this right?')
    expect(html).toContain('Every Monday at 9:00 AM')
    expect(html).toContain('Summarise last week’s invoices in this folder')
    expect(html).toContain('Create schedule')
    expect(html).toContain('stopped after 1 hour')
    expect(html).toContain('1 million')
  })

  it('lists each schedule with its latest run and how to open it', () => {
    const html = draw()
    expect(html).toContain('Every Monday at 9:00 AM')
    expect(html).toContain('Waiting for you to turn it on again')
    expect(html).toContain('Needs your input')
    expect(html).toContain('Open and answer')
    expect(html).toContain('Show all 5 runs')
    expect(html).not.toContain('Timed out')
    expect(html).toContain('2 schedules need you.')
    expect(html).toMatch(/>Pause</)
    expect(html).toMatch(/>Turn on</)
    expect(html).toMatch(/>Delete</)
  })

  it('leads with a schedule’s title where it has one, and keeps its prompt whole under it', () => {
    const html = draw()
    expect(html).toContain('<strong>“Weekly invoices”</strong>')
    expect(html).toContain('<p class="sched-prompt">Summarise last week’s invoices in this folder</p>')
    expect(html).toContain('<strong>List the files added since yesterday</strong>')
  })

  it('shows every run and what happened in it', () => {
    const html = draw('runs')
    for (const word of ['Done', 'Didn’t run (2 times)', 'A safety check blocked a step', 'Timed out', 'Needs your input']) expect(html).toContain(word)
    expect(html).toContain('Waiting for your approval timed out')
    expect(html).toContain('Ran a command 5 times, then changed summary.docx.')
    expect(html).not.toContain('<li>Ran a command</li>')
    expect(html).toContain('Two are unpaid')
  })

  it('asks before deleting', () => {
    const html = draw(undefined, { deleting: 'sch_weekly' })
    expect(html).toContain('Delete this schedule and its run history?')
    expect(html).toContain('Yes, delete')
  })

  it('holds its buttons while the connection is down, and says when the daemon has no schedules', () => {
    expect(draw()).toMatch(/disabled="">Pause</)
    expect(renderToStaticMarkup(<Schedules api={undefined} unsupported onOpen={none} />)).toContain('Update omni')
  })

  it('is in the sidebar', () => {
    const html = renderToStaticMarkup(<Sidebar items={[]} selected={undefined} onSelect={none} onSchedules={none} schedulesOn footer={null} />)
    expect(html).toContain('aria-current="page"')
    expect(html).toContain('Schedules')
  })
})

describe('what a run did', () => {
  it('says repeated steps once, in a sentence', () => {
    expect(stepsSentence(['Ran a command', 'Ran a command', 'Ran a command', 'Changed summary.docx'])).toBe('Ran a command 3 times, then changed summary.docx.')
    expect(stepsSentence(['Read a.pdf'])).toBe('Read a.pdf.')
  })
})
