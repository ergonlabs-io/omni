package audit

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ergonlabs-io/omni/internal/record"
	"github.com/ergonlabs-io/omni/internal/tools"
)

// Settings is what an Exporter is built from. They are omni.conf's [audit] table.
type Settings struct {
	OTLPEndpoint     string
	JSONLDir         string
	JSONLRotateBytes int64
	JSONLDaily       bool
	// IncludeContent is read by whoever makes events (see Convert); the Exporter
	// also empties Content when it is false, so that a mistake there is not a leak.
	IncludeContent bool
	BufferEvents   int
}

// Options are the Exporter's collaborators. All but Settings can be left zero.
type Options struct {
	Settings
	// Device is the name of this device, on every event.
	Device string
	// Redact takes more secrets out of a string, such as the keys this machine holds.
	// The recorder's rules and the shapes of credentials are always applied as well. The daemon passes the secrets it knows.
	Redact func(string) string
	Logf   func(string, ...any)
	// Client sends to the collector. Nil means a client with a timeout.
	Client *http.Client
	Now    func() time.Time
	// Backoff is the wait before the first retry; it doubles up to MaxBackoff.
	Backoff, MaxBackoff time.Duration
	// Attempts is how many times a batch is tried before it is dropped.
	Attempts int
	// FlushEvery is how long events wait to be batched.
	FlushEvery time.Duration
}

// shapes takes out anything shaped like a credential, with no secret of its own to
// know: keys, tokens, private keys.
var shapes = tools.NewSecrets(nil)

const (
	batchSize      = 100
	warnEvery      = 30 * time.Second
	finalFlushWait = 5 * time.Second
)

// Exporter takes events and sends them on, in a goroutine of its own. Emit never
// waits: a full buffer drops the event and counts it.
type Exporter struct {
	o      Options
	in     chan Event
	done   chan struct{}
	mu     sync.Mutex // guards closed against Emit's send
	closed bool
	stop   chan struct{}

	dropped  atomic.Uint64
	exported atomic.Uint64

	lastWarn time.Time // worker only
	warned   uint64    // dropped as of the last warning, worker only
	files    *fileSink
}

// New starts an Exporter. It fails if the JSONL directory can't be made, so that a
// misconfigured trail is noticed at start and not at the first event.
func New(o Options) (*Exporter, error) {
	if o.Logf == nil {
		o.Logf = func(string, ...any) {}
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Client == nil {
		o.Client = &http.Client{Timeout: 10 * time.Second}
	}
	if o.BufferEvents < 1 {
		o.BufferEvents = 10000
	}
	if o.Backoff <= 0 {
		o.Backoff = 500 * time.Millisecond
	}
	if o.MaxBackoff <= 0 {
		o.MaxBackoff = 30 * time.Second
	}
	if o.Attempts < 1 {
		o.Attempts = 6
	}
	if o.FlushEvery <= 0 {
		o.FlushEvery = time.Second
	}
	x := &Exporter{o: o, in: make(chan Event, o.BufferEvents), done: make(chan struct{}), stop: make(chan struct{})}
	if o.JSONLDir != "" {
		f, err := newFileSink(o.JSONLDir, o.JSONLRotateBytes, o.JSONLDaily, o.Now)
		if err != nil {
			return nil, fmt.Errorf("audit: %w", err)
		}
		x.files = f
	}
	go x.run()
	return x, nil
}

// Emit queues an event. It never blocks.
func (x *Exporter) Emit(ev Event) {
	x.mu.Lock()
	defer x.mu.Unlock()
	if x.closed {
		x.dropped.Add(1)
		return
	}
	select {
	case x.in <- ev:
	default:
		x.dropped.Add(1)
	}
}

// Dropped is how many events were thrown away because the buffer was full or a
// collector stayed down.
func (x *Exporter) Dropped() uint64 { return x.dropped.Load() }

// Exported is how many events a sink took.
func (x *Exporter) Exported() uint64 { return x.exported.Load() }

// Close stops taking events and sends what it can of the rest, for as long as ctx
// (or a few seconds, if it has no deadline) allows. What it can't send is counted as
// dropped.
func (x *Exporter) Close(ctx context.Context) error {
	x.mu.Lock()
	if x.closed {
		x.mu.Unlock()
		<-x.done
		return nil
	}
	x.closed = true
	close(x.in)
	x.mu.Unlock()
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, finalFlushWait)
		defer cancel()
	}
	go func() {
		select {
		case <-ctx.Done():
			close(x.stop)
		case <-x.done:
		}
	}()
	<-x.done
	if x.files != nil {
		return x.files.close()
	}
	return nil
}

