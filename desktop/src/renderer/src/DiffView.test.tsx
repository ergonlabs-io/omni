import { describe, expect, it } from 'vitest'
import { renderToStaticMarkup } from 'react-dom/server'
import type { ChangedFile } from '@ergonlabs/omni-client'
import { FileBody } from './DiffView'

const body = (file: Partial<ChangedFile>, onOpenDocument?: (path: string) => void) =>
  renderToStaticMarkup(<FileBody file={{ path: 'a', change: 'modify', added: 0, removed: 0, ...file } as ChangedFile} unified wrap={false} onOpenDocument={onOpenDocument} />)

describe('a file in Changes', () => {
  it('says a copy is a copy of what is still there', () => {
    const html = body({ path: 'Backup/a.jpg', change: 'copy', from: 'a.jpg' })
    expect(html).toContain('Copied from')
    expect(html).toContain('a.jpg')
  })

  it('says an added picture was added, without a patch', () => {
    const html = body({ path: 'b.jpg', change: 'add', binary: true })
    expect(html).toContain('Added.')
    expect(html).not.toContain('No patch was recorded')
  })

  it('opens an Office file in the document view rather than saying no patch was recorded', () => {
    const html = body({ path: 'Budget.xlsx', change: 'modify' }, () => {})
    expect(html).toContain('Open in the document view')
    expect(html).not.toContain('No patch was recorded')
  })
})
