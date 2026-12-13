import { useEffect, useState } from 'react'

// A command the window shows a person to run in Terminal names omni by the app's own
// copy, quoted, when there is one: an install with only the app has no omni on PATH.
// The path is the main process's, never the page's or the daemon's.

const quoted = (path: string) => `'${path.replaceAll("'", `'\\''`)}'`

// withCli puts the app's omni in place of a leading bare `omni`. Anything else is left
// as it is, so this never makes up a command.
export function withCli(command: string, path: string | undefined): string {
  if (!path || !command.startsWith('omni ')) return command
  return quoted(path) + command.slice('omni'.length)
}

let asked: Promise<string | undefined> | undefined

// useCliPath is the app's omni, asked of the main process once.
export function useCliPath(): string | undefined {
  const [path, setPath] = useState<string | undefined>()
  useEffect(() => {
    const ask = window.omni?.cliPath
    if (!ask) return
    asked ??= ask().catch(() => undefined)
    let live = true
    void asked.then((p) => live && setPath(p))
    return () => {
      live = false
    }
  }, [])
  return path
}

// useCommand is a shown command, as the person should paste it.
export const useCommand = (command: string) => withCli(command, useCliPath())
