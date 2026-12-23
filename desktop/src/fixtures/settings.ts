// What the daemon reports for the settings screen, one fixture per state a card can be
// in. Clicks change this copy, so the fixture app behaves like the real one.
import type { AgentStatus, BoundServer, BudgetCaps, Gateway, KeyListResult, ProviderKey, GatewayListResult, GatewayRefreshResult, GatewayTestResult, ModelAgent, ModelInfo, ModelListResult, ModelProvider, Session, SessionModelsResult, SettingsResult, StatusResult } from '@ergonlabs/omni-client'
import type { SetupApi } from '../renderer/src/Settings'
import { projects } from './app'
import { fakeProjectConfig } from './projectConfig'

const claude = (over: Partial<AgentStatus>): AgentStatus => ({
  name: 'claude',
  label: 'Claude Code',
  state: 'signed_in',
  version: '2.1.296',
  path: '/usr/local/bin/claude',
  method: 'claude.ai',
  plan: 'max',
  login: 'claude auth login',
  linked: false,
  ...over,
})

const codex = (over: Partial<AgentStatus>): AgentStatus => ({
  name: 'codex',
  label: 'Codex',
  state: 'signed_in',
  version: '0.163.0',
  path: '/usr/local/bin/codex',
  method: 'chatgpt',
  login: 'codex login',
  linked: false,
  ...over,
})

const out = { method: undefined, plan: undefined }

export const agentFixtures: Record<string, AgentStatus[]> = {
  'signed-in': [claude({}), codex({})],
  linked: [claude({ linked: true }), codex({})],
  'signed-out': [claude({ state: 'signed_out', ...out }), codex({ state: 'signed_out', ...out })],
  missing: [claude({ state: 'not_installed', version: undefined, path: undefined, ...out }), codex({ state: 'not_installed', version: undefined, path: undefined, ...out })],
  mixed: [claude({}), codex({ state: 'unknown', ...out })],
  expired: [claude({ state: 'signed_out', linked: true, ...out }), codex({ state: 'not_installed', version: undefined, path: undefined, ...out })],
  'both-linked': [claude({ linked: true }), codex({ linked: true })],
}

// What model.list reads like with these agents, for New session's picker.
export function fixtureModels(agents: AgentStatus[], list: ModelListResult = models) {
  return {
    models: async (): Promise<ModelListResult> => ({ ...list, agents: agentsListed(agents) }),
  }
}

// A session's own model menu: a few models on one service, or as many as OpenRouter lists,
// with the long names it gives them.
export function fixtureSessionModels(kind: string | null, session: Session) {
  if (kind !== 'few' && kind !== 'many') return undefined
  const named = (provider: string, names: string[]): ModelInfo[] => names.map((model) => ({ model, backend: provider, provider, default: false, listed: true, state: 'ready' }))
  const long = ['anthropic/claude-opus-5.6', 'nvidia/nemotron-3-nano-omni-30b-a3b-reasoning:free-with-a-name-that-goes-on', ...Array.from({ length: 40 }, (_, i) => `maker-${i + 1}/model-${i + 1}`)]
  const current = kind === 'many' ? long[1]! : 'local-model'
  const menu: SessionModelsResult = {
    current,
    switchable: true,
    backend: 'local',
    models: kind === 'many' ? [...named('openrouter', long), ...named('local', ['local-model'])] : named('local', ['local-model', 'local-coder']),
    providers: [
      { name: 'openrouter', kind: 'backend', label: 'OpenRouter', state: 'ready', list: 'listed' },
      { name: 'local', kind: 'backend', label: 'local', state: 'ready', list: 'listed' },
    ],
  }
  return { list: async () => menu, set: async (model: string): Promise<Session> => ({ ...session, model }) }
}

export const agentsListed = (agents: AgentStatus[]): ModelAgent[] =>
  agents.filter((a) => a.linked).map((a) => ({ agent: a.name, label: a.label, state: a.state, ready: a.state === 'signed_in', login: a.login }))