func (x *Exporter) run() {
	defer close(x.done)
	tick := time.NewTicker(x.o.FlushEvery)
	defer tick.Stop()
	var batch []Event
	flush := func() {
		if len(batch) > 0 {
			x.send(batch)
			batch = nil
		}
	}
	for {
		select {
		case ev, ok := <-x.in:
			if !ok {
				flush()
				return
			}
			batch = append(batch, x.clean(ev))
			if len(batch) >= batchSize {
				flush()
			}
		case <-tick.C:
			flush()
			x.warn()
		}
	}
}

// clean redacts every string of an event, and removes the words if they are not
// wanted.
func (x *Exporter) clean(ev Event) Event {
	if !x.o.IncludeContent {
		ev.Content = ""
	}
	ev.Device = x.o.Device
	r := func(s string) string {
		if s == "" {
			return s
		}
		if x.o.Redact != nil {
			s = x.o.Redact(s)
		}
		return record.RedactText(shapes.Redact(s))
	}
	for _, p := range []*string{&ev.Session, &ev.Project, &ev.Device, &ev.Item, &ev.Peer, &ev.Channel, &ev.MessageType, &ev.Authority,
		&ev.Approval, &ev.Subject, &ev.Tool, &ev.Reason, &ev.DecidedBy, &ev.TaintedBy, &ev.TaintSource,
		&ev.Model, &ev.Provider, &ev.Currency, &ev.CostBasis, &ev.Content} {
		*p = r(*p)
	}
	return ev
}

// send gives a batch to each sink. The file sink is local and tried once; the
// collector is tried with backoff, unless the exporter is closing.
func (x *Exporter) send(batch []Event) {
	if x.files != nil {
		if err := x.files.write(batch); err != nil {
			x.fail(len(batch), fmt.Errorf("jsonl: %w", err))
		} else if x.o.OTLPEndpoint == "" {
			x.exported.Add(uint64(len(batch)))
		}
	}
	if x.o.OTLPEndpoint == "" {
		return
	}
	body, err := encodeOTLP(batch, x.o.Device)
	if err != nil {
		x.fail(len(batch), err)
		return
	}
	wait := x.o.Backoff
	var last error
	for attempt := 1; attempt <= x.o.Attempts; attempt++ {
		if last = x.post(body); last == nil {
			x.exported.Add(uint64(len(batch)))
			return
		}
		if attempt == x.o.Attempts || x.stopping() {
			break
		}
		select {
		case <-time.After(wait):
		case <-x.stop:
		}
		wait = min(wait*2, x.o.MaxBackoff)
	}
	x.fail(len(batch), fmt.Errorf("collector: %w", last))
}

func (x *Exporter) stopping() bool {
	select {
	case <-x.stop:
		return true
	default:
		return false
	}
}

func (x *Exporter) post(body []byte) error {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		select {
		case <-x.stop:
			cancel()
		case <-ctx.Done():
		}
	}()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, x.o.OTLPEndpoint, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := x.o.Client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16))
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("status %d", resp.StatusCode)
	}
	return nil
}

// fail counts a batch as dropped and says so, at most every warnEvery.
func (x *Exporter) fail(n int, err error) {
	x.dropped.Add(uint64(n))
	x.warn(err)
}

