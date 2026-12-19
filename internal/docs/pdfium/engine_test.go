package pdfium_test

import (
	"bytes"
	"compress/gzip"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/docs/pdfium"
	"github.com/ergonlabs-io/omni/internal/docs/pdfium/pdftest"
)

// cache is one compile cache for the package's tests, so that only the first
// engine pays to compile the module.
var cache string

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "pdfium-test-")
	if err != nil {
		panic(err)
	}
	cache = dir
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

func start(t *testing.T, mib int) *pdfium.Engine {
	t.Helper()
	e, err := pdfium.Start(pdfium.Config{CacheDir: cache, MemoryMiB: mib})
	if err != nil {
		t.Fatalf("start: %v (%s)", err, pdfium.Raw(err))
	}
	t.Cleanup(e.Close)
	return e
}

func open(t *testing.T, e *pdfium.Engine, data []byte) *pdfium.Document {
	t.Helper()
	d, err := e.Open(data, "")
	if err != nil {
		t.Fatalf("open: %v (%s)", err, pdfium.Raw(err))
	}
	t.Cleanup(d.Close)
	return d
}

func text(t *testing.T, d *pdfium.Document, i int) string {
	t.Helper()
	p, err := d.Text(i)
	if err != nil {
		t.Fatalf("text of page %d: %v (%s)", i+1, err, pdfium.Raw(err))
	}
	return p.Text
}

func TestModuleIsPinned(t *testing.T) {
	m, err := pdfium.Module()
	if err != nil {
		t.Fatal(err)
	}
	if int64(len(m)) != pdfium.Pinned().Module.Size || !bytes.HasPrefix(m, []byte("\x00asm")) {
		t.Fatalf("module is %d bytes", len(m))
	}
}

// TestModuleIsGoPdfiums checks the pinned module is byte for byte the one the
// go-pdfium release in go.mod ships, when that module is in the local cache.
func TestModuleIsGoPdfiums(t *testing.T) {
	p := pdfium.Pinned().Source
	out, err := exec.Command("go", "list", "-m", "-f", "{{.Dir}}", p.GoModule).Output()
	dir := strings.TrimSpace(string(out))
	if err != nil || dir == "" {
		t.Skip("go-pdfium isn't in the module cache here")
	}
	upstream, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(p.GoModulePath)))
	if err != nil {
		t.Skip("go-pdfium's module isn't readable here")
	}
	m, err := pdfium.Module()
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(m, upstream) {
		t.Fatalf("the pinned module isn't go-pdfium %s's", p.GoModuleVersion)
	}
	if !strings.Contains(string(out), p.GoModuleVersion) {
		t.Fatalf("go.mod's go-pdfium is at %s, not the pin's %s", dir, p.GoModuleVersion)
	}
}

func TestTamperedModuleIsRefused(t *testing.T) {
	m, _ := pdfium.Module()
	m = bytes.Clone(m)
	m[len(m)/2] ^= 1
	var gz bytes.Buffer
	w := gzip.NewWriter(&gz)
	w.Write(m)
	w.Close()
	if _, err := pdfium.Unpack(gz.Bytes(), pdfium.Pinned()); err != pdfium.ErrNotPinned {
		t.Fatalf("a changed module unpacked: %v", err)
	}
	p := pdfium.Pinned()
	p.Archive.SHA256 = strings.Repeat("0", 64)
	if _, err := pdfium.Unpack(pdfium.Archive(), p); err != pdfium.ErrNotPinned {
		t.Fatalf("an archive with the wrong hash unpacked: %v", err)
	}
}

func TestText(t *testing.T) {
	e := start(t, 0)
	cases := []struct {
		name   string
		data   []byte
		want   string
		forbid string
	}{
		{"plain", pdftest.Page(pdftest.Line("Quarterly report for the board", 700), ""), "Quarterly report for the board", ""},
		{"incremental update", pdftest.IncrementalUpdate(), "AMOUNT DUE 900", "AMOUNT DUE 100"},
		{"broken xref", pdftest.BrokenXref(), "REPAIRED BODY TEXT", ""},
		{"page tree loop", pdftest.PageTreeLoop(), "LOOP PAGE", ""},
		{"invisible layer", pdftest.InvisibleLayer(), "INVOICE STATUS", ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			d := open(t, e, c.data)
			got := text(t, d, 0)
			if !strings.Contains(got, c.want) || c.forbid != "" && strings.Contains(got, c.forbid) {
				t.Fatalf("text %q, want %q", got, c.want)
			}
		})
	}
}

