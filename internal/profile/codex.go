package profile

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/BurntSushi/toml"

	"github.com/ergonlabs-io/omni/internal/config"
	"github.com/ergonlabs-io/omni/internal/event"
)

// CodexChatGPTUpstream is where Codex sends model traffic when signed in with
// ChatGPT. It is Codex's own default, not a documented API, so it can move in
// any release; the `upstream` config key overrides it without a new omni.
const CodexChatGPTUpstream = config.CodexChatGPTUpstream

// codexChatGPTProvider names the per-run provider. It is distinct from "omni",
// the name our docs suggest for a hand-written provider, so that an entry in
// the user's own config.toml is not replaced.
const codexChatGPTProvider = "omni_chatgpt"

// CodexAuth is how a Codex install is signed in.
type CodexAuth int

const (
	// CodexAuthUnknown means omni could not tell: no auth.json (credentials
	// may be in the OS keyring), or one it could not read.
	CodexAuthUnknown CodexAuth = iota
	// CodexAuthAPIKey is an OpenAI API key.
	CodexAuthAPIKey
	// CodexAuthChatGPT is a ChatGPT account login.
	CodexAuthChatGPT
)

// CodexHome resolves Codex's state directory for the child omni will launch:
// a CODEX_HOME in the user's [env] config wins, as it does in childEnv.
func CodexHome(userEnv map[string]string) string {
	if v := userEnv["CODEX_HOME"]; v != "" {
		return v
	}
	if v := os.Getenv("CODEX_HOME"); v != "" {
		return v
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".codex")
}

// DetectCodexAuth reports how Codex under codexHome is signed in.
//
// auth.json holds live credentials, so this decodes the one field that names
// the mode and keeps the others as opaque bytes that are only tested for
// presence. None of them can reach a diagnostic. Older files have no
// auth_mode, hence the fallback.
func DetectCodexAuth(codexHome string) CodexAuth {
	if codexHome == "" {
		return CodexAuthUnknown
	}
	data, err := os.ReadFile(filepath.Join(codexHome, "auth.json"))
	if err != nil {
		return CodexAuthUnknown
	}
	var f struct {
		Mode   string          `json:"auth_mode"`
		APIKey json.RawMessage `json:"OPENAI_API_KEY"`
		Tokens json.RawMessage `json:"tokens"`
	}
	if err := json.Unmarshal(data, &f); err != nil {
		return CodexAuthUnknown
	}
	switch mode := strings.ToLower(f.Mode); {
	case strings.HasPrefix(mode, "chatgpt"):
		return CodexAuthChatGPT
	case mode == "apikey":
		return CodexAuthAPIKey
	case mode != "":
		return CodexAuthUnknown
	}
	switch {
	case present(f.APIKey):
		return CodexAuthAPIKey
	case present(f.Tokens):
		return CodexAuthChatGPT
	}
	return CodexAuthUnknown
}

func present(raw json.RawMessage) bool {
	return len(raw) > 0 && string(raw) != "null" && string(raw) != `""`
}

// CodexChatGPTArgs returns the per-run overrides that send a ChatGPT-login
// Codex through omni. They are global options, so they go before anything the
// user typed, which stays verbatim and can still override them. Nothing is
// written to ~/.codex/config.toml.
//
// requires_openai_auth keeps Codex presenting its own ChatGPT login.
// supports_websockets=false is what makes the traffic visible: omni records
// HTTP exchanges, and over a WebSocket it would see nothing.
func CodexChatGPTArgs(proxyURL string) []string {
	return []string{
		"-c", "model_provider=" + codexChatGPTProvider,
		"-c", "model_providers." + codexChatGPTProvider + `={name="omni",base_url="` + proxyURL +
			`",wire_api="responses",requires_openai_auth=true,supports_websockets=false}`,
	}
}

// codexAddServer adds a server with -c, which lasts for this run. Nothing is written to
// ~/.codex/config.toml. These go on a command line anyone can read, so what goes in
// Args must be nothing secret. A JSON string is a TOML basic string, and a JSON array
// of them a TOML array.
//
// Each tool omni lists is approved by name, and no other of the server's is, so reading
// a message never waits on a person and the server's other tools stay as Codex asks
// about them. The instructions go in as developer_instructions, after the person's own
// from their config file where it has them, as -c would otherwise replace those.
func codexAddServer(servers ...MCPServer) ([]string, error) {
	var out, said []string
	for _, s := range servers {
		command, err := json.Marshal(s.Command)
		if err != nil {
			return nil, err
		}
		args, err := json.Marshal(s.Args)
		if err != nil {
			return nil, err
		}
		key := "mcp_servers." + s.Name
		out = append(out, "-c", key+".command="+string(command), "-c", key+".args="+string(args))
		for _, t := range s.Tools {
			out = append(out, "-c", key+".tools."+t+`.approval_mode="approve"`)
		}
		if s.CallTimeout > 0 {
			// Codex gives up on a call after a minute by default, and a call that waits
			// on a person can take longer. Starting can start a browser, too.
			out = append(out, "-c", fmt.Sprintf("%s.tool_timeout_sec=%d", key, int(s.CallTimeout.Seconds())),
				"-c", key+".startup_timeout_sec=60")
		}
		if s.Instructions != "" {
			said = append(said, s.Instructions)
		}
	}
	if len(said) > 0 && len(servers) > 0 && !codexSetsInstructions(servers[0].Launch) {
		text := strings.Join(said, "\n\n")
		if mine := codexOwnInstructions(); mine != "" {
			text = mine + "\n\n" + text
		}
		quoted, err := json.Marshal(text)
		if err != nil {
			return nil, err
		}
		out = append(out, "-c", "developer_instructions="+string(quoted))
	}
	return out, nil
}

