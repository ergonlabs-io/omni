// The built app in real Electron, driven over the DevTools protocol against a daemon on a
// scratch home. What the live scripts share. Nothing here can reach ~/.omni, because the
// app, its daemon and any shell the script opens all get the scratch home.
import { spawn } from 'node:child_process'
import { existsSync, mkdirSync, readFileSync, rmSync, symlinkSync, writeFileSync } from 'node:fs'
import { join, resolve } from 'node:path'
import { cleanEnv, sleep, until } from './scratch.mjs'

const repo = resolve(import.meta.dirname, '../..')

// putOnPath puts a folder of fakes first on PATH, with this daemon as `omni`, so a command
// the app shows runs here and never finds an installed omni or a real agent.
export function putOnPath(folder, exe) {
  symlinkSync(resolve(exe), join(folder, 'omni'))
  process.env.PATH = `${folder}:${process.env.PATH}`
}

// A shell as a person's terminal would be, except that it's on the scratch home.
export const terminal = (line, home) => spawn('/bin/sh', ['-c', line], { env: cleanEnv(home), stdio: 'ignore' })

const META = 4

const KEY_CODES = { Enter: 13, Tab: 9, Escape: 27, ArrowUp: 38, ArrowDown: 40, ArrowLeft: 37, ArrowRight: 39, PageUp: 33, PageDown: 34, Home: 36, End: 35, ' ': 32 }

export async function openApp({ root, home, out, electronPath = join(repo, 'node_modules/.bin/electron'), userData = join(root, 'user'), args = [] }) {
  mkdirSync(userData, { recursive: true })
  const problems = []
  rmSync(join(userData, 'DevToolsActivePort'), { force: true }) // an earlier run's port
  const electron = spawn(electronPath, [repo, `--user-data-dir=${userData}`, '--remote-debugging-port=0', ...args], { env: cleanEnv(home), stdio: 'ignore' })
  const portFile = join(userData, 'DevToolsActivePort')
  await until('electron', () => existsSync(portFile) && readFileSync(portFile, 'utf8').includes('\n'), 40_000)
  const port = readFileSync(portFile, 'utf8').split('\n')[0]
  const page = await until('its window', async () => (await (await fetch(`http://127.0.0.1:${port}/json`)).json()).find((t) => t.type === 'page'))
  const ws = new WebSocket(page.webSocketDebuggerUrl)
  await new Promise((done, fail) => ((ws.onopen = done), (ws.onerror = fail)))
  let next = 1
  const waiting = new Map()
  ws.onmessage = (e) => {
    const m = JSON.parse(e.data)
    if (m.method === 'Runtime.exceptionThrown') problems.push(m.params.exceptionDetails.exception?.description ?? m.params.exceptionDetails.text)
    if (m.method === 'Runtime.consoleAPICalled' && (m.params.type === 'error' || m.params.type === 'warning')) problems.push(m.params.args.map((a) => a.value ?? a.description).join(' '))
    if (m.method === 'Log.entryAdded' && m.params.entry.level === 'error') problems.push(m.params.entry.text)
    const w = waiting.get(m.id)
    if (!w) return
    waiting.delete(m.id)
    m.error ? w.reject(new Error(m.error.message)) : w.resolve(m.result)
  }
  const send = (method, params = {}) =>
    new Promise((res, rej) => {
      const id = next++
      waiting.set(id, { resolve: res, reject: rej })
      ws.send(JSON.stringify({ id, method, params }))
    })
  await send('Runtime.enable')
  await send('Log.enable')
  const evalJs = async (expression) => {
    const r = await send('Runtime.evaluate', { expression, returnByValue: true, awaitPromise: true })
    if (r.exceptionDetails) throw new Error(r.exceptionDetails.exception?.description ?? r.exceptionDetails.text)
    return r.result.value
  }
  const text = () => evalJs(`document.body?.innerText ?? ''`)
  const app = {
    userData,
    problems,
    pid: electron.pid,
    send,
    evalJs,
    text,
    // The window itself, as someone would drag it. Emulation would only shrink the page inside it.
    resize: (width, height) => evalJs(`window.resizeTo(${width}, ${height})`),
    waitFor: (want, t) => until(`"${want}"`, async () => (await text()).includes(want), t),
    shot: async (name) => {
      await sleep(300)
      writeFileSync(join(out, `${name}.png`), Buffer.from((await send('Page.captureScreenshot', { format: 'png' })).data, 'base64'))
      console.log(name)
    },
    click: (label) =>
      evalJs(`(() => { const b = [...document.querySelectorAll('button')].find((x) => x.innerText.trim() === ${JSON.stringify(label)} && !x.disabled); b?.click(); if (!b) throw new Error('no button ${label}') })()`),
    type: async (selector, value) => {
      await evalJs(`document.querySelector(${JSON.stringify(selector)}).focus()`)
      await send('Input.insertText', { text: value })
    },
    // A real key, through the browser, as opposed to an event made up in the page.
    press: async (key, modifiers = 0) => {
      const code = KEY_CODES[key] ?? key.toUpperCase().charCodeAt(0)
      const typed = modifiers & META ? undefined : key === 'Enter' ? '\r' : key.length === 1 ? key : undefined
      const k = { key, code: key.length === 1 ? `Key${key.toUpperCase()}` : key, windowsVirtualKeyCode: code, modifiers, ...(typed ? { text: typed } : {}) }
      await send('Input.dispatchKeyEvent', { type: typed ? 'keyDown' : 'rawKeyDown', ...k })
      await send('Input.dispatchKeyEvent', { type: 'keyUp', ...k })
    },
    // Runs a line in the main process, which needs `--inspect=<port>` in args. It is how a
    // test closes the window the way the red button does, which a page can't.
    main: async (port, expression) => {
      const [t] = await (await fetch(`http://127.0.0.1:${port}/json/list`)).json()
      const m = new WebSocket(t.webSocketDebuggerUrl)
      await new Promise((done, fail) => ((m.onopen = done), (m.onerror = fail)))
      const r = await new Promise((done) => {
        m.onmessage = (e) => done(JSON.parse(e.data))
        m.send(JSON.stringify({ id: 1, method: 'Runtime.evaluate', params: { expression: `process.mainModule.require('electron')` + expression, returnByValue: true } }))
      })
      m.close()
      return r.result
    },
    close: () => {
      ws.close()
      electron.kill()
    },
  }
  return app
}