func TestPages(t *testing.T) {
	e := start(t, 0)
	d := open(t, e, pdftest.Pages("first page", "second page", "third page"))
	if d.Pages != 3 || !strings.Contains(text(t, d, 2), "third page") {
		t.Fatalf("pages %d", d.Pages)
	}
	if _, err := d.Text(3); pdfium.KindOf(err) != pdfium.Page {
		t.Fatalf("page 4 of 3: %v", err)
	}
	many := open(t, e, pdftest.ManyKids(200000))
	if many.Pages != 200000 || !strings.Contains(text(t, many, 199999), "MANY PAGES") {
		t.Fatalf("pages %d", many.Pages)
	}
}

func TestPasswords(t *testing.T) {
	e := start(t, 0)
	d := open(t, e, pdftest.Encrypted("OPENS WITHOUT A PASSWORD", "", "owner"))
	if got := text(t, d, 0); !strings.Contains(got, "OPENS WITHOUT A PASSWORD") {
		t.Fatalf("text %q", got)
	}
	if in, err := d.Info(); err != nil || !in.Encrypted || in.SecurityRevision != 2 {
		t.Fatalf("info %+v %v", in, err)
	}
	locked := pdftest.Encrypted("BEHIND A PASSWORD", "user", "owner")
	if _, err := e.Open(locked, ""); pdfium.KindOf(err) != pdfium.Password {
		t.Fatalf("opened with no password: %v (%s)", err, pdfium.Raw(err))
	}
	if _, err := e.Open(locked, "wrong"); pdfium.KindOf(err) != pdfium.Password {
		t.Fatalf("opened with the wrong password: %v", err)
	}
	d2, err := e.Open(locked, "user")
	if err != nil {
		t.Fatalf("the right password: %v", err)
	}
	defer d2.Close()
	if got := text(t, d2, 0); !strings.Contains(got, "BEHIND A PASSWORD") {
		t.Fatalf("text %q", got)
	}
}

func TestNotAPDF(t *testing.T) {
	e := start(t, 0)
	if _, err := e.Open([]byte("this is not a PDF at all"), ""); pdfium.KindOf(err) != pdfium.Unreadable {
		t.Fatalf("got %v", err)
	}
}

func TestActiveIsListed(t *testing.T) {
	e := start(t, 0)
	d := open(t, e, pdftest.Script())
	a, err := d.Active(10)
	if err != nil {
		t.Fatal(err)
	}
	if len(a.JavaScript) != 1 || a.JavaScript[0].Name != "greet" || a.JavaScript[0].Size == 0 || len(a.JavaScript[0].SHA256) != 64 {
		t.Fatalf("javascript %+v", a.JavaScript)
	}
	if len(a.Attachments) != 1 || a.Attachments[0] != "a.txt" {
		t.Fatalf("attachments %+v", a.Attachments)
	}
	var kinds []string
	for _, act := range a.Actions {
		kinds = append(kinds, act.Kind+" "+act.Target)
	}
	if strings.Join(kinds, ", ") != "uri https://example.invalid/track, launch calc.exe" {
		t.Fatalf("actions %q", kinds)
	}
	in, err := d.Info()
	if err != nil {
		t.Fatal(err)
	}
	if len(in.XFA) != 1 || in.XFA[0] != "xdp" {
		t.Fatalf("info %+v", in)
	}
	if a.PagesChecked != 1 {
		t.Fatalf("checked %d pages", a.PagesChecked)
	}
}

