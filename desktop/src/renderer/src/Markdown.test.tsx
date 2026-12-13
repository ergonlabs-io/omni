import { renderToStaticMarkup } from 'react-dom/server'
import { describe, expect, it } from 'vitest'
import { linkTarget } from './link'
import { Markdown } from './Markdown'

const draw = (text: string) => renderToStaticMarkup(<Markdown text={text} />)

describe('Markdown with hostile text', () => {
  it('draws raw HTML as text, never as elements', () => {
    const html = draw('Hello <img src=x onerror="alert(1)"> and <script>alert(2)</script>\n\n<iframe src="https://example.com"></iframe>\n\n<a href="javascript:alert(3)">click</a>')
    expect(html).not.toMatch(/<img|<script|<iframe|<a href="javascript/i)
    expect(html).toContain('&lt;script&gt;alert(2)&lt;/script&gt;')
    expect(html).toContain('&lt;iframe')
  })

  it('makes a javascript: link inert, with no address to follow', () => {
    for (const text of ['[click me](javascript:alert(1))', '[click me](JaVaScRiPt:alert(1))', '[click me](javascript&colon;alert(1))', '<javascript:alert(1)>']) {
      const html = draw(text)
      expect(html, text).not.toMatch(/href="\s*javascript/i)
      expect(html, text).not.toContain('<a ')
    }
  })

  it('opens only https links, and draws the rest as text', () => {
    for (const href of ['http://example.com', 'file:///etc/passwd', 'data:text/html,hi', 'vbscript:x', 'mailto:a@example.com']) {
      expect(draw(`[go](${href})`), href).not.toContain('<a ')
    }
    expect(draw('[go](https://example.com/a)')).toContain('<a href="https://example.com/a"')
  })

  it('shows where a link goes when its text names somewhere else', () => {
    const html = draw('[your bank](https://other.example/login)')
    expect(html).toContain('your bank')
    expect(html).toContain('your bank <span class="link-host">(other.example)</span>')
    const lying = draw('[https://bank.example](https://other.example/)')
    expect(lying).toContain('(other.example)')
  })

  it('doesn’t repeat an address the text already is', () => {
    expect(draw('see https://example.com/docs')).not.toContain('link-host')
    expect(draw('[example.com/docs](https://example.com/docs)')).not.toContain('link-host')
  })

  it('never loads an image', () => {
    const html = draw('![chart](https://example.com/c.png?secret=1)')
    expect(html).not.toContain('<img')
    expect(html).toContain('Image not loaded: chart')
  })
})

describe('linkTarget', () => {
  it('shows a lookalike host as it really is', () => {
    for (const label of ['Apple', 'https://аpple.com/', 'аpple.com', 'https://xn--pple-43d.com/']) {
      expect(linkTarget('https://аpple.com/', label)).toMatchObject({ host: 'xn--pple-43d.com', showHost: true })
      expect(draw(`[${label}](https://аpple.com/)`)).toContain('<span class="link-host">(xn--pple-43d.com)</span>')
    }
  })
  it('shows the target host when the label is a different URL', () => {
    expect(linkTarget('https://аpple.com/', 'https://apple.com/')).toMatchObject({ host: 'xn--pple-43d.com', showHost: true })
    expect(linkTarget('https://apple.com/', 'https://аpple.com/')).toMatchObject({ host: 'apple.com', showHost: true })
  })
  it('refuses a link with a user name, whose host is the part after the @', () => {
    expect(linkTarget('https://bank.example@other.example/', 'bank')).toBeUndefined()
  })
  it('keeps the port in the host', () => {
    expect(linkTarget('https://example.com:8443/x', 'x')).toMatchObject({ host: 'example.com:8443', showHost: true })
  })
})
