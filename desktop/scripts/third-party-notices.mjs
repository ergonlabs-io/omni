// Runtime packages are bundled even though this app lists them in devDependencies.
// Follow their production dependencies, never the build tools' dependency trees.
import { spawnSync } from 'node:child_process'
import { copyFileSync, existsSync, mkdirSync, readdirSync, readFileSync, realpathSync, writeFileSync } from 'node:fs'
import { basename, dirname, join, resolve } from 'node:path'
import { fileURLToPath, pathToFileURL } from 'node:url'

export const RUNTIME_PACKAGES = [
  '@ergonlabs/omni-client',
  '@fontsource/inter',
  '@fontsource/jetbrains-mono',
  'electron-updater',
  'react',
  'react-dom',
  'react-markdown',
  'remark-gfm',
]

const root = resolve(dirname(fileURLToPath(import.meta.url)), '..')
const json = (file) => JSON.parse(readFileSync(file, 'utf8'))
const licenseName = /^(licen[cs]e|copying|ofl)([._-].*)?$/i
const noticeName = /^(notice|copyright)([._-].*)?$/i

function packageDir(name, from) {
  for (let dir = from; ; dir = dirname(dir)) {
    const candidate = join(dir, 'node_modules', name)
    if (existsSync(join(candidate, 'package.json'))) return realpathSync(candidate)
    if (dirname(dir) === dir) return undefined
  }
}

function licenseFiles(dir, name) {
  const files = []
  const collect = (folder) => {
    for (const entry of readdirSync(folder, { withFileTypes: true }).sort((a, b) => a.name.localeCompare(b.name))) {
      if (entry.isFile() && (licenseName.test(entry.name) || noticeName.test(entry.name))) files.push(join(folder, entry.name))
      if (entry.isDirectory() && /^licen[cs]es?$/i.test(entry.name)) collect(join(folder, entry.name))
    }
  }
  collect(dir)
  // The linked client shares the omni repository's license.
  if (name === '@ergonlabs/omni-client' && !files.some((file) => licenseName.test(basename(file)))) {
    const license = resolve(dir, '../../LICENSE')
    if (existsSync(license)) files.push(license)
  }
  return files
}

export function dependencyNotices(project = root, roots = RUNTIME_PACKAGES) {
  const visited = new Set()
  const sections = []
  const missing = []
  const visit = (name, from, optional = false) => {
    const dir = packageDir(name, from)
    if (!dir) {
      if (!optional) missing.push(`${name}: package not installed (from ${from})`)
      return
    }
    if (visited.has(dir)) return
    visited.add(dir)
    const pkg = json(join(dir, 'package.json'))
    const files = licenseFiles(dir, pkg.name)
    // A package that ships no licence file can have its declared licence kept in scripts/licences.
    const kept = join(import.meta.dirname, 'licences', `${pkg.name.replace('/', '+')}@${pkg.version}`, 'LICENSE')
    if (!files.some((file) => licenseName.test(basename(file))) && existsSync(kept)) files.push(kept)
    const texts = files.map((file) => ({ file, text: readFileSync(file, 'utf8').trim() }))
    if (!texts.some(({ file, text }) => licenseName.test(basename(file)) && text)) missing.push(`${pkg.name}@${pkg.version}: no license text`)
    sections.push({ name: `${pkg.name}@${pkg.version}`, text: texts.map(({ file, text }) => `--- ${basename(file)} ---\n${text}`).join('\n\n') })
    const optionalDeps = pkg.optionalDependencies ?? {}
    for (const dep of Object.keys(pkg.dependencies ?? {}).sort()) visit(dep, dir, dep in optionalDeps)
    for (const dep of Object.keys(optionalDeps).sort()) visit(dep, dir, true)
    for (const dep of Object.keys(pkg.peerDependencies ?? {}).sort()) visit(dep, dir, pkg.peerDependenciesMeta?.[dep]?.optional === true)
  }
  for (const name of roots) visit(name, project)
  if (missing.length) throw new Error(`Third-party notices are incomplete:\n${missing.sort().join('\n')}`)
  return sections.sort((a, b) => a.name.localeCompare(b.name)).map(({ name, text }) => `${name}\n${'='.repeat(name.length)}\n\n${text}`).join('\n\n')
}

export function generateNotices(project = root, roots = RUNTIME_PACKAGES) {
  const dependencies = dependencyNotices(project, roots)
  const electron = packageDir('electron', project)
  const license = electron && join(electron, 'dist/LICENSE')
  const chromium = electron && join(electron, 'dist/LICENSES.chromium.html')
  // Electron fetches its binary, licences included, on first use rather than at
  // install, so a fresh checkout (a CI runner) has no dist/ until something runs it.
  const fetcher = electron && join(electron, 'install.js')
  if (fetcher && !existsSync(chromium) && existsSync(fetcher)) spawnSync(process.execPath, [fetcher], { cwd: electron, stdio: 'inherit' })
  if (!license || !existsSync(license) || !readFileSync(license, 'utf8').trim() || !existsSync(chromium)) throw new Error('Electron license files are missing')
  const version = json(join(electron, 'package.json')).version
  return `THIRD-PARTY NOTICES\n\nLicenses for the app's runtime dependencies and bundled fonts.\nElectron's Chromium notices are in LICENSES.chromium.html beside this file.\nThe daemon's license and notices are in bin/LICENSE and bin/THIRD_PARTY_NOTICES.md.\n\n${dependencies}\n\nelectron@${version}\n\n${readFileSync(license, 'utf8').trim()}\n`
}

export function stageDaemonNotices(omni, destination) {
  mkdirSync(destination, { recursive: true })
  for (const name of ['LICENSE', 'THIRD_PARTY_NOTICES.md']) {
    const source = join(omni, name)
    if (!readFileSync(source, 'utf8').trim()) throw new Error(`Empty daemon notice: ${source}`)
    copyFileSync(source, join(destination, name))
  }
}

if (process.argv[1] && import.meta.url === pathToFileURL(resolve(process.argv[1])).href) {
  const notices = generateNotices()
  if (process.argv.includes('--check')) {
    console.log('All runtime dependencies, fonts and Electron have local license text.')
  } else {
    mkdirSync(join(root, 'out'), { recursive: true })
    writeFileSync(join(root, 'out/THIRD-PARTY-NOTICES'), notices)
    console.log('Wrote out/THIRD-PARTY-NOTICES')
  }
}
