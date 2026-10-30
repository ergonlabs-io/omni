import { execFileSync, spawn } from 'node:child_process'
import { mkdtempSync, mkdirSync, rmSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { afterAll, beforeAll, describe, it } from 'vitest'
import { runContract } from '../src/contract.js'
import { connectSocket, socketPath } from '../src/node.js'

// The real daemon, in a home of its own.
const root = mkdtempSync(join(tmpdir(), 'omni-ts-'))
const home = join(root, 'h')
const bin = process.env.OMNI_BIN ?? join(root, 'omni')
let daemon: ReturnType<typeof spawn>

const up = async (socket: string) => {
  for (let i = 0; i < 500; i++) {
    const t = await connectSocket(socket).catch(() => undefined)
    if (t) return t
    await new Promise((r) => setTimeout(r, 20))
  }
  throw new Error('daemon never answered')
}

beforeAll(() => {
  if (!process.env.OMNI_BIN) execFileSync('go', ['build', '-o', bin, '../../cmd/omni'])
  mkdirSync(home)
  daemon = spawn(bin, ['serve'], { env: { ...process.env, OMNI_HOME: home }, stdio: 'ignore' })
}, 120_000)

afterAll(() => {
  daemon.kill('SIGKILL')
  rmSync(root, { recursive: true, force: true })
})

describe('contract', () => {
  it('round trips against a running daemon', async () => {
    const path = join(root, 'project')
    mkdirSync(path)
    await runContract(await up(socketPath(home)), path)
  }, 30_000)
})
