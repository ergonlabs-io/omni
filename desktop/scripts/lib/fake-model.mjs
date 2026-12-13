// A model on loopback that speaks Anthropic's streaming API, so nothing here can reach
// a real one or spend anything. It counts requests, because "no model call" is what
// the no-spend check is measuring.
import { createServer } from 'node:http'

const sse = (res, event, data) => res.write(`event: ${event}\ndata: ${JSON.stringify({ type: event, ...data })}\n\n`)

function start(res, model) {
  res.writeHead(200, { 'content-type': 'text/event-stream' })
  const usage = { input_tokens: 10, output_tokens: 0 }
  sse(res, 'message_start', { message: { id: 'msg_fake', type: 'message', role: 'assistant', model, content: [], stop_reason: null, usage } })
}

function say(res, model, text) {
  start(res, model)
  sse(res, 'content_block_start', { index: 0, content_block: { type: 'text', text: '' } })
  sse(res, 'content_block_delta', { index: 0, delta: { type: 'text_delta', text } })
  sse(res, 'content_block_stop', { index: 0 })
  sse(res, 'message_delta', { delta: { stop_reason: 'end_turn', stop_sequence: null }, usage: { output_tokens: 5 } })
  sse(res, 'message_stop', {})
  res.end()
}

const run = (res, model, id, input) => call(res, model, id, 'bash', typeof input === 'string' ? { command: input } : input)

// A tool of any name, for what a session can call besides a command.
function call(res, model, id, name, input) {
  start(res, model)
  sse(res, 'content_block_start', { index: 0, content_block: { type: 'tool_use', id, name, input: {} } })
  sse(res, 'content_block_delta', { index: 0, delta: { type: 'input_json_delta', partial_json: JSON.stringify(input) } })
  sse(res, 'content_block_stop', { index: 0 })
  sse(res, 'message_delta', { delta: { stop_reason: 'tool_use', stop_sequence: null }, usage: { output_tokens: 5 } })
  sse(res, 'message_stop', {})
  res.end()
}

// Text in small pieces at a steady rate, as a real model streams it.
async function stream(res, model, { text, chunk = 12, everyMs = 16 }) {
  start(res, model)
  sse(res, 'content_block_start', { index: 0, content_block: { type: 'text', text: '' } })
  for (let i = 0; i < text.length && !res.destroyed; i += chunk) {
    sse(res, 'content_block_delta', { index: 0, delta: { type: 'text_delta', text: text.slice(i, i + chunk) } })
    await new Promise((done) => setTimeout(done, everyMs))
  }
  sse(res, 'content_block_stop', { index: 0 })
  sse(res, 'message_delta', { delta: { stop_reason: 'end_turn', stop_sequence: null }, usage: { output_tokens: 5 } })
  sse(res, 'message_stop', {})
  res.end()
}

// The next reply is what the script says: { say }, { run }, { tool: { name, input } }
// (or a function of the request's body that returns one),
// { stream: { text, chunk, everyMs } }, or { hang } to stop partway through and hold the
// connection. A run can be a function of the request's body, for a
// command that depends on what the model was told. With the script empty it says `reply`.
export async function fakeModel({ reply = 'hello from the fake model' } = {}) {
  const script = []
  const open = new Set()
  const requests = []
  const server = createServer((req, res) => {
    let body = ''
    req.on('data', (chunk) => (body += chunk))
    req.on('end', () => {
      if (req.method !== 'POST' || !req.url?.endsWith('/messages')) {
        res.writeHead(404).end()
        return
      }
      requests.push(body)
      const model = JSON.parse(body).model
      const next = script.shift()
      if (next?.hang) {
        start(res, model)
        open.add(res)
        res.on('close', () => open.delete(res))
      } else if (next?.stream) {
        void stream(res, model, next.stream)
      } else if (next?.tool) {
        const tool = typeof next.tool === 'function' ? next.tool(body) : next.tool
        call(res, model, `toolu_${requests.length}`, tool.name, tool.input)
      } else if (next?.run) {
        run(res, model, `toolu_${requests.length}`, typeof next.run === 'function' ? next.run(body) : next.run)
      } else {
        say(res, model, next?.say ?? reply)
      }
    })
  })
  await new Promise((done) => server.listen(0, '127.0.0.1', done))
  return {
    url: `http://127.0.0.1:${server.address().port}`,
    requests,
    script,
    close: () =>
      new Promise((done) => {
        for (const res of open) res.destroy()
        server.closeAllConnections()
        server.close(done)
      }),
  }
}

export const modelConf = (url) =>
  `[native]\nmodel = "local-model"\nbackend = "fake"\n\n[backends.fake]\nbase_url = ${JSON.stringify(url)}\napi_style = "anthropic"\n`
