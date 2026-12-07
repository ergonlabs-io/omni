package fakeagent

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/BurntSushi/toml"
)

// HashEnv, if set to "drifted", makes the fake hash a hook the way a later Codex
// might, so a hash seeded the 0.163.0 way doesn't match.
const HashEnv = "FAKE_CODEX_HASH"

// codexHooks is what hooks/list says about the PreToolUse hooks in -c, the way
// Codex 0.163.0 was seen to: with features.hooks off, in the user's
// config.toml or on the command line, the list is empty, the last -c wins, and a hook
// is trusted only when hooks.state holds its hash. The user's own hooks are listed too.
func codexHooks(args []string) []any {
	enabled := true
	var conf struct {
		Features struct {
			Hooks *bool `toml:"hooks"`
		} `toml:"features"`
		Hooks struct {
			PreToolUse []hookGroup `toml:"PreToolUse"`
		} `toml:"hooks"`
	}
	home := os.Getenv("CODEX_HOME")
	if home == "" {
		home = filepath.Join(os.Getenv("HOME"), ".codex")
	}
	if _, err := toml.DecodeFile(filepath.Join(home, "config.toml"), &conf); err == nil && conf.Features.Hooks != nil {
		enabled = *conf.Features.Hooks
	}
	var flagGroups []hookGroup
	state := map[string]string{}
	for i := 0; i+1 < len(args); i++ {
		if args[i] != "-c" && args[i] != "--config" {
			continue
		}
		i++
		key, value, _ := strings.Cut(args[i], "=")
		switch strings.TrimSpace(key) {
		case "features.hooks":
			enabled = strings.TrimSpace(value) == "true"
		case "hooks":
			var doc struct {
				Hooks struct {
					PreToolUse []hookGroup                  `toml:"PreToolUse"`
					State      map[string]map[string]string `toml:"state"`
				} `toml:"hooks"`
			}
			if _, err := toml.Decode("hooks="+value, &doc); err != nil {
				continue
			}
			flagGroups = doc.Hooks.PreToolUse
			for k, v := range doc.Hooks.State {
				state[k] = v["trusted_hash"]
			}
		}
	}
	if !enabled {
		return []any{}
	}
	out := []any{}
	list := func(groups []hookGroup, source, prefix string) {
		for g, group := range groups {
			for h, hook := range group.Hooks {
				key := prefix + ":pre_tool_use:" + itoa(g) + ":" + itoa(h)
				hash := fakeHash(group.Matcher, hook)
				trust := "untrusted"
				if t, ok := state[key]; ok && t == hash {
					trust = "trusted"
				} else if ok {
					trust = "modified"
				}
				if source == "user" {
					trust = "trusted"
				}
				out = append(out, map[string]any{
					"key": key, "eventName": "preToolUse", "matcher": group.Matcher, "handlerType": hook.Type,
					"command": hook.Command, "async": false, "timeoutSec": hook.Timeout, "source": source,
					"enabled": true, "isManaged": false, "currentHash": hash, "trustStatus": trust,
				})
			}
		}
	}
	list(conf.Hooks.PreToolUse, "user", filepath.Join(home, "config.toml"))
	list(flagGroups, "sessionFlags", "/<session-flags>/config.toml")
	return out
}

type hookGroup struct {
	Matcher string `toml:"matcher"`
	Hooks   []struct {
		Type    string `toml:"type"`
		Command string `toml:"command"`
		Timeout int    `toml:"timeout"`
	} `toml:"hooks"`
}

// fakeHash is a hook's hash as Codex computes it: sha256 of the identity as compact, key-sorted JSON.
func fakeHash(matcher string, hook struct {
	Type    string `toml:"type"`
	Command string `toml:"command"`
	Timeout int    `toml:"timeout"`
}) string {
	type handler struct {
		Async   bool   `json:"async"`
		Command string `json:"command"`
		Timeout int    `json:"timeout"`
		Type    string `json:"type"`
	}
	identity := struct {
		EventName string    `json:"event_name"`
		Hooks     []handler `json:"hooks"`
		Matcher   string    `json:"matcher"`
	}{"pre_tool_use", []handler{{Command: hook.Command, Timeout: hook.Timeout, Type: hook.Type}}, matcher}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf) // serde_json escapes no HTML, so neither does this
	enc.SetEscapeHTML(false)
	_ = enc.Encode(identity)
	data := bytes.TrimSuffix(buf.Bytes(), []byte("\n"))
	if os.Getenv(HashEnv) == "drifted" {
		data = append(data, "drifted"...)
	}
	sum := sha256.Sum256(data)
	return "sha256:" + hex.EncodeToString(sum[:])
}

func itoa(n int) string { return strconv.Itoa(n) }
