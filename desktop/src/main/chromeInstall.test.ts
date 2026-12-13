import { EventEmitter } from 'node:events'
import { PassThrough } from 'node:stream'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { chromeInstaller } from './chromeInstall'

const world = vi.hoisted(() => ({ spawn: vi.fn() }))
vi.mock('node:child_process', () => ({ spawn: world.spawn }))

class Child extends EventEmitter {
  stdout = new PassThrough()
  stderr = new PassThrough()
  async finish(code: number | null, signal: string | null = null) {
    this.stdout.end()
    this.stderr.end()
    await new Promise<void>((done) => setImmediate(done))
    this.emit('close', code, signal)
  }
}

let child: Child
beforeEach(() => {
  child = new Child()
  world.spawn.mockReset().mockReturnValue(child)
})

const deps = (over = {}) => ({
  platform: 'darwin',
  bundledPath: () => '/Applications/omni.app/Contents/Resources/bin/omni',
  home: () => '/person/omni home',
  env: async (home: string) => ({ OMNI_HOME: home, PATH: '/usr/bin:/person/bin' }),
  ...over,
})

describe('Chrome for Testing install', () => {
  it('runs only the bundled command with the sidecar’s home and environment, without a shell', async () => {
    const lines: string[] = []
    const install = chromeInstaller(deps())
    expect(world.spawn).not.toHaveBeenCalled()
    const pending = install((line) => lines.push(line))
    await vi.waitFor(() => expect(world.spawn).toHaveBeenCalledOnce())
    expect(world.spawn).toHaveBeenCalledWith('/Applications/omni.app/Contents/Resources/bin/omni', ['setup', 'chrome', '--yes'], {
      cwd: '/person/omni home', env: { OMNI_HOME: '/person/omni home', PATH: '/usr/bin:/person/bin' }, shell: false, stdio: ['ignore', 'pipe', 'pipe'],
    })
    child.stdout.write('Downloading 10%\rDownloading ')
    child.stdout.write('90%\n')
    child.stdout.write('Chrome for Testing is installed.')
    await child.finish(0)
    expect(await pending).toEqual({ ok: true, output: 'Chrome for Testing is installed.' })
    expect(lines).toEqual(['Downloading 10%', 'Downloading 90%', 'Chrome for Testing is installed.'])
  })

  it('refuses a second install while preparing the environment and while downloading', async () => {
    let release!: (env: NodeJS.ProcessEnv) => void
    const prepared = new Promise<NodeJS.ProcessEnv>((done) => { release = done })
    const install = chromeInstaller(deps({ env: () => prepared }))
    const pending = install(() => {})
    expect(await install(() => {})).toMatchObject({ ok: false, output: expect.stringContaining('already') })
    release({ OMNI_HOME: '/person/omni home' })
    await vi.waitFor(() => expect(world.spawn).toHaveBeenCalledOnce())
    expect(await install(() => {})).toMatchObject({ ok: false })
    await child.finish(0)
    await pending
    child = new Child()
    world.spawn.mockReturnValue(child)
    const again = install(() => {})
    await vi.waitFor(() => expect(world.spawn).toHaveBeenCalledTimes(2))
    await child.finish(0)
    expect((await again).ok).toBe(true)
  })

  it('returns the command’s own error, including a final line without a newline', async () => {
    const lines: string[] = []
    const pending = chromeInstaller(deps())((line) => lines.push(line))
    await vi.waitFor(() => expect(world.spawn).toHaveBeenCalledOnce())
    child.stdout.write('Downloading\n')
    child.stderr.write('Google storage could not be reached.\nTry again later.')
    await child.finish(1)
    expect(await pending).toEqual({ ok: false, output: 'Google storage could not be reached.\nTry again later.' })
    expect(lines.at(-1)).toBe('Try again later.')
  })

  it('uses stdout for failures when the command writes no stderr', async () => {
    const pending = chromeInstaller(deps())(() => {})
    await vi.waitFor(() => expect(world.spawn).toHaveBeenCalledOnce())
    child.stdout.write('Download failed.')
    await child.finish(1)
    expect(await pending).toEqual({ ok: false, output: 'Download failed.' })
  })

  it('explains a missing bundle in dev runs, and refuses other platforms', async () => {
    expect(await chromeInstaller(deps({ bundledPath: () => undefined }))(() => {})).toMatchObject({ ok: false, output: expect.stringContaining('no bundled omni') })
    expect(await chromeInstaller(deps({ platform: 'linux' }))(() => {})).toMatchObject({ ok: false, output: expect.stringContaining('macOS') })
    expect(world.spawn).not.toHaveBeenCalled()
  })

  it('reports spawn and preparation failures, then allows another attempt', async () => {
    const env = vi.fn().mockRejectedValueOnce(new Error('Home is not writable.')).mockResolvedValue({})
    const install = chromeInstaller(deps({ env }))
    expect(await install(() => {})).toEqual({ ok: false, output: 'Home is not writable.' })
    const pending = install(() => {})
    await vi.waitFor(() => expect(world.spawn).toHaveBeenCalledOnce())
    child.emit('error', new Error('Bundled omni could not run.'))
    expect(await pending).toEqual({ ok: false, output: 'Bundled omni could not run.' })
  })
})
