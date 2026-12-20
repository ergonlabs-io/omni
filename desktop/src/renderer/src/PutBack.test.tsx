import { renderToStaticMarkup } from 'react-dom/server'
import { describe, expect, it, vi } from 'vitest'
import { type Outcome, RpcError } from '@ergonlabs/omni-client'
import { apply, check, type Phase, TurnChanges, type TurnFile, undoPutBack } from './PutBack'
import { failWords, planParts, planState, putBackApi, type PutBackApi, resultLine, whyWords } from './putBackApi'

const FILES: TurnFile[] = [
  { path: 'budget/q3.xlsx', change: 'modify', added: 2, removed: 2 },
  { path: 'notes.txt', change: 'add', added: 3 },
]

const plan: Outcome = { reverted: false, exact: true, to: 'cp3', undo: 'cp5', restored: ['budget/q3.xlsx'], removed: ['notes.txt'], trashed: ['notes.txt'] }
const done: Outcome = { ...plan, reverted: true }

const html = (phase: Phase, path?: string, extra: Partial<Parameters<typeof TurnChanges>[0]> = {}) =>
  renderToStaticMarkup(<TurnChanges turn="t1" files={FILES} api={fakeApi()} shown={{ target: { turn: 't1', path }, phase }} {...extra} />)

function fakeApi(over: Partial<PutBackApi> = {}): PutBackApi {
  return { preview: vi.fn(async () => plan), run: vi.fn(async () => done), undo: vi.fn(async () => ({ ...done, restored: ['budget/q3.xlsx', 'notes.txt'], removed: [], trashed: [] })), ...over }
}

describe('a tidy-up', () => {
  const MOVES: TurnFile[] = [
    ...Array.from({ length: 14 }, (_, i) => ({ path: `Photos/IMG_${i}.jpg`, change: 'move', from: `IMG_${i}.jpg` })),
    { path: 'old.txt', change: 'delete', removed: 3 },
  ]

  it('says moves are moves, and a deleted file is deleted', () => {
    const out = renderToStaticMarkup(<TurnChanges turn="t1" files={MOVES} api={fakeApi()} />)
    expect(out).toContain('Moved 14 files and deleted 1')
    expect(out).toContain('Moved 14 files to Photos')
    expect(out).toContain('deleted</span>')
    expect(out).not.toContain('>changed<')
  })
})

