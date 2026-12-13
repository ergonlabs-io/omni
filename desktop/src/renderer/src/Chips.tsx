import { fileSize } from '@ergonlabs/omni-client'
import { Icon, Spinner } from './Icon'
import type { Attachments, Chip } from './useAttachments'

function FileChip({ chip, onRemove }: { chip: Chip; onRemove: () => void }) {
  const going = chip.sent !== undefined
  const percent = going && chip.size > 0 ? Math.round(((chip.sent ?? 0) / chip.size) * 100) : 0
  return (
    <li className={chip.problem ? 'chip refused' : 'chip'} title={chip.name}>
      <span className="chip-mark">{going ? <Spinner /> : <Icon name={chip.problem ? 'alert' : 'file'} size={14} />}</span>
      <span className="chip-name">{chip.name}</span>
      <span className="chip-size">{going ? `${percent}%` : fileSize(chip.size)}</span>
      <button className="chip-x" aria-label={`Remove ${chip.name}`} title="Remove" onClick={onRemove}>
        <Icon name="x" size={12} />
      </button>
    </li>
  )
}

// Chips sit above what you're typing, and each refusal is said in the daemon's words
// under them, before anything is sent.
export function Chips({ attachments }: { attachments: Attachments }) {
  const { chips, remove } = attachments
  if (chips.length === 0) return null
  const problems = [...new Set(chips.flatMap((c) => (c.problem ? [c.problem] : [])))]
  return (
    <div className="chips-box">
      <ul className="chips" aria-label="Attached files">
        {chips.map((c) => (
          <FileChip key={c.key} chip={c} onRemove={() => remove(c.key)} />
        ))}
      </ul>
      {problems.map((p) => (
        <p className="chip-why" role="alert" key={p}>
          {p}
        </p>
      ))}
    </div>
  )
}

// SentFiles are the files a message went with, in the transcript.
export function SentFiles({ files }: { files: { name?: string | null; size?: number | null }[] }) {
  return (
    <ul className="sent-files" aria-label="Attached files">
      {files.map((f, i) => (
        <li className="chip" key={`${f.name}-${i}`} title={f.name ?? ''}>
          <span className="chip-mark">
            <Icon name="file" size={14} />
          </span>
          <span className="chip-name">{f.name}</span>
          <span className="chip-size">{fileSize(f.size ?? 0)}</span>
        </li>
      ))}
    </ul>
  )
}
