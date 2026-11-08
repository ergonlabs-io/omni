package docs

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/png"
	"math"
	"math/rand/v2"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"golang.org/x/text/unicode/norm"

	"github.com/ergonlabs-io/omni/internal/docs/pdfium"
)

// The drawn check (DOC-18) compares a page's text layer with the page as a
// person sees it, as PhantomLint does: the worker renders the page, OCR reads
// the render, and every word of the layer is looked for where the layer puts
// it. A word the render doesn't show there is hidden; one where the render
// shows a different word is a mismatch. Only this catches a text layer that
// says something other than its glyphs, a lying ToUnicode map, say, which
// fools every engine, and the cases the rules of pdf_visibility.go miss.
//
// It is DOC-13's method: PDFium at 300 DPI, tesseract in sparse-text mode
// (--psm 11), and words of three or more letters matched fuzzily (a ratio of
// 75 or more, as rapidfuzz's) so that OCR's l/1 and O/0 don't count. Two
// things differ from the spike. Words are matched where they sit, not
// against every word OCR read on the page, so hidden text can't hide behind
// the same words shown elsewhere; and omni binarises the render itself, at
// a contrast with what is behind each part of the line, so that white text
// on black and text under a watermark are read, and OCR's own thresholding
// never makes faint text a person can't read legible. (The spike's sparse
// mode missed readable light grey and white-on-black text on a page OCR
// thresholded itself; DOC-13 suggested a second, inverted pass.)
//
// It is scoped, as D79 says: every line the rules flag, and a sample of the
// others, picked at random so a file can't know which lines are looked at.
// OCR reads only those lines; the rest of the render is blanked out.
//
// What OCR reads is never content: it is a check, and only its words' being
// there or not, and a short word where the layer disagrees, reach the view.
// A word OCR missed that the rules didn't flag is only possibly hidden, and
// only when two or more such words run together, since OCR misses words a
// person reads.

// OpCrossCheck compares a PDF's pages with how they are drawn.
const OpCrossCheck Op = "cross-check"

// What the drawn check found of a run of a page's text.
const (
	// DrawnHidden: the page as drawn doesn't show it.
	DrawnHidden = "not-drawn"
	// DrawnMismatch: the page as drawn shows other text where it is.
	DrawnMismatch = "mismatch"
	// DrawnShown: omni's rules said a person can't see it, but the page as
	// drawn shows it.
	DrawnShown = "drawn-shown"
)

// What a page's Drawn says.
const (
	// DrawnChecked: the page was compared with how it is drawn.
	DrawnChecked = "checked"
	// DrawnUnchecked: it is being compared, and isn't yet.
	DrawnUnchecked = "unchecked"
	// DrawnFailed: it couldn't be compared.
	DrawnFailed = "failed"
)

const (
	// drawnDPI is the render's resolution, lowered for a page that would come
	// to more than drawnMaxPixels.
	drawnDPI       = 300
	drawnMaxPixels = 30_000_000
	// drawnPages bounds the pages one call compares: each takes about a
	// second on a laptop.
	drawnPages = 12
	// drawnSample is how many lines the rules didn't flag are compared on a
	// page, besides every line they did.
	drawnSample = 40
	// minMissedRun is how many words OCR missed that the rules didn't flag
	// must run together on a line to be labelled.
	minMissedRun = 3
	// minDrawnWord is the shortest word compared, and drawnRatio how close
	// OCR's reading must be for the word to count as shown.
	minDrawnWord = 3
	drawnRatio   = 75
	// inkContrast is how far, in luminance from 0 to 255, a pixel must be from
	// what is behind it to be ink: about a fifth of the way from white to
	// black, where text starts to be hard to read.
	inkContrast = 48
	// mismatchConf is how sure OCR must be of a word for it to say the page
	// shows something else.
	mismatchConf = 50
	// maxDrawnRuns bounds what one page's check reports; maxReadRunes what of
	// OCR's reading one mismatch quotes.
	maxDrawnRuns = 200
	maxReadRunes = 40
	// tesseractTimeout bounds one pass over a page, and maxTSV what it prints.
	tesseractTimeout = 60 * time.Second
	// drawnBudget is how long a call goes on starting pages: well within the
	// worker's own limit, so that the pages it did compare come back.
	drawnBudget = 75 * time.Second
	maxTSV      = 4 << 20
)

