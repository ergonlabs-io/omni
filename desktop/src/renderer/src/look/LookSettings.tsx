import { useEffect, useState } from 'react'
import { bundledSkins } from './bundled'
import { chooseSkin, setLook, setSkins, useLook, useSkins } from './look'
import { copyLook, lookName } from './share'
import { inSeason, type Loaded, type Skin } from './skin'
import { THEMES, type ThemeChoice, type ThemeId } from './themes'
import { themeTokensFor } from './preview'

// Settings' controls for how the app looks: the theme picker, Reduce motion, the Toybox
// and Share this look. The choice applies as it is made, so the window itself is the preview,
// and every card below is drawn live from the theme's own tokens.

export function useBundledSkins(): Loaded[] {
  const [loaded, setLoaded] = useState<Loaded[]>([])
  useEffect(() => {
    let live = true
    void bundledSkins().then((l) => {
      if (!live) return
      setLoaded(l)
      setSkins(l.flatMap((x) => (x.ok ? [x.skin] : [])))
    })
    return () => {
      live = false
    }
  }, [])
  return loaded
}

function Card({ id, title, note, on, onPick, children }: { id: string; title: string; note?: string; on: boolean; onPick: () => void; children: React.ReactNode }) {
  return (
    <button type="button" role="radio" aria-checked={on} className={on ? 'look-card on' : 'look-card'} onClick={onPick} data-card={id}>
      {children}
      <span className="look-card-name">{title}</span>
      {note && <span className="look-card-note">{note}</span>}
    </button>
  )
}

// What a theme looks like, in miniature. aria-hidden: the card's name says what it is.
function Mini({ theme }: { theme: ThemeId }) {
  return (
    <span className="mini" data-theme={theme} aria-hidden="true" style={themeTokensFor(theme)}>
      <span className="mini-side"><i /><i /><i /></span>
      <span className="mini-main">
        <b className="mini-bubble">Add a summary</b>
        <b className="mini-text">Here’s what I found</b>
        <b className="mini-btn">Run</b>
      </span>
    </span>
  )
}

export function ThemePicker({ value, onChange }: { value: ThemeChoice; onChange: (next: ThemeChoice) => void }) {
  return (
    <div className="look-grid" role="radiogroup" aria-label="Theme">
      <Card id="system" title="System" note="Follows your Mac" on={value === 'system'} onPick={() => onChange('system')}>
        <span className="mini split" aria-hidden="true">
          <span data-theme="dark"><Mini theme="dark" /></span>
          <span data-theme="light"><Mini theme="light" /></span>
        </span>
      </Card>
      {THEMES.map((t) => (
        <Card key={t.id} id={t.id} title={t.name} note={t.note} on={value === t.id} onPick={() => onChange(t.id)}>
          <Mini theme={t.id} />
        </Card>
      ))}
    </div>
  )
}

export function ReduceMotion() {
  const look = useLook()
  return (
    <button className={look.reduceMotion ? 'switch on' : 'switch'} role="switch" aria-checked={look.reduceMotion} aria-label="Reduce motion" onClick={() => setLook({ reduceMotion: !look.reduceMotion })} />
  )
}

export function ShareLook({ skin, theme }: { skin?: Skin; theme: ThemeId }) {
  const [said, setSaid] = useState('')
  return (
    <>
      <button
        className="btn"
        onClick={() => {
          setSaid('')
          void copyLook(lookName(theme, skin), skin).then((r) => setSaid(r.ok ? 'Copied. Nothing was uploaded.' : `Couldn’t copy: ${r.reason}`))
        }}
      >
        Share this look
      </button>
      <span className="look-said" role="status">
        {said}
      </span>
    </>
  )
}

export function Toybox({ loaded }: { loaded: Loaded[] }) {
  const look = useLook()
  const skins = useSkins()
  const now = new Date()
  const suggested = skins.filter((s) => inSeason(s.manifest.season, now) && s.manifest.id !== look.skin)
  const refused = loaded.flatMap((l) => (l.ok ? [] : [l]))
  const current = skins.find((s) => s.manifest.id === look.skin)
  return (
    <>
      {suggested.length > 0 && (
        <div className="look-suggest" role="note">
          {suggested.map((s) => (
            <p key={s.manifest.id}>
              <strong>{s.manifest.name}</strong> is in season. <button className="link-btn" onClick={() => chooseSkin(s)}>Try it</button>
            </p>
          ))}
          <p className="look-fine">Nothing changes unless you choose it.</p>
        </div>
      )}
      <div className="look-grid" role="radiogroup" aria-label="Skin">
        <Card id="none" title="No skin" note="Just the theme" on={!look.skin} onPick={() => chooseSkin(undefined)}>
          <Mini theme={look.theme === 'system' ? 'dark' : look.theme} />
        </Card>
        {skins.map((s) => (
          <Card key={s.manifest.id} id={s.manifest.id} title={s.manifest.name} note={s.manifest.description} on={look.skin === s.manifest.id} onPick={() => chooseSkin(s)}>
            <SkinMini skin={s} />
          </Card>
        ))}
      </div>
      {refused.map((r) => (
        <p key={r.id} className="look-refused" role="alert">
          The skin “{r.id}” was refused: {r.reason}
        </p>
      ))}
      <div className="look-actions">
        <ShareLook skin={current} theme={current?.manifest.extends ?? (look.theme === 'system' ? 'dark' : look.theme)} />
      </div>
    </>
  )
}

const uri = (svg: string) => `url("data:image/svg+xml,${encodeURIComponent(svg)}")`

function SkinMini({ skin }: { skin: Skin }) {
  const m = skin.manifest
  const pattern = m.pattern && skin.svg[m.pattern.asset]
  const art = m.art?.empty && skin.svg[m.art.empty.asset]
  return (
    <span className="mini skin" data-theme={m.extends} aria-hidden="true" style={{ ...themeTokensFor(m.extends), ...(m.tokens ? Object.fromEntries(Object.entries(m.tokens).map(([k, v]) => [`--${k}`, v])) : {}) }}>
      {pattern && <span className="mini-pattern" style={{ backgroundImage: uri(pattern), opacity: m.pattern?.opacity, backgroundSize: `${Math.round((m.pattern?.size ?? 100) / 3)}px` }} />}
      <span className="mini-side"><i /><i /><i /></span>
      <span className="mini-main">
        <b className="mini-bubble">Add a summary</b>
        <b className="mini-btn">Run</b>
      </span>
      {art && <span className="mini-art" style={{ backgroundImage: uri(art) }} />}
    </span>
  )
}
