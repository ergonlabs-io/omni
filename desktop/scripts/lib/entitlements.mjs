// The entitlements the app must never carry. Each would let another program run code
// as the app, or attach to it, and the daemon takes the signed app's own press as the
// person's yes for a browser step only from an app without them: it names the same
// ones in the code requirement it checks the app against (internal/appsig).
export const FORBIDDEN = [
  'com.apple.security.get-task-allow',
  'com.apple.security.cs.debugger',
  'com.apple.security.cs.disable-library-validation',
  'com.apple.security.cs.allow-dyld-environment-variables',
  'com.apple.security.cs.allow-unsigned-executable-memory',
  'com.apple.security.cs.disable-executable-page-protection',
]

// forbiddenIn names those an entitlements plist, as text, holds.
export const forbiddenIn = (plist) => FORBIDDEN.filter((key) => plist.includes(`<key>${key}</key>`))
