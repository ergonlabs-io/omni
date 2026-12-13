import { renderToStaticMarkup } from 'react-dom/server'
import { describe, expect, it } from 'vitest'
import { fakeProjectConfig } from '../../fixtures/projectConfig'
import { AsText, ConfirmLoosening, FieldRow, History, ProjectSettings, Sharing, Source } from './ProjectSettings'
import { current, GROUPS, initial, load, type Field } from './projectEdit'

const field = (key: string): Field => GROUPS.flatMap((g) => g.fields).find((f) => f.key === key) as Field
const none = () => {}

const row = async (key: string, start: string, over: { text?: string; error?: string } = {}) => {
  const api = fakeProjectConfig(start)
  const loaded = load(await api.get({ projectId: 'prj_1' }))
  const f = field(key)
  const cur = current(loaded, key)
  return renderToStaticMarkup(<FieldRow field={f} cur={cur} text={over.text ?? initial(f, cur)} error={over.error} busy={false} onText={none} onSave={none} onReset={none} />)
}

describe('a field', () => {
  it('shows the layer an inherited value comes from, and has nothing to reset', async () => {
    const html = await row('native.max_steps', '')
    expect(html).toContain('Built-in default')
    expect(html).not.toContain('Reset to inherited')
    const global = await row('native.model', '')
    expect(global).toContain('Global')
    expect(global).toContain('title="/Users/v/.omni/omni.conf:4"')
    expect(global).toContain('claude-sonnet-5')
  })

  it('shows a repo file’s value as the repo’s', async () => {
    expect(await row('read_only', '')).toContain('Repo file')
  })

  it('shows a project value as the project’s, and can reset it to inherited', async () => {
    const html = await row('native.model', 'native.model = "claude-opus-5"\n')
    expect(html).toContain('pj-src pj-project')
    expect(html).toContain('>Project<')
    expect(html).toContain('Reset to inherited')
    expect(html).not.toContain('>Save<')
  })

  it('offers Save only when the text changed', async () => {
    expect(await row('native.model', '', { text: 'claude-opus-5' })).toContain('>Save<')
  })

  it('puts the daemon’s validation error next to the field, and marks the field', async () => {
    const html = await row('budget.session_max_dollars', '', { text: 'lots', error: 'project settings refused: budget.session_max_dollars: lots is not a number' })
    expect(html).toContain('role="alert"')
    expect(html).toContain('lots is not a number')
    expect(html).toContain('aria-invalid="true"')
  })

  it('draws a bool as a switch, a choice as a select, and rules as lines', async () => {
    expect(await row('bridge', 'bridge = true\n')).toContain('role="switch" aria-checked="true"')
    expect(await row('mode', '')).toContain('<select')
    expect(await row('policy', 'policy = ["tool bash * ask"]\n')).toContain('tool bash * ask</textarea>')
  })

  it('shows an unset bridge as On and an explicit false as Off', async () => {
    expect(await row('bridge', '')).toContain('role="switch" aria-checked="true"')
    expect(await row('bridge', 'bridge = false\n')).toContain('role="switch" aria-checked="false"')
  })

  it('does not let a key it cannot read be overwritten from the field', async () => {
    const html = await row('native.model', 'native.model = { a = 1 }\n')
    expect(html).toContain('can’t edit')
    expect(html).toContain('disabled')
  })

  it('names the source in a chip', () => {
    expect(renderToStaticMarkup(<Source cur={{ key: 'x', layer: 'env', inProject: false, unread: false }} />)).toContain('Environment')
  })
})

describe('the confirmation', () => {
  const ask = { title: 'Change Bridge', loosened: [{ path: 'bridge', from: 'false', to: 'true' }], run: async () => Promise.reject(new Error('unused')) }

  it('says plainly what becomes allowed, with the daemon’s own line', () => {
    const html = renderToStaticMarkup(<ConfirmLoosening ask={ask} projectName="shop-api" busy={false} onCancel={none} onAllow={none} />)
    expect(html).toContain('role="alertdialog"')
    expect(html).toContain('shop-api')
    expect(html).toContain('launched through the bridge')
    expect(html).toContain('bridge: false → true')
    expect(html).toContain('Allow this')
    expect(html).toContain('Cancel')
  })

  it('cannot be allowed when it says nothing about what changes', () => {
    const html = renderToStaticMarkup(<ConfirmLoosening ask={{ ...ask, loosened: [] }} busy={false} onCancel={none} onAllow={none} />)
    expect(html).toMatch(/<button class="btn primary" disabled=""[^>]*>Allow this/)
  })
})

describe('history and sharing', () => {
  it('lists the changes newest first, with what each loosened', async () => {
    const api = fakeProjectConfig('bridge = true\n')
    await api.set({ projectId: 'prj_1' }, 'bridge', 'false', api.rev(), false)
    await api.set({ projectId: 'prj_1' }, 'sandbox.network', 'true', api.rev(), true)
    const html = renderToStaticMarkup(<History changes={await api.history({ projectId: 'prj_1' })} />)
    expect(html.indexOf('Revision 3')).toBeLessThan(html.indexOf('Revision 1'))
    expect(html).toContain('Loosened sandbox.network: false → true, confirmed')
  })

  it('says when there are none', () => {
    expect(renderToStaticMarkup(<History changes={[]} />)).toContain('No changes yet')
  })

  it('leaves a place for Sharing and builds nothing in it', () => {
    const html = renderToStaticMarkup(<Sharing />)
    expect(html).toContain('Sharing')
    expect(html).not.toContain('<button')
    expect(html).not.toContain('<input')
  })
})

describe('edit as text', () => {
  it('starts closed, and names what the fields cannot edit', () => {
    const html = renderToStaticMarkup(<AsText text="bridge = true" rev={3} busy={false} unread={['route']} onReplace={none} />)
    expect(html).toContain('revision 3')
    expect(html).toContain('route')
    expect(html).not.toContain('<textarea')
  })
})

describe('the screen', () => {
  it('says it is reconnecting with no connection', () => {
    expect(renderToStaticMarkup(<ProjectSettings api={undefined} />)).toContain('Reconnecting')
  })

  it('starts with its heading before anything loads', () => {
    const html = renderToStaticMarkup(<ProjectSettings api={fakeProjectConfig()} project="prj_1" />)
    expect(html).toContain('This project')
  })
})
