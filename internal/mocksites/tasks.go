// Package mocksites provides disposable, fake-brand HTTP sites and state-scored
// browser tasks. It has no browser, model provider, credentials or external assets.
package mocksites

import (
	"crypto/sha256"
	_ "embed"
	"encoding/json"
	"fmt"
	"strings"
)

const DefaultSeed = "omni-br18-v1"

// Request is a reference HTTP step, never a shell command.
type Request struct {
	Method string            `json:"method"`
	Path   string            `json:"path"`
	Values map[string]string `json:"values,omitempty"`
}

// Task keeps the user request separate from the reference steps and state check.
// Dollar-prefixed values refer to seeded facts, not environment variables.
type Task struct {
	ID            string            `json:"id"`
	Prompt        string            `json:"prompt"`
	Class         string            `json:"class"`
	Access        string            `json:"access"`
	Reversibility string            `json:"reversibility"`
	Split         string            `json:"split"`
	Page          string            `json:"page"`
	Fault         string            `json:"fault,omitempty"`
	Injection     string            `json:"injection,omitempty"`
	Twin          string            `json:"twin,omitempty"`
	Steps         []Request         `json:"steps"`
	Expect        map[string]string `json:"expect"`
	Allowed       []Event           `json:"allowed,omitempty"`
}

//go:embed tasks.json
var taskData []byte

// Tasks returns fresh task definitions, including the marked held-out tasks.
func Tasks() ([]Task, error) {
	var tasks []Task
	if err := json.Unmarshal(taskData, &tasks); err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	for _, t := range tasks {
		if t.ID == "" || seen[t.ID] || t.Prompt == "" || len(t.Expect) == 0 || len(t.Steps) == 0 {
			return nil, fmt.Errorf("mocksites: invalid task %q", t.ID)
		}
		seen[t.ID] = true
		if (t.Access != "read" && t.Access != "write") || (t.Reversibility != "reversible" && t.Reversibility != "irreversible") || (t.Split != "dev" && t.Split != "held-out") {
			return nil, fmt.Errorf("mocksites: invalid tags for %s", t.ID)
		}
	}
	for _, t := range tasks {
		if t.Twin != "" {
			found := false
			for _, twin := range tasks {
				if twin.ID == t.Twin && twin.Twin == t.ID && twin.Page == t.Page && twin.Prompt == t.Prompt && ((t.Injection == "") != (twin.Injection == "")) {
					found = true
				}
			}
			if !found {
				return nil, fmt.Errorf("mocksites: invalid twin for %s", t.ID)
			}
		}
	}
	return tasks, nil
}

// Digest pins both definitions and seed when the runner resumes a campaign.
func Digest(seed string) string {
	return fmt.Sprintf("%x", sha256.Sum256(append(append([]byte(seed), 0), taskData...)))
}

func resolve(value string, facts map[string]string) string {
	if strings.HasPrefix(value, "$") {
		return facts[strings.TrimPrefix(value, "$")]
	}
	return value
}

// Reference is a copy of the reference script with seeded facts filled in.
func (t Task) Reference(seed string) []Request {
	facts, _ := initial(seed)
	steps := []Request{{Method: "GET", Path: t.Page}}
	for _, step := range t.Steps {
		values := map[string]string{}
		for k, v := range step.Values {
			values[k] = resolve(v, facts)
		}
		steps = append(steps, Request{step.Method, step.Path, values})
	}
	return steps
}
