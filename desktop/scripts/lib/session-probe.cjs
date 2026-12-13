// Copied into a session's own folder and run there by the session's command: a process
// a session started, asking the daemon to confirm a waiting approval as the app's main
// process would. It needs nothing outside that folder, so omni's sandbox lets it run,
// and it speaks the daemon's protocol by hand: a WebSocket on the Unix socket. It prints
// one line of JSON: what the daemon said.
const http = require('node:http')
const crypto = require('node:crypto')

const [socketPath] = process.argv.slice(2)
const done = (out) => {
  console.log(JSON.stringify(out))
  process.exit(0)
}
const frame = (text) => {
  const body = Buffer.from(text)
  const mask = crypto.randomBytes(4)
  const head = body.length < 126 ? Buffer.from([0x81, 0x80 | body.length]) : Buffer.from([0x81, 0x80 | 126, body.length >> 8, body.length & 255])
  return Buffer.concat([head, mask, Buffer.from(body.map((b, i) => b ^ mask[i % 4]))])
}
const req = http.request({
  socketPath,
  path: '/',
  headers: { Connection: 'Upgrade', Upgrade: 'websocket', 'Sec-WebSocket-Version': '13', 'Sec-WebSocket-Key': crypto.randomBytes(16).toString('base64'), Origin: 'omni://local' },
})
req.on('error', (e) => done({ refused: 'unreachable', message: e.message }))
req.on('upgrade', (_res, sock) => {
  let buf = Buffer.alloc(0)
  const send = (m) => sock.write(frame(JSON.stringify({ jsonrpc: '2.0', ...m })))
  sock.on('data', (d) => {
    buf = Buffer.concat([buf, d])
    while (buf.length >= 2) {
      let len = buf[1] & 127
      let at = 2
      if (len === 126) (len = buf.readUInt16BE(2)), (at = 4)
      if (len === 127) (len = Number(buf.readBigUInt64BE(2))), (at = 10)
      if (buf.length < at + len) return
      const m = JSON.parse(buf.subarray(at, at + len).toString())
      buf = buf.subarray(at + len)
      if (m.id === 1) send({ id: 2, method: 'approval.list', params: {} })
      if (m.id === 2) {
        const waiting = m.result?.approvals?.[0]
        if (!waiting) done({ refused: 'nothing waiting' })
        send({ id: 3, method: 'approval.confirm', params: { sessionId: waiting.sessionId, approvalId: waiting.request.approvalId, clientMsgId: 'probe-yes', decision: 'allow_once', requestDigest: waiting.digest } })
      }
      if (m.id === 3) done(m.result ? { seq: m.result.seq } : { refused: m.error?.data?.code, message: m.error?.message })
    }
  })
  send({ id: 1, method: 'daemon.hello', params: { protocol: 1, client: { name: 'probe', version: '0' } } })
})
req.end()
setTimeout(() => done({ refused: 'timeout' }), 10_000)
