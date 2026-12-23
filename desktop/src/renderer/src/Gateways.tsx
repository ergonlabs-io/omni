import { useCallback, useEffect, useRef, useState, type FormEvent } from 'react'
import { withSight } from './models'
import type { Gateway, GatewayListResult, GatewayRefreshResult, GatewaySaveParams, GatewayTestResult, ModelPrice } from '@ergonlabs/omni-client'
import { Icon } from './Icon'
import { message, typeset } from './McpSignIn'
import { Bad, Segments, useOnReturn } from './ui'

// Everything here that decides anything is the daemon's: whether a URL will do, why a
// test failed, where prompts go and what the hold means all come back as words, shown
// as they are. A key is forwarded to gateway.setKey and dropped.
export type GatewayApi = {
  list: () => Promise<GatewayListResult>
  save: (p: GatewaySaveParams) => Promise<Gateway>
  setKey: (name: string, key: string) => Promise<void>
  test: (name: string, model?: string) => Promise<GatewayTestResult>
  // refresh lists a gateway's models with no model call, and the daemon keeps them.
  refresh: (name: string) => Promise<GatewayRefreshResult>
  remove: (name: string) => Promise<void>
  select: (name: string, model?: string) => Promise<void>
}

const STYLES = [
  { value: 'anthropic', label: 'Anthropic Messages' },
  { value: 'openai', label: 'OpenAI Responses' },
]

const CREDENTIALS = [
  { value: 'key', label: 'Key' },
  { value: 'helper', label: 'Helper program' },
  { value: 'none', label: 'No key' },
]

const AUTH = [
  { value: 'x-api-key', label: 'x-api-key' },
  { value: 'bearer', label: 'Authorization: Bearer' },
]

const STYLE_NAME: Record<string, string> = { anthropic: 'Anthropic Messages', openai: 'OpenAI Responses' }

// "ready" from the daemon means it has what a call needs, not that one has worked, so
// stateName says "Ready" only after a test here.
const STATE_NAME: Record<string, string> = {
  held: 'Waiting for real keys',
  no_credential: 'Needs a key',
  unusable: 'Can’t be used',
}

// What the last test or list said about the key, if it said no. Ready can't stand
// beside that: the card would be green over the very words that say it isn't.
const KEY_STATE: Record<string, string> = { bad_key: 'Key refused', billing: 'Out of credit' }

export function keyTrouble(tested?: Tested): string | undefined {
  const code = tested?.result?.ran ? tested.result.reasonCode : tested?.refreshed?.ran ? tested.refreshed.reasonCode : undefined
  return code && KEY_STATE[code] ? code : undefined
}

export function stateName(g: Gateway, tested?: Tested): string {
  if (g.state !== 'ready') return STATE_NAME[g.state] ?? g.state
  const trouble = keyTrouble(tested)
  if (trouble) return KEY_STATE[trouble] as string
  const r = tested?.result
  if (r?.ok) return 'Ready'
  if (r?.ran) return 'Test failed'
  // The one in use is tagged so, and calling it untested after every restart would only worry.
  return g.selected ? '' : 'Not tested'
}

// A test's or a refresh's answer stays with its card until its key or settings change.
export type Tested = { result?: GatewayTestResult; refreshed?: GatewayRefreshResult; problem?: string }