const ready: StatusResult = {
  ready: true,
  model: { default: 'local-model', ready: true },
  providers: [{ name: 'local', kind: 'backend', active: true, state: 'ready' }],
  sandbox: { state: 'available' },
  browser: null,
}

const heldWords = (name: string) =>
  `omni didn’t ask ${name} for its models, because that sends a real credential, and omni isn’t using real provider keys yet: native sessions can’t reach anything that takes one until their sandbox has had an independent review. It offers the models config names meanwhile. Listing works once you set native.allow_real_credentials in omni.conf yourself.`

const families: ModelProvider[] = [
  { name: 'anthropic', kind: 'family', label: 'Anthropic', state: 'held', list: 'config', reasonCode: 'held', problem: heldWords('Anthropic') },
  { name: 'openai', kind: 'family', label: 'OpenAI', state: 'no_credential', list: 'config', reasonCode: 'not_refreshed' },
]

const models: ModelListResult = {
  default: 'local-model',
  backend: 'local',
  source: 'app',
  locked: false,
  models: [
    { model: 'local-model', backend: 'local', provider: 'local', default: true, listed: true, state: 'ready' },
    { model: 'local-coder', backend: 'local', provider: 'local', default: false, listed: true, state: 'ready' },
    { model: 'qwen3:32b', backend: 'ollama', provider: 'ollama', default: false, listed: false, state: 'ready', destination: { kind: 'local', name: 'ollama', host: '127.0.0.1:11434', text: 'Prompts go to ollama on this machine (127.0.0.1:11434). What it does with them is up to that server.' } },
  ],
  providers: [
    ...families,
    { name: 'local', kind: 'backend', label: 'local', state: 'ready', list: 'listed', listedAt: '2026-11-04T09:12:00Z' },
    { name: 'ollama', kind: 'backend', label: 'ollama', state: 'ready', list: 'config', reasonCode: 'no_list', problem: 'ollama doesn’t list its models, so omni offers the ones config names.' },
  ],
  agents: [],
}

export const modelFixtures: Record<string, ModelListResult> = {
  chosen: models,
  locked: { ...models, source: 'config', locked: true },
  none: { locked: false, models: [], providers: families, agents: [] },
  gateway: {
    default: 'claude-sonnet-5',
    backend: 'acme',
    source: 'app',
    locked: false,
    destination: { kind: 'gateway', name: 'acme', host: 'gateway.acme.example', text: 'Prompts, the files sessions read and what commands print go to acme (gateway.acme.example). Whoever runs that service can see them, as with any online AI service, and decides where they go next. Its key is kept on this computer, in ~/.omni/credentials, and only sent to gateway.acme.example.' },
    models: [
      { model: 'claude-sonnet-5', backend: 'acme', provider: 'acme', default: true, listed: true, state: 'ready', images: true },
      { model: 'claude-opus-5', backend: 'acme', provider: 'acme', default: false, listed: true, state: 'ready', images: true },
    ],
    providers: [
      ...families,
      { name: 'acme', kind: 'gateway', label: 'acme', state: 'ready', list: 'stale', reasonCode: 'bad_key', problem: 'gateway.acme.example refused the key. Check it, and check how the gateway wants it sent: as x-api-key, or as Authorization: Bearer.', listedAt: '2026-11-02T16:40:00Z' },
    ],
    agents: [],
  },
}

const noModel = 'no default model: set native.model in omni.conf, or name one when you create a session'

export const settingsFixture: SettingsResult = {
  sandbox: {
    state: 'available',
    kind: 'seatbelt',
    realCredentials: false,
    rules: [
      'Commands can read the session’s folders and the system, and write only the folders it was given.',
      'Commands have no network unless you grant it.',
      'Keys, SSH and cloud credentials, and omni’s own files stay hidden, whatever a session is granted.',
      'If you use Claude Code or Codex here, they follow their own safety rules instead.',
      'omni uses an AI key only if you added it here. Keys it finds elsewhere on your computer aren’t used yet.',
    ],
  },
  data: { home: '/Users/v/.omni', sessions: 42, bytes: 318_000_000, partial: false, recording: false, redact: true },
}

