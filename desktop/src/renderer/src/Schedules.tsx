import { useEffect, useRef, useState } from 'react'
import { newMsgId, type CreateScheduleParams, type ListSchedulesResult, type Run, type Schedule } from '@ergonlabs/omni-client'
import { Icon } from './Icon'
import {
  type Action,
  actionsFor,
  type Choices,
  createRequest,
  dateWords,
  defaults,
  extendBy,
  folderName,
  LIMITS,
  newest,
  reasonWords,
  runWords,
  SPEND,
  stateWords,
  tokenWords,
  waiting,
  whenWords,
} from './scheduleModel'
import { Markdown } from './Markdown'
import { parseSchedule, type Parsed } from './scheduleText'
import { Bad, Offline, useLoaded } from './ui'
import type { Panes } from './useView'

export type ScheduleApi = {
  list: () => Promise<ListSchedulesResult>
  create: (params: CreateScheduleParams) => Promise<unknown>
  update: (scheduleId: string, action: 'pause' | 'resume' | 'extend', by?: string) => Promise<unknown>
  remove: (scheduleId: string) => Promise<unknown>
  pickFolder: () => Promise<string | undefined>
}

// How often the list is read again, so that a run shows as it goes.
const REFRESH_MS = 4000

const message = (e: unknown) => (e instanceof Error ? e.message : String(e))

type Props = {
  api: ScheduleApi | undefined // undefined while the daemon can't be reached
  unsupported?: boolean // a daemon that keeps no schedules
  onOpen: (sessionId: string) => void
  panes?: Panes
  now?: number // for tests and screenshots
  start?: { list?: ListSchedulesResult; sentence?: string; confirm?: boolean; choices?: Partial<Choices>; open?: string; deleting?: string }
}

// Schedules is where a person has a task run by itself, and sees how each run went.
export function Schedules({ api, unsupported, onOpen, panes, now, start }: Props) {
  const loaded = useLoaded(api?.list)
  const { reload } = loaded
  useEffect(() => {
    if (!api) return
    const timer = setInterval(reload, REFRESH_MS)
    return () => clearInterval(timer)
  }, [api, reload])
  const list = start?.list ?? loaded.value
  const schedules = list?.schedules ?? []
  const needs = waiting(schedules).length

  return (
    <main className="home sched">
      {panes && !panes.sidebar && (
        <header className="bar no-side">
          <button className="icon-btn" aria-label="Show the sidebar" title="Show the sidebar  ⌘B" onClick={panes.toggleSidebar}>
            <Icon name="panelLeft" />
          </button>
        </header>
      )}
      <div className="home-scroll">
        <div className="home-col sched-col">
          <div className="home-head">
            <h1>Schedules</h1>
          </div>
          <p className="lede">Have omni do a task by itself, at the times you say. It runs only while your Mac is awake and omni is running, and after a restart each schedule waits for you to turn it on again.</p>
          {unsupported ? (
            <Bad>This version of omni’s background service can’t keep schedules. Update omni.</Bad>
          ) : (
            <>
              {!api && !start?.list && <Offline />}
              <NewSchedule api={api} onCreated={reload} start={start} />
              {loaded.problem && <Bad>{loaded.problem}</Bad>}
              {needs > 0 && (
                <p className="sched-needs" role="status">
                  {needs === 1 ? 'One schedule needs you.' : `${needs} schedules need you.`}
                </p>
              )}
              {list && schedules.length === 0 && <p className="home-keys">Nothing is scheduled yet.</p>}
              <ul className="sched-list">
                {[...schedules].reverse().map((s) => (
                  <Card key={s.id} schedule={s} api={api} onChanged={reload} onOpen={onOpen} now={now} open={start?.open === s.id} deleting={start?.deleting === s.id} />
                ))}
              </ul>
            </>
          )}
        </div>
      </div>
    </main>
  )
}

