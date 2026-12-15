import type { ModelFailure } from '@ergonlabs/omni-client'
import { Icon } from './Icon'
import type { KeyFixApi } from './KeyFix'
import { sentence } from './sentence'

// A model call that failed, said in the daemon's plain words, with the one thing a person
// can do about it. The raw error is kept folded under Details, for whoever helps.
export function FailureRow({ text, failure, tone, onTryAgain, keys }: { text: string; failure: ModelFailure; tone: string; onTryAgain?: () => void; keys?: KeyFixApi }) {
  const replace = failure.fix === 'replace_key' && keys?.replace
  // Only an https address omni named itself is opened: a server never chooses it.
  const credit = failure.fix === 'add_credit' && failure.fixUrl?.startsWith('https://') ? failure.fixUrl : undefined
  return (
    <div className="key-fix-wrap">
      <div className={tone}>
        <Icon name={tone.includes('amber') ? 'info' : 'alert'} size={14} />
        <span>{sentence(text)}</span>
        {onTryAgain && failure.why !== 'bad_key' && failure.why !== 'out_of_credit' && (
          <button className="btn small" onClick={onTryAgain}>
            Try again
          </button>
        )}
      </div>
      {(replace || credit) && (
        <div className="fail-fix">
          {replace && (
            <button className="btn small primary" onClick={() => replace({ gateway: failure.gateway ?? undefined, provider: failure.gateway ? undefined : (failure.family ?? undefined) })}>
              Replace key
            </button>
          )}
          {credit && (
            <button className="btn small primary" onClick={() => void window.omni?.openExternal(credit)}>
              Add credit
            </button>
          )}
          {onTryAgain && (
            <button className="btn small" onClick={onTryAgain}>
              Try again
            </button>
          )}
        </div>
      )}
      {failure.detail && (
        <details className="fail-details">
          <summary>Details</summary>
          <pre>{failure.detail}</pre>
        </details>
      )}
    </div>
  )
}
