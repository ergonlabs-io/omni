// A throwaway omni home. Everything that runs a daemon goes through this, so that no
// script can touch ~/.omni, its sessions or its credentials.
import { execFileSync, spawn } from 'node:child_process'
import { chmodSync, mkdirSync, mkdtempSync, realpathSync, rmSync, writeFileSync } from 'node:fs'
import { homedir, tmpdir } from 'node:os'
import { join } from 'node:path'
import { OmniClient, RpcError } from '@ergonlabs/omni-client'
import { connectSocket, socketPath } from '@ergonlabs/omni-client/node'
import { modelConf } from './fake-model.mjs'

// A Unix socket path has to fit in 103 bytes, and a wrapped session's has a date in it,
// so this can't sit somewhere deep, which on a Mac rules out tmpdir().
export function scratchRoot(prefix = 'omni-') {
  const root = mkdtempSync(join(realpathSync(process.platform === 'darwin' ? '/tmp' : tmpdir()), prefix))
  chmodSync(root, 0o700)
  return root
}

export function scratchHome(root, modelURL) {
  const home = join(root, 'home')
  if (home === join(homedir(), '.omni')) throw new Error('refusing to use the real omni home')
  mkdirSync(home, { recursive: true, mode: 0o700 })
  writeFileSync(join(home, 'omni.conf'), modelConf(modelURL), { mode: 0o600 })
  return home
}

// No key in the environment can be found, whoever runs this. userHome, if given, is the
// daemon's HOME, so that what it keeps for the person, such as their Trash, is a
// throwaway as well.
export function cleanEnv(home, userHome) {
  const env = { ...process.env, OMNI_HOME: home }
  if (userHome) {
    env.HOME = userHome
    delete env.XDG_DATA_HOME
  }
  for (const name of ['ANTHROPIC_API_KEY', 'ANTHROPIC_AUTH_TOKEN', 'OPENAI_API_KEY']) delete env[name]
  return env
}

export const sleep = (ms) => new Promise((done) => setTimeout(done, ms))

export async function until(what, test, timeoutMs = 15_000) {
  const deadline = Date.now() + timeoutMs
  for (;;) {
    const value = await test()
    if (value) return value
    if (Date.now() > deadline) throw new Error(`timed out waiting for ${what}`)
    await sleep(50)
  }
}

export async function connect(home) {
  return OmniClient.connect(await connectSocket(socketPath(home)), { client: { name: 'omni-desktop-script', version: '0.0.1' } })
}

export async function answers(home) {
  try {
    ;(await connect(home)).close()
    return true
  } catch (error) {
    return error instanceof RpcError
  }
}

export function serve(exe, home, userHome) {
  return spawn(exe, ['serve'], { cwd: home, env: cleanEnv(home, userHome), stdio: 'ignore' })
}

export function pidsOf(fragment) {
  try {
    return execFileSync('pgrep', ['-f', fragment]).toString().trim().split('\n').map(Number)
  } catch {
    return []
  }
}

// Daemons here end with their home, but one left by a failed run shouldn't wait for that.
export function removeScratch(root) {
  for (const pid of pidsOf(root)) {
    try {
      process.kill(pid, 'SIGKILL')
    } catch {}
  }
  rmSync(root, { recursive: true, force: true })
}
