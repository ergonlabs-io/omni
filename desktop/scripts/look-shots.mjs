// Every theme and every Toybox skin, in the built app in real Electron, against a daemon on
// a scratch home and a fake model on loopback. Pictures of the empty state, a session, and
// Settings, plus a check that "Share this look" puts an image on the clipboard.
// `npm run build` first, and give it the daemon binary.
//   node scripts/look-shots.mjs <omni-binary> <out-dir>
import { mkdirSync, writeFileSync } from 'node:fs'
import { join } from 'node:path'
import { fakeModel } from './lib/fake-model.mjs'
import { openApp, putOnPath } from './lib/live.mjs'
import { answers, connect, removeScratch, scratchHome, scratchRoot, serve, sleep, until } from './lib/scratch.mjs'

const [exe, out] = process.argv.slice(2)
if (!exe || !out) throw new Error('usage: look-shots.mjs <omni-binary> <out-dir>')
mkdirSync(out, { recursive: true })

const THEMES = ['dark', 'light', 'mocha', 'terminal', 'clear', 'contrast']
const SKINS = [['halloween', 'dark'], ['diwali', 'dark'], ['christmas', 'dark'], ['arcade', 'terminal']]
const META = 4

const REPLY = `The handler returned **500** on validation failures, so I added a typed error and mapped it to 422.

\`\`\`go
func Validate(o Order) error {
	if o.Total < 0 {
		return ErrBadTotal
	}
	return nil
}
\`\`\`

- \`api/errors.go\` holds the new error
- \`api/orders.go\` maps it, and the tests cover both paths

Everything passes, and nothing left this machine.`

const root = scratchRoot('omni-look-')
const model = await fakeModel({ reply: REPLY })
const home = scratchHome(root, model.url)
const project = join(root, 'work')
mkdirSync(project)
writeFileSync(join(project, 'a.txt'), 'hello\n')
putOnPath((() => { const d = join(root, 'bin'); mkdirSync(d); return d })(), exe)
const daemon = serve(exe, home)
let app
let code = 0
try {
  await until('the daemon', () => answers(home))
  app = await openApp({ root, home, out })
  const { evalJs, shot, waitFor, text } = app
  const look = async (theme, skin, base) => {
    await evalJs(`(() => {
      localStorage.clear()
      ${theme ? `localStorage.setItem('omni.theme', ${JSON.stringify(JSON.stringify(theme))})` : ''}
      ${skin ? `localStorage.setItem('omni.skin', ${JSON.stringify(JSON.stringify(skin))}); localStorage.setItem('omni.skinBase', ${JSON.stringify(JSON.stringify(base))})` : ''}
      location.reload()
    })()`)
    await sleep(1200)
    await until('the page', () => evalJs(`!!document.querySelector('#root > *')`), 20_000)
    await sleep(600)
  }
  const attrs = () => evalJs(`({ theme: document.documentElement.dataset.theme, skin: document.documentElement.dataset.skin ?? null, font: getComputedStyle(document.body).fontFamily.slice(0, 40) })`)

  // The empty state, which is where a skin's big picture goes.
  await waitFor('No sessions yet', 20_000)
  for (const [skin, base] of SKINS) {
    await look(null, skin, base)
    await waitFor('No sessions yet', 20_000)
    console.log(skin, JSON.stringify(await attrs()))
    await shot(`skin-${skin}-empty`)
  }
  await look('dark')

  const c = await connect(home)
  await c.call('session.create', { clientMsgId: 'a', path: project, name: 'order-validation', input: { content: [{ type: 'text', text: 'Add a 422 for invalid orders, and cover it with tests.' }] } })
  await c.call('session.create', { clientMsgId: 'b', path: project, name: 'frontend-checkout' })
  await until('the rows', () => evalJs(`document.querySelectorAll('.row').length >= 2`), 20_000)

  const openSession = async () => {
    await until('the rows', () => evalJs(`document.querySelectorAll('.row').length >= 2`), 20_000)
    await evalJs(`[...document.querySelectorAll('.row')].find((r) => r.innerText.includes('order-validation')).click()`)
    await until('the turn', async () => (await text()).includes('nothing left this machine'), 30_000)
    await sleep(300)
  }
  for (const id of THEMES) {
    await look(id)
    await openSession()
    console.log(id, JSON.stringify(await attrs()))
    await shot(`theme-${id}`)
  }
  for (const [skin, base] of SKINS) {
    await look(null, skin, base)
    await openSession()
    console.log(skin, JSON.stringify(await attrs()))
    await shot(`skin-${skin}`)
  }

  // Settings: the picker, the Toybox, and Share this look.
  await look('mocha')
  await app.press(',', META)
  await waitFor('Reduce motion', 10_000)
  await sleep(300)
  await shot('settings-themes')
  await evalJs(`[...document.querySelectorAll('.set-tab')].find((b) => b.innerText.includes('Toybox')).click()`)
  await waitFor('Retro arcade', 10_000)
  await sleep(300)
  await shot('settings-toybox')
  await evalJs(`[...document.querySelectorAll('[role=radio]')].find((b) => b.innerText.includes('Retro arcade')).click()`)
  await sleep(500)
  console.log('chose arcade in the picker', JSON.stringify(await attrs()))
  await shot('settings-toybox-arcade')
  await evalJs(`navigator.clipboard.writeText('')`).catch(() => {})
  await evalJs(`[...document.querySelectorAll('button')].find((b) => b.innerText.trim() === 'Share this look').click()`)
  await waitFor('Nothing was uploaded', 10_000)
  const clip = await evalJs(`(async () => { const items = await navigator.clipboard.read(); const t = items[0]?.types ?? []; const blob = t.includes('image/png') ? await items[0].getType('image/png') : null; if (!blob) return { types: t }; const bmp = await createImageBitmap(blob); return { types: t, bytes: blob.size, width: bmp.width, height: bmp.height } })()`)
  console.log('clipboard', JSON.stringify(clip))
  if (!clip.bytes) throw new Error('no image on the clipboard')
  const card = await evalJs(`(async () => { const items = await navigator.clipboard.read(); const blob = await items[0].getType('image/png'); const b = new Uint8Array(await blob.arrayBuffer()); let s = ''; for (let i = 0; i < b.length; i += 0x8000) s += String.fromCharCode(...b.subarray(i, i + 0x8000)); return btoa(s) })()`)
  writeFileSync(join(out, 'share-card-arcade.png'), Buffer.from(card, 'base64'))

  // Reduce motion turns the skin's animation off, with the OS setting untouched.
  const running = () => evalJs(`document.getAnimations().filter((a) => /skin-/.test(a.animationName ?? '')).length`)
  const moving = await running()
  await evalJs(`document.querySelector('[role=switch][aria-label="Reduce motion"]').click()`)
  await sleep(300)
  const still = await running()
  console.log('skin animations running', moving, 'then, with Reduce motion on:', still, JSON.stringify(await evalJs(`document.documentElement.dataset.motion`)))
  if (!moving || still) throw new Error('Reduce motion did not stop the skin animation')
  console.log('console problems:', [...new Set(app.problems)])
  c.close()
} catch (e) {
  console.error(e)
  code = 1
} finally {
  app?.close()
  daemon.kill()
  await sleep(500)
  await model.close()
  removeScratch(root)
}
process.exit(code)
