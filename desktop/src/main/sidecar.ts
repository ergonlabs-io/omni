import { execFile, execFileSync, spawn } from 'node:child_process'
import { accessSync, closeSync, constants, mkdirSync, openSync, readFileSync, statSync } from 'node:fs'
import { homedir, userInfo } from 'node:os'
import { join, resolve } from 'node:path'
import { app } from 'electron'
import { OmniClient, RpcError, type Transport } from '@ergonlabs/omni-client'
import { connectSocket, socketPath } from '@ergonlabs/omni-client/node'
import { type About, about, busy, rpc } from './ask'
import { runningFrom, type Where } from './diskImage'
import type { Deps as RefreshDeps, Owner, Running } from './refresh'
import { type Daemon, type Exit, startupCheck } from './startup'
import { chromeInstaller } from './chromeInstall'

const PROBE_MS = 2000
const ASK_MS = 5000
const SHELL_MS = 3000
const PATH_MARK = '__omni_path__'

// As the daemon resolves it: an empty OMNI_HOME counts as unset.
export const omniHome = () => resolve(process.env.OMNI_HOME || join(homedir(), '.omni'))
export const daemonSocket = () => socketPath(omniHome())
export const daemonLog = () => join(omniHome(), 'run', 'daemon.log')

const bundledPath = () => (app.isPackaged ? join(process.resourcesPath, 'bin', 'omni') : undefined)

// cliPath is the app's own omni, for a command the window shows a person to run in
// Terminal. An install with only the app has no omni on PATH, so a bare `omni` there
// is "command not found". Run from source there is none, and the window says `omni`.
export const cliPath = (): string | undefined => {
  const path = bundledPath()
  return path && runnable(path) ? path : undefined
}

function runnable(path: string): boolean {
  try {
    accessSync(path, constants.X_OK)
    return true
  } catch {
    return false
  }
}

// answering means a daemon said anything at all. One that refuses this client's
// protocol is still a daemon, and the connection shows that as a mismatch.
async function answering(): Promise<boolean> {
  let timer: ReturnType<typeof setTimeout> | undefined
  const late = new Promise<never>((_, reject) => {
    timer = setTimeout(() => reject(new Error('no answer')), PROBE_MS)
  })
  try {
    const hello = (async () => {
      const transport = await connectSocket(daemonSocket(), { timeoutMs: PROBE_MS })
      const client = await OmniClient.connect(transport, { client: { name: 'omni-desktop-check', version: app.getVersion() } })
      client.close()
    })()
    await Promise.race([hello, late])
    return true
  } catch (error) {
    return error instanceof RpcError
  } finally {
    clearTimeout(timer)
  }
}

// An app opened from Finder gets launchd's PATH, which is only the system folders, and
// the daemon's commands inherit it. So git and node would go missing from every
// session. This takes PATH from the login shell, and nothing else from it.
function loginPath(): Promise<string | undefined> {
  const shell = userInfo().shell || '/bin/zsh' // launchd sets no SHELL
  return new Promise((done) => {
    execFile(shell, ['-ilc', `echo ${PATH_MARK}; /usr/bin/printenv PATH`], { timeout: SHELL_MS }, (_error, stdout) => {
      const found = stdout?.split(PATH_MARK)[1]?.trim().split('\n').at(-1)?.trim()
      done(found?.includes('/') ? found : process.env.PATH)
    })
  })
}

async function daemonEnv(home: string): Promise<NodeJS.ProcessEnv> {
  const env = Object.fromEntries(Object.entries(process.env).filter(([k]) => !k.startsWith('ELECTRON_')))
  return { ...env, OMNI_HOME: home, PATH: await loginPath() }
}

// browserSetup is what the daemon says of its browser: on or off, and whether the
// Chrome for Testing it runs on a Mac is installed. A daemon that can't be asked, or
// is too old to say, says nothing.
export async function browserSetup(): Promise<{ on: boolean; chrome?: string } | undefined> {
  let client: OmniClient | undefined
  try {
    const transport = await connectSocket(daemonSocket(), { timeoutMs: PROBE_MS })
    client = await OmniClient.connect(transport, { client: { name: 'omni-desktop-check', version: app.getVersion() } })
    const status = await client.call('daemon.status', {})
    return status.browserSetup ? { on: status.browserSetup.on, chrome: status.browserSetup.chrome ?? undefined } : undefined
  } catch {
    return undefined
  } finally {
    client?.close()
  }
}

