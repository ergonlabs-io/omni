package docs

import (
	"encoding/xml"
	"fmt"
	"sort"
	"strings"
	"unicode"
)

// RemovedText: words the document had before the turn are gone from it. The
// feature counts can't see this: a rewritten paragraph is still one paragraph,
// so "nothing lost" was said of a CV whose closing line and half its profile a
// turn had cut. Text a tracked deletion keeps in the file isn't gone.
const RemovedText FindingKind = "removed_text"

const (
	// minRemovedWords is the shortest run of words counted as removed from a
	// paragraph that is still there: a changed date or a reworded phrase is an
	// edit, not a loss.
	minRemovedWords = 3
	// maxTextCompare bounds the paragraphs compared word by word, so a turn that
	// rewrote a long document doesn't slow its check: past it the rest are
	// matched whole, which still finds a paragraph that is gone.
	maxTextCompare = 400
	// maxCompareWords bounds the words of a paragraph compared word by word;
	// a longer one is only matched by the words it shares.
	maxCompareWords = 400
)

// inventoryText is the text of a document's paragraphs, for removedText: a
// Word body's, with what tracked deletions keep, and a deck's slides'. A
// document whose text can't be read has none, and isn't compared.
func inventoryText(format Format, parts *partReader) []string {
	switch format {
	case Word:
		paras, err := wordParagraphs(parts)
		if err != nil {
			return nil
		}
		out := make([]string, 0, len(paras))
		for _, p := range paras {
			out = append(out, p.text.String())
		}
		return out
	case PowerPoint:
		var out, names []string
		for _, f := range parts.z.File {
			if strings.HasPrefix(f.Name, "ppt/slides/slide") && strings.HasSuffix(f.Name, ".xml") && !strings.Contains(f.Name[len("ppt/slides/"):], "/") {
				names = append(names, f.Name)
			}
		}
		sort.Strings(names)
		for _, name := range names {
			var b strings.Builder
			_ = stream(parts, name, func(stack []string, se xml.StartElement) {
				if se.Name.Local == "p" {
					b.Reset()
				}
			}, func(stack []string, s string) {
				if stack[len(stack)-1] == "t" {
					b.WriteString(s)
				}
			}, func(stack []string) {
				if stack[len(stack)-1] == "p" {
					out = append(out, b.String())
				}
			})
		}
		return out
	}
	return nil
}

// textWords is a paragraph's words, by letters and digits, folded to lower case.
func textWords(s string) []string {
	return strings.Fields(strings.ToLower(strings.Join(spelt(s), " ")))
}

// spelt is a paragraph's words as they are written.
func spelt(s string) []string {
	return strings.FieldsFunc(s, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
}

// removedText is the text of before's paragraphs that isn't in after's: whole
// paragraphs that are gone, and runs of minRemovedWords words or more cut from
// a paragraph that is still there in some form.
func removedText(before, after []string) []string {
	left := map[string]int{}
	for _, p := range after {
		left[strings.Join(textWords(p), " ")]++
	}
	var gone []string // paragraphs whose words aren't in after as they were
	var goneText []string
	for _, p := range before {
		w := strings.Join(textWords(p), " ")
		if w == "" {
			continue
		}
		if left[w] > 0 {
			left[w]--
			continue
		}
		gone = append(gone, w)
		goneText = append(goneText, p)
	}
	if len(gone) == 0 {
		return nil
	}
	// The paragraphs of after that aren't in before as they were: what a gone
	// paragraph may have become.
	var changed [][]string
	var bags []map[string]int // changed's words, counted once, not for every paragraph compared
	for _, p := range after {
		w := strings.Join(textWords(p), " ")
		if left[w] > 0 {
			left[w]--
			changed = append(changed, strings.Fields(w))
			bags = append(bags, wordCounts(changed[len(changed)-1]))
		}
	}
	var out []string
	for i, g := range gone {
		gw := strings.Fields(g)
		best, bestShared := -1, 0
		if i < maxTextCompare {
			gone := wordCounts(gw)
			for j, c := range changed {
				if c == nil {
					continue
				}
				if s := sharedCounts(gone, bags[j]); s > bestShared {
					best, bestShared = j, s
				}
			}
		}
		// A paragraph that shares less than half its words with any that is left
		// is gone, whatever took its place.
		if best < 0 || bestShared*2 < len(gw) {
			out = append(out, quote(oneLine(goneText[i], 80), 80))
			continue
		}
		if len(gw) > maxCompareWords || len(changed[best]) > maxCompareWords {
			changed[best] = nil
			continue
		}
		written := spelt(goneText[i])
		for _, run := range cutRuns(gw, changed[best]) {
			out = append(out, quote(oneLine(strings.Join(written[run[0]:run[1]], " "), 80), 80))
		}
		changed[best] = nil
	}
	return out
}

// wordCounts is how many times each word is in ws.
func wordCounts(ws []string) map[string]int {
	have := make(map[string]int, len(ws))
	for _, w := range ws {
		have[w]++
	}
	return have
}

// sharedCounts is how many words two paragraphs share, each word counted as often as
// both have it: what shared of their words in order would find.
func sharedCounts(a, b map[string]int) int {
	if len(b) < len(a) {
		a, b = b, a
	}
	n := 0
	for w, c := range a {
		n += min(c, b[w])
	}
	return n
}

// cutRuns are the runs of minRemovedWords words or more of a that b doesn't
// keep, in order, as the start and end of each in a, by the longest sequence
// of words the two share.
func cutRuns(a, b []string) [][2]int {
	// lcs[i][j] is the longest common subsequence of a[i:] and b[j:].
	lcs := make([][]int, len(a)+1)
	for i := range lcs {
		lcs[i] = make([]int, len(b)+1)
	}
	for i := len(a) - 1; i >= 0; i-- {
		for j := len(b) - 1; j >= 0; j-- {
			if a[i] == b[j] {
				lcs[i][j] = lcs[i+1][j+1] + 1
			} else {
				lcs[i][j] = max(lcs[i+1][j], lcs[i][j+1])
			}
		}
	}
	var out [][2]int
	start := -1
	flush := func(end int) {
		if start >= 0 && end-start >= minRemovedWords {
			out = append(out, [2]int{start, end})
		}
		start = -1
	}
	i, j := 0, 0
	for i < len(a) {
		switch {
		case j < len(b) && a[i] == b[j]:
			flush(i)
			i, j = i+1, j+1
		case j < len(b) && lcs[i][j+1] >= lcs[i+1][j]:
			j++
		default:
			if start < 0 {
				start = i
			}
			i++
		}
	}
	flush(len(a))
	return out
}

// removedFinding says what text a turn took out, or nothing.
func removedFinding(before, after []string) []Finding {
	gone := removedText(before, after)
	if len(gone) == 0 {
		return nil
	}
	return []Finding{{Kind: RemovedText, Count: len(gone), Items: cut(gone),
		Text: fmt.Sprintf("Text it had before this turn is gone (%d %s): %s. If the person asked for that, tell them what was taken out; if not, put it back.",
			len(gone), plural(len(gone), "place", "places"), listed(gone, len(gone)))}}
}
