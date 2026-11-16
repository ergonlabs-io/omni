package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/config"
	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/keychain/keychaintest"
	"github.com/ergonlabs-io/omni/internal/provider"
	"github.com/ergonlabs-io/omni/internal/skillgen"
	"github.com/ergonlabs-io/omni/internal/skillrec"
)

// The generator uses the model the project's own settings name, and no other: not
// omni.conf's, and never a free provider's.
func TestTheGeneratorUsesTheProjectsOwnModel(t *testing.T) {
	for _, name := range []string{provider.AnthropicKeyEnv, provider.AnthropicTokenEnv, provider.OpenAIKeyEnv} {
		t.Setenv(name, "")
	}
	home := t.TempDir()
	t.Chdir(t.TempDir())
	conf := "[native]\nbackend = \"local\"\nmodel = \"global-model\"\n" + localBackend
	if err := os.WriteFile(config.GlobalConfigPath(home), []byte(conf), 0o600); err != nil {
		t.Fatal(err)
	}
	s := NewProjects(home, nil)
	p, err := s.projects.Create("c1", "shop", []event.Folder{rw(folder(t))})
	if err != nil {
		t.Fatal(err)
	}
	for_ := generatorModel(Models{Home: home})
	if _, err := for_(p.ID); !errors.Is(err, errNoGeneratorModel) {
		t.Fatalf("omni.conf's model isn't the project's choice: %v", err)
	}
	if _, err := s.projects.SetSettings(p.ID, "[native]\nmodel = \"vendor/some-model:free\"\n", -1); err != nil {
		t.Fatal(err)
	}
	if _, err := for_(p.ID); err == nil || !strings.Contains(err.Error(), "free provider") {
		t.Fatalf("%v", err)
	}
	if _, err := s.projects.SetSettings(p.ID, "[native]\nmodel = \"project-model\"\n", -1); err != nil {
		t.Fatal(err)
	}
	m, err := for_(p.ID)
	if err != nil || m.Name() != "project-model" {
		t.Fatalf("%v %v", m, err)
	}
}

// genPane answers the recorder from a short script: open the accounts page, choose
// the account, and mark its balance.
type genPane struct{ queue []map[string]any }

func (f *genPane) Do(_ context.Context, args map[string]any) (json.RawMessage, error) {
	var out any = map[string]any{"on": true}
	switch args["do"] {
	case "drain":
		out = map[string]any{"events": f.queue, "fresh": true}
	case "output":
		out = map[string]any{"seq": 3, "of": 2, "t": 2000,
			"target":  map[string]any{"role": "definition", "name": "$10.00", "matches": 1, "ancestors": []map[string]any{{"role": "region", "name": "Summary", "matches": 1, "matches_within": 1}}},
			"context": map[string]any{"label": "Balance", "region": "Summary"}, "value": "$10.00"}
	}
	b, _ := json.Marshal(out)
	return b, nil
}

type genModel struct {
	answer         string
	asked          int
	block, started chan struct{}
}

func (g *genModel) Name() string      { return "fixture-model" }
func (g *genModel) TakesImages() bool { return false }
func (g *genModel) Generate(context.Context, skillgen.Request) (string, *event.ModelUsage, error) {
	g.asked++
	if g.block != nil {
		g.started <- struct{}{}
		<-g.block
	}
	return g.answer, nil, nil
}

