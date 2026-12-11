package skillrec

import (
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sync"
	"time"

	"github.com/ergonlabs-io/omni/internal/event"
)

// Pane is the practice browser's record op, as a firstparty.Viewer has it: the
// daemon's own hand on the browser, which no session's tool can name.
type Pane interface {
	Do(ctx context.Context, args map[string]any) (json.RawMessage, error)
}

// Options are one recording's.
type Options struct {
	Store   *Store
	Project event.ProjectID
	Skill   string
	// URL is where it starts, on a practice site; How is how the person got there:
	// typed, link_from_outside or bookmark.
	URL string
	How string
	// Site names the shipped practice site URL is on, when it is one: a run starts
	// that site again, wherever it is then.
	Site string
	// Goal is the person's sentence of what the workflow is for.
	Goal string
	Pane Pane
	// Now and Zone are the person's clock, for derivations such as today.
	Now  func() time.Time
	Zone *time.Location
	// Poll is how often whole steps are fetched. Zero is 150 ms.
	Poll time.Duration
}

// Recorder is a recording in progress.
type Recorder struct {
	o       Options
	r       *Recording
	mu      sync.Mutex
	after   int // the last step taken from the browser
	drops   int // the last take-back taken
	last    int // the last step kept, for a mark or a note
	t0      int64
	steps   int
	writes  []int
	signin  bool
	paused  bool
	kept    map[int]bool
	noFrame map[int]bool
	stop    chan struct{}
	done    chan struct{}
	err     error
	// abort is a recording whose person went: it stops interrupted.
	abort bool
}

var hows = []string{"typed", "link_from_outside", "bookmark"}

