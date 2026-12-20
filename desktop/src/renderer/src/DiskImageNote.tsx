import { useEffect, useState } from 'react'

export const IMAGE_NOTE = {
  title: 'omni is running from the disk image',
  body: 'Eject the image and this copy goes with it. omni won’t start its background helper from here, because that would stop your sessions too. Move omni to Applications and open it from there.',
  how: 'Or drag omni into the Applications folder in the Finder window, eject the disk image, and open omni from Applications.',
}

// DiskImageNote says so when this copy was opened from a mounted disk image, and offers
// to move it. Anything else shows nothing.
export function DiskImageNote({ preview }: { preview?: boolean }) {
  const bridge = window.omni?.diskImage
  const [here, setHere] = useState(preview ?? false)
  const [problem, setProblem] = useState<string>()
  const [moving, setMoving] = useState(false)
  useEffect(() => {
    if (preview || !bridge) return
    void bridge.where().then((w) => setHere(w === 'disk-image'), () => {})
  }, [bridge, preview])
  if (!here) return null
  const move = () => {
    setMoving(true)
    setProblem(undefined)
    void (bridge?.move() ?? Promise.resolve('This app can’t move itself.')).then(
      (why) => {
        setMoving(false)
        if (why) setProblem(why)
      },
      () => setMoving(false),
    )
  }
  return (
    <aside className="image-note" role="alert" aria-label="Running from a disk image">
      <strong>{IMAGE_NOTE.title}</strong>
      <p>{IMAGE_NOTE.body}</p>
      <p className="image-how">{problem ? `${problem} ` : ''}{IMAGE_NOTE.how}</p>
      <button className="btn" disabled={moving || !bridge} onClick={move}>
        {moving ? 'Moving…' : 'Move to Applications'}
      </button>
    </aside>
  )
}