export const installChrome = chromeInstaller({
  platform: process.platform,
  bundledPath,
  home: omniHome,
  env: async (home) => {
    mkdirSync(home, { recursive: true, mode: 0o700 })
    return daemonEnv(home)
  },
})

// launch starts `omni serve` and leaves it. Sessions belong to the daemon, so it has to
// outlive this app, and it starts the way internal/daemon/autostart.go starts one.
function launch(exe: string, home: string): Daemon {
  const logPath = daemonLog()
  let from = 0
  let stop = () => {}
  const exited = (async (): Promise<Exit> => {
    try {
      mkdirSync(join(home, 'run'), { recursive: true, mode: 0o700 })
      const log = openSync(logPath, 'a', 0o600)
      from = statSync(logPath).size
      const env = await daemonEnv(home)
      const child = spawn(exe, ['serve'], { cwd: home, env, detached: true, stdio: ['ignore', log, log] })
      closeSync(log)
      stop = () => child.kill()
      child.unref()
      return await new Promise<Exit>((done) => {
        child.once('error', (error) => done({ code: null, signal: null, unrunnable: error.message }))
        child.once('exit', (code, signal) => done({ code, signal }))
      })
    } catch (error) {
      // Something about OMNI_HOME, which the daemon would have failed on too.
      return { code: null, signal: null, reason: error instanceof Error ? error.message : String(error) }
    }
  })()
  return {
    exited,
    stop: () => stop(),
    log: () => {
      try {
        return readFileSync(logPath).subarray(from).toString()
      } catch {
        return ''
      }
    },
  }
}

// What the running daemon says it is, and what stopping it would cut off. It speaks
// whatever protocol that daemon does (ask.ts), so an older or newer one still answers.
export async function aboutDaemon(): Promise<About | undefined> {
  try {
    const transport = await connectSocket(daemonSocket(), { timeoutMs: PROBE_MS })
    try {
      return await about(rpc(transport, PROBE_MS))
    } finally {
      transport.close()
    }
  } catch {
    return undefined
  }
}

async function probe(): Promise<Running | undefined> {
  let transport: Transport | undefined
  try {
    transport = await connectSocket(daemonSocket(), { timeoutMs: PROBE_MS })
    const call = rpc(transport, ASK_MS)
    const seen = await about(call)
    try {
      return { ...seen, busy: await busy(call, seen.protocol, { name: 'omni-desktop-check', version: app.getVersion() }) }
    } catch {
      return { ...seen, busy: undefined }
    }
  } catch {
    return undefined
  } finally {
    transport?.close()
  }
}

// The daemon's lock file holds its pid. It is ours when its command line is the copy
// of omni inside an omni.app, which is how this app starts it, and the person's own
// install is somewhere else.
const BUNDLED_CMD = /\/omni\.app\/Contents\/Resources\/bin\/omni serve( |$)/

function owner(): Owner | undefined {
  try {
    const pid = Number.parseInt(readFileSync(join(omniHome(), 'run', 'daemon.lock'), 'utf8').trim(), 10)
    if (!Number.isInteger(pid) || pid <= 1) return undefined
    const command = execFileSync('/bin/ps', ['-p', String(pid), '-o', 'command='], { timeout: 2000 }).toString().trim()
    if (!/(^|\/)omni serve( |$)/.test(command)) return undefined
    return { pid, ours: BUNDLED_CMD.test(command) }
  } catch {
    return undefined
  }
}

const alive = (pid: number) => {
  try {
    process.kill(pid, 0)
    return true
  } catch {
    return false
  }
}

// Where this app was opened from, worked out once: it can't change while it runs.
let where: Where | undefined
export function launchedFrom(): Where {
  where ??= runningFrom(app.getPath('exe'), process.platform === 'darwin' && app.isInApplicationsFolder())
  return where
}

const base = startupCheck({
  answering,
  fromImage: () => launchedFrom() === 'disk-image',
  bundled: () => {
    const path = bundledPath()
    return path === undefined ? undefined : runnable(path)
  },
  start: () => launch(bundledPath() as string, omniHome()),
  now: Date.now,
  sleep: (ms) => new Promise((done) => setTimeout(done, ms)),
})

export const checkDaemon = base

export const refreshDeps: RefreshDeps = {
  probe,
  owner,
  terminate: (pid) => process.kill(pid, 'SIGTERM'),
  gone: (pid) => !alive(pid),
  agree: async () => false, // keepCurrent asks the person
  restart: async () => ((await base(true)).state === 'answering' ? (await aboutDaemon())?.version : undefined),
  now: Date.now,
  sleep: (ms) => new Promise((done) => setTimeout(done, ms)),
}
