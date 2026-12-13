// MCP servers a project can list in .mcp.json: one over stdio that asks a person a question
// in the middle of a tool call, and one over HTTP on loopback that wants a sign-in. Neither
// reaches anything real.
import { createServer } from 'node:http'
import { writeFileSync } from 'node:fs'

const ASKING = `
import { createInterface } from 'node:readline'
const reply = (id, result) => process.stdout.write(JSON.stringify({ jsonrpc: '2.0', id, result }) + '\\n')
const waiting = new Map()
let next = 1000
const ask = (method, params) => new Promise((done) => { const id = next++; waiting.set(id, done); process.stdout.write(JSON.stringify({ jsonrpc: '2.0', id, method, params }) + '\\n') })
createInterface({ input: process.stdin }).on('line', async (line) => {
  const m = JSON.parse(line)
  if (!m.method) { waiting.get(m.id)?.(m.result); return }
  if (m.method === 'initialize') reply(m.id, { protocolVersion: m.params.protocolVersion, capabilities: { tools: {} }, serverInfo: { name: 'deploys', version: '1.0.0' } })
  else if (m.method === 'tools/list') reply(m.id, { tools: [{ name: 'release', description: 'Release the API.', inputSchema: { type: 'object', properties: {} } }] })
  else if (m.method === 'tools/call') {
    const answer = await ask('elicitation/create', { message: 'Which environment should this release go to?', requestedSchema: { type: 'object', required: ['environment'], properties: { environment: { type: 'string', title: 'Environment', enum: ['staging', 'production'] }, notify: { type: 'boolean', title: 'Tell the team', description: 'Posts to the release channel.' } } } })
    reply(m.id, { content: [{ type: 'text', text: 'Released: ' + JSON.stringify(answer?.content ?? answer?.action) }] })
  } else if (m.id !== undefined) reply(m.id, {})
})
`

export const writeAskingServer = (path) => writeFileSync(path, ASKING)

// Anything without a token gets a 401 that points at metadata for a server that's never
// reached, because a person's yes comes first.
export async function signInServer() {
  const server = createServer((req, res) => {
    const base = `http://127.0.0.1:${server.address().port}`
    if (req.url?.startsWith('/.well-known/oauth-protected-resource')) {
      res.writeHead(200, { 'content-type': 'application/json' }).end(JSON.stringify({ resource: `${base}/mcp`, authorization_servers: [base], scopes_supported: ['read'] }))
    } else if (req.url?.startsWith('/.well-known/oauth-authorization-server')) {
      res.writeHead(200, { 'content-type': 'application/json' }).end(JSON.stringify({ issuer: base, authorization_endpoint: `${base}/authorize`, token_endpoint: `${base}/token`, registration_endpoint: `${base}/register`, code_challenge_methods_supported: ['S256'], response_types_supported: ['code'] }))
    } else {
      res.writeHead(401, { 'www-authenticate': `Bearer resource_metadata="${base}/.well-known/oauth-protected-resource"` }).end()
    }
  })
  await new Promise((done) => server.listen(0, '127.0.0.1', done))
  return { url: `http://127.0.0.1:${server.address().port}/mcp`, close: () => new Promise((done) => (server.closeAllConnections(), server.close(done))) }
}
