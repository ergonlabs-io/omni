import { Children, isValidElement, type ReactElement, type ReactNode } from 'react'
import { renderToStaticMarkup } from 'react-dom/server'
import { afterAll, beforeAll, describe, expect, it, vi } from 'vitest'
import { firstRuns, roster } from '../../fixtures/app'
import { demoSchedules } from '../../fixtures/schedules'
import { connectionStates } from './Connection'
import { EXAMPLES } from './examples'
import { Examples, Home } from './Home'
import { NewSession, type NewSessionApi } from './NewSession'

const none = () => {}

// The elements under a node, depth first, for finding a button without a DOM.
const elements = (node: ReactNode): ReactElement<Record<string, unknown>>[] =>
  Children.toArray(node).flatMap((child) => {
    if (!isValidElement<Record<string, unknown>>(child)) return []
    return [child, ...elements(child.props.children as ReactNode)]
  })

const words = (html: string) => html.replace(/<[^>]+>/g, ' ').toLowerCase()

describe('the first screen', () => {
  it('says when the app goes to the network by itself', () => {
    const html = renderToStaticMarkup(<Home items={[]} onOpen={none} onNew={none} />)
    expect(html).toContain('doesn’t update itself')
    expect(html).toContain('only sends your messages to the AI model you choose')
    expect(html).not.toContain('checks GitHub')
  })

  it('says what omni does, in plain words', () => {
    const html = renderToStaticMarkup(<Home items={[]} onOpen={none} onNew={none} onExample={none} />)
    expect(html).toContain('spreadsheets, PDFs, Word documents and slides')
    expect(html).toContain('asks you before anything risky')
  })

  it('offers office tasks to start from', () => {
    const html = renderToStaticMarkup(<Home items={[]} onOpen={none} onNew={none} onExample={none} />)
    expect(EXAMPLES.length).toBeGreaterThanOrEqual(4)
    expect(EXAMPLES.length).toBeLessThanOrEqual(6)
    for (const e of EXAMPLES) expect(html).toContain(e.title)
    expect(html).toContain('change the words before anything starts')
  })

  // Read by someone who isn't a developer: none of omni's own terms. The setup steps
  // shown while something is missing carry the daemon's words, so this is the ready
  // screen, and the one before the daemon answers.
  it.each([
    ['when ready', firstRuns['first-run-model']],
    ['before omni answers', undefined],
  ])('uses no jargon %s', (_, status) => {
    const text = words(renderToStaticMarkup(<Home items={[]} onOpen={none} onNew={none} onExample={none} status={status} />))
    for (const jargon of ['taint', 'mcp', 'daemon']) expect(text).not.toContain(jargon)
  })

  it('shows no examples once there are sessions', () => {
    const html = renderToStaticMarkup(<Home items={roster} onOpen={none} onNew={none} onExample={none} />)
    for (const e of EXAMPLES) expect(html).not.toContain(e.title)
  })

  it('fills in an example and sends nothing', () => {
    const onExample = vi.fn()
    const buttons = elements(Examples({ onExample })).filter((el) => el.type === 'button')
    expect(buttons).toHaveLength(EXAMPLES.length)
    ;(buttons[1]!.props.onClick as () => void)()
    expect(onExample).toHaveBeenCalledTimes(1)
    expect(onExample).toHaveBeenCalledWith(EXAMPLES[1]!.prompt)
  })

  it('says in every example what not to touch', () => {
    for (const e of EXAMPLES) expect(e.prompt).toMatch(/Don’t|wait for my yes/)
  })
})

describe('New session from an example', () => {
  // The dialog notes what had focus as it opens. There's no page here.
  beforeAll(() => vi.stubGlobal('document', { activeElement: null }))
  afterAll(() => vi.unstubAllGlobals())
  const create = vi.fn(async () => {})
  const api: NewSessionApi = { projects: [], pickFolder: async () => undefined, resolve: async () => null, create }
  const prompt = (html: string) => /<textarea[^>]*>([^<]*)<\/textarea>/.exec(html)?.[1]

  it('opens with the example’s words, to change or send, and creates nothing', () => {
    const html = renderToStaticMarkup(<NewSession api={api} onClose={none} start={{ prompt: EXAMPLES[0]!.prompt }} preview />)
    expect(prompt(html)).toBe(EXAMPLES[0]!.prompt)
    expect(create).not.toHaveBeenCalled()
  })

  it('offers to connect a model when there is none to run on', () => {
    const status = { model: { ready: false } } as NewSessionApi['status']
    const html = renderToStaticMarkup(<NewSession api={{ ...api, status }} onClose={none} onConnect={() => {}} preview />)
    expect(html).toContain('Connect a model')
    expect(renderToStaticMarkup(<NewSession api={api} onClose={none} onConnect={() => {}} preview />)).not.toContain('Connect a model')
  })

  it('opens empty without one', () => {
    expect(prompt(renderToStaticMarkup(<NewSession api={api} onClose={none} preview />))).toBe('')
  })
})

describe('a schedule that turned off', () => {
  it('is listed under Needs you, and the page is not quiet', () => {
    const html = renderToStaticMarkup(<Home items={[]} onOpen={none} onNew={none} schedules={demoSchedules} onSchedules={none} />)
    expect(html).toContain('1 schedule needs you')
    expect(html).toContain('Needs you')
    expect(html).toContain('List the files added since yesterday')
    expect(html).toContain('Turn it on to approve it again')
    expect(html).not.toContain('All quiet')
  })

  it('counts sessions and schedules together', () => {
    const html = renderToStaticMarkup(<Home items={roster} onOpen={none} onNew={none} schedules={demoSchedules} onSchedules={none} />)
    expect(html).toMatch(/\d+ sessions? and 1 schedule need you/)
  })

  it('leaves a running or paused schedule out', () => {
    const on = demoSchedules.filter((s) => s.state !== 'held')
    const html = renderToStaticMarkup(<Home items={roster} onOpen={none} onNew={none} schedules={on} onSchedules={none} />)
    expect(html).not.toContain('schedule need')
    expect(html).not.toContain('Summarise last week')
  })
})

describe('the reconnecting screen', () => {
  it('claims nothing about sessions that it cannot know', () => {
    const body = connectionStates.find((c) => c.id === 'reconnecting')?.body ?? ''
    expect(body).not.toMatch(/keep running|nothing here has been lost/)
    expect(body).toContain('stopped')
  })
})
