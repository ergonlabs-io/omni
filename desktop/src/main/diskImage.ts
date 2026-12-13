// Running from the mounted disk image. A daemon started from there would die when the
// image is ejected, and take every session with it, so this app never starts one from a
// mounted volume. There's no Electron here: index.ts and sidecar.ts do the real work.
import { execFileSync } from 'node:child_process'
import { realpathSync } from 'node:fs'
import { sep } from 'node:path'

export type Where = 'disk-image' | 'applications' | 'elsewhere'

// The app bundle a main-process executable path is inside: …/omni.app.
export function bundleOf(exe: string): string {
  const at = exe.indexOf('.app/')
  return at === -1 ? exe : exe.slice(0, at + 4)
}

const within = (path: string, root: string) => root !== '/' && (path === root || path.startsWith(root.endsWith(sep) ? root : root + sep))

// mountPoints reads where `hdiutil info -plist` says each disk image is mounted.
export function mountPoints(plist: string): string[] {
  return [...plist.matchAll(/<key>mount-point<\/key>\s*<string>([^<]+)<\/string>/g)].map((m) => (m[1] as string).replace(/&amp;/g, '&'))
}

// whereRunning is strict: a path in a disk image's mount point is the image, and so is
// any other path under /Volumes, because an external drive ejects the same way. The
// boot volume's own /Volumes alias is gone by the time the real path is taken.
export function whereRunning(realBundle: string, images: string[], inApplications: boolean): Where {
  if (images.some((m) => within(realBundle, m)) || realBundle.startsWith('/Volumes/')) return 'disk-image'
  return inApplications ? 'applications' : 'elsewhere'
}

export function runningFrom(exe: string, inApplications: boolean, probe: () => string = imageList): Where {
  let bundle = bundleOf(exe)
  try {
    bundle = realpathSync(bundle)
  } catch {
    // A path that can't be resolved is judged as it is.
  }
  let images: string[] = []
  try {
    images = mountPoints(probe())
  } catch {
    // Without the list, /Volumes still says it.
  }
  return whereRunning(bundle, images, inApplications)
}

const imageList = () => execFileSync('/usr/bin/hdiutil', ['info', '-plist'], { timeout: 5000 }).toString()

export const IMAGE_HOW =
  'Drag omni into the Applications folder in the Finder window, eject the disk image, then open omni from Applications.'
