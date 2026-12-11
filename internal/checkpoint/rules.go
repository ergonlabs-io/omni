package checkpoint

import (
	"path"
	"slices"
	"strings"
)

// A file keeps out of the store for one of three reasons, and all three are decided
// here. What's secret stays in the working tree only, however the repository treats
// it. What can be rebuilt isn't worth the walk. What the session can't change never
// needs undoing, and that is what Options.Held says.

// keptOutDirs are never entered: other tools' state, what omni itself keeps there, and
// what a build makes in such numbers that a walk before every call would feel it.
var keptOutDirs = []string{
	".git", ".hg", ".svn", ".jj", ".omni",
	"node_modules", ".pnpm-store", ".yarn",
	".venv", "venv", "__pycache__", ".tox", ".mypy_cache", ".pytest_cache", ".ruff_cache",
	".gradle", ".next", ".nuxt", ".turbo", ".parcel-cache", ".terraform", ".cache", ".direnv",
}

// secretDirs and secretFiles are named for what they hold, in any folder, in lower
// case because macOS folds it. The sandbox's floor is about a person's home and a
// repository's own settings: a test keeps the names on it in this list too.
var (
	secretDirs = []string{
		".agents", ".aws", ".azure", ".bluemix", ".bundle", ".claude", ".codex", ".colima", ".composer",
		".config", ".copilot", ".cursor", ".dbt", ".docker", ".fly", ".gcloud", ".gem", ".gemini",
		".gnupg", ".huggingface", ".husky", ".idea", ".kaggle", ".kube", ".lima", ".m2", ".mcp.json",
		".ngrok2", ".nuget", ".oci", ".okta", ".omni", ".omni.conf",
		".op", ".openai", ".orbstack", ".password-store", ".secrets", ".snowflake", ".ssh", ".supabase",
		".terraform.d", ".tsh", ".vercel", ".vscode", ".wrangler", "secrets",
	}
	secretFiles = []string{
		".bash_history", ".boto", ".claude.json", ".cursorrules", ".databrickscfg", ".dockercfg", ".envrc", ".git-credentials", ".git-askpass",
		".htpasswd", ".lesshst", ".lefthook.json", ".lefthook.toml", ".lefthook.yaml", ".lefthook.yml",
		".my.cnf", ".mysql_history", ".netrc", ".node_repl_history", ".npmrc", ".pgpass",
		".pre-commit-config.yaml", ".psql_history", ".pypirc", ".python_history", ".s3cfg", ".sentryclirc",
		".terraformrc", ".vault-token", ".wakatime.cfg", ".yarnrc", ".yarnrc.yml", ".zsh_history",
		"credentials", "credentials.json", "credentials.toml", "credentials.yaml", "credentials.yml",
		"lefthook.json", "lefthook.toml", "lefthook.yaml", "lefthook.yml",
		"secrets.json", "secrets.toml", "secrets.yaml", "secrets.yml",
		"service-account.json", "terraform.tfstate",
	}
	secretPrefixes = []string{"id_rsa", "id_dsa", "id_ecdsa", "id_ed25519", ".env.", ".aider"}
	secretSuffixes = []string{
		".age", ".gpg", ".jks", ".kdbx", ".key", ".keystore", ".p12", ".pem", ".pfx", ".ppk",
		".tfstate", ".tfvars", ".tfstate.backup",
	}
	// The templates of a secret are meant to be shared, and are what an agent edits.
	notSecret = []string{".env.dist", ".env.example", ".env.sample", ".env.template"}
)

// keptOut says a directory is never entered.
func keptOut(name string) bool {
	return slices.Contains(keptOutDirs, strings.ToLower(name))
}

// LeftOut says a name is never copied into a store, whichever list has it. The
// sandbox's test compares this with the floor.
func LeftOut(name string) bool {
	return keptOut(name) || IsSecret(name, true) || IsSecret(name, false)
}

