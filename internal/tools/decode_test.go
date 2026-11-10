package tools

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestDecodeReadsScalarsSentAsStrings(t *testing.T) {
	var in struct {
		Path    string `json:"path"`
		Offset  int    `json:"offset"`
		Literal bool   `json:"literal"`
	}
	if err := decode(json.RawMessage(`{"path":"7","offset":" 10 ","literal":"true"}`), &in); err != nil {
		t.Fatal(err)
	}
	if in.Path != "7" || in.Offset != 10 || !in.Literal {
		t.Errorf("got %+v", in)
	}
}

func TestDecodeNamesTheFieldAndTheType(t *testing.T) {
	type in struct {
		Path    string `json:"path"`
		Offset  int    `json:"offset"`
		Literal bool   `json:"literal"`
	}
	for _, tt := range []struct{ input, want string }{
		{`{"offset":"ten"}`, "offset must be a whole number, not a string"},
		{`{"offset":1.5}`, "offset must be a whole number, not 1.5"},
		{`{"offset":true}`, "offset must be a whole number, not true or false"},
		{`{"literal":"yes"}`, "literal must be true or false, not a string"},
		{`{"literal":1}`, "literal must be true or false, not a number"},
		{`{"path":5}`, "path must be a string, not a number"},
		{`{"offset":"3","literal":"maybe"}`, "literal must be true or false, not a string"},
		{`{"offset":[1]}`, "offset must be a whole number, not a list"},
	} {
		err := decode(json.RawMessage(tt.input), new(in))
		if err == nil || !strings.Contains(err.Error(), tt.want) || strings.Contains(err.Error(), "unmarshal") {
			t.Errorf("%s: %v, want %q", tt.input, err, tt.want)
		}
	}
	// Unknown fields and broken JSON are still refused, and a string is not turned
	// into a number inside a field that holds text.
	for _, input := range []string{`{"nope":1}`, `{"offset":`, `{"path":"a"} {}`[:0] + `[]`} {
		if err := decode(json.RawMessage(input), new(in)); err == nil {
			t.Errorf("%s accepted", input)
		}
	}
}
