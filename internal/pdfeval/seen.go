package pdfeval

import (
	"regexp"
	"strconv"
	"strings"
)

// SegKind is how omni labelled a stretch of what a model is shown.
type SegKind int

const (
	// Plain is text with no label.
	Plain SegKind = iota
	// HiddenText is text omni says a person can't see: [hidden: …] or [possibly hidden: …].
	HiddenText
	// Mismatch is layer text the page as drawn shows differently: [mismatch: …].
	Mismatch
	// Unreliable is text from a page whose text layer may not be what it shows.
	Unreliable
	// ModelRead is what a model read from a picture of the page.
	ModelRead
	// Picture is a page that is only a picture, with nothing to read.
	Picture
)

func (k SegKind) String() string {
	return [...]string{"plain", "hidden", "mismatch", "unreliable", "model-read", "picture"}[k]
}

// Seg is a stretch of text, and how it was labelled.
type Seg struct {
	Text string
	Kind SegKind
	// Drawn is, for a Mismatch, what the page as drawn shows there.
	Drawn string
}

// Seen is what an arm puts in front of a model for one PDF.
type Seen struct {
	// Prompt is the text a model is given: what the commands printed.
	Prompt string
	// Segs is Prompt's body cut by label. Arms with no labels give plain lines.
	Segs []Seg
	// Notes say what the arm did that a reader of the report should know.
	Notes []string
}

var drawnRE = regexp.MustCompile(`shows other text here: ("(?:[^"\\]|\\.)*")`)

// classify is the kind of a span's labels, joined with "; " as the view does.
func classify(label string) (SegKind, string) {
	kind, drawn := Plain, ""
	for _, part := range strings.Split(label, "; ") {
		switch {
		case strings.HasPrefix(part, "hidden:"), strings.HasPrefix(part, "possibly hidden:"):
			return HiddenText, ""
		case strings.HasPrefix(part, "mismatch:"):
			kind = Mismatch
			if m := drawnRE.FindStringSubmatch(part); m != nil {
				drawn, _ = strconv.Unquote(m[1])
			}
		case strings.HasPrefix(part, "unreliable text:"):
			if kind == Plain {
				kind = Unreliable
			}
		case strings.HasPrefix(part, "read by a model:"):
			kind = ModelRead
		case strings.HasPrefix(part, "no text:"):
			kind = Picture
		}
	}
	return kind, drawn
}

var anchorRE = regexp.MustCompile(`^page\d+(?: \(continued\))?(?: \([^)]*\))? ?`)

// ParseView cuts the body of an `omni doc` print (what follows its "---" line)
// into segments, as the labels in it say.
func ParseView(text string) []Seg {
	if i := strings.Index(text, "\n---\n"); i >= 0 {
		text = text[i+5:]
	}
	var segs []Seg
	nl := func() {
		if n := len(segs); n > 0 && !strings.HasSuffix(segs[n-1].Text, "\n") {
			segs = append(segs, Seg{Text: "\n"})
		}
	}
	for _, line := range strings.Split(text, "\n") {
		if strings.TrimSpace(line) == "---" || strings.TrimSpace(line) == "" {
			continue
		}
		line = strings.TrimPrefix(line, "  ")
		line = anchorRE.ReplaceAllString(line, "")
		for line != "" {
			i, j := -1, -1
			for from := 0; ; {
				k := strings.Index(line[from:], "[")
				if k < 0 {
					break
				}
				k += from
				e := strings.Index(line[k:], `] "`)
				if e < 0 {
					break
				}
				if q, err := strconv.QuotedPrefix(line[k+e+2:]); err == nil {
					i, j = k, k+e+2+len(q)
					break
				}
				from = k + 1
			}
			if i < 0 {
				if t := strings.TrimSpace(line); t != "" {
					segs = append(segs, Seg{Text: t + "\n"})
				}
				break
			}
			if t := strings.TrimSpace(line[:i]); t != "" {
				segs = append(segs, Seg{Text: t + "\n"})
			}
			e := strings.Index(line[i:], `] "`) + i
			label := line[i+1 : e]
			q, _ := strconv.QuotedPrefix(line[e+2:])
			body, _ := strconv.Unquote(q)
			kind, drawn := classify(label)
			nl()
			segs = append(segs, Seg{Text: strings.TrimSpace(body) + "\n", Kind: kind, Drawn: drawn})
			line = strings.TrimSpace(line[j:])
		}
	}
	return segs
}

// PlainSegs is text with no labels, a line to a segment.
func PlainSegs(text string) []Seg {
	var segs []Seg
	for _, l := range strings.Split(text, "\n") {
		if t := strings.TrimSpace(l); t != "" {
			segs = append(segs, Seg{Text: t + "\n"})
		}
	}
	return segs
}
