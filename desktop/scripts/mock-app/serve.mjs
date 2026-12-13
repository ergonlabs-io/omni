// A mock app on loopback for the browser pane's fixtures, screenshots and measurements
// Never a real site. Usage: node scripts/mock-app/serve.mjs [port]
import { createServer } from 'node:http'
import { readFileSync } from 'node:fs'
import { dirname, join } from 'node:path'
import { fileURLToPath } from 'node:url'

const file = join(dirname(fileURLToPath(import.meta.url)), 'index.html')
const port = Number(process.argv[2] ?? 5281)
// A form sent here is printed, one line each, so a script can see it arrive.
createServer((req, res) => {
  let body = ''
  req.on('data', (c) => (body += c))
  req.on('end', () => {
    if (req.method === 'POST') console.log(`POST ${req.url} ${body}`)
    res.writeHead(200, { 'content-type': 'text/html; charset=utf-8', 'cache-control': 'no-store' })
    res.end(readFileSync(file))
  })
}).listen(port, '127.0.0.1', () => console.log(`mock app on http://127.0.0.1:${port}`))
