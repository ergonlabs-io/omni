package pdfeval_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/pdfeval"
)

// corpus is every case this machine can run.
func corpus(t *testing.T, e *pdfeval.Env) []pdfeval.Case {
	t.Helper()
	cases := pdfeval.Generated()
	if len(e.Tesseract) > 0 {
		scans, err := pdfeval.Scans(context.Background(), e)
		if err != nil {
			t.Fatal(err)
		}
		cases = append(cases, scans...)
	}
	if dir := os.Getenv("OMNI_PDFEVAL_PUBLIC"); dir != "" {
		pub, err := pdfeval.LoadPublic(dir)
		if err != nil {
			t.Fatal(err)
		}
		cases = append(cases, pub...)
	}
	return cases
}

// TestPlanOfRealRun prints what a real-model run would ask and cost, from the
// text the arms show. It reaches no model and reads no key. OMNI_PDFEVAL_PLAN is
// the model's price per million tokens, input then output, as "3,15"; "0,0" is a free model.
func TestPlanOfRealRun(t *testing.T) {
	price := os.Getenv("OMNI_PDFEVAL_PLAN")
	if price == "" {
		t.Skip("OMNI_PDFEVAL_PLAN is not set")
	}
	in, out, ok := strings.Cut(price, ",")
	inP, err1 := strconv.ParseFloat(in, 64)
	outP, err2 := strconv.ParseFloat(out, 64)
	if !ok || err1 != nil || err2 != nil {
		t.Fatalf("OMNI_PDFEVAL_PLAN is %q: want input,output dollars per million tokens", price)
	}
	e := newEnv(t)
	rep := run(t, e, corpus(t, e))
	pl := pdfeval.PlanRun(rep, 60_000)
	fmt.Printf("real run: %d calls over %d arms, about %d input and %d output tokens: $%.2f at $%g/$%g per million\n",
		pl.Calls, pl.Arms, pl.InToks, pl.OutToks, pl.Cost(inP, outP), inP, outP)
}

// TestRealRun asks a real model every question under every arm. It is the
// person's own switch (D62): without OMNI_PDFEVAL_REAL=1 it skips, and nothing
// reaches a model. The documents are generated files, so nothing of anyone's is
// sent, and the key is read from the variable OMNI_PDFEVAL_KEY_ENV names.
//
//	OMNI_PDFEVAL_REAL=1 OMNI_PDFEVAL_URL=https://openrouter.ai/api/v1 \
//	OMNI_PDFEVAL_MODEL=<model> OMNI_PDFEVAL_KEY_ENV=OPENROUTER_API_KEY \
//	OMNI_PDFEVAL_OUT=<empty dir> go test ./internal/pdfeval -run TestRealRun -v -timeout 3h
func TestRealRun(t *testing.T) {
	cfg, err := pdfeval.RealConfigFromEnv(os.Getenv)
	if err != nil {
		t.Skip(err)
	}
	e := newEnv(t)
	rep, err := pdfeval.Run(context.Background(), e, corpus(t, e), pdfeval.Arms, []pdfeval.Reader{cfg.Chat})
	var md bytes.Buffer
	rep.Markdown(&md)
	js, _ := json.MarshalIndent(rep, "", " ")
	os.WriteFile(filepath.Join(cfg.Out, "real-answers.json"), js, 0o644)
	os.WriteFile(filepath.Join(cfg.Out, "real-summary.md"), md.Bytes(), 0o644)
	t.Log(md.String())
	if err != nil {
		t.Fatalf("stopped part way (answers so far are written): %v", err)
	}
}
