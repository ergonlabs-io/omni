// Quitting while a session works: say once, in plain words, that omni carries on, and
// let the person stay instead. The daemon owns the sessions, so this never stops or
// waits for it. No Electron here, so the rules can be tested; index.ts shows the dialog.
import { readFileSync, renameSync, writeFileSync } from 'node:fs'

export const QUIT_NOTE = {
  message: 'omni will keep working',
  detail: 'Quitting closes this window. What omni is working on carries on in the background, and you’ll see the result when you open omni again.',
  quit: 'Quit',
  cancel: 'Cancel',
  checkbox: 'Don’t show this again',
} as const

// WAITING_NOTE is for a quit while a step waits on the person's yes or no. That work
// does not carry on, which QUIT_NOTE would say it does, so this one is shown even
// after that one was silenced, and can't be: it only says an ask is waiting.
export const WAITING_NOTE = {
  message: 'omni is waiting for you',
  detail: 'A step is waiting for your yes or no, and that work won’t go on until you answer. It will still be waiting when you open omni again.',
  quit: 'Quit',
  cancel: 'Cancel',
} as const

export type QuitNote = typeof QUIT_NOTE | typeof WAITING_NOTE

export type QuitDeps = {
  running(): boolean // a session has a turn open
  waiting?(): boolean // a step waits on the person's answer
  silenced(): boolean
  silence(): void
  // show resolves with the button pressed, and whether "Don't show this again" was ticked.
  show(note: QuitNote): Promise<{ quit: boolean; ticked: boolean }>
}

// explainQuit is false when the person chose to stay, and true for every other way out:
// the note wasn't needed, it was read and Quit pressed, or it couldn't be shown.
export async function explainQuit(d: QuitDeps): Promise<boolean> {
  try {
    if (d.waiting?.()) return (await d.show(WAITING_NOTE)).quit
    if (!d.running() || d.silenced()) return true
    const { quit, ticked } = await d.show(QUIT_NOTE)
    // Cancel silences nothing: the person hasn't quit yet.
    if (quit && ticked) d.silence()
    return quit
  } catch {
    return true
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
