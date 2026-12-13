// The renderer's content policy. It is sent with every file of the page (appProtocol.ts)
// and written into the built index.html as a <meta> (electron.vite.config.ts), so the page
// is held to it even if one of the two went missing. Nothing here imports Electron: the
// build config reads it too.
export const CSP = [
  "default-src 'none'",
  "script-src 'self'",
  "style-src 'self' 'unsafe-inline'",
  "img-src 'self' data:", // a remote image is a way to carry data out in its URL
  "font-src 'self'",
  "connect-src 'none'", // the renderer reaches the daemon only through the bridge
  "base-uri 'none'",
  "form-action 'none'",
].join('; ')

// metaTag is the policy at the top of <head> (after the charset), before any script it
// governs: a <meta> policy covers only what comes after it.
export const metaTag = `<meta http-equiv="Content-Security-Policy" content="${CSP}" />`

export function withMeta(html: string): string {
  if (html.includes('http-equiv="Content-Security-Policy"')) return html
  const head = /<head[^>]*>(\s*<meta charset[^>]*>)?/i.exec(html)
  if (!head) throw new Error('index.html has no <head> for the content policy')
  const at = head.index + head[0].length
  return `${html.slice(0, at)}\n    ${metaTag}${html.slice(at)}`
}
