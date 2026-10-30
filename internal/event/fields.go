package event

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"sync"
)

// A field tagged omitempty is optional and any other is required. That one
// rule drives both checkRequired and the JSON Schema, so the two can't drift
// apart. Anything this package encodes passes checkRequired, because
// encoding/json always writes a field that isn't omitempty.

type field struct {
	name     string
	required bool
	typ      reflect.Type
}

var fieldCache sync.Map // reflect.Type -> []field

// fieldsOf lists the JSON fields of a struct type.
func fieldsOf(t reflect.Type) []field {
	if cached, ok := fieldCache.Load(t); ok {
		return cached.([]field)
	}
	var fields []field
	for i := range t.NumField() {
		f := t.Field(i)
		name, options, _ := strings.Cut(f.Tag.Get("json"), ",")
		if !f.IsExported() || name == "-" {
			continue
		}
		if f.Anonymous && name == "" && f.Type.Kind() == reflect.Struct {
			fields = append(fields, fieldsOf(f.Type)...) // encoding/json flattens it
			continue
		}
		if name == "" {
			name = f.Name
		}
		fields = append(fields, field{name, !strings.Contains(options, "omitempty"), f.Type})
	}
	fieldCache.Store(t, fields)
	return fields
}

// checkRequired reports a required field that data lacks, at any depth. It
// only looks at presence: data has already decoded, so the types are right.
//
// A required slice may be null, because that is how a nil one encodes. A
// required value of any other type may not.
func checkRequired(t reflect.Type, data []byte) error {
	switch {
	case t == reflect.TypeFor[Item]() || t == reflect.TypeFor[json.RawMessage]():
		return nil // an Item checks itself; raw JSON has no shape to check
	case t.Kind() == reflect.Pointer:
		return checkRequired(t.Elem(), data)
	case t.Kind() == reflect.Slice:
		switch t.Elem().Kind() {
		case reflect.Struct, reflect.Pointer, reflect.Slice:
		default:
			return nil
		}
		var elems []json.RawMessage
		if err := json.Unmarshal(data, &elems); err != nil {
			return err
		}
		for i, elem := range elems {
			if err := checkRequired(t.Elem(), elem); err != nil {
				return fmt.Errorf("[%d]: %w", i, err)
			}
		}
		return nil
	case t.Kind() != reflect.Struct:
		return nil
	}

	var object map[string]json.RawMessage
	if err := json.Unmarshal(data, &object); err != nil {
		return err
	}
	for _, f := range fieldsOf(t) {
		raw, present := object[f.name]
		if !present {
			if f.required {
				return fmt.Errorf("missing field %q", f.name)
			}
			continue
		}
		if string(raw) == "null" {
			if f.required && f.typ.Kind() != reflect.Slice {
				return fmt.Errorf("field %q is null", f.name)
			}
			continue
		}
		if err := checkRequired(f.typ, raw); err != nil {
			return fmt.Errorf("%s: %w", f.name, err)
		}
	}
	return nil
}
