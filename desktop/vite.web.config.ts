import react from '@vitejs/plugin-react'
import { defineConfig } from 'vite'

// The renderer alone in a browser, for working on the gallery without Electron.
export default defineConfig({
  root: 'src/renderer',
  plugins: [react()],
  server: { host: '127.0.0.1', port: Number(process.env.WEB_PORT ?? 5199), strictPort: true },
})
