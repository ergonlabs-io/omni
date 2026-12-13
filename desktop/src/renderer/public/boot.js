// Runs before the first paint, as a plain script in the head (the CSP allows 'self' scripts
// and no inline ones). It only sets attributes; the tokens they select are in themes.css.
// Keep it in step with resolveLook in look/look.ts. look/look.test.ts holds the two together.
;(function () {
  var root = document.documentElement
  function get(key) {
    try {
      var raw = localStorage.getItem(key)
      return raw === null ? undefined : JSON.parse(raw)
    } catch (e) {
      return undefined
    }
  }
  var THEMES = ['dark', 'light', 'mocha', 'terminal', 'clear', 'contrast']
  var skinBase = get('omni.skinBase')
  var skin = get('omni.skin')
  var choice = get('omni.theme')
  var dark = window.matchMedia('(prefers-color-scheme: dark)').matches
  var theme = typeof skin === 'string' && THEMES.indexOf(skinBase) >= 0 ? skinBase : THEMES.indexOf(choice) >= 0 ? choice : dark ? 'dark' : 'light'
  root.dataset.theme = theme
  if (typeof skin === 'string' && /^[a-z][a-z0-9-]{1,31}$/.test(skin)) root.dataset.skin = skin
  if (get('omni.reduceMotion') === true) root.dataset.motion = 'reduce'
})()
