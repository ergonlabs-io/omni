# @ergonlabs/omni-client

The typed client for the omni daemon's protocol, shared by the desktop and phone apps. The spec is `internal/daemon/api/schema.json`, and `src/generated.ts` is generated from it.

| Entry | Holds |
|---|---|
| `@ergonlabs/omni-client` | `OmniClient`, `follow`, protocol types, and the pure log reducer and text helpers. No Node imports, so a renderer can use it |
| `@ergonlabs/omni-client/node` | `connectSocket`, the WebSocket transport for Node and Electron's main process |
| `@ergonlabs/omni-client/contract` | `runContract`, a round trip for a client repo to run against a real daemon with its own transport |

```ts
import { OmniClient, follow } from '@ergonlabs/omni-client'
import { connectSocket, socketPath } from '@ergonlabs/omni-client/node'

const client = await OmniClient.connect(await connectSocket(socketPath()), {
  client: { name: 'my-app', version: '1.0.0' },
})
await follow(client, sessionId, { from: 0, onChange: (log) => render(log) })
```

A `Transport` carries whole frames, so a renderer with no socket implements it over IPC. Runs on the protocol in `omniProtocol` in `package.json`.

```bash
npm run gen
```

`npm run check` fails when `generated.ts` is behind `schema.json`. It builds the daemon for the contract test, or uses the binary in `OMNI_BIN`.
