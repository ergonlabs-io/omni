package api

import (
	"encoding/json"
	"flag"
	"fmt"
	"maps"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// releasedSchema is the protocol's schema as the last release shipped it. A
// release copies schema.json here (go test -run TestSchemaKeepsTheLastRelease
// -release .), and from then on nothing it promised may go. It sits beside
// schema.json, not under testdata: it is a schema, not recorded data, and the
// corpus check reads everything under testdata as what a session saw.
const releasedSchema = "released-schema.json"

var release = flag.Bool("release", false, "copy schema.json to "+releasedSchema)

type schemaDoc struct {
	Version       int                        `json:"x-protocol-version"`
	Methods       map[string]map[string]any  `json:"x-methods"`
	Notifications map[string]map[string]any  `json:"x-notifications"`
	ErrorData     map[string]any             `json:"x-error-data"`
	Defs          map[string]json.RawMessage `json:"$defs"`
}

type defSchema struct {
	Properties map[string]json.RawMessage `json:"properties"`
	Required   []string                   `json:"required"`
}

func readSchema(t *testing.T, data []byte) schemaDoc {
	t.Helper()
	var d schemaDoc
	if err := json.Unmarshal(data, &d); err != nil {
		t.Fatal(err)
	}
	return d
}

// refs adds every def v names, however deep, and every def those name, to seen.
func (d schemaDoc) refs(v any, seen map[string]bool) {
	switch v := v.(type) {
	case map[string]any:
		for k, x := range v {
			if s, ok := x.(string); ok && k == "$ref" {
				name := strings.TrimPrefix(s, "#/$defs/")
				if seen[name] {
					continue
				}
				seen[name] = true
				var def any
				if err := json.Unmarshal(d.Defs[name], &def); err == nil {
					d.refs(def, seen)
				}
				continue
			}
			d.refs(x, seen)
		}
	case []any:
		for _, x := range v {
			d.refs(x, seen)
		}
	}
}

func experimental(entry map[string]any) bool {
	return entry["x-stability"] == StabilityExperimental
}

// promised is what a release promised: the defs a client sends (in) and the defs
// it is sent (out), through the methods and notifications that aren't experimental.
func (d schemaDoc) promised() (in, out map[string]bool) {
	in, out = map[string]bool{}, map[string]bool{}
	for _, m := range d.Methods {
		if experimental(m) {
			continue
		}
		d.refs(m["params"], in)
		d.refs(m["result"], out)
	}
	for _, n := range d.Notifications {
		if experimental(n) {
			continue
		}
		d.refs(n["params"], out)
	}
	d.refs(d.ErrorData, out)
	return in, out
}

// breaks lists each way now breaks a client written against was.
func breaks(was, now schemaDoc) []string {
	var out []string
	add := func(format string, args ...any) { out = append(out, fmt.Sprintf(format, args...)) }
	for _, name := range slices.Sorted(maps.Keys(was.Methods)) {
		m := was.Methods[name]
		if experimental(m) {
			continue
		}
		switch got, ok := now.Methods[name]; {
		case !ok:
			add("method %s was removed", name)
		case experimental(got):
			add("method %s became experimental", name)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(was.Notifications)) {
		if experimental(was.Notifications[name]) {
			continue
		}
		if _, ok := now.Notifications[name]; !ok {
			add("notification %s was removed", name)
		}
	}
	in, sent := was.promised()
	for _, name := range slices.Sorted(maps.Keys(was.Defs)) {
		if !in[name] && !sent[name] {
			continue
		}
		raw, ok := now.Defs[name]
		if !ok {
			add("%s was removed", name)
			continue
		}
		out = append(out, defBreaks(name, was.Defs[name], raw, in[name], sent[name])...)
	}
	// Definitions are matched by name above. A method that now names another one
	// has changed even if both are still as they were.
	for _, name := range slices.Sorted(maps.Keys(was.Methods)) {
		m, got := was.Methods[name], now.Methods[name]
		if experimental(m) || got == nil {
			continue
		}
		out = append(out, retypeBreaks(was, now, name+" params", m["params"], got["params"], true)...)
		out = append(out, retypeBreaks(was, now, name+" result", m["result"], got["result"], false)...)
	}
	for _, name := range slices.Sorted(maps.Keys(was.Notifications)) {
		n, got := was.Notifications[name], now.Notifications[name]
		if experimental(n) || got == nil {
			continue
		}
		out = append(out, retypeBreaks(was, now, name+" params", n["params"], got["params"], false)...)
	}
	return append(out, retypeBreaks(was, now, "error data", was.ErrorData, now.ErrorData, false)...)
}

// retypeBreaks follows the schema at one place, before and after, to the
// definitions it names, and holds the new one to what the old one promised. in says
// clients send it.
func retypeBreaks(was, now schemaDoc, where string, before, after any, in bool) []string {
	if reflect.DeepEqual(before, after) {
		return nil
	}
	named := func(v any) string {
		m, _ := v.(map[string]any)
		ref, _ := m["$ref"].(string)
		if len(m) != 1 {
			return ""
		}
		return strings.TrimPrefix(ref, "#/$defs/")
	}
	from, to := named(before), named(after)
	if from == "" || to == "" || was.Defs[from] == nil || now.Defs[to] == nil {
		return []string{fmt.Sprintf("%s changed from %v to %v", where, before, after)}
	}
	return defBreaks(fmt.Sprintf("%s (%s, now %s)", where, from, to), was.Defs[from], now.Defs[to], in, !in)
}

// defBreaks lists each way one definition breaks a client written against another.
// in says clients send it, and sent that they are sent it.
func defBreaks(name string, was, now json.RawMessage, in, sent bool) []string {
	var out []string
	add := func(format string, args ...any) { out = append(out, fmt.Sprintf(format, args...)) }
	var before, after defSchema
	_ = json.Unmarshal(was, &before)
	_ = json.Unmarshal(now, &after)
	for _, field := range slices.Sorted(maps.Keys(before.Properties)) {
		got, ok := after.Properties[field]
		switch {
		case !ok:
			add("%s.%s was removed", name, field)
		case !sameSchema(before.Properties[field], got):
			add("%s.%s changed from %s to %s", name, field, before.Properties[field], got)
		}
	}
	if in {
		// A client that leaves out what it always could would now be refused.
		for _, field := range after.Required {
			if !slices.Contains(before.Required, field) {
				add("%s.%s is sent by clients and became required", name, field)
			}
		}
	}
	if sent {
		// A client that counts on a field always being there would find it missing.
		for _, field := range before.Required {
			if !slices.Contains(after.Required, field) {
				add("%s.%s is sent to clients and is no longer always there", name, field)
			}
		}
	}
	return out
}

func sameSchema(a, b json.RawMessage) bool {
	var x, y any
	return json.Unmarshal(a, &x) == nil && json.Unmarshal(b, &y) == nil && sameSchemaValue(x, y)
}

// Examples document known values without restricting them, so adding examples
// keeps the promise. Every other part of a field's schema must stay the same.
func sameSchemaValue(before, after any) bool {
	switch before := before.(type) {
	case map[string]any:
		now, ok := after.(map[string]any)
		if !ok {
			return false
		}
		for key, value := range now {
			if key == "examples" {
				if _, ok := value.([]any); !ok {
					return false
				}
			} else if _, ok := before[key]; !ok {
				return false
			}
		}
		for key, value := range before {
			got, ok := now[key]
			if !ok {
				return false
			}
			if key == "examples" {
				for _, example := range value.([]any) {
					if !slices.ContainsFunc(got.([]any), func(v any) bool { return reflect.DeepEqual(v, example) }) {
						return false
					}
				}
			} else if !sameSchemaValue(value, got) {
				return false
			}
		}
		return true
	case []any:
		now, ok := after.([]any)
		if !ok || len(before) != len(now) {
			return false
		}
		for i, value := range before {
			if !sameSchemaValue(value, now[i]) {
				return false
			}
		}
		return true
	default:
		return reflect.DeepEqual(before, after)
	}
}

// The 1.0 promise: within a major, nothing a release offered is removed, and
// nothing a client could leave out becomes required. Experimental methods are
// outside it.
func TestSchemaKeepsTheLastRelease(t *testing.T) {
	current, err := Schema()
	if err != nil {
		t.Fatal(err)
	}
	if *release {
		if err := os.WriteFile(releasedSchema, append(current, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	data, err := os.ReadFile(releasedSchema)
	if err != nil {
		t.Fatal(err)
	}
	was, now := readSchema(t, data), readSchema(t, current)
	if now.Version < was.Version {
		t.Fatalf("protocol %d is older than the released %d", now.Version, was.Version)
	}
	if now.Version > was.Version {
		// A new major may break what the last one promised, and OldestProtocol keeps
		// the last one served. Its own promise starts at its first release.
		if OldestProtocol > was.Version {
			t.Errorf("protocol %d was released, and the next major must still serve it", was.Version)
		}
		return
	}
	for _, b := range breaks(was, now) {
		t.Error(b)
	}
}

// The check itself, on changes made by hand to the released schema.
func TestTheReleaseCheckCatchesBreaks(t *testing.T) {
	current, err := Schema()
	if err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		change func(d map[string]any)
		want   string
	}{
		"method removed": {func(d map[string]any) {
			delete(d["x-methods"].(map[string]any), "session.list")
		}, "method session.list was removed"},
		"field removed": {func(d map[string]any) {
			props := schemaDef(d, "HelloResult")["properties"].(map[string]any)
			delete(props, "grants")
		}, "HelloResult.grants was removed"},
		"param became required": {func(d map[string]any) {
			h := schemaDef(d, "HelloParams")
			h["required"] = append(h["required"].([]any), "credential")
		}, "HelloParams.credential is sent by clients and became required"},
		"result no longer always there": {func(d map[string]any) {
			h := schemaDef(d, "HelloResult")
			h["required"] = []any{"protocol"}
		}, "HelloResult.daemon is sent to clients and is no longer always there"},
		"type changed": {func(d map[string]any) {
			props := schemaDef(d, "HelloResult")["properties"].(map[string]any)
			props["protocol"] = map[string]any{"type": "string"}
		}, "HelloResult.protocol changed"},
		"example removed": {func(d map[string]any) {
			props := schemaDef(d, "Task")["properties"].(map[string]any)
			props["state"].(map[string]any)["examples"] = []any{"running"}
		}, "Task.state changed"},
		"enum constraint added": {func(d map[string]any) {
			props := schemaDef(d, "Task")["properties"].(map[string]any)
			props["state"].(map[string]any)["enum"] = []any{"running"}
		}, "Task.state changed"},
		"result names another type": {func(d map[string]any) {
			d["x-methods"].(map[string]any)["session.list"].(map[string]any)["result"] = map[string]any{"$ref": "#/$defs/HelloResult"}
		}, "session.list result (ListSessionsResult, now HelloResult)."},
		"params name a stricter type": {func(d map[string]any) {
			h := maps.Clone(schemaDef(d, "HelloParams"))
			h["required"] = append(slices.Clone(h["required"].([]any)), "credential")
			d["$defs"].(map[string]any)["StrictParams"] = h
			d["x-methods"].(map[string]any)["daemon.hello"].(map[string]any)["params"] = map[string]any{"$ref": "#/$defs/StrictParams"}
		}, "daemon.hello params (HelloParams, now StrictParams).credential is sent by clients and became required"},
		"result is no longer a named type": {func(d map[string]any) {
			d["x-methods"].(map[string]any)["session.list"].(map[string]any)["result"] = map[string]any{"type": "string"}
		}, "session.list result changed"},
		"stable became experimental": {func(d map[string]any) {
			d["x-methods"].(map[string]any)["session.list"].(map[string]any)["x-stability"] = StabilityExperimental
		}, "method session.list became experimental"},
	} {
		var root map[string]any
		if err := json.Unmarshal(current, &root); err != nil {
			t.Fatal(err)
		}
		tc.change(root)
		changed, err := json.Marshal(root)
		if err != nil {
			t.Fatal(err)
		}
		got := breaks(readSchema(t, current), readSchema(t, changed))
		if !slices.ContainsFunc(got, func(b string) bool { return strings.HasPrefix(b, tc.want) }) {
			t.Errorf("%s: got %q", name, got)
		}
	}
	// Experimental methods may go, and anything may be added.
	var root map[string]any
	if err := json.Unmarshal(current, &root); err != nil {
		t.Fatal(err)
	}
	methods := root["x-methods"].(map[string]any)
	for name, m := range methods {
		if experimental(m.(map[string]any)) {
			delete(methods, name)
		}
	}
	methods["acme.later"] = map[string]any{"params": map[string]any{"type": "object"}}
	trimmed, _ := json.Marshal(root)
	if got := breaks(readSchema(t, current), readSchema(t, trimmed)); len(got) > 0 {
		t.Errorf("dropping experimental methods: %q", got)
	}
}

func TestTheReleaseCheckAllowsNewExamples(t *testing.T) {
	for _, tc := range []struct{ before, after string }{
		{`{"type":"string"}`, `{"type":"string","examples":["running"]}`},
		{`{"anyOf":[{"type":"string","examples":["running"]},{"type":"null"}]}`,
			`{"anyOf":[{"type":"string","examples":["running","detached"]},{"type":"null"}]}`},
	} {
		if !sameSchema(json.RawMessage(tc.before), json.RawMessage(tc.after)) {
			t.Errorf("adding examples changed %s to %s", tc.before, tc.after)
		}
	}
}

func schemaDef(d map[string]any, name string) map[string]any {
	return d["$defs"].(map[string]any)[name].(map[string]any)
}

// One naming style, for every method and notification.
func TestMethodNamesFollowOneStyle(t *testing.T) {
	names := slices.Collect(maps.Keys(methodTable))
	names = append(names, slices.Collect(maps.Keys(notificationTypes))...)
	names = append(names, NotifyBrowserState, NotifyBrowserFrame)
	for _, name := range names {
		if why := badMethodName(name); why != "" {
			t.Errorf("%s: %s", name, why)
		}
	}
	for name, want := range map[string]string{
		"session.grantFolder": "",
		"project.config.get":  "",
		"task.read_output":    "not dotted lowerCamel segments",
		"sessions.gc":         "a plural namespace",
		"Session.list":        "not dotted lowerCamel segments",
		"session":             "not dotted lowerCamel segments",
	} {
		if got := badMethodName(name); got != want {
			t.Errorf("%s: %q, want %q", name, got, want)
		}
	}
}

// What the 1.0 promise leaves out is the features outside the first launch.
func TestExperimentalMethodsAreTheOnesOutsideTheLaunch(t *testing.T) {
	for name := range methodTable {
		ns, _, _ := strings.Cut(name, ".")
		want := map[string]bool{"peer": true, "remote": true, "skill": true, "channel": true, "subscription": true, "client": true}[ns] ||
			name == "session.sharing"
		if got := stability(name) == StabilityExperimental; got != want {
			t.Errorf("%s: experimental %v", name, got)
		}
	}
}