// NewSchedule reads a sentence, and shows what it understood before anything is saved.
function NewSchedule({ api, onCreated, start }: { api: ScheduleApi | undefined; onCreated: () => void; start: Props['start'] }) {
  const [sentence, setSentence] = useState(start?.sentence ?? '')
  const [choices, setChoices] = useState<Choices>({ ...defaults, ...start?.choices })
  const [parsed, setParsed] = useState<Parsed | undefined>(() => {
    const first = start?.confirm ? parseSchedule(start.sentence ?? '') : undefined
    return first?.ok ? first.parsed : undefined
  })
  const [problem, setProblem] = useState<string>()
  const [busy, setBusy] = useState(false)
  const msgId = useRef<string>(undefined) // kept through a failure, so a retry can't make two

  const set = (next: Partial<Choices>) => {
    msgId.current = undefined
    setChoices({ ...choices, ...next })
  }
  const edit = (text: string) => {
    msgId.current = undefined
    setSentence(text)
    setParsed(undefined)
    setProblem(undefined)
  }
  const check = () => {
    const result = parseSchedule(sentence)
    if (!result.ok) return setProblem(result.problem)
    if (!choices.folder) return setProblem('Choose the folder it works in.')
    setProblem(undefined)
    setParsed(result.parsed)
  }
  const pick = async () => {
    const folder = await api?.pickFolder()
    if (folder) {
      setProblem(undefined)
      set({ folder })
    }
  }
  const create = async () => {
    if (!api || !parsed || busy) return
    msgId.current ??= newMsgId()
    setBusy(true)
    setProblem(undefined)
    try {
      await api.create(createRequest(parsed, choices, msgId.current))
      msgId.current = undefined
      setSentence('')
      setParsed(undefined)
      onCreated()
    } catch (e) {
      setProblem(message(e))
    }
    setBusy(false)
  }

  return (
    <section className="sched-new sheet" aria-label="New schedule">
      <label>
        What should happen, and when?
        <textarea className="sheet-prompt" rows={2} value={sentence} placeholder="Every Monday at 9am, summarise last week’s invoices in this folder" onChange={(e) => edit(e.target.value)} />
      </label>
      <div className="sched-folder">
        <button type="button" className="btn small" onClick={() => void pick()} disabled={!api}>
          <Icon name="folder" size={13} />
          {choices.folder ? 'Change folder' : 'Choose a folder'}
        </button>
        <span title={choices.folder}>{choices.folder ? folderName(choices.folder) : 'No folder yet'}</span>
      </div>
      <div className="sheet-row">
        <label>
          How much it may use each run
          <select value={choices.spend} onChange={(e) => set({ spend: e.target.value })}>
            {SPEND.map((o) => (
              <option key={o.value} value={o.value}>
                {o.label}
              </option>
            ))}
          </select>
        </label>
        <label>
          Stop a run after
          <select value={choices.limit} onChange={(e) => set({ limit: e.target.value })}>
            {LIMITS.map((o) => (
              <option key={o.value} value={o.value}>
                {o.label}
              </option>
            ))}
          </select>
        </label>
      </div>
      <label>
        If your Mac is asleep at that time
        <select value={choices.missed} onChange={(e) => set({ missed: e.target.value as Choices['missed'] })}>
          <option value="run">Run it once when the Mac wakes</option>
          <option value="skip">Skip it</option>
        </select>
      </label>
      {problem && <Bad>{problem}</Bad>}
      {!parsed && (
        <div className="sheet-foot">
          <button type="button" className="btn primary" onClick={check} disabled={!sentence.trim()}>
            Continue
          </button>
        </div>
      )}
      {parsed && (
        <div className="sched-confirm" role="group" aria-label="Check this before saving">
          <h3>Is this right?</h3>
          <dl>
            <dt>What</dt>
            <dd>{parsed.prompt}</dd>
            <dt>When</dt>
            <dd>{parsed.when.words}</dd>
            <dt>Folder</dt>
            <dd title={choices.folder}>{folderName(choices.folder)}</dd>
            <dt>Limits</dt>
            <dd>
              Each run uses at most about {tokenWords(Number(choices.spend))} tokens (the units AI models count text in), and is stopped after {LIMITS.find((l) => l.value === choices.limit)?.label}, even if it is waiting for your approval.
            </dd>
            {parsed.when.kind === 'repeat' && (
              <>
                <dt>Ends</dt>
                <dd>{parsed.when.endsWords ?? 'After 30 days. You can keep it going.'}</dd>
              </>
            )}
          </dl>
          <div className="sheet-foot">
            <button type="button" className="btn ghost" onClick={() => setParsed(undefined)}>
              Change
            </button>
            <button type="button" className="btn primary" onClick={() => void create()} disabled={!api || busy}>
              {busy ? 'Saving…' : 'Create schedule'}
            </button>
          </div>
        </div>
      )}
    </section>
  )
}

// runAction does one of a schedule's buttons.
export function runAction(api: ScheduleApi, s: Schedule, action: Action, now?: number): Promise<unknown> {
  if (action === 'delete') return api.remove(s.id)
  if (action === 'extend') {
    const extended = api.update(s.id, 'extend', extendBy(s, now))
    // One that had ended comes back paused, and pressing the button meant keep running.
    return s.state === 'expired' ? extended.then(() => api.update(s.id, 'resume')) : extended
  }
  return api.update(s.id, action)
}

// stepsSentence says what a run did in one sentence: the same step over and over is
// said once, with how many times, rather than listed.
export function stepsSentence(steps: string[]): string {
  const runs: { text: string; n: number }[] = []
  for (const text of steps) {
    const last = runs[runs.length - 1]
    if (last && last.text === text) last.n++
    else runs.push({ text, n: 1 })
  }
  const parts = runs.map((r, i) => {
    const said = r.n === 1 ? r.text : `${r.text} ${r.n} times`
    return i === 0 ? said : said[0]!.toLowerCase() + said.slice(1)
  })
  return parts.join(', then ') + '.'
}

