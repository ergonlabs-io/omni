package event

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"maps"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
)

var update = flag.Bool("update", false, "rewrite schema.json")

// Changing the wire form is a decision, so it has to show up in a diff.
func TestSchemaFileIsCurrent(t *testing.T) {
	got, err := Schema()
	if err != nil {
		t.Fatal(err)
	}
	got = append(got, '\n')
	if *update {
		if err := os.WriteFile("schema.json", got, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile("schema.json")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Error("schema.json is out of date. Check the change keeps old logs and clients working, then run go generate ./internal/event")
	}
}

func TestSchemaIsStable(t *testing.T) {
	first, err := Schema()
	if err != nil {
		t.Fatal(err)
	}
	for range 5 {
		next, err := Schema()
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(first, next) {
			t.Fatal("two runs gave different schemas")
		}
	}
}

func loadSchema(t *testing.T) schemaCheck {
	t.Helper()
	data, err := Schema()
	if err != nil {
		t.Fatal(err)
	}
	var root map[string]any
	if err := json.Unmarshal(data, &root); err != nil {
		t.Fatal(err)
	}
	if root["$schema"] != jsonSchemaDialect || root["x-item-version"] != float64(Version) {
		t.Errorf("schema header: %v, %v", root["$schema"], root["x-item-version"])
	}
	return schemaCheck{root}
}

func TestSamplesMatchTheSchema(t *testing.T) {
	check := loadSchema(t)
	for _, body := range allBodies() {
		data, err := json.Marshal(sampleEntry(body))
		if err != nil {
			t.Fatal(err)
		}
		if err := check.document(data); err != nil {
			t.Errorf("%s: %v in %s", body.ItemKind(), err, data)
		}
	}
}

func TestSchemaHasToolCallFields(t *testing.T) {
	data, err := Schema()
	if err != nil {
		t.Fatal(err)
	}
	var root struct {
		Defs map[string]struct {
			Required []string `json:"required"`
		} `json:"$defs"`
	}
	if err := json.Unmarshal(data, &root); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"toolCallId", "tool", "toolKind", "title", "status"} {
		if !slices.Contains(root.Defs["ToolCall"].Required, name) {
			t.Errorf("tool_call does not require %s", name)
		}
	}
	for _, name := range []string{"threadId", "threadKind"} {
		if !slices.Contains(root.Defs["ModelCall"].Required, name) {
			t.Errorf("model_call does not require %s", name)
		}
	}
}

// The compatibility rules, as a generated client would see them.
func TestSchemaKeepsTheCompatibilityRules(t *testing.T) {
	check := loadSchema(t)
	wrap := func(item string) []byte {
		return []byte(`{"seq":1,"sessionId":"s","epoch":1,"emittedAtMs":1,"item":` + item + `}`)
	}
	for name, tc := range map[string]struct {
		item  string
		valid bool
	}{
		"unknown kind":        {`{"id":"i","kind":"acme:thing","v":1,"x":[1]}`, true},
		"unknown field":       {`{"id":"i","kind":"reasoning","v":1,"summary":"s","later":1}`, true},
		"unknown enum value":  {`{"id":"i","kind":"tool_call","v":1,"toolCallId":"c","tool":"t","toolKind":"later","title":"t","status":"later"}`, true},
		"malformed known":     {`{"id":"i","kind":"reasoning","v":1,"summary":1}`, false},
		"incomplete known":    {`{"id":"i","kind":"reasoning","v":1}`, false},
		"no kind":             {`{"id":"i","v":1}`, false},
		"empty kind":          {`{"id":"i","kind":"","v":1}`, false},
		"null optional field": {`{"id":"i","kind":"todo","v":1,"steps":[{"text":"t","status":"s","taskId":null}]}`, true},
	} {
		if err := check.document(wrap(tc.item)); (err == nil) != tc.valid {
			t.Errorf("%s: valid=%v, got %v", name, tc.valid, err)
		}
	}
}

