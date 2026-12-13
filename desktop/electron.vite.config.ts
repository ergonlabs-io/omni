import { resolve } from 'node:path'
import react from '@vitejs/plugin-react'
import { defineConfig } from 'electron-vite'
import type { Plugin } from 'vite'
import { withMeta } from './src/main/csp'

// The client and ws go into the bundle, so a packaged app carries no node_modules.
const bundled = { build: { externalizeDeps: { exclude: ['@ergonlabs/omni-client', 'ws'] } } }

// The built page carries its content policy as a <meta> too, so it holds even where a
// response header wouldn't. Only in a build: the dev server's page runs Vite's own inline
// script and socket, which the policy forbids.
const contentPolicy = (): Plugin => ({ name: 'omni-content-policy', apply: 'build', transformIndexHtml: { order: 'post', handler: withMeta } })

export default defineConfig({
  main: bundled,
  preload: {},
  renderer: {
    root: 'src/renderer',
    // Nothing inlined: the CSP has font-src 'self', and a data: font is blocked.
    build: { assetsInlineLimit: 0, rollupOptions: { input: resolve(__dirname, 'src/renderer/index.html') } },
    plugins: [react(), contentPolicy()],
  },
})
