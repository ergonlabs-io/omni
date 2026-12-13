import { spawn } from 'node:child_process'
import { StringDecoder } from 'node:string_decoder'

export type ChromeInstallResult = { ok: boolean; output: string }

type Deps = {
  platform: string
  bundledPath(): string | undefined
  home(): string
  env(home: string): Promise<NodeJS.ProcessEnv>
}

// One install for the whole app, including while its environment is being prepared.
// The renderer supplies neither a command nor arguments.
export function chromeInstaller(deps: Deps) {
  let running = false
  return async (onLine: (line: string) => void): Promise<ChromeInstallResult> => {
    if (running) return { ok: false, output: 'Chrome for Testing is already being installed.' }
    if (deps.platform !== 'darwin') return { ok: false, output: 'This install is only available on macOS.' }
    const exe = deps.bundledPath()
    if (!exe) return { ok: false, output: 'This app has no bundled omni. Run omni setup chrome --yes in your terminal, then try again.' }
    running = true
    try {
      const home = deps.home()
      const env = await deps.env(home)
      return await new Promise<ChromeInstallResult>((done) => {
        const child = spawn(exe, ['setup', 'chrome', '--yes'], { cwd: home, env, shell: false, stdio: ['ignore', 'pipe', 'pipe'] })
        let output = ''
        let errors = ''
        let last = ''
        const read = (stderr: boolean) => {
          const decoder = new StringDecoder('utf8')
          let pending = ''
          const accept = (text: string) => {
            output = (output + text).slice(-65536)
            if (stderr) errors = (errors + text).slice(-65536)
            pending = (pending + text).slice(-16384)
            const lines = pending.split(/[\r\n]+/)
            pending = lines.pop() ?? ''
            const line = lines.filter((s) => s.trim()).at(-1)
            if (line) {
              last = line.trim()
              onLine(last)
            }
          }
          return {
            data: (chunk: Buffer) => accept(decoder.write(chunk)),
            end: () => {
              accept(decoder.end())
              if (pending.trim()) {
                last = pending.trim()
                onLine(last)
              }
            },
          }
        }
        const stdout = read(false)
        const stderr = read(true)
        child.stdout.on('data', stdout.data).on('end', stdout.end)
        child.stderr.on('data', stderr.data).on('end', stderr.end)
        child.once('error', (e) => done({ ok: false, output: e.message }))
        child.once('close', (code, signal) => done({
          ok: code === 0,
          output: code === 0 ? last : errors.trim() || output.trim() || `Chrome for Testing could not be installed (${signal ?? code}).`,
        }))
      })
    } catch (e) {
      return { ok: false, output: e instanceof Error ? e.message : String(e) }
    } finally {
      running = false
    }
  }
}