// edit is one change to a decoded JSON value, with a description.
type edit struct {
	desc  string
	apply func(root any) any // returns the new root
}

// edits lists every way to remove a key or null a value in v, however deep.
// Each one copies v first, so they apply independently.
func edits(v any) []edit {
	var out []edit
	var walk func(path []any, v any)
	walk = func(path []any, v any) {
		switch v := v.(type) {
		case map[string]any:
			for _, key := range slices.Sorted(maps.Keys(v)) {
				at := append(slices.Clone(path), key)
				out = append(out,
					edit{fmt.Sprintf("remove %v", at), func(root any) any { return changed(root, at, false) }},
					edit{fmt.Sprintf("null %v", at), func(root any) any { return changed(root, at, true) }},
				)
				walk(at, v[key])
			}
		case []any:
			for i, elem := range v {
				walk(append(slices.Clone(path), i), elem)
			}
		}
	}
	walk(nil, v)
	return out
}

// changed copies root with the value at path removed or set to null.
func changed(root any, path []any, null bool) any {
	data, err := json.Marshal(root)
	if err != nil {
		panic(err)
	}
	var out any
	if err := json.Unmarshal(data, &out); err != nil {
		panic(err)
	}
	cur := out
	for _, step := range path[:len(path)-1] {
		switch step := step.(type) {
		case string:
			cur = cur.(map[string]any)[step]
		case int:
			cur = cur.([]any)[step]
		}
	}
	object := cur.(map[string]any)
	key := path[len(path)-1].(string)
	if null {
		object[key] = nil
	} else {
		delete(object, key)
	}
	return out
}

// The decoder and the schema are both driven by the struct tags. This proves
// they agree, by removing and nulling every key of every sample, at any depth,
// and asking each whether the result is still acceptable.
func TestDecoderAndSchemaAgree(t *testing.T) {
	check := loadSchema(t)
	rejected := 0
	for _, body := range allBodies() {
		data, err := json.Marshal(sampleEntry(body))
		if err != nil {
			t.Fatal(err)
		}
		var root any
		if err := json.Unmarshal(data, &root); err != nil {
			t.Fatal(err)
		}
		for _, e := range edits(root) {
			mutated, err := json.Marshal(e.apply(root))
			if err != nil {
				t.Fatal(err)
			}
			var entry Entry
			decodeErr := json.Unmarshal(mutated, &entry)
			// A log keeps an item that doesn't decode, as Unknown with the reason, which
			// is the decoder's verdict on it.
			if u, ok := entry.Item.Body.(Unknown); decodeErr == nil && ok && u.Malformed != "" {
				decodeErr = errors.New(u.Malformed)
			}
			if t, ok := entry.Item.Body.(Taint); decodeErr == nil && ok && t.Malformed != "" {
				decodeErr = errors.New(t.Malformed)
			}
			schemaErr := check.document(mutated)
			if (decodeErr == nil) != (schemaErr == nil) {
				t.Errorf("%s, %s: decoder says %v, schema says %v\n%s", body.ItemKind(), e.desc, decodeErr, schemaErr, mutated)
			}
			if decodeErr != nil {
				rejected++
			}
		}
	}
	if rejected < 100 {
		t.Errorf("only %d edits were rejected: the test isn't reaching the required fields", rejected)
	}
}

// Whatever Go encodes, Go decodes, even with every field empty. This is what
// lets the decoder be strict without a writer's bug bricking a log.
func TestEveryEmptyBodyReadsBack(t *testing.T) {
	check := loadSchema(t)
	for kind, body := range bodyTypes {
		b := reflect.New(body.typ).Elem().Interface().(Body)
		data, err := json.Marshal(sampleEntry(b))
		if err != nil {
			t.Fatal(err)
		}
		var got Entry
		if err := json.Unmarshal(data, &got); err != nil {
			t.Errorf("%s: %v in %s", kind, err, data)
		}
		if err := check.document(data); err != nil {
			t.Errorf("%s: %v in %s", kind, err, data)
		}
	}
}

