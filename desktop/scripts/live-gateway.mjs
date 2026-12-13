// A gateway set up through the app, used rather than read: real Electron, a real daemon on
// a scratch home and a mock gateway on loopback. The key is a made-up one, and no login or
// provider is touched. `npm run build` first. Exits 1 if anything a person would notice is
// wrong.
//   node scripts/live-gateway.mjs <omni-binary> <out-dir>
import { chmodSync, existsSync, mkdirSync, readdirSync, readFileSync, statSync, writeFileSync } from 'node:fs'
import { createServer } from 'node:http'
import { join } from 'node:path'
import { openApp, putOnPath } from './lib/live.mjs'
import { answers, connect, removeScratch, scratchHome, scratchRoot, serve, sleep, until } from './lib/scratch.mjs'

const [exe, out] = process.argv.slice(2)
mkdirSync(out, { recursive: true })
const KEY = 'test-gateway-key-not-real'
const META = 4

const event = (type, data) => `event: ${type}\ndata: ${JSON.stringify({ type, ...data })}\n\n`
const REPLY = [
  event('message_start', { message: { id: 'm', type: 'message', role: 'assistant', content: [], usage: { input_tokens: 1, output_tokens: 1 } } }),
  event('content_block_start', { index: 0, content_block: { type: 'text', text: '' } }),
  event('content_block_delta', { index: 0, delta: { type: 'text_delta', text: 'From the gateway.' } }),
  event('content_block_stop', { index: 0 }),
  event('message_delta', { delta: { stop_reason: 'end_turn' }, usage: { output_tokens: 1 } }),
  event('message_stop', {}),
].join('')

const results = []
const check = (name, ok, detail = '') => {
  results.push({ name, ok })
  console.log(`${ok ? 'ok  ' : 'FAIL'} ${name}${ok || !detail ? '' : `: ${detail}`}`)
}

const calls = []
const gateway = createServer((req, res) => {
  calls.push(req.url)
  req.resume()
  if (req.headers['x-api-key'] !== KEY) {
    res.writeHead(401, { 'content-type': 'application/json' }).end(`{"error":{"message":"bad key ${req.headers['x-api-key']}"}}`)
  } else if (req.url === '/v1/models') {
    res.writeHead(200, { 'content-type': 'application/json' }).end('{"data":[{"id":"gw-small"},{"id":"gw-large"}]}')
  } else if (req.url === '/v1/messages') {
    res.writeHead(200, { 'content-type': 'text/event-stream' }).end(REPLY)
  } else res.writeHead(404).end()
})
await new Promise((done) => gateway.listen(0, '127.0.0.1', done))
const url = `http://127.0.0.1:${gateway.address().port}`