// Begin starts recording: a recording in the store, its key, and the browser opened at
// the start with the listeners in place, held by the person.
func Begin(ctx context.Context, o Options) (*Recorder, error) {
	if o.Store == nil || o.Pane == nil {
		return nil, errors.New("skillrec: a recording needs a store and a browser")
	}
	if o.How == "" {
		o.How = "typed"
	}
	if !slices.Contains(hows, o.How) {
		return nil, fmt.Errorf("how the start was reached is one of %v", hows)
	}
	u, err := url.Parse(o.URL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, errors.New("a recording starts at an http address")
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Zone == nil {
		o.Zone = time.Local
	}
	if o.Poll <= 0 {
		o.Poll = 150 * time.Millisecond
	}
	r, err := o.Store.create(o.Project, o.Skill, u.Scheme+"://"+u.Host, o.Site, o.How)
	if err != nil {
		return nil, err
	}
	rec := &Recorder{o: o, r: r, kept: map[int]bool{}, noFrame: map[int]bool{}, stop: make(chan struct{}), done: make(chan struct{})}
	if g := clean(o.Goal); g != "" {
		if err := r.append(entry{Op: "goal", Goal: g}); err != nil {
			return nil, rec.fail(err)
		}
	}
	if _, err := o.Pane.Do(ctx, map[string]any{"op": "start"}); err != nil {
		return nil, rec.fail(err)
	}
	if _, err := o.Pane.Do(ctx, map[string]any{"op": "record", "do": "start", "key": hex.EncodeToString(r.key), "url": o.URL}); err != nil {
		return nil, rec.fail(err)
	}
	go rec.loop()
	return rec, nil
}

// fail ends a recording that never got going: it is interrupted, with what it has.
func (rec *Recorder) fail(err error) error {
	_, _ = rec.r.finish(StateInterrupted)
	return err
}

// ID is the recording's.
func (rec *Recorder) ID() string { return rec.r.ID() }

func (rec *Recorder) loop() {
	defer close(rec.done)
	t := time.NewTicker(rec.o.Poll)
	defer t.Stop()
	for {
		select {
		case <-rec.stop:
			return
		case <-t.C:
		}
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		_, err := rec.drain(ctx)
		cancel()
		rec.mu.Lock()
		rec.err = err
		rec.mu.Unlock()
	}
}

// wire is what the driver sends of a step.
type wire struct {
	Seq          int               `json:"seq"`
	Kind         string            `json:"kind"`
	T            int64             `json:"t"`
	Class        string            `json:"class"`
	PathAfter    string            `json:"path_after"`
	HeadingAfter string            `json:"heading_after"`
	Requests     Requests          `json:"requests"`
	Scrolls      int               `json:"scrolls"`
	IdleMs       int64             `json:"idle_ms"`
	How          string            `json:"how"`
	Target       *wireTarget       `json:"target"`
	Under        bool              `json:"under"`
	Excerpt      json.RawMessage   `json:"excerpt"`
	Attrs        map[string]string `json:"attrs"`
	Secret       bool              `json:"secret"`
	Value        *string           `json:"value"`
	Option       *string           `json:"option"`
	ValueHMAC    string            `json:"value_hmac"`
	Link         *struct {
		PageTextAfter int `json:"page_text_after"`
	} `json:"link"`
	On     *bool  `json:"on"`
	Origin string `json:"origin"`
}

type wireTarget struct {
	Role      string `json:"role"`
	Name      string `json:"name"`
	Matches   int    `json:"matches"`
	Ancestors []struct {
		Role          string `json:"role"`
		Name          string `json:"name"`
		Matches       int    `json:"matches"`
		MatchesWithin int    `json:"matches_within"`
	} `json:"ancestors"`
	Row *struct {
		Position int      `json:"position"`
		Count    int      `json:"count"`
		Headers  []string `json:"headers"`
		Cells    []string `json:"cells"`
	} `json:"row"`
}

type drained struct {
	On      bool   `json:"on"`
	Paused  bool   `json:"paused"`
	Pending int    `json:"pending"`
	Fresh   bool   `json:"fresh"`
	Signin  bool   `json:"signin"`
	Events  []wire `json:"events"`
	Drops   []struct {
		N          int   `json:"n"`
		Seqs       []int `json:"seqs"`
		FramesOnly []int `json:"frames_only"`
	} `json:"drops"`
	Frames []int `json:"frames"`
}

var (
	roleWord   = regexp.MustCompile(`^[a-z]{1,40}$`)
	hmacHex    = regexp.MustCompile(`^[0-9a-f]{64}$`)
	classes    = []string{"read", "navigate", "type", "download", "submit", "signin", "security", "delete", "pay", "captcha", "trade"}
	kinds      = []string{KindNavigate, KindClick, KindType, KindSelect, KindCheck, KindSubmit, KindSignin}
	navHows    = []string{"back", "forward", "reload", "typed"}
	attrName   = regexp.MustCompile(`^data-[a-z0-9-]{1,40}$`)
	outputName = regexp.MustCompile(`^[a-z][a-z0-9_]{0,62}$`)
)

// Status is where a recording is.
type Status struct {
	ID         string `json:"id"`
	Steps      int    `json:"steps"`
	WriteSteps []int  `json:"write_steps,omitempty"`
	LastSeq    int    `json:"last_seq"`
	Paused     bool   `json:"paused"`
	Signin     bool   `json:"signin"`
	Pending    int    `json:"pending"`
	Fresh      bool   `json:"fresh"`
}

// Drain takes every whole step the browser has, now. The loop does this on its own;
// a caller that needs to know the trace is up to date calls it too.
func (rec *Recorder) Drain(ctx context.Context) (Status, error) { return rec.drain(ctx) }

func (rec *Recorder) drain(ctx context.Context) (Status, error) {
	rec.mu.Lock()
	defer rec.mu.Unlock()
	if rec.r.j == nil {
		return rec.status(drained{}), nil
	}
	for {
		raw, err := rec.o.Pane.Do(ctx, map[string]any{"op": "record", "do": "drain", "after": rec.after, "drops_after": rec.drops})
		if err != nil {
			return Status{}, err
		}
		var d drained
		if err := json.Unmarshal(raw, &d); err != nil {
			return Status{}, fmt.Errorf("the browser's steps couldn't be read: %w", err)
		}
		rec.signin = d.Signin
		// Take-backs first: they are about steps already here.
		for _, dr := range d.Drops {
			if dr.N <= rec.drops {
				continue
			}
			for _, seq := range dr.Seqs {
				rec.r.forget(seq, false)
				if rec.kept[seq] {
					delete(rec.kept, seq)
					rec.steps--
					rec.writes = slices.DeleteFunc(rec.writes, func(x int) bool { return x == seq })
				}
			}
			for _, seq := range dr.FramesOnly {
				rec.r.forget(seq, true)
			}
			if len(dr.Seqs) > 0 {
				// The journal is written again without them: a sign-in's steps keep
				// nothing, not even their targets or HMACs.
				if err := rec.r.unwrite(dr.Seqs); err != nil {
					return Status{}, err
				}
			}
			if len(dr.FramesOnly) > 0 {
				if err := rec.r.append(entry{Op: "unframe", Seqs: dr.FramesOnly}); err != nil {
					return Status{}, err
				}
			}
			// Taken in only once it is applied, so a failure leaves it for the next drain.
			rec.drops = dr.N
		}
		for _, w := range d.Events {
			if w.Seq <= rec.after {
				continue
			}
			if err := rec.take(w); err != nil {
				// Not taken: its captures go, and the next drain asks for it again.
				rec.r.forget(w.Seq, false)
				return Status{}, err
			}
			rec.after = w.Seq
		}
		// Every frame the browser holds is fetched, so none waits there: one the trace
		// doesn't want is fetched and thrown away.
		for _, seq := range d.Frames {
			if err := rec.frame(ctx, seq, rec.kept[seq] && !rec.noFrame[seq]); err != nil {
				return Status{}, err
			}
		}
		if len(d.Events) < 64 {
			return rec.status(d), nil
		}
	}
}

func (rec *Recorder) status(d drained) Status {
	return Status{ID: rec.r.ID(), Steps: rec.steps, WriteSteps: slices.Clone(rec.writes), LastSeq: rec.last, Paused: rec.paused, Signin: rec.signin, Pending: d.Pending, Fresh: d.Fresh}
}

// take turns a step from the browser into the trace's: only sanitised attributes stay,
// and every literal becomes a capture.
func (rec *Recorder) take(w wire) error {
	r := rec.r
	if !slices.Contains(kinds, w.Kind) {
		return nil
	}
	if rec.t0 == 0 {
		rec.t0 = w.T
	}
	e := Event{Seq: w.Seq, TMs: max(0, w.T-rec.t0), Kind: w.Kind}
	if w.Kind == KindSignin {
		if u, err := url.Parse(w.Origin); err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != "" {
			e.Origin = u.Scheme + "://" + u.Host
		}
		return rec.keep(e, nil)
	}
	if slices.Contains(classes, w.Class) {
		e.DriverClass = w.Class
	}
	if w.Target != nil {
		t, noFrame, err := rec.target(w.Seq, w.Target)
		if err != nil {
			return err
		}
		e.Target = t
		if noFrame {
			rec.noFrame[w.Seq] = true
		}
	}
	e.UnderDescribed = w.Under
	if tmpl, names, ids := template(w.PathAfter); tmpl != "" {
		e.URLAfter = tmpl
		for i, id := range ids {
			ref, err := r.idCapture(w.Seq, id)
			if err != nil {
				return err
			}
			if e.URLTemplateVars == nil {
				e.URLTemplateVars = map[string]string{}
			}
			e.URLTemplateVars[names[i]] = ref
		}
	}
	if h, ref, err := r.pageText(w.Seq, "heading", w.HeadingAfter); err != nil {
		return err
	} else if h != "" {
		e.HeadingAfter, e.HeadingRef = h, ref
	}
	req := w.Requests
	e.Requests = &Requests{NonGet: max(0, req.NonGet), Aborted: max(0, req.Aborted), OffOrigin: max(0, req.OffOrigin)}
	e.Write = req.NonGet > 0
	// The first navigation is the start, whose how is the person's word, in Start.
	if w.Kind == KindNavigate && slices.Contains(navHows, w.How) && rec.steps > 0 {
		e.How = w.How
	}
	if w.Scrolls > 0 || w.IdleMs > 1500 {
		e.Hints = &Hints{Scrolls: w.Scrolls, WaitMs: w.IdleMs}
	}
	var props []Proposal
	switch w.Kind {
	case KindType:
		if w.Secret || w.Value == nil {
			e.Secret = w.Secret
			// The browser held the value back, as a secret's or a sign-in page's: the
			// keyframe would show what was typed into the field.
			rec.noFrame[w.Seq] = true
			break
		}
		// The browser's detection is best-effort, so the daemon decides too: a value is
		// withheld unless it is known not to be a secret (plainValue). Withheld, it is
		// kept as nothing: no capture, no HMAC (a code's would be found by trying them
		// all) and no keyframe.
		if !plainValue(*w.Value) {
			e.ValueWithheld = true
			rec.noFrame[w.Seq] = true
			break
		}
		ref, err := r.capture(w.Seq, "lit", *w.Value)
		if err != nil {
			return err
		}
		e.ValueRef = ref
		if hmacHex.MatchString(w.ValueHMAC) {
			e.ValueHMAC = w.ValueHMAC
		}
		if w.Link != nil && w.Link.PageTextAfter >= 0 {
			props = append(props, Proposal{Seq: w.Seq, Kind: "link", AfterSeq: w.Link.PageTextAfter})
		}
		for _, tag := range derivations(*w.Value, rec.o.Now().In(rec.o.Zone)) {
			props = append(props, Proposal{Seq: w.Seq, Kind: "derivation", Tag: tag})
		}
	case KindSelect:
		// An option is the page's own label, so only the shape scan applies to it. A
		// secret <select> (a card's expiry month, say) keeps nothing, as a secret field.
		if w.Secret {
			e.Secret = true
			rec.noFrame[w.Seq] = true
		} else if w.Option != nil && sensitiveValue(*w.Option) {
			e.ValueWithheld = true
			rec.noFrame[w.Seq] = true
		} else if w.Option != nil {
			ref, err := r.capture(w.Seq, "opt", *w.Option)
			if err != nil {
				return err
			}
			e.OptionRef = ref
		}
	case KindCheck:
		if w.On != nil {
			on := *w.On
			e.On = &on
		}
	}
	if len(w.Excerpt) > 0 && string(w.Excerpt) != "null" {
		ref, err := r.capture(w.Seq, "excerpt", w.Excerpt)
		if err != nil {
			return err
		}
		e.ExcerptRef = ref
	}
	for _, name := range sortedKeys(w.Attrs) {
		if !attrName.MatchString(name) || w.Attrs[name] == "" {
			continue
		}
		ref, err := r.capture(w.Seq, "attr", w.Attrs[name])
		if err != nil {
			return err
		}
		if e.Attrs == nil {
			e.Attrs = map[string]string{}
		}
		e.Attrs[name] = ref
	}
	return rec.keep(e, props)
}

func (rec *Recorder) keep(e Event, props []Proposal) error {
	// One line, so a step and its proposals are whole together or not at all.
	if err := rec.r.append(entry{Op: "event", Event: &e, Proposals: props}); err != nil {
		return err
	}
	rec.kept[e.Seq] = true
	if e.Kind != KindSignin {
		rec.steps++
		rec.last = e.Seq
	}
	if e.Write {
		rec.writes = append(rec.writes, e.Seq)
	}
	return nil
}

// target is a driver's target as the trace keeps it. A page's text that holds a
// digit (an amount, a date, the last digits of an account) is kept with each run of
// digits as {n}, and the whole text as a capture; one the scans refuse is Withheld. A
// row's cells are a capture; its header names stay, scanned and with digits masked.
func (rec *Recorder) target(seq int, w *wireTarget) (*Target, bool, error) {
	noFrame := longDigits(w.Name)
	t := &Target{Ancestors: []Ancestor{}, MatchesAtRecord: max(0, w.Matches)}
	if roleWord.MatchString(w.Role) {
		t.Role = w.Role
	}
	name, ref, err := rec.r.pageText(seq, "name", w.Name)
	if err != nil {
		return nil, false, err
	}
	t.Name, t.NameRef = name, ref
	if name == Withheld {
		noFrame = true
	}
	for _, a := range w.Ancestors {
		if !roleWord.MatchString(a.Role) {
			continue
		}
		name, ref, err := rec.r.pageText(seq, "name", a.Name)
		if err != nil {
			return nil, false, err
		}
		t.Ancestors = append(t.Ancestors, Ancestor{Role: a.Role, Name: name, NameRef: ref, Matches: max(0, a.Matches), MatchesWithin: max(0, a.MatchesWithin)})
	}
	if w.Row != nil {
		row := &Row{Position: max(0, w.Row.Position), Count: max(0, w.Row.Count)}
		for _, h := range w.Row.Headers {
			row.Headers = append(row.Headers, maskDigits(clean(h)))
		}
		if len(w.Row.Cells) > 0 {
			ref, err := rec.r.capture(seq, "row", w.Row.Cells)
			if err != nil {
				return nil, false, err
			}
			row.CellsRef = ref
		}
		t.Row = row
	}
	return t, noFrame, nil
}

// frame fetches a step's keyframe, masks it, and keeps the masked bytes only.
func (rec *Recorder) frame(ctx context.Context, seq int, want bool) error {
	raw, err := rec.o.Pane.Do(ctx, map[string]any{"op": "record", "do": "frame", "seq": seq})
	if err != nil || !want {
		return err
	}
	var f struct {
		None    bool   `json:"none"`
		PNG     string `json:"png"`
		Width   int    `json:"width"`
		Height  int    `json:"height"`
		Allowed Rect   `json:"allowed"`
		Remove  []Rect `json:"remove"`
	}
	if err := json.Unmarshal(raw, &f); err != nil || f.None {
		return nil
	}
	data, err := base64.StdEncoding.DecodeString(f.PNG)
	if err != nil {
		return nil
	}
	masked, err := mask(data, f.Width, f.Height, f.Allowed, f.Remove)
	if err != nil {
		return nil
	}
	path := filepath.Join(framesDir(rec.r.dir), fmt.Sprintf("%d.png", seq))
	if err := writeFile(path, masked); err != nil {
		return err
	}
	return rec.r.append(entry{Op: "frame", Seq: seq, Ref: fmt.Sprintf("frame:%d", seq)})
}

// Note pins the person's words to the last step.
func (rec *Recorder) Note(text string) error {
	rec.mu.Lock()
	defer rec.mu.Unlock()
	t := clean(text)
	if t == "" {
		return errors.New("a note needs some words")
	}
	return rec.r.append(entry{Op: "note", Note: &Note{Seq: rec.last, By: "person", Text: t}})
}

// Mistake marks the last step as a mistake, by the person.
func (rec *Recorder) Mistake() (int, error) {
	rec.mu.Lock()
	defer rec.mu.Unlock()
	if rec.last == 0 {
		return 0, errors.New("there is no step yet to mark")
	}
	return rec.last, rec.r.append(entry{Op: "mark", Mark: &Mark{Seq: rec.last, Kind: "mistake", By: "person", Confirmed: true}})
}

// Output marks the element the person last clicked as an output, by their name for it.
func (rec *Recorder) Output(ctx context.Context, name string) (int, error) {
	if !outputName.MatchString(name) {
		return 0, errors.New("an output's name is lower-case letters, digits and underscores, starting with a letter")
	}
	if _, err := rec.drain(ctx); err != nil {
		return 0, err
	}
	rec.mu.Lock()
	defer rec.mu.Unlock()
	raw, err := rec.o.Pane.Do(ctx, map[string]any{"op": "record", "do": "output"})
	if err != nil {
		return 0, err
	}
	var o struct {
		Seq     int         `json:"seq"`
		Of      int         `json:"of"`
		T       int64       `json:"t"`
		Target  *wireTarget `json:"target"`
		Context struct {
			Label        string `json:"label"`
			Region       string `json:"region"`
			PeriodText   string `json:"period_text"`
			CurrencyText string `json:"currency_text"`
		} `json:"context"`
		Value string `json:"value"`
	}
	// The mark's number is the browser's, from the steps' own count, so it sits in
	// order among them. It is never a step, so draining needn't know it.
	if err := json.Unmarshal(raw, &o); err != nil || o.Target == nil || o.Seq <= 0 || rec.kept[o.Seq] {
		return 0, errors.New("the browser couldn't say what was clicked")
	}
	t, _, err := rec.target(o.Seq, o.Target)
	if err != nil {
		return 0, err
	}
	ctxOut := &OutputContext{}
	for _, f := range []struct {
		name, text string
		to         *string
	}{{"label", o.Context.Label, &ctxOut.Label}, {"region", o.Context.Region, &ctxOut.Region}, {"period_text", o.Context.PeriodText, &ctxOut.PeriodText}, {"currency_text", o.Context.CurrencyText, &ctxOut.CurrencyText}} {
		shown, ref, err := rec.r.pageText(o.Seq, "context", f.text)
		if err != nil {
			return 0, err
		}
		*f.to = shown
		if ref != "" {
			if ctxOut.Refs == nil {
				ctxOut.Refs = map[string]string{}
			}
			ctxOut.Refs[f.name] = ref
		}
	}
	if o.Value != "" {
		ref, err := rec.r.capture(o.Seq, "out", o.Value)
		if err != nil {
			return 0, err
		}
		ctxOut.ValueRef = ref
	}
	e := Event{Seq: o.Seq, TMs: max(0, o.T-rec.t0), Kind: KindMarkOutput, Target: t, Output: name, Context: ctxOut, OfSeq: o.Of}
	if err := rec.r.append(entry{Op: "event", Event: &e}); err != nil {
		return 0, err
	}
	rec.kept[o.Seq] = true
	return o.Seq, nil
}

// Pause stops taking steps until Resume, and the trace marks the gap.
func (rec *Recorder) Pause(ctx context.Context) error {
	if _, err := rec.drain(ctx); err != nil {
		return err
	}
	rec.mu.Lock()
	defer rec.mu.Unlock()
	if rec.paused {
		return nil
	}
	if _, err := rec.o.Pane.Do(ctx, map[string]any{"op": "record", "do": "pause"}); err != nil {
		return err
	}
	rec.paused = true
	return rec.r.append(entry{Op: "gap", Gap: &Gap{AfterSeq: rec.last, Kind: "paused"}})
}

// Resume takes steps again after a pause.
func (rec *Recorder) Resume(ctx context.Context) error {
	rec.mu.Lock()
	defer rec.mu.Unlock()
	if !rec.paused {
		return nil
	}
	if _, err := rec.o.Pane.Do(ctx, map[string]any{"op": "record", "do": "resume"}); err != nil {
		return err
	}
	rec.paused = false
	return nil
}

// Stop ends the recording: what is still settling is finished and taken, and the
// trace is compiled. The browser is handed back.
func (rec *Recorder) Stop(ctx context.Context) (*Trace, error) {
	rec.mu.Lock()
	select {
	case <-rec.stop:
	default:
		close(rec.stop)
	}
	rec.mu.Unlock()
	<-rec.done
	_, stopErr := rec.o.Pane.Do(ctx, map[string]any{"op": "record", "do": "stop"})
	_, drainErr := rec.drain(ctx)
	rec.mu.Lock()
	defer rec.mu.Unlock()
	// A recording that couldn't take every step is interrupted, never recorded: what
	// it has is all up to the step it last took whole.
	state := StateRecorded
	if stopErr != nil || drainErr != nil || rec.abort {
		state = StateInterrupted
	}
	t, err := rec.r.finish(state)
	return t, errors.Join(err, stopErr, drainErr)
}

// Abandon is the daemon going away mid-recording: the journal is left as it is, and
// the next start finds the recording interrupted.
func (rec *Recorder) Abandon() {
	rec.mu.Lock()
	select {
	case <-rec.stop:
	default:
		close(rec.stop)
	}
	rec.mu.Unlock()
	<-rec.done
	rec.mu.Lock()
	defer rec.mu.Unlock()
	if rec.r.j != nil {
		rec.r.j.Close()
		rec.r.j = nil
	}
}

// Err is the last error the loop met taking steps, if any.
func (rec *Recorder) Err() error {
	rec.mu.Lock()
	defer rec.mu.Unlock()
	return rec.err
}

func openJournal(dir string) (*os.File, error) {
	return os.OpenFile(filepath.Join(dir, "journal.jsonl"), os.O_WRONLY|os.O_APPEND, 0o600)
}

func removeAll(dir string) error {
	if err := os.RemoveAll(dir); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}