// embedded is the gateways part of the API providers section, under its own heading.
export function Gateways({ api, embedded, onList, replaceKeyOf }: { api: GatewayApi; embedded?: boolean; onList?: (list: GatewayListResult) => void; replaceKeyOf?: string }) {
  const [list, setList] = useState<GatewayListResult>()
  const [problem, setProblem] = useState<string>()
  const [form, setForm] = useState<Gateway | 'new'>()
  const [tests, setTests] = useState<Record<string, Tested>>({})
  const [testing, setTesting] = useState<{ name: string; refreshing?: boolean }>()

  const reload = useCallback(
    () =>
      api.list().then(
        (next) => {
          setList(next)
          setProblem(undefined)
          onList?.(next)
        },
        (e: unknown) => setProblem(message(e)),
      ),
    [api, onList],
  )
  useEffect(() => void reload(), [reload])
  useOnReturn(reload)

  const test = async (name: string, model?: string) => {
    setTesting({ name })
    try {
      const result = await api.test(name, model)
      setTests((t) => ({ ...t, [name]: { result } }))
    } catch (e) {
      setTests((t) => ({ ...t, [name]: { problem: message(e) } }))
    }
    setTesting(undefined)
    await reload()
  }

  const refresh = async (name: string) => {
    setTesting({ name, refreshing: true })
    try {
      const refreshed = await api.refresh(name)
      setTests((t) => ({ ...t, [name]: { refreshed } }))
    } catch (e) {
      setTests((t) => ({ ...t, [name]: { problem: message(e) } }))
    }
    setTesting(undefined)
    await reload()
  }

  if (!list) return <>{problem ? <Bad>{typeset(problem)}</Bad> : <p className="set-note">Checking…</p>}</>
  const gateways = list.gateways ?? []

  return (
    <>
      {embedded ? (
        <p className="set-note gw-intro">Send omni’s own sessions to your company’s AI service, and use its models. Its key is kept safely on this Mac.</p>
      ) : (
        <header className="set-head">
          <h3>Company or custom services</h3>
          <p>Send omni’s own sessions to your company’s AI service, and use its models.</p>
        </header>
      )}
      <WhereTo text={list.destination?.text} remote={list.destination?.kind === 'gateway' || list.destination?.kind === 'backend'} />
      {list.hold && (
        <p className="set-problem gw-hold">
          {typeset(list.hold)}
        </p>
      )}
      {problem && <Bad>{typeset(problem)}</Bad>}
      {list.problem && <Bad>{typeset(list.problem)}</Bad>}

      {gateways.length === 0 && !form && !list.problem && (
        <div className="gw-empty">
          <Icon name="globe" size={20} />
          <p>Nothing added yet. Sessions use each model maker’s own service.</p>
          <button className="btn primary" onClick={() => setForm('new')}>
            Add a service
          </button>
        </div>
      )}

      {gateways.length > 0 && (
        <div className="agent-cards">
          {gateways.map((g) =>
            form !== 'new' && form?.name === g.name ? (
              <GatewayForm
                key={g.name}
                api={api}
                editing={g}
                onCancel={() => setForm(undefined)}
                onDone={async (name) => {
                  setForm(undefined)
                  await reload()
                  await test(name)
                }}
              />
            ) : (
              <GatewayCard
                key={g.name}
                api={api}
                gateway={g}
                locked={list.locked ?? undefined}
                tested={tests[g.name]}
                replaceKey={g.name === replaceKeyOf}
                testing={testing?.name === g.name ? (testing.refreshing ? 'refreshing' : 'testing') : undefined}
                onTest={(model) => void test(g.name, model)}
                onRefresh={() => void refresh(g.name)}
                onEdit={() => setForm(g)}
                onChange={reload}
                onChanged={() => setTests((t) => ({ ...t, [g.name]: {} }))}
              />
            ),
          )}
        </div>
      )}

      {form === 'new' && (
        <GatewayForm
          api={api}
          onCancel={() => setForm(undefined)}
          onDone={async (name) => {
            setForm(undefined)
            await reload()
            await test(name)
          }}
        />
      )}
      {gateways.length > 0 && !form && (
        <button className="btn gw-add" onClick={() => setForm('new')}>
          <Icon name="plus" size={14} /> Add a service
        </button>
      )}

      <ul className="set-rules gw-notes">
        {(list.notes ?? []).map((note) => (
          <li key={note}>{typeset(note)}</li>
        ))}
      </ul>
    </>
  )
}

// QuickConnect offers OpenRouter until it's the one in use, and says so when a person has
// just set it up here. It sits at the top of the page, where a first run is looking, and
// reads the list Gateways below it read, so that what a person does down there is seen up here.
export function QuickConnect({ api, list, onChanged, onStart }: { api: GatewayApi; list?: GatewayListResult; onChanged: () => void; onStart?: () => void }) {
  const [done, setDone] = useState<string>() // the model just chosen
  const gateways = list?.gateways ?? []
  const inUse = gateways.some((g) => g.host === OPENROUTER.host && g.keySaved && g.selected)
  // The list is read again after the choice. Once it has shown OpenRouter in use, a later
  // "Stop using" below takes the done step away too.
  const seen = useRef(false)
  useEffect(() => {
    if (inUse) seen.current = true
    else if (seen.current) {
      seen.current = false
      setDone(undefined)
    }
  }, [inUse])
  if (done) return <Connected model={done} onStart={onStart} />
  if (!list || list.problem || inUse) return null
  return <ConnectOpenRouter api={api} existing={gateways.find((g) => g.name === OPENROUTER.name)} locked={list.locked ?? undefined} onChanged={onChanged} onDone={setDone} />
}