describe('a turn’s changes', () => {
  it('lists the files with a button for the turn and one for each file', () => {
    const out = renderToStaticMarkup(<TurnChanges turn="t1" files={FILES} api={fakeApi()} />)
    expect(out).toContain('Changed 1 file and made 1')
    expect(out).toContain('Put back what this turn changed')
    expect(out).toContain('aria-label="Put back budget/q3.xlsx"')
    expect(out).toContain('aria-label="Put back notes.txt"')
    expect(out).toContain('>made<')
    expect(out).not.toContain('disabled')
  })

  it('waits while the turn runs, and says why', () => {
    const out = renderToStaticMarkup(<TurnChanges turn="t1" files={FILES} api={fakeApi()} held="omni is still working." />)
    expect(out.match(/disabled=""/g)?.length).toBe(3)
    expect(out).toContain('omni is still working.')
  })

  it('shows nothing for a turn that changed nothing', () => {
    expect(renderToStaticMarkup(<TurnChanges turn="t1" files={[]} api={fakeApi()} />)).toBe('')
    // Once put back, a file says so and can't be put back again; the count follows.
    const back = renderToStaticMarkup(<TurnChanges turn="t1" files={FILES} api={fakeApi()} back={new Set(['notes.txt'])} />)
    expect(back).toContain('Changed 1 file and put back 1')
    expect(back).toContain('Already put back')
    const all = renderToStaticMarkup(<TurnChanges turn="t1" files={FILES} api={fakeApi()} back={new Set(['notes.txt', 'budget/q3.xlsx'])} />)
    expect(all).toContain('Everything this turn changed is put back')
  })

  it('says what will happen before anything does', () => {
    const out = html({ at: 'plan', plan })
    expect(out).toContain('alertdialog')
    expect(out).toContain('will change these files')
    expect(out).toContain('Go back to how it was before this turn')
    expect(out).toContain('budget/q3.xlsx')
    expect(out).toContain('so it goes to the Trash')
    expect(out).toContain('>Put back<')
    expect(out).toContain('Cancel')
    expect(out).not.toContain('Put back anyway')
  })

  it('stops at work that isn’t omni’s, and offers to go ahead keeping a copy', () => {
    const blocked: Outcome = { ...plan, conflicts: [{ path: 'budget/q3.xlsx', why: "it was also changed outside this session's tool calls" }] }
    const out = html({ at: 'plan', plan: blocked })
    expect(out).toContain('can’t be put back yet, so nothing has changed')
    expect(out).toContain('changed after this turn, by you or another program')
    expect(out).toContain('Put back anyway')
    expect(out).toContain('keeps a copy')
    expect(out).not.toContain('>Put back<')
    // A reason force can't get past offers nothing to force.
    const fixed: Outcome = { ...plan, conflicts: [{ path: 'x', why: 'x is protected', fixed: true }] }
    expect(html({ at: 'plan', plan: fixed })).not.toContain('Put back anyway')
  })

  it('names what a later turn changed too, what changed since and what no copy holds', () => {
    const out = html({ at: 'plan', plan: { ...plan, later: ['budget/q3.xlsx'], kept: ['other.txt'], notKept: ['.env'] } })
    expect(out).toContain('A later turn changed this too')
    expect(out).toContain('Changed since by you or another program')
    expect(out).toContain('omni never keeps copies of these')
    expect(out).toContain('.env')
  })

  it('says when there is nothing to put back', () => {
    expect(html({ at: 'plan', plan: { reverted: false, exact: true, to: 'cp1' } }, 'notes.txt')).toContain('this file is already as before this turn')
  })

  it('says what happened, and offers to undo it', () => {
    const out = html({ at: 'done', result: done })
    expect(out).toContain('Put back 1 file, and moved 1 file this turn made to the Trash.')
    expect(out).toContain('stay there until you empty it')
    expect(out).toContain('>Undo<')
    expect(html({ at: 'done', result: done, undone: true })).toContain('Undone')
  })

  it('says what couldn’t be put back after, and why', () => {
    const partly: Outcome = { ...done, removed: [], trashed: [], kept: ['other.txt'], conflicts: [{ path: 'notes.txt', why: "couldn't move notes.txt to the Trash (/h/.Trash): permission denied" }] }
    const out = html({ at: 'done', result: partly })
    expect(out).toContain('Couldn’t be put back')
    expect(out).toContain('couldn’t be moved to the Trash')
    expect(out).toContain('other.txt')
  })

  it('shows a refusal in words', () => {
    expect(html({ at: 'failed', why: 'omni is still working in this session. Stop it, or wait for it to finish, then try again.' })).toContain('role="alert"')
    expect(html({ at: 'checking' })).toContain('Checking what would change')
    expect(html({ at: 'working' })).toContain('Putting back')
  })
})

describe('the steps a click takes', () => {
  it('asks first, and does nothing until told', async () => {
    const api = fakeApi()
    const phase = await check(api, { turn: 't1', path: 'notes.txt' })
    expect(api.preview).toHaveBeenCalledWith({ turn: 't1', path: 'notes.txt' })
    expect(api.run).not.toHaveBeenCalled()
    expect(phase).toEqual({ at: 'plan', plan })
  })

  it('puts back, and then undoes', async () => {
    const api = fakeApi()
    expect(await apply(api, { turn: 't1' }, false)).toEqual({ at: 'done', result: done })
    expect(api.run).toHaveBeenCalledWith({ turn: 't1' }, false)
    const undone = await undoPutBack(api, 'cp5')
    expect(api.undo).toHaveBeenCalledWith('cp5')
    expect(undone).toMatchObject({ at: 'done', undone: true })
  })

  it('a busy session says so', async () => {
    const api = fakeApi({ preview: vi.fn(async () => Promise.reject(new RpcError(-32000, 'session s is in a turn', { code: 'session_busy' } as never))) })
    const phase = await check(api, { turn: 't1' })
    expect(phase.at).toBe('failed')
    expect(phase.at === 'failed' && phase.why).toContain('omni is still working in this session')
  })
})

