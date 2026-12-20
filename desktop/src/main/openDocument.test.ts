import { mkdirSync, mkdtempSync, realpathSync, rmSync, symlinkSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { afterEach, describe, expect, it } from 'vitest'
import { downloaded, fileDeps, MACRO_NOTE, openDocument, type OpenDeps, shownName } from './openDocument'

// A scratch project with synthetic files, and an opener that only says what it was given.
function world() {
  const top = realpathSync(mkdtempSync(join(tmpdir(), 'omni-open-')))
  const work = join(top, 'project')
  const outside = join(top, 'elsewhere')
  mkdirSync(join(work, 'docs'), { recursive: true })
  mkdirSync(outside)
  writeFileSync(join(work, 'docs', 'plan.docx'), 'synthetic')
  writeFileSync(join(work, 'notes.txt'), 'synthetic')
  writeFileSync(join(outside, 'secret.docx'), 'synthetic')
  symlinkSync(join(outside, 'secret.docx'), join(work, 'docs', 'link.docx'))
  mkdirSync(join(work, 'folder.docx'))
  writeFileSync(join(work, 'docs', 'budget.xlsm'), 'synthetic')
  symlinkSync(join(work, 'docs', 'budget.xlsm'), join(work, 'docs', 'budget.xlsx'))
  const opened: string[] = []
  const asked: string[] = []
  const questions: string[] = []
  const marked: string[] = []
  let answer = false
  let during: (() => void) | undefined
  const deps: OpenDeps = {
    ...fileDeps,
    quarantine: async (p) => {
      marked.push(p)
      during?.()
      return ''
    },
    workspace: async (id) => {
      asked.push(id)
      return id === 'ses_1' ? work : undefined
    },
    open: async (p) => {
      opened.push(p)
      return ''
    },
    confirmMacros: async (p) => {
      questions.push(p)
      return answer
    },
  }
  return { top, work, deps, opened, asked, questions, marked, answer: (yes: boolean) => (answer = yes), whileMarking: (f: () => void) => (during = f) }
}

let tops: string[] = []
afterEach(() => {
  for (const t of tops) rmSync(t, { recursive: true, force: true })
  tops = []
})

describe('openDocument', () => {
  it('opens a session’s Office file with the system’s opener, by where the daemon says it works', async () => {
    const w = world()
    tops.push(w.top)
    expect(await openDocument(w.deps, 'ses_1', 'docs/plan.docx')).toBeUndefined()
    expect(w.asked).toEqual(['ses_1'])
    expect(w.opened).toEqual([join(w.work, 'docs', 'plan.docx')])
  })

  it('opens nothing outside the session’s folder, or that isn’t an Office file', async () => {
    const w = world()
    tops.push(w.top)
    const refusals = await Promise.all(
      [
        ['ses_1', '../elsewhere/secret.docx'],
        ['ses_1', join(w.top, 'elsewhere', 'secret.docx')],
        ['ses_1', 'docs/link.docx'], // a link out of the folder
        ['ses_1', 'notes.txt'],
        ['ses_1', 'folder.docx'],
        ['ses_1', 'docs/missing.docx'],
        ['ses_2', 'docs/plan.docx'], // no folder the daemon knows
        ['ses_1', 42],
        [undefined, 'docs/plan.docx'],
      ].map(([s, p]) => openDocument(w.deps, s, p)),
    )
    for (const r of refusals) expect(typeof r).toBe('string')
    expect(w.opened).toEqual([])
  })

  it('says when the system couldn’t open it', async () => {
    const w = world()
    tops.push(w.top)
    expect(await openDocument({ ...w.deps, open: async () => 'No application knows how to open it.' }, 'ses_1', 'docs/plan.docx')).toBe(
      'It couldn’t be opened: No application knows how to open it.',
    )
  })

  it('opens a macro-enabled file only once the person says to', async () => {
    const w = world()
    tops.push(w.top)
    const file = join(w.work, 'docs', 'budget.xlsm')
    expect(await openDocument(w.deps, 'ses_1', 'docs/budget.xlsm')).toBe('It wasn’t opened.')
    expect(w.questions).toEqual([file])
    expect(w.opened).toEqual([])
    w.answer(true)
    expect(await openDocument(w.deps, 'ses_1', 'docs/budget.xlsm')).toBeUndefined()
    expect(w.opened).toEqual([file])
  })

  it('asks by where a link ends up, not by the name it was given', async () => {
    const w = world()
    tops.push(w.top)
    expect(await openDocument(w.deps, 'ses_1', 'docs/budget.xlsx')).toBe('It wasn’t opened.')
    expect(w.questions).toEqual([join(w.work, 'docs', 'budget.xlsm')])
    expect(w.opened).toEqual([])
  })

  it('asks nothing for a file that can’t hold macros', async () => {
    const w = world()
    tops.push(w.top)
    expect(await openDocument(w.deps, 'ses_1', 'docs/plan.docx')).toBeUndefined()
    expect(w.questions).toEqual([])
  })

  it('names the file in the question with hidden and direction-changing characters spelled out', () => {
    expect(shownName('invoice\u202Excod.docm')).toBe('invoice[U+202E]xcod.docm')
    expect(shownName('a\u200Bb\u0007.xlsm')).toBe('a[U+200B]b[U+0007].xlsm')
    expect(MACRO_NOTE.message('report\u2066.pptm')).toContain('report[U+2066].pptm')
    expect(MACRO_NOTE.detail).toContain('Protected View')
  })
})

describe('what opens is marked, and is what was asked about', () => {
  it('marks the file before it opens', async () => {
    const w = world()
    tops.push(w.top)
    expect(await openDocument(w.deps, 'ses_1', 'docs/plan.docx')).toBeUndefined()
    expect(w.marked).toEqual(w.opened)
  })

  it('opens nothing when the file is swapped for a link while it is checked', async () => {
    const w = world()
    tops.push(w.top)
    const file = join(w.work, 'docs', 'plan.docx')
    w.whileMarking(() => {
      rmSync(file)
      symlinkSync(join(w.work, 'docs', 'budget.xlsm'), file)
    })
    expect(await openDocument(w.deps, 'ses_1', 'docs/plan.docx')).toMatch(/changed|isn’t/)
    expect(w.opened).toEqual([])
  })

  it('opens nothing it couldn’t mark', async () => {
    const w = world()
    tops.push(w.top)
    w.deps.quarantine = async () => 'no room'
    expect(await openDocument(w.deps, 'ses_1', 'docs/plan.docx')).toMatch(/couldn’t mark/)
    expect(w.opened).toEqual([])
  })
})

describe('downloaded', () => {
  it('keeps only a mark with the download bit', () => {
    expect(downloaded('0083;676a1b2c;Safari;')).toBe(true)
    expect(downloaded('0081;1;omni;')).toBe(true)
    expect(downloaded('0040;676a1b2c;evil;')).toBe(false)
    expect(downloaded('zz;1;x;')).toBe(false)
    expect(downloaded(undefined)).toBe(false)
  })
})

describe.runIf(process.platform === 'darwin')('fileDeps.quarantine', () => {
  it('replaces a mark the agent set without the download bit, and keeps a browser’s', async () => {
    const { execFileSync } = await import('node:child_process')
    const dir = mkdtempSync(join(tmpdir(), 'omni-quarantine-'))
    try {
      const read = (p: string) => execFileSync('/usr/bin/xattr', ['-p', 'com.apple.quarantine', p]).toString().trim()
      const planted = join(dir, 'planted.docx')
      writeFileSync(planted, 'x')
      execFileSync('/usr/bin/xattr', ['-w', 'com.apple.quarantine', '0040;1;agent;', planted])
      expect(await fileDeps.quarantine(planted)).toBe('')
      expect(read(planted)).toMatch(/^0083;[0-9a-f]+;omni;$/)
      const browsed = join(dir, 'browsed.docx')
      writeFileSync(browsed, 'x')
      execFileSync('/usr/bin/xattr', ['-w', 'com.apple.quarantine', '0083;1;Safari;', browsed])
      expect(await fileDeps.quarantine(browsed)).toBe('')
      expect(read(browsed)).toBe('0083;1;Safari;')
    } finally {
      rmSync(dir, { recursive: true, force: true })
    }
  })
})