// Through the daemon: what the recording asks the person, then their confirmations
// (the account bound, by the identity key) and the pending version written.
func TestGenerateThroughTheDaemon(t *testing.T) {
	home := t.TempDir()
	store := skillrec.NewStore(home)
	step := func(seq int, kind, path string, extra map[string]any) map[string]any {
		e := map[string]any{"seq": seq, "kind": kind, "t": 1000 + seq*100, "class": "navigate", "path_after": path, "requests": map[string]any{}}
		for k, v := range extra {
			e[k] = v
		}
		return e
	}
	pane := &genPane{queue: []map[string]any{
		step(1, skillrec.KindNavigate, "/accounts", map[string]any{"heading_after": "Accounts"}),
		step(2, skillrec.KindClick, "/accounts/ACC-1234-5678", map[string]any{"heading_after": "Checking",
			"target": map[string]any{"role": "link", "name": "Checking ••5678", "matches": 1, "ancestors": []map[string]any{{"role": "main", "matches": 1, "matches_within": 1}}}}),
	}}
	rec, err := skillrec.Begin(context.Background(), skillrec.Options{Store: store, Project: "prj_a", Skill: "read-balance", URL: "http://127.0.0.1:9/accounts",
		Goal: "Read my checking balance", Pane: pane, Poll: time.Hour, Now: time.Now, Zone: time.UTC})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rec.Drain(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := rec.Output(context.Background(), "balance"); err != nil {
		t.Fatal(err)
	}
	if _, err := rec.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	model := &genModel{answer: `{"steps": [{"seq": 1, "op": "navigate"}, {"seq": 2, "op": "click"}, {"seq": 3, "op": "extract_value", "output": "balance", "type": "money", "within": {"role": "region", "name": "Summary"}}]}`}
	kc := keychaintest.New()
	r := &Recordings{On: func() bool { return true }, Store: store, Keys: kc, Home: home,
		ModelFor: func(event.ProjectID) (skillgen.Model, error) { return model, nil }}
	prep, err := r.PrepareGenerate(context.Background(), "prj_a", rec.ID())
	if err != nil {
		t.Fatal(err)
	}
	if prep.Skill != "read-balance" || prep.Identity == nil || prep.Identity.Bound || prep.Identity.ShownAs != "Checking ••{n}" || prep.Model != "fixture-model" || prep.Pending {
		t.Fatalf("%+v", prep)
	}
	ref := api.SkillRecordRef{RecordingID: rec.ID()}
	// Without the person's yes to the account, nothing is generated and the model isn't asked.
	if _, err := r.Generate(context.Background(), "prj_a", api.SkillGenerateParams{SkillRecordRef: ref}, api.GenSpend{}); !errors.Is(err, skillgen.ErrRefused) || model.asked != 0 {
		t.Fatalf("%v %d", err, model.asked)
	}
	res, err := r.Generate(context.Background(), "prj_a", api.SkillGenerateParams{SkillRecordRef: ref, ConfirmIdentity: true}, api.GenSpend{})
	if err != nil {
		t.Fatal(err)
	}
	if res.Steps != 3 || res.Outputs[0] != "balance" || res.Dir != filepath.Join(home, "projects", "prj_a", "skills", "read-balance", "pending") || len(kc.Items()) != 1 {
		t.Fatalf("%+v %v", res, kc.Items())
	}
	if prep, _ = r.PrepareGenerate(context.Background(), "prj_a", rec.ID()); !prep.Pending || !prep.Identity.Bound {
		t.Fatalf("%+v", prep)
	}
	// Off, nothing is reachable.
	r.On = func() bool { return false }
	if _, err := r.PrepareGenerate(context.Background(), "prj_a", rec.ID()); err == nil {
		t.Fatal("generation answered with recorded skills off")
	}
}

// A free provider's model is refused by any spelling, and so is a router alias on a
// backend that picks the endpoint itself.
func TestFreeTiersAreRefusedHoweverSpelled(t *testing.T) {
	for model, free := range map[string]bool{
		"vendor/some-model:free": true, "Vendor/Some-Model:FREE": true, " vendor/some-model:free ": true, "openrouter/free": true,
		"claude-fixture": false, "vendor/some-model": false,
	} {
		if got := freeTier(model, ""); got != free {
			t.Errorf("freeTier(%q) = %v", model, got)
		}
	}
	for model, free := range map[string]bool{"openrouter/auto": true, "auto": true, "anthropic/claude-x": false} {
		if got := freeTier(model, "https://openrouter.ai/api/v1"); got != free {
			t.Errorf("on openrouter, freeTier(%q) = %v", model, got)
		}
	}
}

// One generation per project at a time: a second, while the first's call is out, is
// refused, and refused before any call, it leaves the recording's pictures alone.
func TestOneGenerationPerProject(t *testing.T) {
	home := t.TempDir()
	store := skillrec.NewStore(home)
	r := &Recordings{On: func() bool { return true }, Store: store, Keys: keychaintest.New(), Home: home}
	model := &genModel{answer: `{"steps": []}`}
	r.ModelFor = func(event.ProjectID) (skillgen.Model, error) { return model, nil }
	ref := api.SkillRecordRef{RecordingID: "rec_0123456789abcdef"}
	done := make(chan error, 1)
	// The first holds the slot while its call is out; its recording needn't exist for
	// that, as the slot is taken first.
	r.startGenerating("prj_a")
	if _, err := r.Generate(context.Background(), "prj_a", api.SkillGenerateParams{SkillRecordRef: ref}, api.GenSpend{}); !errors.Is(err, skillgen.ErrBusy) {
		t.Fatalf("%v", err)
	}
	go func() {
		_, err := r.Generate(context.Background(), "prj_b", api.SkillGenerateParams{SkillRecordRef: ref}, api.GenSpend{})
		done <- err
	}()
	if err := <-done; errors.Is(err, skillgen.ErrBusy) {
		t.Fatal("another project's generation was held up")
	}
	r.doneGenerating("prj_a")
	if !r.startGenerating("prj_a") {
		t.Fatal("the slot wasn't given back")
	}
}
