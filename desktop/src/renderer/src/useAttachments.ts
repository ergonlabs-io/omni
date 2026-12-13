import { useCallback, useEffect, useRef, useState } from 'react'
import { type Artifact, type ArtifactCheckResult, fileSize, RpcError } from '@ergonlabs/omni-client'

export type Limits = ArtifactCheckResult['limits']

// What the composer needs from the daemon, which is everything about a file. It only
// forwards one, and shows what comes back.
export type AttachApi = {
  limits: () => Promise<Limits>
  upload: (file: File, onProgress: (sent: number) => void) => Promise<Artifact>
  discard: (id: string) => Promise<void>
}

export type Chip = {
  key: string
  name: string
  size: number
  sent?: number // while it's going up
  id?: string // once the daemon has it
  problem?: string // why the daemon won't take it
}

export type Attachments = {
  chips: Chip[]
  limits?: Limits
  add: (files: FileList | File[]) => void
  remove: (key: string) => void
  clear: () => void
  ids: string[]
  busy: boolean // something is still going up
  refused: boolean // something has to be taken off before sending
}

let nextKey = 0

export const limitsText = (limits: Limits | undefined): string =>
  limits ? `Attach files: up to ${limits.maxPerMessage}, ${fileSize(limits.maxFileBytes)} each` : 'Attach files'

// useAttachments keeps what's above the composer. seed is for the gallery.
export function useAttachments(api: AttachApi | undefined, seed?: Chip[]): Attachments {
  const [chips, setChips] = useState<Chip[]>(seed ?? [])
  const [limits, setLimits] = useState<Limits>()
  // What add has counted so far, which a batch of files can't read from state.
  const count = useRef(chips.length)

  useEffect(() => {
    let current = true
    api?.limits().then(
      (found) => current && setLimits(found),
      () => {},
    )
    return () => {
      current = false
    }
    // Once for this composer: they're the daemon's, and don't change under it.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [])

  const change = useCallback((key: string, to: Partial<Chip>) => {
    setChips((all) => all.map((c) => (c.key === key ? { ...c, ...to } : c)))
  }, [])

  const add: Attachments['add'] = (files) => {
    for (const file of Array.from(files)) {
      const key = `file-${++nextKey}`
      setChips((all) => [...all, { key, name: file.name, size: file.size, sent: 0 }])
      count.current++
      if (limits && count.current > limits.maxPerMessage) {
        change(key, { sent: undefined, problem: `A message can carry at most ${limits.maxPerMessage} files.` })
        continue
      }
      if (!api) continue
      api.upload(file, (sent) => change(key, { sent })).then(
        (done) => change(key, { sent: undefined, id: done.id }),
        (e: unknown) => {
          const refused = e instanceof RpcError && e.code === 'attachment_refused'
          change(key, { sent: undefined, problem: refused || e instanceof Error ? (e as Error).message : String(e) })
        },
      )
    }
  }

  const remove: Attachments['remove'] = (key) => {
    const chip = chips.find((c) => c.key === key)
    if (chip?.id) void api?.discard(chip.id).catch(() => {})
    count.current--
    setChips((all) => all.filter((c) => c.key !== key))
  }

  const clear = () => {
    count.current = 0
    setChips([])
  }

  return {
    chips,
    limits,
    add,
    remove,
    clear,
    ids: chips.flatMap((c) => (c.id ? [c.id] : [])),
    busy: chips.some((c) => c.sent !== undefined),
    refused: chips.some((c) => c.problem),
  }
}
