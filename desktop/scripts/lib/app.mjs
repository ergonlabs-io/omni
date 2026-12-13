// Installs the built app the way a person does, opens it the way Finder does, and drives
// its window over the DevTools protocol, so the UI under test is the real one.
import { execFile, execFileSync } from 'node:child_process'
import { existsSync, mkdirSync, readFileSync, readdirSync } from 'node:fs'
import { dirname, join, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'
import { hostArch } from './archs.mjs'
import { pidsOf, sleep, until } from './scratch.mjs'

const repo = resolve(dirname(fileURLToPath(import.meta.url)), '../..')

// The dmg for this Mac's architecture: that is the one that can be opened here.
export function builtDmg(arch = hostArch) {
  const name = readdirSync(join(repo, 'dist')).find((f) => f.endsWith(`-${arch}.dmg`))
  if (!name) throw new Error(`no ${arch} dmg in dist. Run npm run package first.`)
  return join(repo, 'dist', name)
}

// Mount, copy into an Applications folder, unmount: what dragging it across does.
export function install(dmg, root) {
  const mount = join(root, 'mount')
  const apps = join(root, 'Applications')
  mkdirSync(mount)
  mkdirSync(apps)
  execFileSync('hdiutil', ['attach', dmg, '-nobrowse', '-readonly', '-mountpoint', mount], { stdio: 'ignore' })
  try {
    execFileSync('ditto', [join(mount, 'omni.app'), join(apps, 'omni.app')])
  } finally {
    execFileSync('hdiutil', ['detach', mount], { stdio: 'ignore' })
  }
  return join(apps, 'omni.app')
}

class Window {
  constructor(ws) {
    this.ws = ws
    this.next = 1
    this.waiting = new Map()
    ws.onmessage = (e) => {
      const m = JSON.parse(e.data)
      const w = this.waiting.get(m.id)
      if (!w) return
      this.waiting.delete(m.id)
      if (m.error) w.reject(new Error(m.error.message))
      else w.resolve(m.result)
    }
  }
  send(method, params = {}) {
    const id = this.next++
    return new Promise((resolve, reject) => {
      this.waiting.set(id, { resolve, reject })
      this.ws.send(JSON.stringify({ id, method, params }))
    })
  }
  async eval(expression) {
    const r = await this.send('Runtime.evaluate', { expression, returnByValue: true, awaitPromise: true })
    if (r.exceptionDetails) throw new Error(r.exceptionDetails.exception?.description ?? r.exceptionDetails.text)
    return r.result.value
  }
  text = () => this.eval(`document.body?.innerText ?? ''`)
  waitFor = (want, timeoutMs) => until(`"${want}" in the window`, async () => (await this.text()).includes(want), timeoutMs)
  async click(label) {
    const found = await this.eval(`(() => {
      const b = [...document.querySelectorAll('button')].find((x) => x.innerText.trim() === ${JSON.stringify(label)} && !x.disabled)
      b?.click()
      return Boolean(b)
    })()`)
    if (!found) throw new Error(`no button "${label}"`)
  }
  async type(selector, text) {
    await this.eval(`document.querySelector(${JSON.stringify(selector)}).focus()`)
    await this.send('Input.insertText', { text })
  }
  async press(key, code = key) {
    const k = { key, code, windowsVirtualKeyCode: key === 'Enter' ? 13 : 0, text: key === 'Enter' ? '\r' : undefined }
    await this.send('Input.dispatchKeyEvent', { type: 'keyDown', ...k })
    await this.send('Input.dispatchKeyEvent', { type: 'keyUp', ...k })
  }
  async screenshot() {
    return Buffer.from((await this.send('Page.captureScreenshot', { format: 'png' })).data, 'base64')
  }
}

export class App {
  constructor(path, home, userData) {
    this.path = path
    this.home = home
    this.userData = userData
  }

  // Through `open`, so it gets launchd's environment and not this shell's.
  async open() {
    const portFile = join(this.userData, 'DevToolsActivePort')
    execFileSync('rm', ['-f', portFile])
    await new Promise((done, fail) =>
      execFile(
        'open',
        ['-n', this.path, '--env', `OMNI_HOME=${this.home}`, '--args', `--user-data-dir=${this.userData}`, '--remote-debugging-port=0'],
        (e) => (e ? fail(e) : done()),
      ),
    )
    await until('the app to open', () => existsSync(portFile) && readFileSync(portFile, 'utf8').includes('\n'), 30_000)
    const port = readFileSync(portFile, 'utf8').split('\n')[0]
    const page = await until('its window', async () => {
      const targets = await (await fetch(`http://127.0.0.1:${port}/json`)).json()
      return targets.find((t) => t.type === 'page')
    })
    const ws = new WebSocket(page.webSocketDebuggerUrl)
    await new Promise((done, fail) => {
      ws.onopen = done
      ws.onerror = fail
    })
    this.window = new Window(ws)
    return this.window
  }

  pids = () => pidsOf(`MacOS/omni.*user-data-dir=${this.userData}`)
  allPids = () => pidsOf(`user-data-dir=${this.userData}`)

  async quit() {
    this.window?.ws.close()
    for (const pid of this.pids()) process.kill(pid, 'SIGTERM')
    await until('the app to quit', () => this.allPids().length === 0)
    await sleep(100)
  }
}

export const processCommand = (pid) => execFileSync('ps', ['-o', 'command=', '-p', String(pid)]).toString().trim()
export const processEnv = (pid) => execFileSync('ps', ['eww', '-o', 'command=', '-p', String(pid)]).toString()
export const rssKB = (pid) => {
  try {
    return Number(execFileSync('ps', ['-o', 'rss=', '-p', String(pid)]).toString().trim()) || 0
  } catch {
    return 0
  }
}