export function Connected({ model, onStart }: { model: string; onStart?: () => void }) {
  return (
    <section className="agent-card gw-card gw-quick" aria-label="Connected">
      <p className="gw-ok" role="status">
        <Icon name="check" size={14} /> A test call worked.
      </p>
      <strong>You’re set</strong>
      <p className="agent-note">
        New sessions use <span className="gw-id">{model}</span>. You can change it later under Default model in AI models.
      </p>
      {onStart && (
        <div className="gw-line">
          <button className="btn primary" type="button" autoFocus onClick={onStart}>
            Start your first session
          </button>
        </div>
      )}
    </section>
  )
}

// OPENROUTER is the one gateway set up from a key alone: a person with no company
// gateway and no provider account needs nothing else to start. It names no model:
// which one to use is the person's to pick from OpenRouter's own list.
const OPENROUTER = { name: 'openrouter', host: 'openrouter.ai', url: 'https://openrouter.ai/api', keys: 'https://openrouter.ai/keys' }

// RECOMMENDED are cheap models that can use tools, shown above the whole list where
// OpenRouter lists them. None is chosen for the person.
const RECOMMENDED = ['deepseek/deepseek-v4.1-flash', 'qwen/qwen4-35b-a3b']

// saveOpenRouterKey saves the gateway and its key and asks for the list of models, which
// calls none of them. It returns what to tell the person if there's no list to choose from.
export async function saveOpenRouterKey(api: GatewayApi, key: string, existing?: Gateway): Promise<string | undefined> {
  const base = existing ? saved(existing) : { name: OPENROUTER.name, url: OPENROUTER.url, apiStyle: 'anthropic', authScheme: 'bearer' }
  await api.save({ ...base, credential: 'key', replace: !!existing })
  await api.setKey(OPENROUTER.name, key)
  const result = await api.refresh(OPENROUTER.name)
  if (result.listed && result.models?.length) return undefined
  return result.problem ?? 'OpenRouter listed no models. Try again in a moment.'
}

// chooseOpenRouterModel tries one call to the model the person picked, and only then makes it
// what new sessions use.
export async function chooseOpenRouterModel(api: GatewayApi, model: string): Promise<string | undefined> {
  const result = await api.test(OPENROUTER.name, model)
  if (!result.ok) return result.problem ?? 'The test call didn’t work.'
  await api.select(OPENROUTER.name, model)
  return undefined
}

