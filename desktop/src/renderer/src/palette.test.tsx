// The palette's own effects, which drawing it to static markup never runs. There is
// no DOM library here, so this is the little of one react-dom asks for to mount.
import type { SearchHit, SearchSessionsResult } from '@ergonlabs/omni-client'
import { act, createElement } from 'react'
import { afterAll, afterEach, beforeAll, beforeEach, describe, expect, it, vi } from 'vitest'
import { roster } from '../../fixtures/app'

class Node {
  childNodes: Node[] = []
  parentNode: Node | null = null
  style: Record<string, unknown> & { setProperty: () => void } = { setProperty: () => {} }
  namespaceURI = 'http://www.w3.org/1999/xhtml'
  private own = ''
  nodeName: string
  constructor(
    public nodeType: number,
    name: string,
    public ownerDocument: unknown,
  ) {
    this.nodeName = name.toUpperCase()
  }
  get tagName() {
    return this.nodeName
  }
  get textContent(): string {
    return this.own + this.childNodes.map((n) => n.textContent).join('')
  }
  set textContent(text: string) {
    this.own = text
    this.childNodes = []
  }
  set nodeValue(text: string) {
    this.own = text
  }
  get firstChild(): Node | null {
    return this.childNodes[0] ?? null
  }
  appendChild(child: Node) {
    return this.insertBefore(child, null)
  }
  insertBefore(child: Node, before: Node | null) {
    child.parentNode?.removeChild(child)
    child.parentNode = this
    this.childNodes.splice(before ? this.childNodes.indexOf(before) : this.childNodes.length, 0, child)
    return child
  }
  removeChild(child: Node) {
    this.childNodes.splice(this.childNodes.indexOf(child), 1)
    child.parentNode = null
    return child
  }
  setAttribute() {}
  removeAttribute() {}
  addEventListener() {}
  removeEventListener() {}
  focus() {}
}

const document: Record<string, unknown> = {
  nodeType: 9,
  activeElement: null,
  createElement: (name: string) => new Node(1, name, document),
  createElementNS: (_: string, name: string) => new Node(1, name, document),
  createTextNode: (text: string) => Object.assign(new Node(3, '#text', document), { textContent: text }),
  addEventListener: () => {},
  removeEventListener: () => {},
}

// find is the first element of a name under node.
const find = (node: Node, name: string): Node | undefined => (node.nodeName === name ? node : node.childNodes.map((n) => find(n, name)).find(Boolean))

type Stoppable = ((query: string) => Promise<SearchSessionsResult>) & { stop: () => void }

// mount draws the palette and gives ways to type in it and to close it.
async function mount(search: Stoppable) {
  const { createRoot } = await import('react-dom/client')
  const { Palette } = await import('./Palette')
  const container = new Node(1, 'div', document)
  const root = createRoot(container as unknown as Element)
  await act(async () => root.render(createElement(Palette, { sessions: roster, commands: [], onOpen: () => {}, onClose: () => {}, search, preview: true })))
  return {
    text: () => container.textContent,
    type: async (value: string) => {
      const input = find(container, 'INPUT')!
      const props = Object.entries(input).find(([key]) => key.startsWith('__reactProps'))![1] as { onChange: (e: { target: { value: string } }) => void }
      await act(async () => props.onChange({ target: { value } }))
      await act(async () => void (await vi.advanceTimersByTimeAsync(1000)))
    },
    close: () => act(async () => root.unmount()),
  }
}

const searching = (answer: () => Promise<SearchSessionsResult>) => Object.assign(vi.fn(answer), { stop: vi.fn() })
const unanswered = () => searching(() => new Promise<SearchSessionsResult>(() => {}))

beforeAll(() => {
  vi.stubGlobal('document', document)
  vi.stubGlobal('window', { document, HTMLIFrameElement: class {} })
  vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)
})
afterAll(() => vi.unstubAllGlobals())
beforeEach(() => vi.useFakeTimers())
afterEach(() => vi.useRealTimers())

describe('the palette’s search', () => {
  it('is ended when the palette closes', async () => {
    const search = unanswered()
    const palette = await mount(search)
    await palette.type('needle')
    expect(search).toHaveBeenCalledWith('needle')
    search.stop.mockClear()
    await palette.close()
    expect(search.stop).toHaveBeenCalled()
  })

  it('is ended when the words are cleared', async () => {
    const search = unanswered()
    const palette = await mount(search)
    await palette.type('needle')
    search.stop.mockClear()
    await palette.type('')
    expect(search.stop).toHaveBeenCalled()
    await palette.close()
  })

  it('says when every match is in a session that isn’t listed', async () => {
    const gone = { session: { ...roster[0]!.session, id: 'gone' }, atMs: 1, line: 'a needle', itemId: 'itm' } as unknown as SearchHit
    const palette = await mount(searching(() => Promise.resolve({ hits: [gone] })))
    await palette.type('qqzz')
    expect(palette.text()).toContain('What matched is in sessions that aren’t listed here.')
    expect(palette.text()).not.toContain('Nothing matches.')
    await palette.close()
  })
})
