import { execFileSync, spawn } from 'node:child_process'
import { mkdtempSync, mkdirSync, rmSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { afterAll, beforeAll, describe, expect, it } from 'vitest'
import { OmniClient } from '../src/client.js'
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

  it('says a model is missing, and sees one set with nothing restarted', async () => {
    const client = await OmniClient.connect(await up(socketPath(home)), { client: { name: 'contract', version: '0' } })
    const before = await client.call('daemon.status', {})
    expect(before.model).toMatchObject({ ready: false, reasonCode: 'no_model' })
    expect(before.ready).toBe(false)
    writeFileSync(
      join(home, 'omni.conf'),
      '[native]\nmodel = "local"\nbackend = "fake"\n\n[backends.fake]\nbase_url = "http://127.0.0.1:1"\napi_style = "anthropic"\n',
    )
    const after = await client.call('daemon.status', {})
    expect(after.model).toMatchObject({ ready: true, default: 'local' })
    expect(after.providers?.find((p) => p.name === 'fake')).toMatchObject({ active: true, state: 'ready' })
    client.close()
  }, 30_000)
})
