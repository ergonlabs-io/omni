# Themes and the Toybox

Two things change how omni looks. A **theme** is a set of design-token values. A **skin**
(in the Toybox) is a theme plus decorations. Both are chosen in Settings, are remembered on
this Mac, and apply before the first paint. Nothing is loaded from the network, and
nothing is uploaded.

Pictures of each theme and skin, taken in the built app against a fake model, are in
[`screens/look/`](screens/look): `theme-<id>.png`, `skin-<id>.png`, `skin-<id>-empty.png`,
`settings-themes.png`, `settings-toybox*.png` and `share-card-arcade.png`. Regenerate them with
`node scripts/look-shots.mjs <omni-binary> docs/screens/look` after `npm run build`.

## Themes

`src/renderer/src/tokens.css` holds the tokens and the dark (default) and light values.
`src/renderer/src/themes.css` holds the rest. A theme is one block:
`[data-theme='paper'] { --canvas: …; --text: …; --sans: …; --r-md: …; }`. It sets surfaces,
text, the state colours, the focus ring, the font tokens and the radii, and nothing else.
Everything in `styles.css` is built from tokens, so a theme needs no other change.

| id | what it is |
|---|---|
| `dark` | The original look (the default). |
| `light` | The original light. |
| `mocha` | Warm pastel dark, rounder corners, a peach accent. The shareable one. |
| `terminal` | Phosphor green on black, one monospace face, almost square. |
| `clear` | Colour-blind safe: running, needs you and failed are blue, orange and pink, and a test holds them apart under simulated red-green colour blindness. |
| `contrast` | Black and white, strong edges. Text passes AAA (7:1). An accessibility option for low vision. |

The first five are the presets; High contrast is the accessibility sixth. They were picked from
eleven candidates for what each adds (a default dark and light, a character theme, a dev-flavoured
one, and one for colour blindness).

**Contrast.** `look/themes.test.ts` reads the two CSS files and checks every theme: `--text`,
`--text-2` and `--text-3` on every surface (4.5:1), the label on a solid control (4.5:1), the
three state colours as text (4.5:1), and the focus ring (3:1). `contrast` is held to 7:1 for
text and 3:1 for its control edges. A theme that fails does not pass `npm run check`. This
caught two real misses in the existing light theme, which were fixed (a darker green and a
firmer focus ring).

**Fonts.** Only Inter and JetBrains Mono ship (the `@fontsource` packages already in
`node_modules`, both SIL OFL 1.1), so a theme picks between those two. The arcade skin also
ships `Omni Pixel`, drawn for this app by `scripts/make-pixel-font.py` from 5×7 bitmaps
(no third-party font data). Nothing is fetched: the CSP's `font-src 'self'` stays as it was.

**Before first paint.** `src/renderer/public/boot.js` is a plain script in `<head>` (the CSP
allows `'self'` scripts and no inline ones). It reads `omni.theme`, `omni.skin`, `omni.skinBase`
and `omni.reduceMotion` from localStorage and sets `data-theme`, `data-skin` and `data-motion`
on the root. `look.test.ts` runs it against `resolveLook` so the two can't drift.
Storage that is empty or throws means the system's light or dark.

**Picking.** Settings → General has the picker. The cards are drawn live from each theme's
own tokens, and choosing one applies at once. Choosing a theme turns off a skin, because a
skin brings the theme it extends. The sidebar's sun/moon button still flips light and dark.

## Reduce motion

Settings → General (and Toybox) has **Reduce motion**. It sets `data-motion="reduce"`, and
`themes.css` then removes every animation and transition. The OS setting
(`prefers-reduced-motion`) already did this in `styles.css`. A skin's animations are only ever
emitted inside `@media (prefers-reduced-motion: no-preference)` and under
`html:not([data-motion="reduce"])`; `look.test.ts` checks every one of them.

## The Toybox

Settings → Toybox lists the skins. A skin may carry a **season window** (`"season": {"from":
"10-15", "to": "11-01"}`, month-day, wrapping the new year if `from` is later than `to`). In the
window the Toybox shows "Diwali is in season. Try it", and **nothing is ever applied without the
person choosing it**.

A skin gives the app: a faint background **pattern**, up to three small **art** pieces, a few
**colour** overrides, an optional display **font**, and named **animations**. Decorations are
drawn in places the app keeps clear, and never over content or controls:

| piece | where | how |
|---|---|---|
| `pattern` | behind everything | `body::before`, `z-index: -1`, opacity ≤ 0.2 |
| `art.sidebar` | the sidebar's header row, between the window buttons and the hide button | `.side-bar::before`, ≤ 36 px |
| `art.empty` | the empty state's own column | `.home-col.start::after`, ≤ 160 px |
| `art.composer` | perched on the composer's top edge | `.comp-col::after`, ≤ 44 px |

All of it is a background on a pseudo-element with no content: no DOM, nothing for a screen
reader to read, `pointer-events: none`. A pattern is behind the content, so it can't cover it; the
loader also computes the worst case: `--text`, `--text-2` and `--text-3` must stay at 4.5:1 against the
canvas with the pattern's own colours at its own opacity. Colour overrides must leave every
pair in the theme check passing, or the skin is refused.

### Adding a skin

1. Make `src/renderer/src/look/skins/<id>/` with art as SVG (or PNG), an optional WOFF2, and
   `manifest.json`:

```json
{
  "schema": 1,
  "id": "spring",
  "name": "Spring",
  "description": "Blossom and soft green.",
  "version": 1,
  "extends": "light",
  "season": { "from": "03-15", "to": "04-30" },
  "tokens": { "solid": "#2f6f3e", "on-solid": "#ffffff" },
  "pattern": { "asset": "pattern.svg", "size": 120, "opacity": 0.1, "animation": "drift" },
  "art": {
    "sidebar":  { "asset": "petal.svg",  "size": 28, "opacity": 1, "animation": "sway" },
    "empty":    { "asset": "branch.svg", "size": 140, "opacity": 1 },
    "composer": { "asset": "petal.svg",  "size": 36, "opacity": 1, "animation": "float" }
  },
  "font": { "asset": "display.woff2", "family": "Spring Display", "use": "display" },
  "assets": {},
  "credits": "Original art made for omni."
}
```

2. Run `node scripts/skin-hash.mjs` to fill `assets` with each file's sha256.
3. `npm test`. Every skin in the folder is loaded and checked in full by `look/skin.test.ts`.
   Skins are found by a glob, so there is no registry to edit. A skin that fails is refused,
   not shown as a card as usual, and the Toybox says why ("The skin 'spring' was refused: …").

**Schema** (every object is closed: an unknown field refuses the skin).
`schema` is `1`; `id` is `[a-z][a-z0-9-]{1,31}`; `name` ≤ 40 and `description` ≤ 140 plain characters
(no `< > & " \`` or control or bidi characters); `extends` is a built-in theme id; `tokens` keys
are `solid`, `on-solid`, `focus`, `green`, `amber`, `red`, with `#rrggbb` values; `pattern.size`
24–400 and `opacity` 0.02–0.2; `art.<slot>` is `sidebar`, `empty` or `composer` with `size` 16 up to the
slot's cap and `opacity` 0.3–1; `animation` is one of `float`, `twinkle`, `flicker`, `sway`, `drift`
(a pattern only has `drift`); `font.use` is `display` (headings), `font.family` is letters and spaces.
`assets` lists every file by name with its sha256, up to 12; a file that is declared but unused, or
used but undeclared, refuses the skin. File names are `[a-z0-9-]+.(svg|png|woff2)`: there is no way to
write a path or a URL. There is no field for script, CSS, a selector, HTML or a URL.

**What is checked** before any of it is used (`look/skin.ts`, `look/svg.ts`):

- the manifest against the schema above, and each file's size (SVG ≤ 24 KB, PNG ≤ 64 KB and ≤ 512 px,
  WOFF2 ≤ 80 KB), type signature (PNG, `wOF2`) and sha256;
- SVG by a strict allowlist parser, not a filter. Only `svg g defs path circle ellipse rect line polyline
  polygon linearGradient radialGradient stop clipPath use`, with a fixed set of presentation attributes
  whose values are validated (colours are `#hex`, `none` or `url(#id)`). A `script`, `style`,
  `foreignObject`, `image`, `text`, `animate`/`set`, an event attribute, `href` to anything but `#id`,
  an entity, a DOCTYPE, a comment, CDATA, a processing instruction, a `<use>` reaching another `<use>`, a
  reference to nothing, or too many elements or too deep refuses the whole file. What is drawn is rebuilt
  from the parsed tree, so it is exactly what was checked;
- the colours and the pattern against AA, as above.

The renderer then turns the manifest into styles from **fixed templates** (`look/compile.ts`). The skin
supplies numbers, enum names, `#rrggbb` colours, a letters-and-spaces font family and `data:` URIs that
the loader built; it can't name a selector, a property or an address. Tests check the output has no
remote URL, script or unknown selector.

**CSP unchanged.** Art is `data:` images (`img-src 'self' data:` already allows them). The font is
a file of the bundle (`font-src 'self'`). The renderer can't `fetch` (`connect-src 'none'`), so it
can't read the font's bytes: the font is checked at build time instead, by `look/skin.test.ts` on the real
file and its sha256 (part of `npm run check`), and at run time only its address is checked.

### Skins from a signed feed (not built)

Skins ship in the app and arrive with signed updates. The manifest is built to move: it is closed,
self-contained (every file named with its sha256) and versioned (`schema`, `version`). A feed could be:

1. A signed index in the same style as the updater's: a JSON list of `{id, version, manifestUrl, sha256}`
   signed with a key whose public half ships in the app.
2. The **main process** (not the renderer) fetches, verifies the signature and each file's sha256, runs
   the same `loadSkin` checks, and keeps accepted skins in the user-data folder. Only
   the main process touches the network, as with the daemon.
3. The renderer gets the skins' files through the preload bridge as bytes, or through a
   dedicated read-only protocol. Bytes go through `loadSkin`, which checks them again. SVG and PNG are
   already `data:` URIs and need no CSP change. **A feed font is the one thing that would need a CSP
   change**, because `font-src 'self'` doesn't cover bytes: it needs a scheme served by the main
   process (and added to `font-src`) or the font left out. That change should be reviewed on its own.
4. Rollback and revocation: the index lists a minimum `version` per id and a revoked list, and a
   skin that no longer validates is dropped back to the theme (`setSkins` does this already for a
   remembered skin that has gone).

## Share this look

Settings → General and Toybox have **Share this look**. It draws a 1200×630 card (the current theme's
colours and type, a mock session, and the skin's art) on a canvas and copies it to the clipboard as a
PNG, with the name ("Paper theme", "Halloween skin"). It is a card, not a window screenshot: a screenshot
would take a new bridge to the main process and could show session text. Nothing is uploaded or written
to disk. `share-card-arcade.png` is one.

## Performance

A skin is a pattern on one fixed layer behind the content, three small pseudo-elements, and (only when
motion is allowed) compositor-only animations: `transform` and `opacity`, never layout. The pattern's
drift is one `transform` on one layer. `node scripts/measure-skin.mjs <omni-binary>` runs the scroll and
type-while-streaming checks of `measure-long.mjs` on one long session with no skin and then each skin, in
real Electron; results are a `skin-cost` line in `measurements.jsonl`.