// IsSecret says a name is secret: as a file, or with dir, as a directory.
func IsSecret(name string, dir bool) bool {
	name = strings.ToLower(name)
	if slices.Contains(notSecret, name) || (!dir && strings.HasSuffix(name, ".pub")) {
		return false
	}
	if dir && slices.Contains(secretDirs, name) {
		return true
	}
	// A name made for a directory stands for the file too: .mcp.json is one.
	if slices.Contains(secretDirs, name) || slices.Contains(secretFiles, name) || name == ".env" {
		return true
	}
	for _, p := range secretPrefixes {
		if strings.HasPrefix(name, p) {
			return true
		}
	}
	for _, s := range secretSuffixes {
		if strings.HasSuffix(name, s) {
			return true
		}
	}
	return false
}

// Bounds on what a .gitignore can cost. The daemon reads these, and a command can
// have written them.
const (
	maxIgnoreBytes = 256 << 10
	maxIgnoreRules = 4096
)

// ignoreRule is one line of a .gitignore.
type ignoreRule struct {
	negate   bool
	dirOnly  bool
	anchored bool
	parts    []string
}

// ignoreFile is a .gitignore and the directory it speaks for, relative to the root.
type ignoreFile struct {
	dir   string
	rules []ignoreRule
}

// parseIgnore reads the lines of a .gitignore that can be understood. What can't be,
// past the bounds or otherwise, gets a file copied that needn't be, which only costs
// space.
func parseIgnore(dir string, data []byte) *ignoreFile {
	f := &ignoreFile{dir: dir}
	for line := range strings.SplitSeq(string(data), "\n") {
		line = strings.TrimRight(line, "\r")
		for strings.HasSuffix(line, " ") && !strings.HasSuffix(line, `\ `) {
			line = strings.TrimSuffix(line, " ")
		}
		if line == "" || line[0] == '#' || len(f.rules) >= maxIgnoreRules {
			continue
		}
		var r ignoreRule
		if line[0] == '!' {
			r.negate, line = true, line[1:]
		} else if strings.HasPrefix(line, `\!`) || strings.HasPrefix(line, `\#`) {
			line = line[1:]
		}
		if strings.HasSuffix(line, "/") {
			r.dirOnly, line = true, strings.TrimRight(line, "/")
		}
		r.anchored = strings.Contains(line, "/")
		line = strings.TrimPrefix(line, "/")
		if line == "" {
			continue
		}
		r.parts = strings.Split(line, "/")
		f.rules = append(f.rules, r)
	}
	return f
}

// ignored applies a stack of .gitignore files, outermost first. As in git the last
// rule to match wins, and the deepest file goes last. It isn't asked about what's
// inside a directory that was ignored, so nothing can bring that back, as in git.
func ignored(stack []*ignoreFile, rel string, dir bool) bool {
	out := false
	for _, f := range stack {
		within := rel
		if f.dir != "" {
			var under bool
			if within, under = strings.CutPrefix(rel, f.dir+"/"); !under {
				continue
			}
		}
		for _, r := range f.rules {
			if r.dirOnly && !dir {
				continue
			}
			if r.matches(within) {
				out = !r.negate
			}
		}
	}
	return out
}

func (r ignoreRule) matches(rel string) bool {
	if !r.anchored {
		return matchName(r.parts[0], path.Base(rel))
	}
	return matchParts(r.parts, strings.Split(rel, "/"))
}

// matchParts matches a pattern's segments against a path's. ** is any number of
// segments. Going back only ever as far as the latest ** is enough, and it keeps this
// to the product of the two lengths, whatever a .gitignore holds.
func matchParts(parts, names []string) bool {
	p, n := 0, 0
	star, resume := -1, 0
	for n < len(names) {
		switch {
		case p < len(parts) && parts[p] == "**":
			star, resume = p, n
			p++
		case p < len(parts) && matchName(parts[p], names[n]):
			p++
			n++
		case star >= 0:
			resume++
			p, n = star+1, resume
		default:
			return false
		}
	}
	for p < len(parts) && parts[p] == "**" {
		p++
	}
	return p == len(parts)
}

func matchName(pattern, name string) bool {
	ok, _ := path.Match(pattern, name)
	return ok
}