// The sentence above the button is what the person agrees to by pressing it.
function ConnectOpenRouter({ api, existing, locked, onChanged, onDone }: { api: GatewayApi; existing?: Gateway; locked?: string; onChanged: () => void; onDone: (model: string) => void }) {
  const [key, setKey] = useState('')
  const [rekey, setRekey] = useState(false)
  const [search, setSearch] = useState('')
  const [model, setModel] = useState('')
  const [busy, setBusy] = useState<string>()
  const [problem, setProblem] = useState<string>()

  // A gateway of this name that goes somewhere else is the person's own, and is left be.
  if (existing && (existing.host !== OPENROUTER.host || !existing.editable)) return null

  const listed = existing?.keySaved ? (existing.listed ?? []) : []
  const choosing = listed.length > 0 && !rekey
  // A key that's saved but whose model list didn't come is shown as saved, not asked for again.
  const keyKept = !!existing?.keySaved && listed.length === 0 && !rekey
  const found = listed.filter((m) => m.toLowerCase().includes(search.trim().toLowerCase())).sort()
  const searching = !!search.trim()
  const picks = searching ? [] : RECOMMENDED.filter((m) => listed.includes(m))
  const rest = found.filter((m) => !picks.includes(m))
  // What a search has hidden can't be what the button uses.
  const chosen = found.includes(model) ? model : ''

  const run = async (label: string, work: () => Promise<string | undefined>) => {
    setBusy(label)
    setProblem(undefined)
    try {
      const stopped = await work()
      setProblem(stopped)
      if (!stopped) setRekey(false)
    } catch (e) {
      setProblem(message(e))
    }
    setBusy(undefined)
    onChanged()
  }

  const submit = (e: FormEvent) => {
    e.preventDefault()
    if (choosing)
      return void run('Testing…', async () => {
        const stopped = await chooseOpenRouterModel(api, chosen)
        if (!stopped) onDone(chosen)
        return stopped
      })
    const sent = key.trim()
    setKey('')
    void run('Getting models…', () => saveOpenRouterKey(api, sent, existing))
  }

  return (
    <form className="agent-card gw-card gw-quick" aria-label="Connect OpenRouter" onSubmit={submit}>
      <strong>Connect OpenRouter</strong>
      <p className="agent-note">
        One key for many AI models, paid as you go. Get a key at{' '}
        <a
          className="link"
          href={OPENROUTER.keys}
          onClick={(e) => {
            e.preventDefault()
            void window.omni?.openExternal(OPENROUTER.keys)
          }}
        >
          openrouter.ai/keys
        </a>
        . The key is kept safely on this Mac. Your prompts, and what omni reads for them, are sent to openrouter.ai and on to the model’s maker.
      </p>
      {choosing ? (
        <>
          <p className="agent-note">Your key is saved. Choose the model new sessions use. You can change it later under Default model in AI models.</p>
          <div className="gw-line gw-typed">
            <input type="search" aria-label="Search models" placeholder={`Search ${listed.length} models`} value={search} spellCheck={false} onChange={(e) => setSearch(e.target.value)} />
          </div>
          {picks.length > 0 && (
            <fieldset className="gw-models">
              <legend>Recommended: cheap, and able to work with your files</legend>
              {picks.map((m) => (
                <ModelRow key={m} model={m} price={existing?.prices?.[m]} sees={existing?.imageModels?.includes(m)} chosen={chosen === m} onChoose={setModel} />
              ))}
            </fieldset>
          )}
          {/* A new search starts at the top of what it found. */}
          <fieldset key={search.trim()} className="gw-models gw-all">
            <legend className={picks.length > 0 ? undefined : 'gw-unseen'}>All other models</legend>
            {rest.map((m) => (
              <ModelRow key={m} model={m} price={existing?.prices?.[m]} sees={existing?.imageModels?.includes(m)} chosen={chosen === m} onChoose={setModel} />
            ))}
            {found.length === 0 && <p className="agent-note">No models match “{search.trim()}”.</p>}
          </fieldset>
          {!!existing?.imageModels?.length && <p className="gw-hint">A model that sees pictures can look at your photos and screenshots. The others only learn a picture’s size, date and camera.</p>}
          {Object.keys(existing?.prices ?? {}).length > 0 && <p className="gw-hint">Prices are OpenRouter’s, in US dollars per million tokens (pieces of words): in is what omni reads, out is what it writes.</p>}
          <div className="gw-line">
            <button className="btn primary" type="submit" disabled={!!busy || !chosen || !!locked}>
              {busy ?? 'Use this model'}
            </button>
            <button className="link" type="button" disabled={!!busy} onClick={() => setRekey(true)}>
              Use a different key
            </button>
          </div>
        </>
      ) : keyKept ? (
        <>
          <p className="agent-note">Your key is saved on this Mac. The list of models didn’t come yet.</p>
          <div className="gw-line">
            <button className="btn primary" type="button" disabled={!!busy || !!locked} onClick={() => void run('Getting models…', async () => {
              const result = await api.refresh(OPENROUTER.name)
              return result.listed && result.models?.length ? undefined : (result.problem ?? 'OpenRouter listed no models. Try again in a moment.')
            })}>
              {busy ?? 'Get the models'}
            </button>
            <button className="link" type="button" disabled={!!busy} onClick={() => setRekey(true)}>
              Use a different key
            </button>
          </div>
        </>
      ) : (
        <div className="gw-line gw-typed">
          <input type="password" aria-label="OpenRouter key" placeholder="Paste your OpenRouter key" value={key} autoComplete="off" spellCheck={false} onChange={(e) => setKey(e.target.value)} />
          <button className="btn primary" type="submit" disabled={!!busy || !key.trim() || !!locked}>
            {busy ?? 'Continue'}
          </button>
        </div>
      )}
      {locked && <p className="agent-note">{typeset(locked)}</p>}
      {problem && <Bad>{typeset(problem)}</Bad>}
    </form>
  )
}