describe('the words and the calls', () => {
  it('asks the daemon for one turn, or one file of it, and a dry run first', async () => {
    const call = vi.fn(async () => plan)
    const api = putBackApi({ call } as never, 'ses_1')
    await api.preview({ turn: 't1' })
    expect(call).toHaveBeenLastCalledWith('session.revert', { sessionId: 'ses_1', undoTurn: 't1', dryRun: true })
    await api.run({ turn: 't1', path: 'a.txt' }, false)
    expect(call).toHaveBeenLastCalledWith('session.revert', expect.objectContaining({ sessionId: 'ses_1', undoTurn: 't1', paths: ['a.txt'] }))
    expect((call.mock.lastCall as unknown as [string, Record<string, unknown>])[1]).not.toHaveProperty('force')
    expect((call.mock.lastCall as unknown as [string, Record<string, unknown>])[1].clientMsgId).toBeTruthy()
    await api.run({ turn: 't1' }, true)
    expect(call).toHaveBeenLastCalledWith('session.revert', expect.objectContaining({ force: true }))
    await api.undo('cp7')
    expect(call).toHaveBeenLastCalledWith('session.revert', expect.objectContaining({ sessionId: 'ses_1', checkpoint: 'cp7' }))
  })

  it('reads plans and results', () => {
    expect(planState(plan)).toEqual({ nothing: false, blocked: false, forcible: false })
    expect(planParts(plan).map((p) => p.text)).toEqual(['Go back to how it was before this turn', 'Made by this turn, so it goes to the Trash'])
    expect(resultLine({ reverted: false, exact: false, to: 'x', conflicts: [{ path: 'a', why: 'b' }] })).toContain('Nothing was changed')
    expect(resultLine({ ...done, repeat: true })).toBe('That was already put back.')
    expect(resultLine({ reverted: true, exact: true, to: 'x', restored: ['a', 'b'], fromTrash: ['a'], trashLeft: ['b'] })).toBe("Put back 2 files. 1 file came back from omni's copy, so the Trash may still hold another.")
    // A turn's moves go back as moves, not as files made and files to the Trash.
    const moves: Outcome = { reverted: false, exact: false, to: 'cp1', restored: ['a.pdf', 'b.txt'], removed: ['Sorted/a.pdf', 'made.txt'], trashed: ['made.txt'], moved: [{ from: 'Sorted/a.pdf', to: 'a.pdf' }] }
    expect(planParts(moves).map((p) => [p.text, p.paths.map((x) => x.path)])).toEqual([
      ['Moved back to where it was before this turn', ['a.pdf']],
      ['Go back to how it was before this turn', ['b.txt']],
      ['Made by this turn, so it goes to the Trash', ['made.txt']],
    ])
    expect(resultLine({ ...moves, reverted: true })).toBe('Moved 1 file back to where it was, and put back 1 file, and moved 1 file this turn made to the Trash.')
    // Folders a turn made to sort photos into aren't counted as files.
    const sorted: Outcome = { reverted: true, exact: true, to: 'cp1', restored: ['a.jpg', 'b.jpg'], removed: ['Photos/2024/a.jpg', 'Photos/2024/b.jpg', 'Photos/2024', 'Photos'], moved: [{ from: 'Photos/2024/a.jpg', to: 'a.jpg' }, { from: 'Photos/2024/b.jpg', to: 'b.jpg' }], folders: ['Photos/2024', 'Photos'] }
    expect(resultLine(sorted)).toBe('Moved 2 files back to where they were, and took away 2 folders this turn made, once empty.')
    expect(planParts(sorted).map((p) => p.text)).toEqual(['Moved back to where they were before this turn', 'Folders this turn made, taken away once empty'])
    // Nothing done because everything failed isn't "nothing needed".
    const failed: Outcome = { reverted: true, exact: false, to: 'cp1', conflicts: [{ path: 'made.txt', why: "couldn't move made.txt to the Trash" }] }
    expect(resultLine(failed)).toBe('Nothing was put back.')
    expect(resultLine({ reverted: true, exact: true, to: 'cp1' })).toContain('Nothing needed putting back')
    expect(whyWords({ path: 'a', why: "it isn't what this session last left there" })).toBe('it was changed since omni last touched it')
    expect(failWords(new Error('invalid params: this session hasn\'t changed anything to revert: turn t changed no files'))).toContain('didn’t change any files')
  })
})
