import '@fontsource/inter/400.css'
import '@fontsource/inter/500.css'
import '@fontsource/inter/600.css'
import '@fontsource/jetbrains-mono/400.css'
import '@fontsource/jetbrains-mono/500.css'
import { StrictMode } from 'react'
import { createRoot } from 'react-dom/client'
import { App } from './App'
import './tokens.css'
import './themes.css'
import './look.css'
import './styles.css'
import { bundledSkins } from './look/bundled'
import { setSkins } from './look/look'
import { startTheme } from './useView'

// Before anything draws, so the first frame is already the right theme.
startTheme(new URLSearchParams(location.hash.slice(1)).get('theme'))

// The skins that shipped with this build, checked now, so one that was chosen comes back.
void bundledSkins().then((all) => setSkins(all.flatMap((l) => (l.ok ? [l.skin] : []))))

createRoot(document.getElementById('root') as HTMLElement).render(
  <StrictMode>
    <App />
  </StrictMode>,
)