const servers: BoundServer[] = [
  { url: 'https://mcp.linear.app/mcp', kind: 'sign-in', state: 'ready', authorizationHost: 'mcp.linear.app' },
  { url: 'https://mcp.notion.com/mcp', kind: 'sign-in', state: 'needs-sign-in', authorizationHost: 'mcp.notion.com' },
  { url: 'https://tools.internal.example/mcp', kind: 'token', state: 'ready' },
]

const HOLD =
  'A gateway works on a key you save for it here. One that gets its key from a program, a client certificate or omni.conf stays saved and uncalled until native sessions’ sandbox has had an independent review, or you set native.allow_real_credentials in omni.conf yourself.'

const gatewayNotes = [
  'Only omni’s own sessions use a gateway. Claude Code and Codex keep their own sign-in and send prompts where they always did.',
  'Choosing a gateway applies to new sessions. An open session moves to it the next time it starts up.',
]

const remoteTo = (name: string, host: string) => ({
  kind: 'gateway',
  name,
  host,
  text: `Prompts, the files sessions read and what commands print go to ${name} (${host}). Whoever runs that service can see them, as with any online AI service, and decides where they go next. Its key is kept on this computer, in ~/.omni/credentials, and only sent to ${host}.`,
})

const acme = (over: Partial<Gateway> = {}): Gateway => ({
  name: 'acme',
  url: 'https://gateway.acme.example',
  host: 'gateway.acme.example',
  apiStyle: 'anthropic',
  authScheme: 'bearer',
  credential: 'key',
  keySaved: true,
  models: [],
  listed: [],
  editable: true,
  selected: false,
  state: 'held',
  ca: false,
  clientCert: false,
  destination: remoteTo('acme', 'gateway.acme.example'),
  ...over,
})

const local: Gateway = {
  name: 'ollama',
  url: 'http://127.0.0.1:11434',
  host: '127.0.0.1:11434',
  apiStyle: 'anthropic',
  credential: 'none',
  ca: false,
  clientCert: false,
  keySaved: false,
  models: [],
  listed: ['qwen3:32b', 'llama4:70b'],
  editable: true,
  selected: false,
  state: 'ready',
  destination: { kind: 'local', name: 'ollama', host: '127.0.0.1:11434', text: 'Prompts go to ollama on this machine (127.0.0.1:11434). What it does with them is up to that server.' },
}

const noDestination = { text: 'Prompts go to Anthropic’s API.', kind: 'provider', name: 'anthropic' }

const lifted = (g: Gateway[], over: Partial<GatewayListResult> = {}) => ({ gateways: g, realCredentials: true, notes: gatewayNotes, destination: noDestination, ...over }) as GatewayListResult
const heldList = (g: Gateway[], over: Partial<GatewayListResult> = {}) => lifted(g, { realCredentials: false, hold: HOLD, ...over })

const listedModels = ['claude-sonnet-5', 'claude-opus-5', 'claude-haiku-5']
const usable = (over: Partial<Gateway> = {}) => acme({ state: 'ready', listed: listedModels, ...over })