function ModelRow({ model, price, sees, chosen, onChoose }: { model: string; price?: ModelPrice; sees?: boolean | undefined; chosen: boolean; onChoose: (model: string) => void }) {
  return (
    <label className="gw-model">
      <input type="radio" name="openrouter-model" value={model} checked={chosen} onChange={() => onChoose(model)} />
      <span className="gw-id">{model}</span>
      {sees && <span className="gw-sees">sees pictures</span>}
      {price && <span className="gw-price">{priceWords(price)}</span>}
    </label>
  )
}

export function priceWords({ input, output }: ModelPrice): string {
  if (input === 0 && output === 0) return 'free'
  // Two figures are enough to compare by, and a cheap one stays more than $0.00.
  const money = (n: number) => `$${n >= 1 ? n.toFixed(2) : Number(n.toPrecision(2))}`
  return `${money(input)} in · ${money(output)} out`
}

// WhereTo is the first thing on the page, because it's the thing that matters.
function WhereTo({ text, remote }: { text?: string; remote: boolean }) {
  return (
    <section className={remote ? 'gw-where remote' : 'gw-where'} aria-label="Where prompts go">
      <Icon name="globe" size={16} />
      <div>
        <strong>Where prompts go now</strong>
        <p>{text ? typeset(text) : 'Nowhere yet: no model is set up.'}</p>
      </div>
    </section>
  )
}

type CardProps = {
  api: GatewayApi
  gateway: Gateway
  locked?: string
  tested?: Tested
  replaceKey?: boolean // a session's refused key sent the person here to replace it
  testing?: 'testing' | 'refreshing'
  onTest: (model?: string) => void
  onRefresh: () => void
  onEdit: () => void
  onChange: () => Promise<void>
  onChanged: () => void // what a test said no longer holds
}