func TestRender(t *testing.T) {
	e := start(t, 0)
	d := open(t, e, pdftest.Page(pdftest.Line("RENDER ME", 700), ""))
	img, done, err := d.Render(0, 72, 16_000_000)
	if err != nil {
		t.Fatal(err)
	}
	defer done()
	if b := img.Bounds(); b.Dx() != 612 || b.Dy() != 792 {
		t.Fatalf("bounds %v", b)
	}
	img2, done2, err := d.Render(0, 300, 1_000_000)
	if err != nil {
		t.Fatal(err)
	}
	defer done2()
	if b := img2.Bounds(); b.Dx()*b.Dy() > 1_000_000 || b.Dx() < 800 {
		t.Fatalf("a capped render is %v", b)
	}
}

// TestFlateBomb is a 400 MB bomb: it stops inside the engine, which
// is then never used again, and a new engine reads ordinary files.
func TestFlateBomb(t *testing.T) {
	if testing.Short() {
		t.Skip("inflates hundreds of megabytes")
	}
	e := start(t, 0)
	d := open(t, e, pdftest.FlateBomb(400))
	t0 := time.Now()
	_, err := d.Text(0)
	if k := pdfium.KindOf(err); k != pdfium.Memory {
		t.Fatalf("the bomb read: %v (%s)", err, pdfium.Raw(err))
	}
	t.Logf("stopped in %s: %v (%.200s)", time.Since(t0), err, pdfium.Raw(err))
	if !e.Broken() {
		t.Fatal("the engine is still in use after a trap")
	}
	if _, err := e.Open(pdftest.Pages("after"), ""); pdfium.KindOf(err) != pdfium.Trap {
		t.Fatalf("a broken engine opened a file: %v", err)
	}
	fresh := start(t, 256)
	if got := text(t, open(t, fresh, pdftest.Pages("after the bomb")), 0); !strings.Contains(got, "after the bomb") {
		t.Fatalf("text %q", got)
	}
}

func TestNestedForms(t *testing.T) {
	e := start(t, 0)
	d := open(t, e, pdftest.NestedForms(2000))
	// PDFium stops at its own depth: the text comes back empty, not a crash.
	if _, err := d.Text(0); err != nil {
		t.Fatalf("nested forms: %v (%s)", err, pdfium.Raw(err))
	}
}

// Read gives each character with what the rules that judge it need, and the
// page's objects in painting order.
func TestReadCharsAndObjects(t *testing.T) {
	e := start(t, 0)
	d := open(t, e, pdftest.Page("0.5 g "+pdftest.Text("Hi", 100, 700, 20, ""), ""))
	pr, err := d.Read(0)
	if err != nil {
		t.Fatalf("%v (%s)", err, pdfium.Raw(err))
	}
	if pr.Width != 612 || len(pr.Chars) != 2 {
		t.Fatalf("page %+v", pr)
	}
	h := pr.Chars[0]
	if h.Unicode != 'H' || h.Size != 20 || h.Unmapped || h.Generated || h.Fill[0] < 120 || h.Fill[0] > 135 || h.Fill[3] != 255 ||
		h.Box[0] < 99 || h.Box[2] > 120 || h.Box[1] < 699 || h.Box[3] > 720 {
		t.Fatalf("char %+v", h)
	}
	if len(pr.Objects) != 1 || pr.Objects[0].Kind != pdfium.TextObject || pr.Objects[0].Mode != 0 {
		t.Fatalf("objects %+v", pr.Objects)
	}
	d = open(t, e, pdftest.ScannedPage([]string{"OCR WORDS"}, false))
	pr, err = d.Read(0)
	if err != nil || len(pr.Objects) != 2 || pr.Objects[0].Kind != pdfium.ImageObject || pr.Objects[0].Box[2] != 612 ||
		pr.Objects[1].Kind != pdfium.TextObject || pr.Objects[1].Mode != 3 {
		t.Fatalf("scan %+v %v", pr.Objects, err)
	}
	d = open(t, e, pdftest.Unmapped("abc"))
	if pr, err = d.Read(0); err != nil || len(pr.Chars) != 3 || !pr.Chars[0].Unmapped {
		t.Fatalf("unmapped %+v %v", pr.Chars, err)
	}
}