// OpenRouter with a key saved and its list fetched, before the person has chosen a model.
const openRouterListed = ['anthropic/claude-sonnet-5', 'deepseek/deepseek-v4.1-flash', 'google/gemini-3.5-pro', 'openai/gpt-6.1', 'qwen/qwen4-35b-a3b']
const openRouterPrices = {
  'anthropic/claude-sonnet-5': { input: 3, output: 15 },
  'deepseek/deepseek-v4.1-flash': { input: 0.05, output: 0.48 },
  'google/gemini-3.5-pro': { input: 2, output: 12 },
  'openai/gpt-6.1': { input: 1.25, output: 10 },
  'qwen/qwen4-35b-a3b': { input: 0.024, output: 0.144 },
}
const openRouter = () => usable({ name: 'openrouter', url: 'https://openrouter.ai/api', host: 'openrouter.ai', listed: openRouterListed, prices: openRouterPrices, imageModels: ['anthropic/claude-sonnet-5', 'google/gemini-3.5-pro', 'openai/gpt-6.1'], destination: remoteTo('openrouter', 'openrouter.ai') })

// Everything gateway.list can say, one state a page can be in.
export const gatewayFixtures: Record<string, GatewayListResult> = {
  none: heldList([]),
  'openrouter-choose': lifted([openRouter()]),
  // A key is saved but the list of models didn't come: the box says saved, and offers to try again.
  'openrouter-saved': lifted([{ ...openRouter(), listed: [], state: 'ready' }]),
  held: heldList([acme()]),
  'needs-key': lifted([acme({ keySaved: false, state: 'no_credential' })]),
  ready: lifted([usable(), local]),
  'in-use': lifted([usable({ selected: true, model: 'claude-sonnet-5' }), local], { destination: remoteTo('acme', 'gateway.acme.example') }),
  local: heldList([{ ...local, selected: true }], { destination: local.destination }),
  locked: lifted([usable(), { ...local, name: 'mine', editable: false, selected: true }], {
    locked: 'native.backend is set at /Users/v/.omni/omni.conf:12, which wins: change it there',
    destination: { kind: 'local', name: 'mine', host: '127.0.0.1:11434', text: 'Prompts go to mine on this machine (127.0.0.1:11434). What it does with them is up to that server.' },
  }),
  'long-name': lifted([usable({ name: 'platform-inference-gateway-eu-west-1-production', host: 'inference-gateway.platform.eu-west-1.internal.acme-corporation.example', listed: ['anthropic.claude-opus-5-20261101-v1:0:1m-with-a-very-long-suffix'] })]),
}

// One answer per way a test can go, in the daemon's words.
const failed = (reasonCode: string, problem: string, httpStatus?: number): GatewayTestResult => ({ ok: false, ran: true, reasonCode, problem, httpStatus, models: [], listed: false })

export const gatewayTests: Record<string, GatewayTestResult> = {
  ok: { ok: true, ran: true, model: 'claude-sonnet-5', models: listedModels, listed: true },
  held: { ok: false, ran: false, reasonCode: 'credentials_held', problem: 'omni didn’t call acme, because it isn’t using real provider keys yet: native sessions can’t reach anything that takes a key until their sandbox has had an independent review. The gateway stays saved. It works once you set native.allow_real_credentials in omni.conf yourself.', models: [], listed: false },
  url: failed('unreachable', 'omni couldn’t reach gateway.acme.example. Check the URL, and that this machine is on the right network or VPN.'),
  key: failed('bad_key', 'gateway.acme.example refused the key. Check it, and check how the gateway wants it sent: as x-api-key, or as Authorization: Bearer.', 401),
  style: failed('wrong_style', 'gateway.acme.example answered, but not as the Anthropic Messages API. Try the other API style.', 404),
  'openrouter-refused': failed('bad_key', 'openrouter.ai refused the key. Check it and try again.', 401),
  models: failed('no_models', 'gateway.acme.example can’t list its models, so omni has nothing to test with. Add a model by hand and test again.'),
  cert: failed('untrusted_cert', 'This machine doesn’t trust gateway.acme.example’s certificate, so omni sent nothing more. If your company runs its own certificate authority, add it to this machine’s trusted certificates. omni has no setting of its own for one.'),
  mtls: failed('client_cert', 'gateway.acme.example asks for a client certificate, and omni can’t present one yet.'),
}