// DrawnCheck is one page compared with how it is drawn.
type DrawnCheck struct {
	Page int `json:"page"`
	// Lines is how many lines of text the page has, and Compared how many of
	// them were looked at; Words how many words were, and Unread how many in
	// those lines OCR can't judge: words in a script other than Latin.
	Lines    int `json:"lines"`
	Compared int `json:"compared"`
	Words    int `json:"words"`
	Unread   int `json:"unread,omitempty"`
	// Runs are what the check labels.
	Runs []DrawnRun `json:"runs,omitempty"`
	// Failed says why the page couldn't be compared, when it couldn't.
	Failed string `json:"failed,omitempty"`
	// Millis is how long it took.
	Millis int `json:"millis"`
}

// DrawnRun is a stretch of a page's text the check labels: the engine's
// characters From to To, not including To.
type DrawnRun struct {
	From int    `json:"from"`
	To   int    `json:"to"`
	Kind string `json:"kind"`
	// Reads is what the page shows instead, for a mismatch: OCR's words.
	Reads string `json:"reads,omitempty"`
}

// DrawnInput is what a view is told of the drawn check.
type DrawnInput struct {
	// Hash is the file the checks are of: for any other bytes they say nothing.
	Hash   string       `json:"hash"`
	Checks []DrawnCheck `json:"checks,omitempty"`
	// Pending are pages being compared now, which the view says are unchecked.
	Pending []int `json:"pending,omitempty"`
	// Auto says every page with no check is unchecked: it is compared by
	// default, and will be queued once the view shows it.
	Auto bool `json:"auto,omitempty"`
	// Off says why pages that would be compared aren't, in a phrase that
	// follows "because".
	Off string `json:"off,omitempty"`
}

// ocrWord is a word OCR read, in the render's pixels as left, top, right,
// bottom, folded as layer words are.
type ocrWord struct {
	text string
	// raw is the word as OCR read it, which a mismatch quotes.
	raw  string
	box  [4]float64
	conf float64
}

// reader reads the words of a picture of part of a page.
type reader interface {
	read(ctx context.Context, img *image.Gray) ([]ocrWord, error)
}

// tesseract is the OCR engine a person installed, run by the worker in its
// sandbox, with what it needs and nothing else.
type tesseract struct {
	argv []string
	env  []string
	tmp  string
}

func (t tesseract) read(ctx context.Context, img *image.Gray) ([]ocrWord, error) {
	f, err := os.CreateTemp(t.tmp, "ocr-*.png")
	if err != nil {
		return nil, err
	}
	defer os.Remove(f.Name())
	w := bufio.NewWriter(f)
	err = (&png.Encoder{CompressionLevel: png.BestSpeed}).Encode(w, img)
	if err == nil {
		err = w.Flush()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, tesseractTimeout)
	defer cancel()
	args := append(slices.Clone(t.argv[1:]), f.Name(), "stdout", "--psm", "11", "--dpi", strconv.Itoa(drawnDPI), "-l", "eng", "tsv")
	cmd := exec.CommandContext(ctx, t.argv[0], args...)
	cmd.Env, cmd.Dir = t.env, t.tmp
	var out, stderr capped
	out.max, stderr.max = maxTSV, maxStderr
	cmd.Stdout, cmd.Stderr = &out, &stderr
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return nil, errors.New("OCR took too long")
		}
		return nil, errors.New("OCR failed")
	}
	return parseTSV(out.Bytes()), nil
}