func (x *Exporter) warn(cause ...error) {
	total := x.dropped.Load()
	if total == x.warned {
		return
	}
	if !x.lastWarn.IsZero() && x.o.Now().Sub(x.lastWarn) < warnEvery {
		return
	}
	x.lastWarn = x.o.Now()
	why := "the buffer was full"
	if len(cause) > 0 {
		why = cause[0].Error()
	}
	x.o.Logf("audit: dropped %d events so far (%d since the last warning): %s", total, total-x.warned, why)
	x.warned = total
}

// encodeOTLP is the OTLP/HTTP logs request in its JSON encoding.
func encodeOTLP(batch []Event, device string) ([]byte, error) {
	type kv map[string]any
	str := func(k, v string) kv { return kv{"key": k, "value": kv{"stringValue": v}} }
	num := func(k string, v int64) kv { return kv{"key": k, "value": kv{"intValue": fmt.Sprint(v)}} }
	records := make([]kv, 0, len(batch))
	for _, ev := range batch {
		var attrs []kv
		add := func(k, v string) {
			if v != "" {
				attrs = append(attrs, str(k, v))
			}
		}
		add("omni.kind", string(ev.Kind))
		add("omni.session", ev.Session)
		add("omni.project", ev.Project)
		add("omni.device", ev.Device)
		add("omni.item", ev.Item)
		add("omni.peer", ev.Peer)
		add("omni.channel", ev.Channel)
		add("omni.message.type", ev.MessageType)
		add("omni.message.authority", ev.Authority)
		add("omni.approval", ev.Approval)
		add("omni.approval.subject", ev.Subject)
		add("omni.tool", ev.Tool)
		add("omni.reason", ev.Reason)
		add("omni.decided_by", ev.DecidedBy)
		add("omni.taint.kind", ev.TaintedBy)
		add("omni.taint.source", ev.TaintSource)
		add("gen_ai.request.model", ev.Model)
		add("gen_ai.system", ev.Provider)
		add("omni.cost.currency", ev.Currency)
		add("omni.cost.basis", ev.CostBasis)
		add("omni.content", ev.Content)
		if ev.Seq != 0 {
			attrs = append(attrs, num("omni.seq", int64(ev.Seq)))
		}
		if ev.Bytes != 0 {
			attrs = append(attrs, num("omni.bytes", ev.Bytes))
		}
		if ev.Hop != 0 {
			attrs = append(attrs, num("omni.hop", ev.Hop))
		}
		for k, v := range map[string]*int64{"gen_ai.usage.input_tokens": ev.InputTokens, "gen_ai.usage.output_tokens": ev.OutputTokens,
			"omni.usage.cache_read_tokens": ev.CacheReadTokens, "omni.usage.cache_write_tokens": ev.CacheWriteTokens} {
			if v != nil {
				attrs = append(attrs, num(k, *v))
			}
		}
		if ev.Cost != nil {
			attrs = append(attrs, kv{"key": "omni.cost.amount", "value": kv{"doubleValue": *ev.Cost}})
		}
		if ev.Automatic {
			attrs = append(attrs, kv{"key": "omni.automatic", "value": kv{"boolValue": true}})
		}
		if ev.SenderTainted {
			attrs = append(attrs, kv{"key": "omni.message.sender_tainted", "value": kv{"boolValue": true}})
		}
		records = append(records, kv{
			"timeUnixNano":   fmt.Sprint(ev.TimeMs * int64(time.Millisecond)),
			"severityNumber": 9, "severityText": "INFO",
			"body":       kv{"stringValue": string(ev.Kind)},
			"attributes": attrs,
		})
	}
	resource := []kv{str("service.name", "omni")}
	if device != "" {
		resource = append(resource, str("host.name", device))
	}
	return json.Marshal(kv{"resourceLogs": []kv{{
		"resource":  kv{"attributes": resource},
		"scopeLogs": []kv{{"scope": kv{"name": "omni.audit"}, "logRecords": records}},
	}}})
}
