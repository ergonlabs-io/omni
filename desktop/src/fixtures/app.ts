// The shape of a real workspace, for the fixture app. The full list of scenarios is what
// the gallery walks through, but nobody has seventeen sessions called the same thing.
import type { Project, StatusResult } from '@ergonlabs/omni-client'
import { scenarios } from '.'

const SHOWN = ['approval', 'failed', 'everyday', 'streaming', 'helper', 'window', 'long', 'tool-output', 'plan', 'long-title', 'terminal', 'wrapped', 'stopped-turn', 'unnamed', 'ended', 'interrupted', 'no-model']

export const roster = SHOWN.flatMap((id) => scenarios.filter((s) => s.id === id))

export const projects: Project[] = [
  { id: 'prj_1', name: 'shop-api', aliases: null, createdAtMs: 0, folders: null, defaults: { bridge: false, nudge: false, model: 'claude-sonnet-5' }, settings: 'native.model = "claude-sonnet-5"\n', settingsRev: 1 },
  { id: 'prj_2', name: 'website', aliases: null, createdAtMs: 0, folders: null, defaults: { bridge: false, nudge: false }, settings: '', settingsRev: 0 },
]

const sandbox = { state: 'available' }
const family = (name: string, state: string) => ({ name, kind: 'family', active: false, state })
const noKeys = [family('anthropic', 'no_credential'), family('openai', 'no_credential')]

// What daemon.status says on a first run, by the name in the address.
export const firstRuns: Record<string, StatusResult | undefined> = {
  'first-run-today': undefined,
  'first-run': {
    ready: false,
    model: { ready: false, reasonCode: 'no_model', problem: 'no default model: set native.model in omni.conf, or name one when you create a session' },
    providers: noKeys,
    sandbox,
    browser: null,
  },
  'first-run-held': {
    ready: false,
    model: {
      default: 'claude-sonnet-5',
      ready: false,
      reasonCode: 'credentials_held',
      problem: 'native sessions can’t call the anthropic API: omni keeps real provider credentials from native sessions until their sandbox has had an independent review. Set native.backend in omni.conf to a [backends] entry at a loopback address, such as http://127.0.0.1:11434, with no api_key_env',
    },
    providers: noKeys,
    sandbox,
    browser: null,
  },
  'first-run-key': {
    ready: false,
    model: {
      default: 'local-model',
      ready: false,
      reasonCode: 'no_credential',
      problem: 'backend local needs $LOCAL_KEY, which is set neither in the environment nor in ~/.omni/credentials',
    },
    providers: [...noKeys, { name: 'local', kind: 'backend', active: true, state: 'no_credential' }],
    sandbox,
    browser: null,
  },
  'first-run-sandbox': {
    ready: false,
    model: { default: 'local-model', ready: true },
    providers: [...noKeys, { name: 'local', kind: 'backend', active: true, state: 'ready' }],
    sandbox: { state: 'unavailable', detail: 'bubblewrap isn’t installed. Install it with your package manager, and omni will find it.' },
    browser: null,
  },
  'first-run-model': {
    ready: true,
    model: { default: 'local-model', ready: true },
    providers: [...noKeys, { name: 'local', kind: 'backend', active: true, state: 'ready' }],
    sandbox,
    browser: null,
  },
}