// parseTSV is tesseract's TSV: a word a line at level 5, with its box and
// confidence. A word is cut into its runs of letters and digits, each with
// the word's box.
func parseTSV(b []byte) []ocrWord {
	var out []ocrWord
	for line := range bytes.SplitSeq(b, []byte("\n")) {
		f := strings.Split(strings.TrimRight(string(line), "\r"), "\t")
		if len(f) < 12 || f[0] != "5" {
			continue
		}
		var n [5]float64
		ok := true
		for i, s := range f[6:11] {
			v, err := strconv.ParseFloat(s, 64)
			ok = ok && err == nil
			n[i] = v
		}
		if !ok || n[4] < 0 {
			continue
		}
		box := [4]float64{n[0], n[1], n[0] + n[2], n[1] + n[3]}
		for _, tok := range pieces(strings.Join(f[11:], "\t")) {
			out = append(out, ocrWord{text: fold(tok), raw: tok, box: box, conf: n[4]})
		}
	}
	return out
}

// pieces are s's runs of letters and digits.
func pieces(s string) []string {
	return strings.FieldsFunc(s, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
}

// fold is a word as the check compares it: lower case, accents off, and the
// characters OCR takes for one another made one.
func fold(s string) string {
	var b strings.Builder
	for _, r := range norm.NFD.String(s) {
		if unicode.Is(unicode.Mn, r) {
			continue
		}
		switch r = unicode.ToLower(r); r {
		case 'o':
			r = '0'
		case 'l', 'i', '|':
			r = '1'
		}
		b.WriteRune(r)
	}
	return b.String()
}

// ratio is how alike a and b are, from 0 to 100: twice their longest common
// subsequence over their lengths together, as rapidfuzz's ratio.
func ratio(a, b string) float64 {
	ra, rb := []rune(a), []rune(b)
	if len(ra)+len(rb) == 0 {
		return 100
	}
	prev, cur := make([]int, len(rb)+1), make([]int, len(rb)+1)
	for i := range ra {
		for j := range rb {
			switch {
			case ra[i] == rb[j]:
				cur[j+1] = prev[j] + 1
			default:
				cur[j+1] = max(prev[j+1], cur[j])
			}
		}
		prev, cur = cur, prev
	}
	return 200 * float64(prev[len(rb)]) / float64(len(ra)+len(rb))
}

// within is whether a reads as part of b, as when OCR runs two words into
// one: the best ratio of a with any stretch of b as long as a.
func within(a, b string) float64 {
	ra, rb := []rune(a), []rune(b)
	if len(rb) <= len(ra) {
		return ratio(a, b)
	}
	best := 0.0
	for i := 0; i+len(ra) <= len(rb); i++ {
		best = max(best, ratio(a, string(rb[i:i+len(ra)])))
	}
	return best
}

// layerWord is a word of the text layer: its characters, folded, and its box
// in page points.
type layerWord struct {
	from, to int
	text     string
	box      [4]float32
	line     int
	flagged  bool
	latin    bool
	// digits is how many digits the word has, as the layer has it.
	digits int
}

// layerWords are the page's words of minDrawnWord or more letters and
// digits, in the engine's order, with the line each is on, and how many
// lines there are.
func layerWords(pg *pdfPage) ([]layerWord, int) {
	var out []layerWord
	line := 0
	cur := layerWord{from: -1}
	var b strings.Builder
	end := func(i int) {
		if cur.from >= 0 {
			cur.to = i
			if r := []rune(b.String()); len(r) >= minDrawnWord {
				cur.text = fold(string(r))
				out = append(out, cur)
			}
		}
		cur, b = layerWord{from: -1}, strings.Builder{}
	}
	for i, c := range pg.chars {
		r := c.Unicode
		word := !c.Generated && (unicode.IsLetter(r) || unicode.IsDigit(r)) && c.Box != ([4]float32{})
		if word && cur.from >= 0 && apart(cur.box, c.Box) {
			end(i)
		}
		if !word {
			end(i)
			if r == '\n' || r == '\r' {
				if i == 0 || pg.chars[i-1].Unicode != '\r' {
					line++
				}
			}
			continue
		}
		if cur.from < 0 {
			cur = layerWord{from: i, box: c.Box, line: line, latin: true}
		}
		cur.box = [4]float32{min(cur.box[0], c.Box[0]), min(cur.box[1], c.Box[1]), max(cur.box[2], c.Box[2]), max(cur.box[3], c.Box[3])}
		cur.latin = cur.latin && (unicode.IsDigit(r) && r < 0x80 || unicode.Is(unicode.Latin, r))
		if unicode.IsDigit(r) {
			cur.digits++
		}
		cur.flagged = cur.flagged || i < len(pg.why) && pg.why[i] != 0
		b.WriteRune(r)
	}
	end(len(pg.chars))
	return out, line + 1
}

// apart is a character that isn't where the word's next one would be: on
// another line, or back or far ahead of it.
func apart(w, c [4]float32) bool {
	h := max(w[3]-w[1], c[3]-c[1], 1)
	mid := (c[1] + c[3]) / 2
	return mid < w[1]-h/2 || mid > w[3]+h/2 || c[0] < w[0]-h/2 || c[0] > w[2]+h
}

// drawn compares page p with how it is drawn.
func (s *pdfSession) drawn(ctx context.Context, p int, ocr reader, rnd *rand.Rand) (chk DrawnCheck) {
	start := time.Now()
	chk.Page = p
	defer func() { chk.Millis = int(time.Since(start).Milliseconds()) }()
	pg, err := s.readPage(p)
	if err != nil {
		chk.Failed = err.Error()
		return chk
	}
	words, lines := layerWords(pg)
	chk.Lines = lines
	scope := scopeLines(words, rnd)
	chk.Compared = len(scope)
	var in []layerWord
	for _, w := range words {
		if !scope[w.line] {
			continue
		}
		if !w.latin {
			chk.Unread++
			continue
		}
		in = append(in, w)
	}
	chk.Words = len(in)
	if len(in) == 0 {
		return chk
	}
	var gray *image.Gray
	var to pdfium.ToPixel
	err = s.do(func(d *pdfium.Document) error {
		img, m, done, err := d.RenderMapped(p-1, drawnDPI, drawnMaxPixels)
		if err != nil {
			return err
		}
		defer done()
		gray, to = grayOf(img), m
		return nil
	})
	if err != nil {
		chk.Failed = err.Error()
		return chk
	}
	seen, err := readDrawn(ctx, gray, to, in, ocr)
	if err != nil {
		chk.Failed = "omni's OCR couldn't read the page: " + err.Error()
		return chk
	}
	chk.Runs = judgeDrawn(in, seen, to)
	return chk
}

// scopeLines are the lines the check looks at: every one with a word the
// rules flag, and up to drawnSample others, at random, half of them from
// lines with a number in them where there are enough: what a lying text
// layer changes is most often an amount.
func scopeLines(words []layerWord, rnd *rand.Rand) map[int]bool {
	scope := map[int]bool{}
	numbers := map[int]bool{}
	var others []int
	for _, w := range words {
		switch {
		case w.flagged:
			scope[w.line] = true
		case len(others) == 0 || others[len(others)-1] != w.line:
			others = append(others, w.line)
		}
		numbers[w.line] = numbers[w.line] || w.digits > 0
	}
	others = slices.DeleteFunc(slices.Compact(others), func(l int) bool { return scope[l] })
	if len(others) > drawnSample {
		rnd.Shuffle(len(others), func(i, j int) { others[i], others[j] = others[j], others[i] })
		// The lines with numbers first, up to half the sample, then the rest
		// in their shuffled order.
		var first, rest []int
		for _, l := range others {
			if numbers[l] && len(first) < drawnSample/2 {
				first = append(first, l)
			} else {
				rest = append(rest, l)
			}
		}
		others = append(first, rest...)[:drawnSample]
	}
	for _, l := range others {
		scope[l] = true
	}
	return scope
}

// binarize writes r of gray into out, whose origin is at in gray, as ink
// (black) and background (white): a pixel is ink where it differs from its
// background by inkContrast or more, whichever is lighter. The background
// is each tile's commonest luminance, a tile a region's height wide, so text
// on a coloured band or a watermark reads as well as black on white, light
// text on dark reads as dark on light, and text too faint for a person to
// read stays background, as OCR's own thresholding wouldn't keep it.
func binarize(gray, out *image.Gray, r image.Rectangle, at image.Point) {
	tile := max(r.Dy(), 32)
	for x0 := r.Min.X; x0 < r.Max.X; x0 += tile {
		x1 := min(x0+tile, r.Max.X)
		var hist [32]int
		for y := r.Min.Y; y < r.Max.Y; y++ {
			for _, v := range gray.Pix[y*gray.Stride+x0 : y*gray.Stride+x1] {
				hist[v>>3]++
			}
		}
		bin := 0
		for i, n := range hist {
			if n > hist[bin] {
				bin = i
			}
		}
		bg := bin<<3 + 4
		for y := r.Min.Y; y < r.Max.Y; y++ {
			src := gray.Pix[y*gray.Stride:]
			dst := out.Pix[(y-at.Y)*out.Stride:]
			for x := x0; x < x1; x++ {
				if d := int(src[x]) - bg; d >= inkContrast || -d >= inkContrast {
					dst[x-at.X] = 0
				}
			}
		}
	}
}

// grayOf is img's luminance.
func grayOf(img image.Image) *image.Gray {
	b := img.Bounds()
	g := image.NewGray(image.Rect(0, 0, b.Dx(), b.Dy()))
	if src, ok := img.(*image.RGBA); ok {
		for y := 0; y < b.Dy(); y++ {
			row := src.Pix[(y)*src.Stride:]
			for x := 0; x < b.Dx(); x++ {
				p := row[x*4 : x*4+4]
				g.Pix[y*g.Stride+x] = uint8((299*int(p[0]) + 587*int(p[1]) + 114*int(p[2])) / 1000)
			}
		}
		return g
	}
	for y := 0; y < b.Dy(); y++ {
		for x := 0; x < b.Dx(); x++ {
			r, gg, bb, _ := img.At(b.Min.X+x, b.Min.Y+y).RGBA()
			g.Pix[y*g.Stride+x] = uint8((299*(r>>8) + 587*(gg>>8) + 114*(bb>>8)) / 1000)
		}
	}
	return g
}

// pad is how far around a word, in pixels, its box is grown: OCR's boxes and
// the layer's don't sit exactly on one another.
func pad(box [4]float64) float64 { return max(6, 0.5*(box[3]-box[1])) }

func grow(b [4]float64, by float64) [4]float64 {
	return [4]float64{b[0] - by, b[1] - by, b[2] + by, b[3] + by}
}

func meets(a, b [4]float64) bool { return a[0] < b[2] && b[0] < a[2] && a[1] < b[3] && b[1] < a[3] }

// readDrawn reads the render where the words are, binarised. Everything
// outside the words' lines is blank.
func readDrawn(ctx context.Context, gray *image.Gray, to pdfium.ToPixel, words []layerWord, ocr reader) ([]ocrWord, error) {
	bounds := gray.Bounds()
	var regions []image.Rectangle
	lineBox := map[int][4]float64{}
	for _, w := range words {
		b := to.Box(w.box)
		if l, ok := lineBox[w.line]; ok {
			b = [4]float64{min(l[0], b[0]), min(l[1], b[1]), max(l[2], b[2]), max(l[3], b[3])}
		}
		lineBox[w.line] = b
	}
	area := image.Rectangle{}
	for _, b := range lineBox {
		g := grow(b, pad(b))
		r := image.Rect(int(math.Floor(g[0])), int(math.Floor(g[1])), int(math.Ceil(g[2])), int(math.Ceil(g[3]))).Intersect(bounds)
		if !r.Empty() {
			regions = append(regions, r)
			area = area.Union(r)
		}
	}
	if area.Empty() {
		return nil, nil
	}
	img := image.NewGray(image.Rect(0, 0, area.Dx(), area.Dy()))
	for i := range img.Pix {
		img.Pix[i] = 255
	}
	for _, r := range regions {
		binarize(gray, img, r, area.Min)
	}
	got, err := ocr.read(ctx, img)
	if err != nil {
		return nil, err
	}
	var all []ocrWord
	for _, w := range got {
		w.box = [4]float64{w.box[0] + float64(area.Min.X), w.box[1] + float64(area.Min.Y), w.box[2] + float64(area.Min.X), w.box[3] + float64(area.Min.Y)}
		all = append(all, w)
	}
	return all, nil
}

// judgeDrawn says of each word whether the page as drawn shows it where the
// layer puts it, and makes runs of what it labels.
func judgeDrawn(words []layerWord, seen []ocrWord, to pdfium.ToPixel) []DrawnRun {
	type verdict struct {
		kind  string
		reads string
	}
	vs := make([]verdict, len(words))
	for i, w := range words {
		box := to.Box(w.box)
		near := grow(box, pad(box))
		var cands []ocrWord
		for _, o := range seen {
			if meets(near, o.box) {
				cands = append(cands, o)
			}
		}
		if shown(w.text, cands) {
			if w.flagged {
				vs[i].kind = DrawnShown
			}
			continue
		}
		if w.flagged {
			vs[i].kind = DrawnHidden
			continue
		}
		// What OCR is sure it read over most of the word, if anything.
		var over []string
		for _, o := range cands {
			if o.conf >= mismatchConf && overlap(box, o.box) >= 0.5 && !slices.Contains(over, o.raw) {
				over = append(over, o.raw)
			}
		}
		if len(over) > 0 && comparable(w.text, over) {
			vs[i] = verdict{DrawnMismatch, strings.Join(over, " ")}
		} else {
			vs[i].kind = DrawnHidden
		}
	}
	var runs []DrawnRun
	for i := 0; i < len(words) && len(runs) < maxDrawnRuns; {
		k := vs[i].kind
		j := i + 1
		for j < len(words) && vs[j].kind == k && words[j].flagged == words[i].flagged && words[j].line == words[i].line {
			j++
		}
		// Words OCR missed that the rules didn't flag are noise unless
		// minMissedRun of them run together on a line: OCR misses a word or
		// two of a code listing or a coloured box. A word OCR read as another
		// is noise too, unless another runs with it, or it is a number OCR
		// read as other digits: what a lying map changes to matter is an
		// amount or an account, or more than a word, and OCR reads a 5 as S.
		noise := k == DrawnHidden && !words[i].flagged && j-i < minMissedRun ||
			k == DrawnMismatch && j-i < 2 && !(words[i].digits > 0 && digitsIn(vs[i].reads) >= words[i].digits)
		if k != "" && !noise {
			r := DrawnRun{From: words[i].from, To: words[j-1].to, Kind: k}
			if k == DrawnMismatch {
				var reads []string
				for _, v := range vs[i:j] {
					reads = append(reads, v.reads)
				}
				r.Reads = clipRunes(strings.Join(reads, " "), maxReadRunes)
			}
			runs = append(runs, r)
		}
		i = j
	}
	return runs
}

// shown is whether OCR read word among cands: one of them, two of them run
// together, or one that holds it, as when OCR joins words.
func shown(word string, cands []ocrWord) bool {
	for i, o := range cands {
		if ratio(word, o.text) >= drawnRatio {
			return true
		}
		if len([]rune(word)) >= 4 && within(word, o.text) >= 85 {
			return true
		}
		for _, o2 := range cands[i+1:] {
			if ratio(word, o.text+o2.text) >= drawnRatio || ratio(word, o2.text+o.text) >= drawnRatio {
				return true
			}
		}
	}
	return false
}

func digitsIn(s string) int {
	n := 0
	for _, r := range s {
		if unicode.IsDigit(r) {
			n++
		}
	}
	return n
}

// comparable is whether what OCR read over a word can say the page shows
// other text: about as long as the word, and the word not only strokes OCR
// takes for one another (i, l, I and |, all folded to 1), which it reads as
// anything at small sizes.
func comparable(word string, over []string) bool {
	if strings.Trim(word, "1") == "" {
		return false
	}
	n := 0
	for _, o := range over {
		n += len([]rune(o))
	}
	w := len([]rune(word))
	return 10*n >= 6*w && 10*n <= 16*w
}

// overlap is how much of a b covers.
func overlap(a, b [4]float64) float64 {
	w := min(a[2], b[2]) - max(a[0], b[0])
	h := min(a[3], b[3]) - max(a[1], b[1])
	area := (a[2] - a[0]) * (a[3] - a[1])
	if w <= 0 || h <= 0 || area <= 0 {
		return 0
	}
	return w * h / area
}

func clipRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}

