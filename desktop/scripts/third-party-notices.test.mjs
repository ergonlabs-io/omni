import { mkdtempSync, mkdirSync, readFileSync, readdirSync, rmSync, symlinkSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { dirname, join, resolve } from 'node:path'
import { createRequire } from 'node:module'
import { fileURLToPath } from 'node:url'
import { parse } from '@babel/parser'
import { afterEach, describe, expect, it } from 'vitest'
import { dependencyNotices, generateNotices, RUNTIME_PACKAGES, stageDaemonNotices } from './third-party-notices.mjs'

const repo = resolve(dirname(fileURLToPath(import.meta.url)), '..')
const scratch = []
const temporary = () => {
  const dir = mkdtempSync(join(tmpdir(), 'omni-notices-'))
  scratch.push(dir)
  return dir
}
afterEach(() => scratch.splice(0).forEach((dir) => rmSync(dir, { recursive: true, force: true })))

const put = (dir, name, text) => {
  const path = join(dir, name)
  mkdirSync(dirname(path), { recursive: true })
  writeFileSync(path, text)
}
const pkg = (dir, name, version, extra = {}, license = `${name} license text`) => {
  const path = join(dir, 'node_modules', name)
  put(path, 'package.json', JSON.stringify({ name, version, ...extra }))
  if (license !== null) put(path, 'LICENSE', license)
  return path
}

describe('third-party notices', () => {
  it('follows production dependencies, installed optional dependencies and peers at their actual versions', () => {
    const root = temporary()
    const app = pkg(root, 'app-lib', '1.0.0', {
      dependencies: { shared: '*', child: '*' },
      devDependencies: { compiler: '*' },
      optionalDependencies: { optional: '*', absent: '*' },
      peerDependencies: { peer: '*', absentPeer: '*' },
      peerDependenciesMeta: { absentPeer: { optional: true } },
    })
    pkg(root, 'shared', '1.0.0')
    const child = pkg(root, 'child', '1.0.0', { dependencies: { shared: '*' } })
    pkg(child, 'shared', '2.0.0')
    pkg(root, 'peer', '1.0.0')
    pkg(root, 'optional', '1.0.0')
    pkg(root, 'compiler', '1.0.0', {}, null)
    put(app, 'NOTICE.txt', 'Additional attribution')
    const text = dependencyNotices(root, ['app-lib'])
    for (const name of ['app-lib@1.0.0', 'shared@1.0.0', 'shared@2.0.0', 'child@1.0.0', 'optional@1.0.0', 'peer@1.0.0', 'Additional attribution']) expect(text).toContain(name)
    expect(text).not.toContain('compiler')
    expect(text).not.toContain(root)
    expect(dependencyNotices(root, ['app-lib'])).toBe(text)
  })

  it('resolves a linked client dependency from the real package location', () => {
    const root = temporary()
    const omni = temporary()
    const client = join(omni, 'clients/ts')
    put(client, 'package.json', JSON.stringify({ name: '@ergonlabs/omni-client', version: '1.0.0', dependencies: { ws: '*' } }))
    put(omni, 'LICENSE', 'omni MIT license text')
    pkg(client, 'ws', '8.0.0')
    mkdirSync(join(root, 'node_modules/@ergonlabs'), { recursive: true })
    symlinkSync(client, join(root, 'node_modules/@ergonlabs/omni-client'))
    const text = dependencyNotices(root, ['@ergonlabs/omni-client'])
    expect(text).toContain('omni MIT license text')
    expect(text).toContain('ws@8.0.0')
  })

  it.each([null, '', '   '])('fails when a transitive dependency has no license text (%j)', (license) => {
    const root = temporary()
    pkg(root, 'app-lib', '1.0.0', { dependencies: { unlicensed: '*' } })
    const dep = pkg(root, 'unlicensed', '2.0.0', { license: 'MIT' }, license)
    put(dep, 'NOTICE', 'Attribution alone is not a license')
    expect(() => dependencyNotices(root, ['app-lib'])).toThrow('unlicensed@2.0.0: no license text')
  })

  it('fails when a required production dependency is absent', () => {
    const root = temporary()
    pkg(root, 'app-lib', '1.0.0', { dependencies: { absent: '*' } })
    expect(() => dependencyNotices(root, ['app-lib'])).toThrow('absent: package not installed')
  })

  it('includes the installed Inter and JetBrains Mono OFL texts', () => {
    const text = dependencyNotices(repo, ['@fontsource/inter', '@fontsource/jetbrains-mono'])
    for (const name of ['inter', 'jetbrains-mono']) expect(text).toContain(readFileSync(join(repo, 'node_modules/@fontsource', name, 'LICENSE'), 'utf8').trim())
    expect(text).toContain('SIL OPEN FONT LICENSE Version 1.1')
  })

  it('includes Electron’s license and requires its Chromium notices', () => {
    const root = temporary()
    pkg(root, 'app-lib', '1.0.0')
    const electron = pkg(root, 'electron', '45.0.0')
    put(electron, 'dist/LICENSE', 'Electron license text')
    expect(() => generateNotices(root, ['app-lib'])).toThrow('Electron license files are missing')
    put(electron, 'dist/LICENSES.chromium.html', '<html>Chromium notices</html>')
    const text = generateNotices(root, ['app-lib'])
    expect(text).toContain('Electron license text')
    expect(text).toContain('LICENSES.chromium.html beside this file')
  })

  it('copies the daemon’s own license and notices beside its binary', () => {
    const out = temporary()
    const source = join(repo, '../omni')
    stageDaemonNotices(source, out)
    for (const name of ['LICENSE', 'THIRD_PARTY_NOTICES.md']) expect(readFileSync(join(out, name), 'utf8')).toBe(readFileSync(join(source, name), 'utf8'))
    expect(() => stageDaemonNotices(temporary(), out)).toThrow()
  })

  it('ships the generated app notices and both daemon notices in extraResources', () => {
    const config = createRequire(import.meta.url)('../electron-builder.config.cjs')
    expect(config.extraResources).toEqual(expect.arrayContaining([
      { from: 'out/THIRD-PARTY-NOTICES', to: 'THIRD-PARTY-NOTICES' },
      { from: 'dist/sidecar/${arch}/LICENSE', to: 'bin/LICENSE' },
      { from: 'dist/sidecar/${arch}/THIRD_PARTY_NOTICES.md', to: 'bin/THIRD_PARTY_NOTICES.md' },
    ]))
    expect(JSON.parse(readFileSync(join(repo, 'package.json'), 'utf8')).scripts.build).toContain('node scripts/third-party-notices.mjs')
  })

  it('covers every package imported by app code, including bundled fonts', () => {
    const packages = new Set()
    const scan = (dir) => {
      for (const entry of readdirSync(dir, { withFileTypes: true })) {
        const file = join(dir, entry.name)
        if (entry.isDirectory()) scan(file)
        else if (/\.[cm]?tsx?$/.test(entry.name) && !/\.test\./.test(entry.name)) {
          const ast = parse(readFileSync(file, 'utf8'), { sourceType: 'module', plugins: ['typescript', 'jsx'] })
          for (const statement of ast.program.body) {
            if (statement.type !== 'ImportDeclaration') continue
            const fileName = statement.source.value
            if (fileName.startsWith('.') || fileName.startsWith('node:') || fileName === 'electron') continue
            packages.add(fileName.split('/').slice(0, fileName.startsWith('@') ? 2 : 1).join('/'))
          }
        }
      }
    }
    for (const dir of ['src/main', 'src/preload', 'src/renderer/src']) scan(join(repo, dir))
    expect([...packages].sort()).toEqual([...RUNTIME_PACKAGES].sort())
  })
})