function fixtureGateways(state: string, testState: string): SetupApi['gateways'] {
  let list: GatewayListResult = gatewayFixtures[state] ?? heldList([])
  const change = (next: Gateway[]) => {
    list = { ...list, gateways: next }
  }
  return {
    list: async () => list,
    save: async (p) => {
      if (p.url.endsWith('/v1')) throw new Error('leave /v1 off the end, as omni adds the API’s own path: use ' + p.url.slice(0, -3))
      const host = new URL(p.url).host
      const got = acme({ name: p.name, url: p.url, host, apiStyle: p.apiStyle, authScheme: p.authScheme, credential: p.credential ?? 'key', keySaved: false, state: list.realCredentials ? 'no_credential' : 'held', models: p.models ?? [], headers: p.headers, destination: remoteTo(p.name, host) })
      change([...(list.gateways ?? []).filter((g) => g.name !== p.name), got])
      return got
    },
    setKey: async (name) => change((list.gateways ?? []).map((g) => (g.name === name ? { ...g, keySaved: true } : g))),
    test: async () => gatewayTests[testState || (list.realCredentials ? 'ok' : 'held')] as GatewayTestResult,
    refresh: async (name): Promise<GatewayRefreshResult> => {
      if (!list.realCredentials) return { ran: false, listed: false, models: [], reasonCode: 'held', problem: heldWords(name) }
      const listedAt = new Date().toISOString()
      const models = name === 'openrouter' ? openRouterListed : listedModels
      change((list.gateways ?? []).map((g) => (g.name === name ? { ...g, listed: models, listedAt } : g)))
      return { ran: true, listed: true, models, listedAt }
    },
    remove: async (name) => change((list.gateways ?? []).filter((g) => g.name !== name)),
    select: async (name, model) => {
      const chosen = (list.gateways ?? []).find((g) => g.name === name)
      list = { ...list, destination: chosen?.destination ?? noDestination, gateways: (list.gateways ?? []).map((g) => ({ ...g, selected: g.name === name, model: g.name === name ? model : g.model })) }
    },
  }
}

const kept = 'Keys are kept in your macOS login keychain, under "omni provider keys". omni sends one to its own provider for native sessions in the projects it covers, and nowhere else: not to the log, config, recordings, or any command a session runs.'

const budgetLines = (cap = 0) => [
  cap ? `Native sessions stop for the day once they've spent $${cap} at list price.` : 'No daily spend cap: native sessions spend what their turns cost.',
  'A session stops at 2,000,000 tokens.',
]
const budget = (cap = 0, locked?: string): BudgetCaps => ({ limits: { dayMaxDollars: cap || undefined, sessionMaxTokens: 2_000_000 }, lines: budgetLines(cap), locked })

const noKey = (provider: string): ProviderKey => ({ provider, added: false, allProjects: false, projects: [] })
const keyed = (provider: string, over: Partial<ProviderKey> = {}): ProviderKey => ({ provider, added: true, addedAt: '2026-11-04T10:00:00Z', allProjects: false, projects: [{ id: 'prj_1', name: 'shop-api' }], ...over })

// Everything key.list can say, one state the section can be in.
export const keyFixtures = {
  none: { keys: [noKey('anthropic'), noKey('openai')], kept, budget: budget() },
  one: { keys: [keyed('anthropic'), noKey('openai')], kept, budget: budget(25) },
  every: { keys: [keyed('anthropic', { allProjects: true, projects: [] }), keyed('openai', { projects: [{ id: 'prj_1', name: 'shop-api' }, { id: 'prj_2', name: 'website' }] })], kept, budget: budget(25) },
  locked: { keys: [keyed('anthropic'), noKey('openai')], kept, budget: budget(10, 'budget.day_max_dollars is set at /Users/v/.omni/omni.conf:4, which wins: change it there') },
  broken: { keys: [noKey('anthropic'), noKey('openai')], kept, budget: budget(), problem: 'omni can’t read the keychain: secret-tool isn’t installed' },
} satisfies Record<string, KeyListResult>