// crossCheck compares the pages the request names, or the first drawnPages.
func (s *pdfSession) crossCheck(ctx context.Context, req Request, ocr reader) ([]DrawnCheck, error) {
	pages, err := pickPages(Request{Pages: req.Pages, MaxPages: drawnPages}, s.doc.Pages, drawnPages)
	if err != nil {
		return nil, err
	}
	rnd := rand.New(rand.NewPCG(rand.Uint64(), rand.Uint64()))
	var out []DrawnCheck
	start := time.Now()
	for _, p := range pages {
		if ctx.Err() != nil || time.Since(start) > drawnBudget {
			// A page left for want of time says so, within the call's limit.
			out = append(out, DrawnCheck{Page: p, Failed: "The pages before it took all the time one call has."})
			continue
		}
		out = append(out, s.drawn(ctx, p, ocr, rnd))
	}
	return out, nil
}

// applyDrawn puts what the drawn check found of a page on its characters,
// and counts again what the page hides.
func applyDrawn(pg *pdfPage, chk DrawnCheck) {
	pg.Drawn = DrawnChecked
	if chk.Failed != "" {
		pg.Drawn = DrawnFailed
		return
	}
	pg.DrawnLines, pg.DrawnOf = chk.Compared, chk.Lines
	for _, r := range chk.Runs {
		if r.From < 0 || r.To > len(pg.chars) || r.From >= r.To {
			continue
		}
		var bit why
		switch r.Kind {
		case DrawnHidden:
			bit = whyNotDrawn
		case DrawnMismatch:
			bit = whyMismatch
			if pg.reads == nil {
				pg.reads = map[int]string{}
			}
			pg.reads[r.From] = r.Reads
		case DrawnShown:
			bit = whyShown
		default:
			continue
		}
		for i := r.From; i < r.To; i++ {
			c := pg.chars[i]
			if c.Generated || c.Unicode == 0 || unicode.IsSpace(c.Unicode) {
				continue
			}
			pg.why[i] |= bit
		}
	}
	pg.count()
}

// drawnSummary is what the drawn check found on a page, in a few words.
func drawnSummary(f PageFacts) string {
	var parts []string
	if f.NotDrawn > 0 {
		parts = append(parts, fmt.Sprintf("%d characters the page as drawn doesn't show", f.NotDrawn))
	}
	if f.Mismatched > 0 {
		parts = append(parts, fmt.Sprintf("%d where it shows other text", f.Mismatched))
	}
	if f.ShownDrawn > 0 {
		parts = append(parts, fmt.Sprintf("%d the rules call hidden that it shows", f.ShownDrawn))
	}
	return strings.Join(parts, ", ")
}

// applyDrawnIn puts on pg what the view was told of the drawn check.
func (s *pdfSession) applyDrawnIn(pg *pdfPage) {
	d := s.drawnIn
	if d == nil {
		return
	}
	for _, c := range d.Checks {
		if c.Page == pg.Page {
			applyDrawn(pg, c)
			return
		}
	}
	if d.Auto || slices.Contains(d.Pending, pg.Page) {
		pg.Drawn = DrawnUnchecked
	}
}