function GatewayCard({ api, gateway: g, locked, tested, replaceKey, testing, onTest, onRefresh, onEdit, onChange, onChanged }: CardProps) {
  const models = [...new Set([...(g.model ? [g.model] : []), ...(g.models ?? []), ...(g.listed ?? [])])]
  const [model, setModel] = useState<string>()
  const [typed, setTyped] = useState('')
  const [typing, setTyping] = useState(false)
  const [key, setKey] = useState('')
  const [keying, setKeying] = useState(!!replaceKey)
  const [asking, setAsking] = useState(false)
  const [removing, setRemoving] = useState(false)
  const [busy, setBusy] = useState(false)
  const [problem, setProblem] = useState<string>()
  const chosen = model ?? models[0]
  const needsKey = g.credential === 'key' && !g.keySaved
  // The daemon left this one out, so all there is to do is take it away.
  const ignored = g.state === 'unusable' && !g.url

  const act = async (work: () => Promise<unknown>) => {
    setBusy(true)
    setProblem(undefined)
    try {
      await work()
    } catch (e) {
      setProblem(message(e))
    }
    setBusy(false)
    await onChange()
  }

  const saveKey = (e: FormEvent) => {
    e.preventDefault()
    const sent = key
    setKey('')
    void act(async () => {
      await api.setKey(g.name, sent)
      setKeying(false)
      onChanged()
    })
  }

  const addModel = (e: FormEvent) => {
    e.preventDefault()
    const name = typed.trim()
    if (!name) return
    void act(async () => {
      await api.save({ ...saved(g), models: [...new Set([...(g.models ?? []), name])], replace: true })
      setTyped('')
      setTyping(false)
      onChanged()
      setModel(name)
    })
  }

  const facts = [g.host, STYLE_NAME[g.apiStyle] ?? g.apiStyle, g.credential === 'helper' ? 'key helper' : g.credential === 'none' ? 'no key' : g.credential === 'env' ? 'key from omni.conf' : g.keySaved ? 'key saved' : undefined].filter(Boolean)

  return (
    <section className="agent-card gw-card" aria-label={g.name}>
      <div className="agent-top">
        <span className={g.state === 'ready' && !keyTrouble(tested) && (tested?.result?.ok || (g.selected && !tested?.result?.ran)) ? 'agent-dot on' : g.state === 'held' || needsKey ? 'agent-dot wait' : keyTrouble(tested) ? 'agent-dot bad' : 'agent-dot'} />
        <div className="agent-name">
          <strong>
            {g.name}
            {g.selected && <span className="gw-tag">In use</span>}
          </strong>
          <span>{facts.join(' · ')}</span>
        </div>
        <span className="gw-state">{stateName(g, tested)}</span>
      </div>

      {ignored && g.detail && <p className="set-problem gw-result">{typeset(g.detail)}</p>}

      {!ignored && (needsKey || keying) && (
        <form className="gw-line gw-typed" onSubmit={saveKey}>
          <input type="password" aria-label={`Key for ${g.name}`} placeholder={`Key, only ever sent to ${g.host}`} value={key} autoComplete="off" spellCheck={false} autoFocus={keying} onChange={(e) => setKey(e.target.value)} />
          <button className="btn small primary" type="submit" disabled={busy || !key}>
            Save key
          </button>
        </form>
      )}

      {models.length > 0 && (
        <div className="gw-line">
          <label htmlFor={`gw-model-${g.name}`}>Model</label>
          <span className="select gw-select">
            <select id={`gw-model-${g.name}`} value={chosen} onChange={(e) => setModel(e.target.value)}>
              {models.map((m) => (
                <option key={m} value={m}>
                  {withSight(m, g.imageModels?.includes(m))}
                </option>
              ))}
            </select>
            <Icon name="chevronDown" size={12} />
          </span>
        </div>
      )}
      {g.editable && models.length > 0 && !typing && (
        <button className="link gw-more" onClick={() => setTyping(true)}>
          Add another model by name
        </button>
      )}
      {g.editable && !ignored && (models.length === 0 || typing) && (
        <form className="gw-line gw-typed" onSubmit={addModel}>
          <input aria-label={`Add a model to ${g.name}`} placeholder="Add a model by name" value={typed} spellCheck={false} autoFocus={typing} onChange={(e) => setTyped(e.target.value)} />
          <button className="btn small" type="submit" disabled={busy || !typed.trim()}>
            Add
          </button>
        </form>
      )}

      {testing === 'testing' && <p className="agent-note">Testing, with one small call…</p>}
      {testing === 'refreshing' && <p className="agent-note">Asking for its models, with no model call…</p>}
      {!testing && <TestLine tested={tested} />}
      {problem && <Bad>{typeset(problem)}</Bad>}

      {asking ? (
        <div className="gw-ask" role="group" aria-label={`Use ${g.name}`}>
          <p>{typeset(g.destination?.text ?? '')}</p>
          <div className="agent-foot">
            <button
              className="btn primary"
              disabled={busy}
              onClick={() =>
                void act(async () => {
                  await api.select(g.name, chosen)
                  setAsking(false)
                })
              }
            >
              Send prompts here
            </button>
            <button className="btn ghost" onClick={() => setAsking(false)}>
              Cancel
            </button>
          </div>
        </div>
      ) : removing ? (
        <div className="gw-ask" role="group" aria-label={`Remove ${g.name}`}>
          <p>Remove {g.name} and its key? Open sessions on it send nothing more: their next message is refused.{g.selected ? ' New sessions go back to having no default model.' : ''}</p>
          <div className="agent-foot">
            <button className="btn danger" disabled={busy} onClick={() => void act(() => api.remove(g.name))}>
              Remove
            </button>
            <button className="btn ghost" onClick={() => setRemoving(false)}>
              Keep it
            </button>
          </div>
        </div>
      ) : (
        <div className="agent-foot">
          {!ignored &&
            (g.selected ? (
              <button className="btn" disabled={busy || !!locked} onClick={() => void act(() => api.select(''))}>
                Stop using
              </button>
            ) : (
              <button className="btn primary" disabled={busy || !!locked || !chosen} title={!chosen ? 'Refresh its models, or add one by name' : undefined} onClick={() => setAsking(true)}>
                Use for new sessions
              </button>
            ))}
          {!ignored && (
            <button className="btn" disabled={busy || !!testing} onClick={() => onTest(chosen)}>
              Test
            </button>
          )}
          {!ignored && (
            <button className="btn" disabled={busy || !!testing} title="Ask it for its models, with no model call" onClick={onRefresh}>
              Refresh models
            </button>
          )}
          {g.editable && (
            <span className="gw-right">
              {g.credential === 'key' && g.keySaved && !keying && (
                <button className="btn ghost" disabled={busy} onClick={() => setKeying(true)}>
                  Replace key
                </button>
              )}
              {!ignored && (
                <button className="btn ghost" onClick={onEdit}>
                  Edit
                </button>
              )}
              <button className="btn ghost" onClick={() => setRemoving(true)}>
                Remove
              </button>
            </span>
          )}
        </div>
      )}
      {!g.editable && <p className="agent-note">Declared in omni.conf, so it’s changed there.</p>}
      {locked && !g.selected && <p className="agent-note">{typeset(locked)}</p>}
    </section>
  )
}