export function fixtureKeys(state: string): SetupApi['keys'] {
  let list: KeyListResult = structuredClone((keyFixtures as Record<string, KeyListResult>)[state] ?? keyFixtures.none) as KeyListResult
  const named = (ids: string[]) => ids.map((id) => ({ id, name: projects.find((p) => p.id === id)?.name }))
  const put = (k: ProviderKey) => {
    list = { ...list, keys: (list.keys ?? []).map((x) => (x.provider === k.provider ? k : x)) }
    return k
  }
  return {
    list: async () => list,
    // The fixture keeps nothing of the key, as the daemon doesn't hand one back.
    add: async (input) => {
      if (!input.key.startsWith('sk-')) return { ok: false, problem: `that doesn’t look like ${input.provider === 'openai' ? 'an OpenAI' : 'an Anthropic'} API key, which starts with sk-` }
      const first = !(list.keys ?? []).some((k) => k.added)
      const key = put({ provider: input.provider, added: true, addedAt: new Date().toISOString(), allProjects: !!input.allProjects, projects: named(input.projects ?? []) })
      return { ok: true, result: { key, first, budget: list.budget } }
    },
    scope: async (p) => put({ ...((list.keys ?? []).find((k) => k.provider === p.provider) as ProviderKey), allProjects: !!p.allProjects, projects: p.allProjects ? [] : named(p.projects ?? []) }),
    remove: async (provider) => {
      put(noKey(provider))
      return list
    },
    setDayCap: async (dollars) => {
      if (list.budget.locked) throw new Error(list.budget.locked)
      list = { ...list, budget: budget(dollars) }
      return list.budget
    },
    projects: async () => projects,
  }
}

export function fixtureSetup(agentState = 'signed-in', modelState = 'chosen', mcpState = 'some', gatewayState = 'none', testState = '', keyState = 'none'): SetupApi {
  let bound = mcpState === 'none' ? [] : servers
  let agents = (agentFixtures[agentState] ?? []).map((a) => ({ ...a }))
  let list = modelFixtures[modelState] ?? models
  let host = 'mcp.linear.app'
  return {
    agents: async () => agents,
    link: async (name, linked) => {
      agents = agents.map((a) => (a.name === name ? { ...a, linked } : a))
    },
    models: async () => ({ ...list, agents: agentsListed(agents) }),
    refreshModels: async () => {
      list = { ...list, providers: (list.providers ?? []).map((p) => (p.reasonCode === 'not_refreshed' ? { ...p, reasonCode: 'no_credential', problem: `omni has no ${p.label} key: set it in ~/.omni/credentials.` } : p)) }
      return { ...list, agents: agentsListed(agents) }
    },
    setModel: async (model, backend) => {
      list = { ...list, default: model, backend, models: (list.models ?? []).map((m) => ({ ...m, default: m.model === model && m.backend === backend })) }
    },
    status: async () => (list.default ? ready : { ...ready, ready: false, model: { ready: false, reasonCode: 'no_model', problem: noModel }, providers: [] }),
    settings: async () => settingsFixture,
    gateways: fixtureGateways(gatewayState, testState),
    keys: fixtureKeys(keyState),
    projectConfig: fakeProjectConfig('native.model = "claude-sonnet-5"\nbudget.session_max_dollars = 5\n'),
    mcp: {
      list: async () => bound,
      begin: async (url) => {
        host = new URL(url).host
        return { signIn: 'si_1', server: url, issuer: `https://${host}`, authorizationHost: host, scopes: ['read'] }
      },
      open: async () => ({ authorizationHost: host, authorizeUrl: `https://${host}/authorize` }),
      progress: async () => ({ state: 'open' }),
      cancel: async () => {},
      signOut: async (url) => {
        bound = bound.filter((b) => b.url !== url)
      },
      browse: async () => {},
    },
  }
}
