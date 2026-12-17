// Builds the app's entry (src/main/entry.ts) and omni's browser (src/main/browserHost.ts),
// each a bundle on its own beside out/main/index.js. They are built apart from the app's
// main bundle on purpose: built together, the bundler puts its shared helpers in the app's
// bundle, and the browser's process would then load the app to get them. A browser that
// runs web pages must have none of the app's code (browserHost.ts says why).
import { resolve } from 'node:path'
import { build } from 'vite'

const root = resolve(import.meta.dirname, '..')
for (const name of ['entry', 'browserHost']) {
  await build({
    configFile: false,
    root,
    logLevel: 'warn',
    build: {
      outDir: resolve(root, 'out/main'),
      emptyOutDir: false,
      minify: false,
      target: 'node22',
      ssr: true,
      lib: { entry: resolve(root, `src/main/${name}.ts`), formats: ['cjs'], fileName: () => `${name}.js` },
      rollupOptions: { external: ['electron', /^node:/] },
    },
  })
}
