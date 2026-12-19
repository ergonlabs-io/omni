// Quitting while a session works: say once, in plain words, that omni carries on. The
// daemon owns the sessions, so this never stops or waits for it. No Electron here, so
// the rules can be tested; index.ts shows the dialog.
import { readFileSync, renameSync, writeFileSync } from 'node:fs'

export const QUIT_NOTE = {
  message: 'omni will keep working',
  detail: 'Quitting closes this window. What omni is working on carries on in the background, and you’ll see the result when you open omni again.',
  quit: 'Quit',
  checkbox: 'Don’t show this again',
} as const

// WAITING_NOTE is for a quit while a step waits on the person's yes or no. That work
// does not carry on, which QUIT_NOTE would say it does, so this one is shown even
// after that one was silenced, and can't be: it only says an ask is waiting.
export const WAITING_NOTE = {
  message: 'omni is waiting for you',
  detail: 'A step is waiting for your yes or no, and that work won’t go on until you answer. It will still be waiting when you open omni again.',
  quit: 'Quit',
} as const

export type QuitNote = typeof QUIT_NOTE | typeof WAITING_NOTE

export type QuitDeps = {
  running(): boolean // a session has a turn open
  waiting?(): boolean // a step waits on the person's answer
  silenced(): boolean
  silence(): void
  // show resolves with whether "Don't show this again" was ticked.
  show(note: QuitNote): Promise<boolean>
}

// explainQuit returns once the person has seen the note (or it wasn't needed). The caller
// quits afterwards either way: nothing here can say no.
export async function explainQuit(d: QuitDeps): Promise<boolean> {
  try {
    if (d.waiting?.()) {
      await d.show(WAITING_NOTE)
      return true
    }
    if (!d.running() || d.silenced()) return false
    if (await d.show(QUIT_NOTE)) d.silence()
    return true
  } catch {
    return false
  }
}

const file = (dir: string) => `${dir}/quit-note.json`

export function quitNoteSilenced(dir: string): boolean {
  try {
    return JSON.parse(readFileSync(file(dir), 'utf8'))?.silenced === true
  } catch {
    return false
  }
}

export function silenceQuitNote(dir: string): void {
  try {
    const tmp = `${file(dir)}.tmp`
    writeFileSync(tmp, JSON.stringify({ silenced: true, at: new Date().toISOString() }))
    renameSync(tmp, file(dir))
  } catch {
    // If it can't be written it shows again, which is harmless.
  }
}
