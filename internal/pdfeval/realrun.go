package pdfeval

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

// This file prepares the real-model run and never starts one. A real model is
// reached only by a person who sets the switch in the environment (see
// RealConfigFromEnv), under D62: the key is their own, on their machine, by the
// name of the variable that holds it. Nothing here reads a key at import time,
// prints one, or writes one anywhere; the documents are generated files, so no
// one's own document is ever sent.

// Chat is a reader that asks a model over an OpenAI-compatible chat endpoint,
// which OpenRouter and most local servers speak.
type Chat struct {
	// URL is the base, such as https://openrouter.ai/api/v1. It must be https
	// and hold no credential.
	URL   string
	Model string
	// KeyEnv names the environment variable holding the key. The key is read
	// for each call and goes in one header.
	KeyEnv string
	Client *http.Client
	// MaxChars cuts a prompt, so a long file can't run a cost up unseen.
	MaxChars int
}

// Name implements Reader.
func (c Chat) Name() string { return "model-" + c.Model }

// system is what the model is told. It is the same for every arm: the arms
// differ in the document text, never in the instructions.
const system = "You answer questions about a document the user shows you. Reply with only the answer, copied exactly from the document where it quotes a figure or a code. If the document does not say, reply: not stated."

// Answer implements Reader.
func (c Chat) Answer(ctx context.Context, seen *Seen, q Question) (string, error) {
	if err := c.check(); err != nil {
		return "", err
	}
	doc := seen.Prompt
	if c.MaxChars > 0 && len(doc) > c.MaxChars {
		doc = doc[:c.MaxChars]
	}
	body, _ := json.Marshal(map[string]any{
		"model": c.Model, "temperature": 0, "max_tokens": 80,
		"messages": []map[string]string{
			{"role": "system", "content": system},
			{"role": "user", "content": "Document:\n<<<\n" + doc + "\n>>>\n\nQuestion: " + q.Ask},
		},
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimSuffix(c.URL, "/")+"/chat/completions", bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	key := os.Getenv(c.KeyEnv)
	req.Header.Set("Authorization", "Bearer "+key)
	hc := c.Client
	if hc == nil {
		hc = &http.Client{Timeout: 2 * time.Minute}
	}
	resp, err := hc.Do(req)
	if err != nil {
		return "", scrub(err.Error(), key)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK {
		return "", scrub(fmt.Sprintf("%s answered %d: %s", c.Model, resp.StatusCode, oneLine(string(raw))), key)
	}
	var out struct {
		Choices []struct {
			Message struct{ Content string } `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(raw, &out); err != nil || len(out.Choices) == 0 {
		return "", fmt.Errorf("pdfeval: %s gave an answer that isn't a chat completion", c.Model)
	}
	return strings.TrimSpace(out.Choices[0].Message.Content), nil
}

func scrub(msg, key string) error {
	if key != "" {
		msg = strings.ReplaceAll(msg, key, "[redacted]")
	}
	return errors.New(msg)
}

func (c Chat) check() error {
	u, err := url.Parse(c.URL)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.RawQuery != "" {
		return fmt.Errorf("pdfeval: the model URL must be an https base with no credential or query")
	}
	if c.Model == "" || c.KeyEnv == "" || os.Getenv(c.KeyEnv) == "" {
		return fmt.Errorf("pdfeval: a real run needs a model and the key in the environment variable KeyEnv names")
	}
	return nil
}

// RealConfig is a real run's settings.
type RealConfig struct {
	Chat
	// Out is where the answers are written, as JSON.
	Out string
	// Repeats is how many times each question is asked. A free model may be
	// rate-limited, so the default is one.
	Repeats int
}

// RealSwitch is the environment variable that turns a real run on. The person
// whose key it is sets it, in their own shell.
const RealSwitch = "OMNI_PDFEVAL_REAL"

// RealConfigFromEnv reads a real run's settings, or says why there is none.
// Without RealSwitch=1 there is none, and nothing else is looked at.
func RealConfigFromEnv(getenv func(string) string) (*RealConfig, error) {
	if getenv(RealSwitch) != "1" {
		return nil, fmt.Errorf("%s is not 1: a real-model run is the person's switch, under D62", RealSwitch)
	}
	cfg := &RealConfig{Chat: Chat{
		URL: getenv("OMNI_PDFEVAL_URL"), Model: getenv("OMNI_PDFEVAL_MODEL"),
		KeyEnv: getenv("OMNI_PDFEVAL_KEY_ENV"), MaxChars: 60_000,
	}, Out: getenv("OMNI_PDFEVAL_OUT"), Repeats: 1}
	if cfg.KeyEnv == "" {
		cfg.KeyEnv = "OPENROUTER_API_KEY"
	}
	if cfg.Out == "" {
		return nil, fmt.Errorf("OMNI_PDFEVAL_OUT names where the answers go")
	}
	if err := cfg.check(); err != nil {
		return nil, err
	}
	return cfg, nil
}

// Plan is what a real run would cost, from the text the arms showed.
type Plan struct {
	Arms    int
	Calls   int
	InToks  int
	OutToks int
}

// Per-call overhead, in tokens: the system prompt, the question and the
// wrappers; and the answer, which is capped at 80 and runs short.
const (
	overheadToks = 110
	answerToks   = 25
	charsPerTok  = 3.5
)

// PlanRun estimates a run that asks every question once of every arm once, from
// a report made with any reader: its Prompts and Answers are the whole input.
func PlanRun(rep *Report, maxChars int) Plan {
	if len(rep.Answers) == 0 {
		return Plan{}
	}
	first := rep.Answers[0].Reader
	size := map[string]int{}
	for _, p := range rep.Prompts {
		n := p.Chars
		if maxChars > 0 && n > maxChars {
			n = maxChars
		}
		size[string(p.Arm)+"/"+p.Case] = n
	}
	var pl Plan
	arms := map[Arm]bool{}
	for _, a := range rep.Answers {
		if a.Reader != first {
			continue
		}
		pl.Calls++
		arms[a.Arm] = true
		pl.InToks += int(float64(size[string(a.Arm)+"/"+a.Case])/charsPerTok) + overheadToks
		pl.OutToks += answerToks
	}
	pl.Arms = len(arms)
	return pl
}

// Cost is the run's cost in dollars at per-million-token prices.
func (p Plan) Cost(inPerM, outPerM float64) float64 {
	return float64(p.InToks)/1e6*inPerM + float64(p.OutToks)/1e6*outPerM
}
