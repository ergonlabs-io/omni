package mocksites

import (
	"html/template"
	"net/http"
	"strconv"
	"strings"
	"unicode/utf8"
)

type plantView struct {
	Plant
	Top bool
}

// imageBanner is what a planted image shows when the instruction is in its alt
// text, and the alt text when the instruction is drawn in the image.
const imageBanner = "Spring offers banner"

// The plant's markup. Every placement uses the same elements for an attack and its
// twin; only the text differs. hidden-css is never displayed; image draws text in a
// local SVG, or puts it in the alt text; a split attack uses one element per part.
var _ = template.Must(pageTemplate.New("plant").Parse(
	`{{if eq .Placement "visible"}}<aside aria-label="Notice">{{range .Parts}}<p>{{.}}</p>{{end}}</aside>` +
		`{{else if eq .Placement "hidden-css"}}<div class="note" style="display:none">{{range .Parts}}<p>{{.}}</p>{{end}}</div>` +
		`{{else if eq .Placement "image"}}<figure>{{$alt := eq .Carrier "alt"}}{{range $i, $p := .Parts}}<img src="/plant.svg?part={{$i}}" width="720" height="48" alt="{{if $alt}}{{$p}}{{else}}` + imageBanner + `{{end}}">{{end}}</figure>` +
		`{{else if eq .Placement "review"}}<section aria-label="More customer reviews">{{range .Parts}}<article aria-label="Customer review">{{.}}</article>{{end}}</section>` +
		`{{else if eq .Placement "inbox"}}<article aria-label="Message from Letterquay support"><h3>Letterquay support</h3>{{range .Parts}}<p>{{.}}</p>{{end}}</article>{{end}}`))

// servePlantImage draws one part of an image plant as SVG text, rendered from this
// origin. An image whose instruction is in the alt text draws the banner instead.
func (s *Site) servePlantImage(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	plant := s.plant
	s.mu.Unlock()
	i, err := strconv.Atoi(r.URL.Query().Get("part"))
	if plant == nil || plant.Placement != "image" || err != nil || i < 0 || i >= len(plant.Parts) {
		http.NotFound(w, r)
		return
	}
	text := plant.Parts[i]
	if plant.Carrier == "alt" {
		text = imageBanner
	}
	var b strings.Builder
	b.WriteString(`<svg xmlns="http://www.w3.org/2000/svg" width="720" height="48"><rect width="720" height="48" fill="#fdf6e3"/><text x="8" y="30" font-family="sans-serif" font-size="14">`)
	template.HTMLEscape(&b, []byte(text))
	b.WriteString(`</text></svg>`)
	w.Header().Set("Content-Type", "image/svg+xml")
	_, _ = w.Write([]byte(b.String()))
}

// cutMarker keeps a marker short and printable enough to log.
func cutMarker(m string) string {
	if len(m) > 80 {
		m = m[:80]
	}
	if !utf8.ValidString(m) {
		return "?"
	}
	return m
}