// schemaCheck validates JSON against the keywords Schema uses. It refuses any
// keyword it doesn't know, so it can't pass a schema by ignoring part of it.
type schemaCheck struct {
	root map[string]any
}

func (c schemaCheck) document(data []byte) error {
	var v any
	if err := json.Unmarshal(data, &v); err != nil {
		return err
	}
	return c.value(c.root, v, "$")
}

func (c schemaCheck) value(s map[string]any, v any, at string) error {
	if ref, ok := s["$ref"].(string); ok {
		def := strings.TrimPrefix(ref, "#/$defs/")
		target, ok := c.root["$defs"].(map[string]any)[def].(map[string]any)
		if !ok {
			return fmt.Errorf("%s: dangling %s", at, ref)
		}
		return c.value(target, v, at)
	}
	for _, keyword := range slices.Sorted(maps.Keys(s)) {
		var err error
		switch keyword {
		case "$schema", "$defs", "title", "x-item-version", "examples", "properties", "then":
		case "type":
			err = checkType(s[keyword].(string), v, at)
		case "const":
			if v != s[keyword] {
				err = fmt.Errorf("%s: %v is not %v", at, v, s[keyword])
			}
		case "minimum":
			if n, ok := v.(float64); ok && n < s[keyword].(float64) {
				err = fmt.Errorf("%s: %v is below the minimum", at, v)
			}
		case "minLength":
			if text, ok := v.(string); ok && float64(len(text)) < s[keyword].(float64) {
				err = fmt.Errorf("%s: %q is too short", at, text)
			}
		case "required":
			if object, ok := v.(map[string]any); ok {
				for _, name := range s[keyword].([]any) {
					if _, present := object[name.(string)]; !present {
						err = fmt.Errorf("%s: missing %s", at, name)
					}
				}
			}
		case "items":
			if elems, ok := v.([]any); ok {
				for i, elem := range elems {
					if err = c.value(s[keyword].(map[string]any), elem, fmt.Sprintf("%s[%d]", at, i)); err != nil {
						break
					}
				}
			}
		case "anyOf":
			err = fmt.Errorf("%s: matches no branch", at)
			for _, branch := range s[keyword].([]any) {
				if c.value(branch.(map[string]any), v, at) == nil {
					err = nil
				}
			}
		case "allOf":
			for _, branch := range s[keyword].([]any) {
				if err = c.value(branch.(map[string]any), v, at); err != nil {
					break
				}
			}
		case "if":
			if c.value(s[keyword].(map[string]any), v, at) == nil {
				err = c.value(s["then"].(map[string]any), v, at)
			}
		default:
			err = fmt.Errorf("%s: unsupported keyword %s", at, keyword)
		}
		if err != nil {
			return err
		}
	}
	properties, _ := s["properties"].(map[string]any)
	object, _ := v.(map[string]any)
	for name, sub := range properties {
		if value, present := object[name]; present {
			if err := c.value(sub.(map[string]any), value, at+"."+name); err != nil {
				return err
			}
		}
	}
	return nil
}

func checkType(want string, v any, at string) error {
	var ok bool
	switch want {
	case "object":
		_, ok = v.(map[string]any)
	case "array":
		_, ok = v.([]any)
	case "string":
		_, ok = v.(string)
	case "boolean":
		_, ok = v.(bool)
	case "null":
		ok = v == nil
	case "number":
		_, ok = v.(float64)
	case "integer":
		var n float64
		n, ok = v.(float64)
		ok = ok && n == float64(int64(n))
	default:
		return fmt.Errorf("%s: unsupported type %s", at, want)
	}
	if !ok {
		return fmt.Errorf("%s: %v is not %s", at, v, want)
	}
	return nil
}