// Info and Active say whether a document is tagged, what its signatures
// cover and what its form fields hold.
func TestTaggedSignedAndFields(t *testing.T) {
	e := start(t, 0)
	in, err := open(t, e, pdftest.Tagged("x")).Info()
	if err != nil || !in.Tagged {
		t.Fatalf("tagged %+v %v", in, err)
	}
	signed := pdftest.Signed("x", 2)
	in, err = open(t, e, signed).Info()
	if err != nil || in.Signatures != 1 || len(in.Signed) != 1 || in.Signed[0].SubFilter != "adbe.pkcs7.detached" || len(in.Signed[0].ByteRange) != 4 {
		t.Fatalf("signed %+v %v", in, err)
	}
	if r := in.Signed[0].ByteRange; r[0] != 0 || r[2]+r[3] >= len(signed) {
		t.Fatalf("range %v of %d bytes", r, len(signed))
	}
	act, err := open(t, e, pdftest.Form()).Active(10)
	if err != nil || len(act.Fields) != 3 {
		t.Fatalf("fields %+v %v", act.Fields, err)
	}
	if f := act.Fields; f[0].Name != "payee" || f[0].Type != "text" || f[0].Value != "Acme Ltd" || f[0].Page != 1 || len(f[0].Options) != 0 || f[1].Type != "check box" || !f[1].Checked || !f[2].Hidden || !f[2].ReadOnly {
		t.Fatalf("fields %+v", f)
	}
	// A document with no form starts no form environment and lists none.
	if act, err := open(t, e, pdftest.Pages("x")).Active(10); err != nil || len(act.Fields) != 0 {
		t.Fatalf("no form %+v %v", act, err)
	}
}

// Read gives a tagged page's structure tree, in the tree's order, and the
// marked-content id of each character, which ties the two together; an
// untagged page has neither.
func TestReadStructureTree(t *testing.T) {
	e := start(t, 0)
	pr, err := open(t, e, pdftest.Columns(1, true, false)).Read(0)
	if err != nil {
		t.Fatalf("%v (%s)", err, pdfium.Raw(err))
	}
	var roles []string
	var mcids []int
	for _, g := range pr.Tags {
		if g.MCID >= 0 {
			mcids = append(mcids, g.MCID)
			if pr.Tags[g.Parent].Role != "P" {
				t.Fatalf("marked content %d is in a %q", g.MCID, pr.Tags[g.Parent].Role)
			}
		} else {
			roles = append(roles, g.Role)
		}
	}
	// The title, then the left column's lines (MCIDs 1, 3, 5, ...), then
	// the right's (2, 4, 6, ...), as the tree says.
	if len(mcids) != 25 || mcids[0] != 0 || mcids[1] != 1 || mcids[2] != 3 || mcids[13] != 2 || roles[0] != "Document" || pr.CutTags {
		t.Fatalf("tags %v roles %v", mcids, roles)
	}
	byMCID := map[int]string{}
	for _, c := range pr.Chars {
		if !c.Generated {
			byMCID[c.MCID] += string(c.Unicode)
		}
	}
	if !strings.HasPrefix(byMCID[0], "A Study") || !strings.HasPrefix(byMCID[1], "left column line 01") || !strings.HasPrefix(byMCID[2], "right column line 01") {
		t.Fatalf("chars by MCID %v", byMCID)
	}
	// The header and page number are artifacts: no MCID.
	if !strings.Contains(byMCID[-1], "Journal of Generated") {
		t.Fatalf("artifacts %q", byMCID[-1])
	}
	pr, err = open(t, e, pdftest.Columns(1, false, false)).Read(0)
	if err != nil || len(pr.Tags) != 0 || pr.Chars[0].MCID != -1 {
		t.Fatalf("untagged %v %v", pr.Tags, err)
	}
}

