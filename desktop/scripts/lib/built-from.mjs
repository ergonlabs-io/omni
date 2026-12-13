// Whether a Go binary was built from a given commit, by the build settings Go records in
// it (`go version -m`). The app and its daemon come from one repository, so a release
// checks the daemon inside is the commit being released, not something built earlier or
// elsewhere and left in dist/.

// Why the binary isn't from that commit, or '' if it is. A tree with changes not in the
// commit (vcs.modified=true) is only allowed when dirtyOk says so: a release must not be.
export function notBuiltFrom(goVersionM, commit, { dirtyOk = false } = {}) {
  const setting = (key) => new RegExp(`^\\s*build\\s+${key.replace('.', '\\.')}=(\\S*)$`, 'm').exec(goVersionM)?.[1]
  const revision = setting('vcs.revision')
  if (!revision) return 'it records no commit (built outside a git checkout, or with -buildvcs=false)'
  if (revision !== commit) return `it was built from ${revision.slice(0, 12)}, not ${commit.slice(0, 12)}`
  const modified = setting('vcs.modified')
  if (modified !== 'false' && !dirtyOk) return `it was built from ${revision.slice(0, 12)} with changes not in that commit`
  return ''
}
