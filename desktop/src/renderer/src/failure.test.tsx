import { renderToStaticMarkup } from 'react-dom/server'
import { describe, expect, it } from 'vitest'
import { FailureRow } from './Failure'
import type { KeyFixApi } from './KeyFix'

const keys = { replace: () => {} } as unknown as KeyFixApi
const base = { provider: 'OpenRouter', host: 'openrouter.ai', family: 'anthropic', gateway: 'openrouter', detail: 'anthropic: auth (HTTP 401) [authentication_error]: User not found.' }

describe('a failed model call', () => {
  it('says what to do, offers Replace key, and folds the raw error under Details', () => {
    const html = renderToStaticMarkup(<FailureRow text="openrouter.ai refused your key." failure={{ ...base, why: 'bad_key', fix: 'replace_key' }} tone="line bad" keys={keys} onTryAgain={() => {}} />)
    expect(html).toContain('openrouter.ai refused your key.')
    expect(html).toContain('Replace key')
    expect(html).toContain('<details class="fail-details"><summary>Details</summary>')
    // The summary line itself is never the raw error.
    expect(html.split('<details')[0]).not.toContain('authentication_error')
  })

  it('offers a link to add credit only to an address omni named over https', () => {
    const credit = { ...base, why: 'out_of_credit', fix: 'add_credit', fixUrl: 'https://openrouter.ai/settings/credits' }
    expect(renderToStaticMarkup(<FailureRow text="Your OpenRouter account is out of credit." failure={credit} tone="line bad" />)).toContain('Add credit')
    expect(renderToStaticMarkup(<FailureRow text="x" failure={{ ...credit, fixUrl: 'javascript:alert(1)' }} tone="line bad" />)).not.toContain('Add credit')
  })

  it('offers Try again for a network failure and no key button', () => {
    const html = renderToStaticMarkup(<FailureRow text="Can't reach openrouter.ai. Check your internet connection." failure={{ ...base, why: 'unreachable' }} tone="line bad" onTryAgain={() => {}} keys={keys} />)
    expect(html).toContain('Try again')
    expect(html).not.toContain('Replace key')
  })
})
