// Where a link in agent text goes, as the person sees it before clicking. Only an https
// link opens (the main process refuses the rest), and its host is shown beside the text
// unless the text already is that address: "[your bank](https://other.example)" reads
// "your bank (other.example)". The host is URL's own, so a lookalike name shows in its
// punycode form.
export type LinkTarget = { href: string; host: string; showHost: boolean }

export function linkTarget(href: string | undefined, label: string): LinkTarget | undefined {
  if (!href) return undefined
  let url: URL
  try {
    url = new URL(href)
  } catch {
    return undefined
  }
  if (url.protocol !== 'https:' || !url.hostname || url.username || url.password) return undefined
  return { href: url.href, host: url.host, showHost: url.hostname.split('.').some((part) => part.startsWith('xn--')) || !sameAddress(label, url) }
}

function sameAddress(label: string, url: URL): boolean {
  const text = label.trim()
  if (!text) return false
  try {
    const said = new URL(/^[a-z][a-z0-9+.-]*:/i.test(text) ? text : `https://${text}`)
    return said.href === url.href || said.href.replace(/\/$/, '') === url.href.replace(/\/$/, '')
  } catch {
    return false
  }
}
