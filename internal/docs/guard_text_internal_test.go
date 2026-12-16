package docs

import (
	"reflect"
	"strings"
	"testing"
)

func TestRemovedTextFindsWhatATurnCutAndNotWhatItChanged(t *testing.T) {
	before := []string{
		"Profile",
		"Garden designer with ten years of planting. I design for people as much as plants, and I am happiest with soil on my boots.",
		"Experience",
		"Designed twelve show gardens in 2025.",
		"References available on request.",
		"",
	}
	cases := []struct {
		name  string
		after []string
		want  []string
	}{
		{"nothing changed", before, nil},
		{"a date changed and a paragraph moved", []string{"Experience", "Profile", before[1], "Designed twelve show gardens in 2026.", "References available on request."}, nil},
		{"a paragraph was added", append(append([]string{}, before...), "Volunteer at the city farm."), nil},
		{"the closing line is gone", before[:4], []string{`"References available on request."`}},
		{"half a sentence was cut", []string{"Profile", "Garden designer with ten years of planting. I design for people as much as plants.", "Experience", before[3], before[4]},
			[]string{`"and I am happiest with soil on my boots"`}},
		{"a paragraph was rewritten into another", []string{"Profile", "Planting lead.", "Experience", before[3], before[4]},
			[]string{quote(oneLine(before[1], 80), 80)}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := removedText(before, c.after)
			if !reflect.DeepEqual(got, c.want) {
				t.Fatalf("removed %q, want %q", got, c.want)
			}
		})
	}
}

func TestRemovedTextFindingSaysWhatToDo(t *testing.T) {
	f := removedFinding([]string{"Keep this.", "Cut this line."}, []string{"Keep this."})
	if len(f) != 1 || f[0].Kind != RemovedText || f[0].Count != 1 {
		t.Fatalf("findings: %+v", f)
	}
	for _, want := range []string{`"Cut this line."`, "tell them what was taken out", "put it back"} {
		if !strings.Contains(f[0].Text, want) {
			t.Errorf("the finding doesn't say %q: %s", want, f[0].Text)
		}
	}
	if removedFinding([]string{"a"}, []string{"a"}) != nil {
		t.Fatal("a finding with nothing removed")
	}
}

func TestRemovedTextStaysQuickOnALongRewrite(t *testing.T) {
	var before, after []string
	for i := range 3000 {
		before = append(before, strings.Repeat("word ", 500)+string(rune('a'+i%26)))
		after = append(after, strings.Repeat("other ", 500))
	}
	if got := removedText(before, after); len(got) != 3000 {
		t.Fatalf("%d removed, want 3000", len(got))
	}
}