const root = scratchRoot('omni-gateway-')
const home = scratchHome(root, url)
writeFileSync(join(home, 'omni.conf'), '')
const fakes = join(root, 'bin')
mkdirSync(fakes)
putOnPath(fakes, exe)
const daemon = serve(exe, home)
let app
try {
  await until('the daemon', () => answers(home))
  app = await openApp({ root, home, out })
  const { evalJs, press, shot, text, waitFor } = app

  const clickText = (label, within = 'body') =>
    evalJs(`(() => { const b = [...document.querySelector(${JSON.stringify(within)}).querySelectorAll('button')].find((e) => e.textContent.trim() === ${JSON.stringify(label)}); if (!b) throw new Error('no button ' + ${JSON.stringify(label)}); b.click() })()`)
  const fill = (selector, value) =>
    evalJs(`(() => { const e = document.querySelector(${JSON.stringify(selector)}); const set = Object.getOwnPropertyDescriptor(e.constructor.prototype, 'value').set; set.call(e, ${JSON.stringify(value)}); e.dispatchEvent(new Event('input', { bubbles: true })) })()`)

  await waitFor('New session')
  await press(',', META)
  await waitFor('Inference gateways')
  await clickText('Inference gateways', '.set-nav')
  await waitFor('Where prompts go now')
  await waitFor('isn’t using real provider keys')
  await shot('live-empty')

  await clickText('Add a gateway')
  await waitFor('Default API style')
  await fill('.gw-form input[placeholder="acme"]', 'acme')
  await fill('.gw-form input[placeholder="https://gateway.example.com"]', `${url}/v1`)
  await clickText('Save and test', '.gw-form')
  await waitFor('leave /v1 off the end')
  check('the daemon’s refusal of a URL shows in the form', true)

  await fill('.gw-form input[placeholder="https://gateway.example.com"]', url)
  await fill('.gw-form input[type="password"]', KEY)
  await clickText('Save and test', '.gw-form')
  await waitFor('didn’t call acme')
  await shot('live-held')
  check('under the hold the test says so and sends nothing', calls.length === 0, `${calls.length} calls`)
  const stored = readFileSync(join(home, 'credentials'), 'utf8')
  check('the key went to ~/.omni/credentials', stored.includes(KEY))
  check('the credentials file is 0600', (statSync(join(home, 'credentials')).mode & 0o777) === 0o600)

  // What a person does on their own machine, here on a scratch home.
  writeFileSync(join(home, 'omni.conf'), '[native]\nallow_real_credentials = true\n')
  await clickText('Test', '.gw-card')
  await waitFor('It works')
  await shot('live-works')
  check('the test calls the gateway and lists its models', (await text()).includes('It lists 2 models') && calls.includes('/v1/messages'))
  check('the password field is gone with the form', !(await evalJs(`!!document.querySelector('input[type=password]')`)))

  await clickText('Replace key', '.gw-card')
  await sleep(100)
  await fill('.gw-card input[type="password"]', 'another-key-not-real')
  await clickText('Save key', '.gw-card')
  await sleep(300)
  await clickText('Test', '.gw-card')
  await waitFor('refused the key')
  await shot('live-bad-key')
  check('a refused key says so', !(await text()).includes('another-key-not-real'))
  await clickText('Replace key', '.gw-card')
  await sleep(100)
  await fill('.gw-card input[type="password"]', KEY)
  await clickText('Save key', '.gw-card')
  await sleep(300)
  check('a new key clears what the last test said', !(await text()).includes('refused the key'))

  const appFile = join(home, 'settings.d', 'app.toml')
  const pick = (model, backend) =>
    evalJs(`(() => { const e = document.querySelector('select[aria-label="Default model"]'); const set = Object.getOwnPropertyDescriptor(HTMLSelectElement.prototype, 'value').set; set.call(e, ${JSON.stringify(JSON.stringify([model, backend]))}); e.dispatchEvent(new Event('change', { bubbles: true })) })()`)
  await clickText('Models & accounts', '.set-nav')
  await waitFor('gw-small')
  await pick('gw-small', 'acme')
  await waitFor('Send prompts here')
  await shot('live-model-ask')
  check('the Default model picker asks before it selects a gateway', !existsSync(appFile) || !readFileSync(appFile, 'utf8').includes('acme'))
  await clickText('Cancel', '.gw-ask')
  await sleep(100)
  check('saying no leaves it as it was', !(await text()).includes('Send prompts here') && (!existsSync(appFile) || !readFileSync(appFile, 'utf8').includes('acme')))
  await clickText('Inference gateways', '.set-nav')
  await waitFor('Where prompts go now')

  await clickText('Use for new sessions', '.gw-card')
  await waitFor('Send prompts here')
  await clickText('Send prompts here', '.gw-card')
  await waitFor('In use')
  await shot('live-in-use')
  await clickText('Models & accounts', '.set-nav')
  await waitFor('gw-small')
  check('the model picker has the gateway’s models', true)
  await waitFor('on this machine')
  check('Models says where prompts go', true)
  await shot('live-models')

  await clickText('Inference gateways', '.set-nav')
  await waitFor('Where prompts go now')
  const project = join(root, 'project')
  mkdirSync(project)
  const client = await connect(home)
  const posts = () => calls.filter((c) => c === '/v1/messages').length
  const before = posts()
  await client.call('session.create', { clientMsgId: 'g', path: project, name: 'on-the-gateway', input: { content: [{ type: 'text', text: 'Say hello.' }] } })
  await until('the first turn', () => posts() > before, 20_000)
  await sleep(500)
  const sent = posts()

  await clickText('Remove', '.gw-card')
  await waitFor('and its key?')
  await shot('live-remove-ask')
  check('the confirm says what happens to open sessions', (await text()).includes('their next message is refused'))
  await clickText('Remove', '.gw-ask')
  await waitFor('No gateways yet')
  check('removing it takes the key', !readFileSync(join(home, 'credentials'), 'utf8').includes(KEY))

  await press('Escape')
  await until('the row', () => evalJs(`document.querySelectorAll('.row').length > 0`))
  await evalJs(`document.querySelector('.row').click()`)
  await waitFor('From the gateway.', 20_000)
  await app.type('.box textarea', 'Are you still there?')
  await press('Enter')
  await waitFor('was removed', 20_000)
  await shot('live-session-refused')
  check('an open session’s next message is refused and says why', (await text()).includes('nothing was sent to it'))
  check('nothing more went to the gateway', posts() === sent, `${sent} then ${posts()}`)
  client.close()

  await press(',', META)
  await waitFor('Inference gateways')
  await clickText('Inference gateways', '.set-nav')
  await waitFor('Where prompts go now')

  // A key the daemon refuses, on a gateway it has just saved.
  await clickText('Add a gateway')
  await waitFor('Default API style')
  await fill('.gw-form input[placeholder="acme"]', 'beta')
  await fill('.gw-form input[placeholder="https://gateway.example.com"]', url)
  await fill('.gw-form input[type="password"]', 'has a space')
  await clickText('Save and test', '.gw-form')
  await waitFor('no spaces')
  await fill('.gw-form input[type="password"]', 'beta-key-not-real')
  await clickText('Save and test', '.gw-form')
  await waitFor('refused the key')
  check('adding again after a refused key works', !(await text()).includes('already a gateway'))

  // A helper gateway, moved to another server, with its arguments.
  const helper = join(root, 'helper')
  writeFileSync(helper, '#!/bin/sh\necho helper-key-not-real\n', { mode: 0o700 })
  await clickText('Add a gateway')
  await waitFor('Default API style')
  await fill('.gw-form input[placeholder="acme"]', 'gamma')
  await fill('.gw-form input[placeholder="https://gateway.example.com"]', url)
  await clickText('Helper program', '.gw-form')
  await waitFor('Arguments, one per line')
  check('choosing how it gets a key saves nothing yet', !readFileSync(join(home, 'settings.d', 'gateways.toml'), 'utf8').includes('gamma'))
  await fill('.gw-form input[placeholder="/usr/local/bin/gateway-key"]', helper)
  await fill('.gw-form textarea', '--profile\nwork')
  await clickText('Save and test', '.gw-form')
  await waitFor('gamma')
  await sleep(500)
  const gamma = '.gw-card[aria-label="gamma"]'
  await clickText('Edit', gamma)
  await waitFor('Change gamma')
  check('editing a helper shows its arguments', (await evalJs(`document.querySelector('.gw-form textarea').value`)) === '--profile\nwork')
  const moved = `http://127.0.0.1:${gateway.address().port + 1}`
  await fill('.gw-form input[placeholder="https://gateway.example.com"]', moved)
  await clickText('Save and test', '.gw-form')
  await until('the move', () => readFileSync(join(home, 'settings.d', 'gateways.toml'), 'utf8').includes(moved))
  const after = readFileSync(join(home, 'settings.d', 'gateways.toml'), 'utf8')
  check('a helper gateway can move, and keeps its arguments', after.includes('--profile'))

  // What a client wrote can't stop omni, and is there to be taken out.
  await sleep(500)
  const file = join(home, 'settings.d', 'gateways.toml')
  writeFileSync(file, `${readFileSync(file, 'utf8')}\n[backends.bad]\nbase_url = "https://gw.example.com"\napi_key_helper = ["/bin/echo", "sk-ant-abcdefghijklmnop"]\n`)
  await clickText('Models & accounts', '.set-nav')
  await sleep(200)
  await clickText('Inference gateways', '.set-nav')
  await waitFor('can’t use this gateway')
  await shot('live-ignored')
  check('a gateway omni ignores is shown, with nothing of what it holds', !(await text()).includes('sk-ant-'))
  await clickText('Remove', '.gw-card[aria-label="bad"]')
  await sleep(100)
  await clickText('Remove', '.gw-card[aria-label="bad"] .gw-ask')
  await until('it to go', async () => !(await text()).includes('can’t use this gateway'))
  check('it can be removed from the app', !readFileSync(file, 'utf8').includes('sk-ant-'))

  chmodSync(file, 0o666)
  await clickText('Models & accounts', '.set-nav')
  await sleep(200)
  await clickText('Inference gateways', '.set-nav')
  await waitFor('anyone could change where prompts go')
  await shot('live-unreadable')
  check('a file omni ignores says so, and not “No gateways yet”', !(await text()).includes('No gateways yet'))
  chmodSync(file, 0o600)

  const leaks = []
  const walk = (dir) => {
    for (const name of readdirSync(dir)) {
      const path = join(dir, name)
      const st = statSync(path, { throwIfNoEntry: false })
      if (!st) continue
      if (st.isDirectory()) walk(path)
      else if (st.isFile() && readFileSync(path, 'latin1').includes(KEY)) leaks.push(path)
    }
  }
  walk(home)
  check('no file under the home holds the key, the daemon’s log among them', leaks.length === 0, leaks.join(' '))
  check('no console errors', app.problems.length === 0, app.problems.join(' | '))
} catch (e) {
  check('the run finished', false, String(e?.stack ?? e))
} finally {
  await app?.close?.()
  daemon.kill()
  gateway.close()
  await sleep(300)
  removeScratch(root)
}
process.exit(results.every((r) => r.ok) ? 0 : 1)