function Card({ schedule: s, api, onChanged, onOpen, now, open, deleting }: { schedule: Schedule; api: ScheduleApi | undefined; onChanged: () => void; onOpen: (id: string) => void; now?: number; open?: boolean; deleting?: boolean }) {
  const [problem, setProblem] = useState<string>()
  const [busy, setBusy] = useState(false)
  const [confirming, setConfirming] = useState(!!deleting)
  const [all, setAll] = useState(!!open)
  const state = stateWords(s)
  const reason = reasonWords(s)
  const runs = newest(s.runs)
  const shown = all ? runs : runs.slice(0, 1)

  const act = async (action: Action) => {
    if (!api || busy) return
    if (action === 'delete' && !confirming) return setConfirming(true)
    setBusy(true)
    setProblem(undefined)
    try {
      await runAction(api, s, action)
    } catch (e) {
      setProblem(message(e))
    }
    setBusy(false)
    setConfirming(false)
    onChanged()
  }

  return (
    <li className="sched-card" aria-label={s.title || s.prompt}>
      <div className="sched-top">
        {/* A short title, where the schedule has one, leads in quotes, as the agent's; the
            prompt it runs stays under it, whole. */}
        <strong>{s.title ? `“${s.title}”` : s.prompt}</strong>
        <span className={`sched-badge ${state.tone}`}>{state.word}</span>
      </div>
      {s.title && <p className="sched-prompt">{s.prompt}</p>}
      <p className="home-keys">
        {whenWords(s)}
        {s.folder && <> · in {folderName(s.folder)}</>}
        {s.state === 'active' && s.nextAtMs ? <> · next {dateWords(s.nextAtMs, now)}</> : null}
        {s.cron && s.expiresAtMs ? <> · ends {dateWords(s.expiresAtMs, now)}</> : null}
      </p>
      {s.author.kind === 'agent' && <p className="home-keys">omni proposed this one in a session, and you approved it.</p>}
      {reason && <p className="sched-reason">{reason}</p>}
      {problem && <Bad>{problem}</Bad>}
      <div className="sched-acts">
        {confirming ? (
          <>
            <span>Delete this schedule and its run history?</span>
            <button type="button" className="btn small danger" disabled={!api || busy} onClick={() => void act('delete')}>
              Yes, delete
            </button>
            <button type="button" className="btn small ghost" onClick={() => setConfirming(false)}>
              Keep it
            </button>
          </>
        ) : (
          actionsFor(s, now).map((a) => (
            <button key={a.action} type="button" className={a.action === 'delete' ? 'btn small ghost' : 'btn small'} disabled={!api || busy} onClick={() => void act(a.action)}>
              {a.label}
            </button>
          ))
        )}
      </div>
      {runs.length === 0 ? (
        <p className="home-keys">It hasn’t run yet.</p>
      ) : (
        <ul className="sched-runs" aria-label="Runs">
          {shown.map((r) => (
            <RunRow key={r.id} run={r} onOpen={onOpen} now={now} open={all} />
          ))}
        </ul>
      )}
      {runs.length > 1 && (
        <button type="button" className="btn small ghost" aria-expanded={all} onClick={() => setAll(!all)}>
          {all ? 'Show only the latest run' : `Show all ${runs.length} runs`}
        </button>
      )}
    </li>
  )
}

function RunRow({ run, onOpen, now, open }: { run: Run; onOpen: (id: string) => void; now?: number; open: boolean }) {
  const words = runWords(run)
  const [more, setMore] = useState(open)
  const log = run.log ?? []
  const has = log.length > 0 || !!run.answer
  return (
    <li className="sched-run">
      <div className="sched-run-top">
        <span className={`sched-badge ${words.tone}`}>{words.word}</span>
        <span className="home-when">{dateWords(run.slotMs, now)}</span>
      </div>
      {words.detail && <p className="home-keys">{words.detail}</p>}
      <div className="sched-acts">
        {has && (
          <button type="button" className="btn small ghost" aria-expanded={more} onClick={() => setMore(!more)}>
            {more ? 'Hide what happened' : 'What happened'}
          </button>
        )}
        {run.sessionId && (
          <button type="button" className={run.status === 'needs_input' ? 'btn small primary' : 'btn small ghost'} onClick={() => onOpen(run.sessionId!)}>
            {run.status === 'needs_input' ? 'Open and answer' : 'Open the conversation'}
          </button>
        )}
      </div>
      {more && has && (
        <div className="sched-log">
          {log.length > 0 && <p>{stepsSentence(log.map((step) => step.text))}</p>}
          {run.answer && (
            <>
              <h4>What it said</h4>
              <Markdown text={run.answer} />
            </>
          )}
        </div>
      )}
    </li>
  )
}