function TestLine({ tested }: { tested?: Tested }) {
  if (!tested) return null
  if (tested.problem) return <Bad>{typeset(tested.problem)}</Bad>
  const f = tested.refreshed
  if (f?.listed)
    return (
      <p className="gw-ok" role="status">
        <Icon name="check" size={14} /> It lists {f.models?.length ?? 0} model{f.models?.length === 1 ? '' : 's'}.
      </p>
    )
  // No list isn't a failure, and nothing sent under the hold isn't the gateway's.
  if (f && (!f.ran || f.reasonCode === 'no_list')) return <p className="set-problem gw-result">{typeset(f.problem ?? '')}</p>
  if (f) return <Bad>{typeset(f.problem ?? '')}</Bad>
  const r = tested.result
  if (!r) return null
  if (r.ok) {
    const listed = r.listed ? ` It lists ${r.models?.length ?? 0} model${r.models?.length === 1 ? '' : 's'}.` : ''
    return (
      <p className="gw-ok" role="status">
        <Icon name="check" size={14} /> It works: {r.model} answered.{listed}
      </p>
    )
  }
  // Nothing was sent, so this isn't a failure of the gateway.
  if (!r.ran) return <p className="set-problem gw-result">{typeset(r.problem ?? '')}</p>
  return <Bad>{typeset(r.problem ?? '')}</Bad>
}

// saved is what a card already has, for a change that isn't about any of it.
function saved(g: Gateway): GatewaySaveParams {
  return { name: g.name, url: g.url, apiStyle: g.apiStyle, authScheme: g.authScheme, headers: g.headers, model: g.model, models: g.models }
}

const linesOf = (text: string) =>
  text
    .split('\n')
    .map((l) => l.trim())
    .filter(Boolean)