// codexHome is where Codex keeps its config. A variable so that a test can point it
// at a fake.
var codexHome = func() string {
	if h := os.Getenv("CODEX_HOME"); h != "" {
		return h
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".codex")
}

// codexOwnInstructions is the developer_instructions in the person's config file, or
// nothing if it has none or can't be read: the launch then gives omni's alone.
func codexOwnInstructions() string {
	dir := codexHome()
	if dir == "" {
		return ""
	}
	var cfg struct {
		DeveloperInstructions string `toml:"developer_instructions"`
	}
	if _, err := toml.DecodeFile(filepath.Join(dir, "config.toml"), &cfg); err != nil {
		return ""
	}
	return cfg.DeveloperInstructions
}

// codexSetsInstructions is whether the person's own -c sets developer_instructions,
// which comes after omni's and so already wins.
func codexSetsInstructions(args []string) bool {
	var set bool
	typed(args, "--config", "-c", func(v string) {
		if strings.HasPrefix(strings.TrimSpace(v), "developer_instructions=") {
			set = true
		}
	})
	return set
}

// codexLimit gives Codex the session's read-write folders with --add-dir, which its
// workspace-write sandbox makes writable along with the folder it starts in. Codex
// reads the whole disk under that sandbox, so a read-only folder needs no flag: it
// stays read-only because nothing makes it writable. That fails where a read-only
// folder shares files with a writable one, and wherever the sandbox is off.
//
// What's denied goes in a permission profile, Codex's only way to keep a path from its
// commands. A profile is the whole sandbox, so omni builds it from the person's own:
// the mode, their own profile if they have one, the network and the folders
// sandbox_workspace_write adds or holds back (see codexSandbox). With the sandbox off,
// omni leaves it off and says the deny can't apply. The = keeps each flag to its one
// value.
func codexLimit(r Reach) (Limits, error) {
	var l Limits
	sandbox := readCodexSandbox(r)
	deny, extra, why := codexDenyArgs(sandbox, r.Deny)
	l.Args = append(l.Args, deny...)
	if extra != "" {
		l.Notes = append(l.Notes, extra)
	}
	if why != "" {
		l.Reachable = append(l.Reachable, fmt.Sprintf("Codex's commands can reach %s: %s", listed(r.Deny), why))
	}
	// Codex refuses to start when --add-dir meets a read-only sandbox, so a read-only
	// launch keeps the session's folders read-only, and says so.
	readOnly := sandbox.mode == codexReadOnly && sandbox.extends == ""
	writable := []string{r.Dir}
	var kept []string
	for _, f := range r.Folders {
		if !writes(f) {
			continue
		}
		writable = append(writable, f.Path)
		if f.Path != r.Dir && isDir(f.Path) {
			if readOnly {
				kept = append(kept, f.Path)
				continue
			}
			l.Args = append(l.Args, "--add-dir="+f.Path)
		}
	}
	if len(kept) > 0 {
		l.Notes = append(l.Notes, fmt.Sprintf("Codex runs read-only here, so it can't change %s, "+
			"which this session may change. Start it in workspace-write to let it", listed(kept)))
	}
	var shared, apart []string
	for _, f := range r.Folders {
		if writes(f) || f.Access == event.AccessName {
			continue
		}
		if slices.ContainsFunc(writable, func(w string) bool { return w != "" && overlaps(f.Path, w) }) {
			shared = append(shared, f.Path)
		} else {
			apart = append(apart, f.Path)
		}
	}
	if why := sandbox.off(); why != "" {
		if all := append(shared, apart...); len(all) > 0 {
			l.Gaps = append(l.Gaps, fmt.Sprintf("Codex can't be relied on to keep %s read-only: %s", listed(all), why))
		}
		return l, nil
	}
	if len(shared) > 0 {
		l.Gaps = append(l.Gaps, fmt.Sprintf("Codex can't keep %s read-only, because it shares files with a folder "+
			"this session may change, and Codex's sandbox has no setting for that", listed(shared)))
	}
	return l, nil
}

// codexSandboxOff says why Codex's sandbox won't hold a folder read-only on this
// launch, or "" if it will.
func codexSandboxOff(r Reach) string { return readCodexSandbox(r).off() }

// off says why this sandbox won't hold a folder read-only, or "" if it will. Codex
// starts read-only or workspace-write unless told otherwise, and both hold one.
func (s codexSandbox) off() string {
	switch {
	case s.bypass, s.mode == codexFull && !s.fromConfig:
		return "it was started with its sandbox off"
	case s.sandboxFlag:
		return ""
	case s.unreadable:
		return "omni couldn't read Codex's config to see whether its sandbox is on"
	case s.mode == codexFull:
		return "Codex's config turns its sandbox off"
	case s.extends != "" && s.mode == "":
		return "Codex's config uses a permission profile, which omni doesn't read"
	}
	return ""
}
