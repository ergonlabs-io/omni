import { configDefaults, defineConfig } from 'vitest/config'

export default defineConfig({
  test: {
    // Worktrees under .claude hold other branches' tests, which aren't this tree's to run.
    exclude: [...configDefaults.exclude, '.claude/**'],
    // The theme code reads tokens.css and themes.css as text (?raw), and vitest empties a
    // stylesheet unless it is asked to keep it.
    css: { include: [/\.css\?raw$/] },
  },
})