function GatewayForm({ api, editing, onCancel, onDone }: { api: GatewayApi; editing?: Gateway; onCancel: () => void; onDone: (name: string) => Promise<void> }) {
  const [name, setName] = useState(editing?.name ?? '')
  const [url, setUrl] = useState(editing?.url ?? '')
  const [style, setStyle] = useState(editing?.apiStyle ?? 'anthropic')
  const [credential, setCredential] = useState(editing?.credential ?? 'key')
  const [auth, setAuth] = useState(editing?.authScheme || 'x-api-key')
  const [helper, setHelper] = useState(editing?.helper ?? '')
  const [helperArgs, setHelperArgs] = useState((editing?.helperArgs ?? []).join('\n'))
  const [models, setModels] = useState((editing?.models ?? []).join('\n'))
  const [headers, setHeaders] = useState((editing?.headers ?? []).join('\n'))
  const [key, setKey] = useState('')
  const [busy, setBusy] = useState(false)
  const [problem, setProblem] = useState<string>()
  // Saved, and then its key was refused: trying again changes what's there.
  const [added, setAdded] = useState(false)

  const submit = async (e: FormEvent) => {
    e.preventDefault()
    setBusy(true)
    setProblem(undefined)
    try {
      const params: GatewaySaveParams = {
        name: name.trim(),
        url,
        apiStyle: style,
        authScheme: style === 'anthropic' && credential !== 'none' ? auth : undefined,
        credential,
        helper: credential === 'helper' ? [helper.trim(), ...linesOf(helperArgs)] : undefined,
        headers: linesOf(headers),
        model: editing?.model,
        models: linesOf(models),
        replace: !!editing || added,
      }
      const got = await api.save(params)
      setAdded(true)
      if (credential === 'key' && key) await api.setKey(got.name, key)
      setKey('')
      await onDone(got.name)
    } catch (err) {
      setProblem(message(err))
      setBusy(false)
    }
  }

  return (
    <form className="agent-card gw-form" onSubmit={(e) => void submit(e)} aria-label={editing ? `Change ${editing.name}` : 'Add a service'}>
      <h4>{editing ? `Change ${editing.name}` : 'Add a service'}</h4>
      <div className="sheet-row">
        <label>
          Name
          <input value={name} disabled={!!editing || added} placeholder="acme" spellCheck={false} autoFocus={!editing} required onChange={(e) => setName(e.target.value)} />
        </label>
        <label>
          Address
          <input value={url} placeholder="https://example.com" spellCheck={false} required onChange={(e) => setUrl(e.target.value)} />
          <span className="gw-hint">The address before /v1.</span>
        </label>
      </div>

      <div className="gw-field">
        <span>Kind of service</span>
        <Segments label="Kind of service" value={style} options={STYLES} onChange={setStyle} />
        {style === 'openai' && <span className="gw-hint">omni calls /v1/responses. A service with only /v1/chat/completions won’t work.</span>}
      </div>

      <div className="gw-field">
        <span>How it gets a key</span>
        <Segments label="How it gets a key" value={credential === 'env' ? 'key' : credential} options={CREDENTIALS} onChange={setCredential} />
        {credential === 'key' && (
          <>
            <input type="password" aria-label="Key" value={key} autoComplete="off" spellCheck={false} placeholder={editing?.keySaved ? 'Saved. Leave empty to keep it' : undefined} onChange={(e) => setKey(e.target.value)} />
            <span className="gw-hint">{editing?.keySaved ? 'It stays unless the address moves to another server.' : 'Kept safely on this Mac and can’t be shown again.'}</span>
          </>
        )}
        {credential === 'none' && <span className="gw-hint">Only for a server on this machine.</span>}
      </div>

      {credential === 'helper' && (
        <div className="sheet-row">
          <label>
            Program
            <input value={helper} placeholder="/path/to/your-key-program" spellCheck={false} required onChange={(e) => setHelper(e.target.value)} />
            <span className="gw-hint">It prints a short-lived key. It runs as you, outside the sandbox.</span>
          </label>
          <label>
            Arguments, one per line
            <textarea rows={2} value={helperArgs} spellCheck={false} onChange={(e) => setHelperArgs(e.target.value)} />
          </label>
        </div>
      )}

      {style === 'anthropic' && credential !== 'none' && (
        <div className="gw-field">
          <span>How the service wants the key</span>
          <Segments label="How the service wants the key" value={auth} options={AUTH} onChange={setAuth} />
        </div>
      )}

      <div className="sheet-row">
        <label>
          Models to offer, one per line
          <textarea rows={3} value={models} spellCheck={false} placeholder="claude-sonnet-5" onChange={(e) => setModels(e.target.value)} />
          <span className="gw-hint">Only if the service can’t list its own.</span>
        </label>
        <label>
          Extra lines to send with each request, one per line
          <textarea rows={3} value={headers} spellCheck={false} placeholder="X-Tenant: acme" onChange={(e) => setHeaders(e.target.value)} />
          <span className="gw-hint">Never a key or password: these are saved as plain text.</span>
        </label>
      </div>

      {problem && <Bad>{typeset(problem)}</Bad>}
      <div className="sheet-foot">
        <button className="btn ghost" type="button" onClick={onCancel}>
          Cancel
        </button>
        <button className="btn primary" type="submit" disabled={busy}>
          Save and test
        </button>
      </div>
    </form>
  )
}
