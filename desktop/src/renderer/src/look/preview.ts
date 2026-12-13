import type { CSSProperties } from 'react'
import { themeTokens, type ThemeId } from './themes'

// The card for a theme sets that theme's tokens on itself, as inline custom properties. The
// stylesheet has the same values under [data-theme], which is what the page uses; setting
// them here as well means a card is right even inside a different theme's page, and that a
// font token resolves on the card itself.
export const themeTokensFor = (id: ThemeId): CSSProperties => {
  const t = themeTokens(id)
  const keep = ['--canvas', '--sidebar', '--bubble', '--surface', '--text', '--text-2', '--text-3', '--solid', '--on-solid', '--line', '--selected', '--green', '--sans', '--r-sm', '--r-md', '--r-lg']
  return Object.fromEntries(keep.map((k) => [k, t[k]])) as CSSProperties
}
