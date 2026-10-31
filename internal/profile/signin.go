package profile

import (
	"encoding/json"
	"regexp"
	"strings"
)

// SignIn is what an agent says about its own login. It holds only these fields: the
// status commands also print an email and an organisation, and a masked key, and
// omni has no use for any of them.
type SignIn struct {
	Known    bool   // the agent gave an answer omni could read
	SignedIn bool   //
	Method   string // how, in the agent's words: "claude.ai", "chatgpt", "api_key"
	Plan     string // the subscription, if the agent says
}

// plainWord is what may pass from an agent's output into a result.
var plainWord = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,39}$`)

func word(s string) string {
	if plainWord.MatchString(s) {
		return s
	}
	return ""
}

// parseClaudeStatus reads `claude auth status --json`, which prints the same shape
// signed in or out.
func parseClaudeStatus(output string) SignIn {
	var got struct {
		LoggedIn         *bool  `json:"loggedIn"`
		AuthMethod       string `json:"authMethod"`
		SubscriptionType string `json:"subscriptionType"`
	}
	if json.Unmarshal([]byte(output), &got) != nil || got.LoggedIn == nil {
		return SignIn{}
	}
	if !*got.LoggedIn {
		return SignIn{Known: true}
	}
	return SignIn{Known: true, SignedIn: true, Method: word(got.AuthMethod), Plan: word(got.SubscriptionType)}
}

// parseCodexStatus reads `codex login status`, which is one line of text: "Logged
// in using ChatGPT", "Logged in using an API key - sk-***", or "Not logged in".
func parseCodexStatus(output string) SignIn {
	line := strings.ToLower(strings.TrimSpace(output))
	switch {
	case strings.HasPrefix(line, "not logged in"):
		return SignIn{Known: true}
	case strings.HasPrefix(line, "logged in using chatgpt"):
		return SignIn{Known: true, SignedIn: true, Method: "chatgpt"}
	case strings.HasPrefix(line, "logged in using an api key"):
		return SignIn{Known: true, SignedIn: true, Method: "api_key"}
	case strings.HasPrefix(line, "logged in"):
		return SignIn{Known: true, SignedIn: true}
	}
	return SignIn{}
}
