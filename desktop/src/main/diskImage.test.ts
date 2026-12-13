import { describe, expect, it } from 'vitest'
import { bundleOf, mountPoints, runningFrom, whereRunning } from './diskImage'
import { type Check, type Daemon, type Deps, startupCheck } from './startup'

const PLIST = `<?xml version="1.0"?><plist><dict><key>images</key><array><dict>
<key>system-entities</key><array>
<dict><key>content-hint</key><string>GUID_partition_scheme</string></dict>
<dict><key>mount-point</key><string>/private/tmp/scratch &amp; co/mount</string></dict>
<dict><key>mount-point</key><string>/Volumes/omni 0.1.0</string></dict>
</array></dict></array></dict></plist>`

describe('running from a disk image', () => {
  it('reads where each image is mounted', () => {
    expect(mountPoints(PLIST)).toEqual(['/private/tmp/scratch & co/mount', '/Volumes/omni 0.1.0'])
    expect(mountPoints('')).toEqual([])
  })

  it('finds the app bundle from the main process executable', () => {
    expect(bundleOf('/Volumes/omni 0.1.0/omni.app/Contents/MacOS/omni')).toBe('/Volumes/omni 0.1.0/omni.app')
    expect(bundleOf('/x/node_modules/electron/dist/Electron.app/Contents/MacOS/Electron')).toBe('/x/node_modules/electron/dist/Electron.app')
  })

  it('calls an app in a mounted image, or anywhere under /Volumes, a disk image', () => {
    expect(whereRunning('/private/tmp/scratch & co/mount/omni.app', mountPoints(PLIST), false)).toBe('disk-image')
    expect(whereRunning('/Volumes/omni 0.1.0/omni.app', [], false)).toBe('disk-image')
    expect(whereRunning('/Volumes/Backup/omni.app', [], true)).toBe('disk-image')
  })

  it('leaves Applications, and everywhere else, alone', () => {
    expect(whereRunning('/Applications/omni.app', mountPoints(PLIST), true)).toBe('applications')
    expect(whereRunning('/Users/v/Downloads/omni.app', mountPoints(PLIST), false)).toBe('elsewhere')
    // A path that only starts the same way as a mount point is not inside it.
    expect(whereRunning('/Volumes2/omni.app', ['/Volumes'], false)).toBe('elsewhere')
  })

  it('still says so when the list of images cannot be read', () => {
    const fail = () => {
      throw new Error('no hdiutil')
    }
    expect(runningFrom('/Volumes/omni/omni.app/Contents/MacOS/omni', false, fail)).toBe('disk-image')
    expect(runningFrom('/Applications/omni.app/Contents/MacOS/omni', true, fail)).toBe('applications')
  })
})

describe('the startup check from a disk image', () => {
  const world = (fromImage: boolean, up = false) => {
    let started = 0
    let time = 0
    const deps: Deps = {
      answering: async () => up,
      bundled: () => true,
      fromImage: () => fromImage,
      start: () => {
        started++
        return { exited: new Promise(() => {}), stop: () => {}, log: () => '' } satisfies Daemon
      },
      now: () => time,
      sleep: async (ms) => {
        time += ms
      },
    }
    return { check: startupCheck(deps), started: () => started }
  }

  it('starts no daemon, however many times it is asked or retried', async () => {
    const w = world(true)
    expect(await w.check()).toEqual({ state: 'diskimage' } satisfies Check)
    expect(await w.check(true)).toEqual({ state: 'diskimage' })
    expect(w.started()).toBe(0)
  })

  it('still connects to a daemon that is already answering, which is not ours to start', async () => {
    const w = world(true, true)
    expect(await w.check()).toEqual({ state: 'answering' })
    expect(w.started()).toBe(0)
  })

  it('starts one as usual from anywhere else', async () => {
    const w = world(false)
    expect((await w.check()).state).toBe('failed') // it never answers here; what counts is that it was tried
    expect(w.started()).toBe(1)
  })
})
