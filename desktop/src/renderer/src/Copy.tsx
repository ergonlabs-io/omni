import { useEffect, useState } from 'react'
import { copyText } from './clipboard'
import { Icon } from './Icon'

// Copy is the one way to copy. Agent-written commands get this and never a Run.
export function Copy({ text, label = 'Copy' }: { text: string; label?: string }) {
  const [done, setDone] = useState(false)
  useEffect(() => {
    if (!done) return
    const timer = setTimeout(() => setDone(false), 1200)
    return () => clearTimeout(timer)
  }, [done])
  return (
    <button
      className="copy"
      aria-label={done ? 'Copied' : label}
      title={done ? 'Copied' : label}
      onClick={() => void copyText(text).then(() => setDone(true), () => {})}
    >
      <Icon name={done ? 'check' : 'copy'} size={14} />
    </button>
  )
}