// TestRenderMapped places a character's box where the render drew it, with
// a crop box that moves the page's origin and with the page turned.
func TestRenderMapped(t *testing.T) {
	e := start(t, 0)
	for _, tc := range []struct{ name, extra string }{
		{"plain", ""},
		{"cropped", "/CropBox [50 100 612 792]"},
		{"rotated", "/Rotate 90"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data := pdftest.PageWith("0 g 200 400 40 30 re f", tc.extra)
			d := open(t, e, data)
			img, to, done, err := d.RenderMapped(0, 150, 16_000_000)
			if err != nil {
				t.Fatal(err)
			}
			defer done()
			box := to.Box([4]float32{200, 400, 240, 430})
			cx, cy := int((box[0]+box[2])/2), int((box[1]+box[3])/2)
			if r, _, _, _ := img.At(cx, cy).RGBA(); r > 0x1000 {
				t.Fatalf("the box's middle (%d, %d) isn't dark in a %v render: %v", cx, cy, img.Bounds(), box)
			}
			ox, oy := int(box[0])-10, int(box[1])-10
			if r, _, _, _ := img.At(ox, oy).RGBA(); r < 0xF000 {
				t.Fatalf("outside the box (%d, %d) is dark: %v", ox, oy, box)
			}
			if w := box[2] - box[0]; tc.name != "rotated" && (w < 40*150/72-2 || w > 40*150/72+2) {
				t.Fatalf("the box is %v pixels wide", w)
			}
		})
	}
}

func TestFillForm(t *testing.T) {
	e := start(t, 512)
	original := pdftest.Membership()
	d := open(t, e, original)
	saved, out, err := d.FillForm([]pdfium.Fill{
		{Name: "Full name", Text: "Maren Holloway"},
		{Name: "Address", Text: "1 Mill Lane\nBristol"},
		{Name: "Newsletter", On: true, IsOn: true},
		{Name: "Plan", Text: "family"},
		{Name: "Branch", Text: "Eastside"},
		{Name: "Interests", Text: "History"},
	})
	if err != nil || saved == nil {
		t.Fatalf("%v %+v (%s)", err, out, pdfium.Raw(err))
	}
	for _, o := range out {
		if o.Problem != "" {
			t.Errorf("%+v", o)
		}
	}
	// An incremental save: the original's bytes come first, unchanged.
	if !bytes.HasPrefix(saved, original) {
		t.Fatal("the saved copy doesn't begin with the original's bytes")
	}
	act, err := open(t, e, saved).Active(10)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]pdfium.Field{}
	for _, f := range act.Fields {
		got[f.Name] = f
	}
	for name, want := range map[string]string{"Full name": "Maren Holloway", "Branch": "Eastside", "Interests": "History", "Plan": "Family", "Office use": "card 0042"} {
		if got[name].Value != want {
			t.Errorf("%s: %q, want %q", name, got[name].Value, want)
		}
	}
	if !strings.Contains(pdfium.Lines(got["Address"].Value), "1 Mill Lane\nBristol") || !got["Newsletter"].Checked || !got["Plan"].Checked {
		t.Errorf("%+v", got)
	}
	if o := got["Branch"].Options; len(o) != 3 || o[1] != "Eastside" {
		t.Errorf("branch choices %v", o)
	}
	if o := got["Plan"].Options; len(o) != 2 || o[0] != "Basic" || o[1] != "Family" {
		t.Errorf("plan choices %v", o)
	}
	if got["Staff note"].Value != "" || !got["Staff note"].Hidden {
		t.Errorf("the hidden field changed: %+v", got["Staff note"])
	}
}

func TestFillFormSavesNothingWithAProblem(t *testing.T) {
	e := start(t, 512)
	d := open(t, e, pdftest.Membership())
	saved, out, err := d.FillForm([]pdfium.Fill{
		{Name: "Full name", Text: "Maren"},
		{Name: "Nope", Text: "x"},
		{Name: "Branch", Text: "Westside"},
		{Name: "Office use", Text: "x"},
		{Name: "Staff note", Text: "x"},
		{Name: "Email", On: true, IsOn: true},
		{Name: "Newsletter", Text: "perhaps"},
	})
	if err != nil || saved != nil {
		t.Fatalf("%v, %d bytes saved", err, len(saved))
	}
	want := map[string]string{"Full name": "", "Nope": "no field", "Branch": "no such choice", "Office use": "read-only", "Staff note": "hidden", "Email": "isn't a check box", "Newsletter": "takes true or false"}
	for _, o := range out {
		if !strings.Contains(o.Problem, want[o.Name]) || (want[o.Name] != "" && o.Problem == "") {
			t.Errorf("%s: %q", o.Name, o.Problem)
		}
	}
	if len(out[2].Options) != 3 {
		t.Errorf("choices %v", out[2].Options)
	}
}
