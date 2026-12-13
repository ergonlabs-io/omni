// A daemon start makes no model call. Bundling a daemon makes this matter more,
// since the app starts one whenever none is answering. So this measures it on the real
// binary: stop a daemon in the middle of a turn, start another, and count requests.
import { mkdirSync, writeFileSync } from 'node:fs'
import { join } from 'node:path'
import { fakeModel } from './fake-model.mjs'
import { answers, connect, removeScratch, scratchHome, scratchRoot, serve, sleep, until } from './scratch.mjs'

const SETTLE_MS = 2000 // long enough for a daemon that was going to resume to have asked

export async function startMakesNoModelCall(exe) {
  const model = await fakeModel()
  const root = scratchRoot()
  let daemon
  try {
    const home = scratchHome(root, model.url)
    const folder = join(root, 'work')
    mkdirSync(folder)
    writeFileSync(join(folder, 'README'), 'scratch\n')

    daemon = serve(exe, home)
    await until('the daemon', () => answers(home))
    const client = await connect(home)
    model.script.push({ hang: true })
    await client.call('session.create', {
      clientMsgId: 'nospend-1',
      path: folder,
      input: { content: [{ type: 'text', text: 'this turn will be cut off' }] },
    })
    await until('the turn to reach the model', () => model.requests.length === 1)
    client.close()

    daemon.kill('SIGKILL')
    await new Promise((done) => daemon.once('exit', done))
    daemon = serve(exe, home)
    await until('the restarted daemon', () => answers(home))
    await sleep(SETTLE_MS)
    return model.requests.length - 1
  } finally {
    daemon?.kill('SIGKILL')
    await model.close()
    removeScratch(root)
  }
}
