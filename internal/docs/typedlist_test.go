package docs_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/docs/docwire"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/tools"
	"github.com/ergonlabs-io/omni/internal/tools/sandbox"
)

// typedCV is a CV as TextEdit saves one: no styles and no lists. A bullet is a tab,
// "•" and a tab in the text, and a job's line is a bold title and plain dates.
func typedCV() pkg {
	run := func(rpr, text string) string {
		text = strings.ReplaceAll(text, "\t", `</w:t><w:tab/><w:t xml:space="preserve">`)
		return `<w:r><w:rPr>` + rpr + `</w:rPr><w:t xml:space="preserve">` + text + `</w:t></w:r>`
	}
	para := func(ppr string, runs ...string) string {
		return `<w:p><w:pPr>` + ppr + `</w:pPr>` + strings.Join(runs, "") + `</w:p>`
	}
	const font = `<w:rFonts w:ascii="Georgia" w:hAnsi="Georgia"/>`
	job := func(title, dates string) string {
		return para(`<w:spacing w:after="240"/>`, run(font+`<w:b/>`, title), run(font, dates))
	}
	bullet := func(text string) string {
		return para(`<w:ind w:left="720"/>`, run(font+`<w:color w:val="1A4B39"/>`, "\t•\t"), run(font, text))
	}
	body := para(``, run(font+`<w:b/><w:sz w:val="36"/>`, "Work")) + // p1
		job("Shop manager, Green Door Books", " (2021 to now)") + // p2
		bullet("Run a team of four") + // p3
		bullet("Look after orders and returns") + // p4
		job("Sales assistant, Harbour Toys", " (2017 to 2021)") + // p5
		bullet("Kept the till") + // p6
		para(``, run(font, "References on request.")) + // p7
		`<w:sectPr/>`
	return pkg{
		{"[Content_Types].xml", types("word/document.xml", "application/vnd.openxmlformats-officedocument.wordprocessingml.document.main+xml")},
		{"_rels/.rels", rels(rel("rId1", "officeDocument", "word/document.xml"))},
		{"word/document.xml", []byte(xmlHead + `<w:document ` + nsW + `><w:body>` + body + `</w:body></w:document>`)},
	}
}

// formatOf is the run properties of the run that holds text in a paragraph.
func formatOf(t *testing.T, para, text string) string {
	t.Helper()
	for _, r := range regexp.MustCompile(`(?s)<w:r[ >].*?</w:r>`).FindAllString(para, -1) {
		if strings.Contains(r, text) {
			return regexp.MustCompile(`(?s)<w:rPr>.*?</w:rPr>`).FindString(r)
		}
	}
	t.Fatalf("no run holds %q in %s", text, para)
	return ""
}

// paraWith is the paragraph of a Word part that has text in one of its runs.
func paraWith(t *testing.T, part []byte, text string) string {
	t.Helper()
	for _, p := range regexp.MustCompile(`(?s)<w:p[ >].*?</w:p>`).FindAllString(string(part), -1) {
		if strings.Contains(p, text) {
			return p
		}
	}
	t.Fatalf("no paragraph holds %q", text)
	return ""
}

// In a document whose bullets are typed characters, a new item starts with them
// too, however the model writes it. A recorded session lost them on each insert,
// was told "Saved", and spent a turn finding out why.
func TestAnItemOfATypedListHasItsBullet(t *testing.T) {
	if testing.Short() {
		t.Skip("runs the document engine")
	}
	for name, edit := range map[string]string{
		"words alone, like an item":   `{"op":"insert","after":"p2","text":"Plan events","like":"p3"}`,
		"tab bullet tab, like":        `{"op":"insert","after":"p2","text":"\t•\tPlan events","like":"p3"}`,
		"a tab, like":                 `{"op":"insert","after":"p2","text":"\tPlan events","like":"p3"}`,
		"a dash for the bullet, like": `{"op":"insert","after":"p2","text":"- Plan events","like":"p3"}`,
		"a bullet, after a title":     `{"op":"insert","after":"p2","text":"• Plan events"}`,
		"words alone, after an item":  `{"op":"insert","after":"p3","text":"Plan events"}`,
		"tracked":                     `{"op":"insert","after":"p3","text":"Plan events","tracked":true}`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := editDoc(t, "cv.docx", typedCV().zip(t), edit)
			at := "p3"
			if strings.Contains(edit, `"after":"p3"`) {
				at = "p4"
			}
			if got := e.after[at]; got != "\t•\tPlan events" {
				t.Fatalf("%s is %q", at, got)
			}
			p := paraWith(t, e.partsAft["word/document.xml"], "Plan events")
			if !strings.Contains(p, `<w:ind w:left="720"/>`) {
				t.Errorf("the item isn't indented as the others: %s", p)
			}
			// The bullet's colour is the bullet's, not the words'.
			if f := formatOf(t, p, "•"); !strings.Contains(f, "1A4B39") {
				t.Errorf("the bullet's format is %s", f)
			}
			if f := formatOf(t, p, "Plan events"); strings.Contains(f, "1A4B39") || !strings.Contains(f, "Georgia") {
				t.Errorf("the words' format is %s", f)
			}
			if tracked := strings.Contains(edit, "tracked"); tracked != strings.Contains(p, "<w:ins ") {
				t.Errorf("tracked is %v in %s", !tracked, p)
			}
		})
	}
}

// The example in omni doc help word: a job's title and bullets in one call. The
// title is bold and its dates plain, as the other jobs' are.
func TestANewJobInOneCallLooksLikeTheOthers(t *testing.T) {
	if testing.Short() {
		t.Skip("runs the document engine")
	}
	e := editDoc(t, "cv.docx", typedCV().zip(t),
		`{"op":"insert","after":"p1","text":"Events coordinator, Riverside & Co (2026 to now)","like":"p2"}`,
		`{"op":"insert","after":"p1","text":"Plan events\nLook after volunteers","like":"p3"}`)
	for at, want := range map[string]string{
		"p1": "Work", "p2": "Events coordinator, Riverside & Co (2026 to now)", "p3": "\t•\tPlan events",
		"p4": "\t•\tLook after volunteers", "p5": "Shop manager, Green Door Books (2021 to now)", "p6": "\t•\tRun a team of four",
	} {
		if e.after[at] != want {
			t.Errorf("%s is %q, not %q", at, e.after[at], want)
		}
	}
	// The answer says what was saved, not what was asked for.
	if want := `New: p2 "Events coordinator, Riverside & Co (2026 to now)", p3 "\t•\tPlan events", p4 "\t•\tLook after volunteers".`; !strings.Contains(e.reply.Stdout, want) {
		t.Errorf("the answer doesn't say %s: %s", want, e.reply.Stdout)
	}
	p := paraWith(t, e.partsAft["word/document.xml"], "Events coordinator")
	if f := formatOf(t, p, "Events coordinator"); !strings.Contains(f, "<w:b/>") {
		t.Errorf("the title isn't bold: %s", p)
	}
	if f := formatOf(t, p, "2026 to now"); strings.Contains(f, "<w:b/>") {
		t.Errorf("the dates are bold: %s", p)
	}
}

// What a line is like says nothing about where to change format when the new text
// hasn't its mark once, and a tab in any text is a tab.
func TestInsertedTextKeepsItsTabsAndOneFormatWithoutTheMark(t *testing.T) {
	if testing.Short() {
		t.Skip("runs the document engine")
	}
	e := editDoc(t, "cv.docx", typedCV().zip(t),
		`{"op":"insert","after":"p7","text":"Cook, Bluebell","like":"p2"}`,
		`{"op":"insert","after":"p7","text":"Role\tPlace","like":"p7"}`)
	if e.after["p8"] != "Cook, Bluebell" || e.after["p9"] != "Role\tPlace" {
		t.Fatalf("p8 is %q and p9 is %q", e.after["p8"], e.after["p9"])
	}
	if f := formatOf(t, paraWith(t, e.partsAft["word/document.xml"], "Bluebell"), "Cook, Bluebell"); !strings.Contains(f, "<w:b/>") {
		t.Errorf("the title isn't bold: %s", f)
	}
}

// With a real Word list nothing changes: the list draws the bullet, and one typed
// with tabs around it is dropped as "• " always was. A tab inside the text stays.
func TestARealListDrawsItsOwnBulletWhateverIsTyped(t *testing.T) {
	if testing.Short() {
		t.Skip("runs the document engine")
	}
	for _, text := range []string{`Plan events`, `• Plan events`, `\t•\tPlan events`, `\tPlan events`} {
		t.Run(text, func(t *testing.T) {
			t.Parallel()
			e := editDoc(t, "cv.docx", cvDocx().zip(t),
				`{"op":"insert","after":"p4","text":"`+text+`","like":"p2"}`, `{"op":"insert","after":"p3","text":"Role\tPlace"}`)
			if e.after["p4"] != "Role\tPlace" || e.after["p6"] != "Plan events" {
				t.Fatalf("p4 is %q and p6 is %q", e.after["p4"], e.after["p6"])
			}
			for _, words := range []string{"Plan events", "Role"} {
				if p := paraWith(t, e.partsAft["word/document.xml"], words); !strings.Contains(p, `<w:numId w:val="1"/>`) || strings.Contains(p, "•") {
					t.Errorf("%q isn't a plain item of the list: %s", words, p)
				}
			}
		})
	}
}

// A paragraph that is no longer there to be like is a refusal: saved in another look,
// the edit would be reported as done.
func TestAnInsertLikeAParagraphTheCallRemovedIsRefused(t *testing.T) {
	if testing.Short() {
		t.Skip("runs the document engine")
	}
	r := newRig(t)
	svc, s := newService(t, r, true)
	path := put(t, r.project, "cv.docx", typedCV().zip(t))
	v := view(t, svc, s, path)
	rep := call(t, svc, s, docwire.CLIRequest{Verb: "edit", Files: []string{"cv.docx"}, Hash: v.Hash,
		Edits: rawEdits(`{"op":"delete","at":"p3"}`, `{"op":"insert","after":"p2","text":"Plan events","like":"p3"}`)})
	if rep.Exit != docwire.ExitFailed || !strings.Contains(rep.Error, `The paragraph "like" names can't be copied from`) {
		t.Fatalf("exit %d, %q", rep.Exit, rep.Error)
	}
	if now := view(t, svc, s, path); now.Hash != v.Hash {
		t.Fatal("the document changed")
	}
}

// The person is shown the line that is saved, bullet and all, not the words as the
// model wrote them.
func TestAPreviewShowsTheBulletThatIsSaved(t *testing.T) {
	p := newPreviewRig(t)
	path := put(t, p.r.project, "cv.docx", typedCV().zip(t))
	v := view(t, p.svc, p.s, path)
	pv, err := p.preview(t, docwire.CLIRequest{Files: []string{"cv.docx"}, Hash: v.Hash,
		Edits: rawEdits(`{"op":"insert","after":"p2","text":"\tPlan events","like":"p3"}`)})
	if err != nil {
		t.Fatal(err)
	}
	d := pv.Preview()
	if d.Changes != 1 || d.Cut || !strings.Contains(d.Patch, "+ p3 \t•\tPlan events\n") {
		t.Fatalf("the preview is %+v", d)
	}
	if _, err := pv.Commit(); err != nil {
		t.Fatal(err)
	}
	after := view(t, p.svc, p.s, path)
	if got := texts(after)["p3"]; got != "\t•\tPlan events" || after.Hash != d.After {
		t.Fatalf("saved %q at %s, and the preview showed %s", got, after.Hash, d.After)
	}
}

// An edit whose words no document could take is refused with what to write
// instead, and before anyone is asked about it: PreviewBashEdit ends the call.
func TestAnEditNoDocumentCouldTakeIsRefusedBeforeAnyoneIsAsked(t *testing.T) {
	r := newRig(t)
	svc, s := newService(t, r, false)
	sb, err := sandbox.New(sandbox.Options{
		Policy: func() (sandbox.Policy, error) {
			folders := []event.Folder{{Path: r.project, Access: event.AccessRW}}
			return sandbox.Policy{Folders: folders, Project: folders}, nil
		},
		Home: r.home, OmniHome: r.omniHome,
	})
	if err != nil {
		t.Skipf("sandbox unavailable: %v", err)
	}
	defer sb.Close()
	hash := view(t, svc, s, put(t, r.project, "cv.docx", typedCV().zip(t))).Hash
	deck := view(t, svc, s, put(t, r.project, "deck.pptx", richPptx().zip(t))).Hash
	env := s.env()
	env.Workspace, env.Sandbox, env.Documents = r.project, sb, svc
	for _, c := range []struct{ file, edit, want string }{
		{"cv.docx", `{"op":"replace","at":"p3","find":"four","with":"four"}`, `"with" is the same text as "find"`},
		{"cv.docx", `{"op":"replace","at":"p3","find":"four","with":"four\nand five"}`, "Add paragraphs with insert"},
		{"cv.docx", `{"op":"replace","at":"p3","find":"four","with":"a\u0007b"}`, `"with" holds a control character`},
		{"cv.docx", `{"op":"insert","after":"p3","text":"a\u000bb"}`, `"text" holds a control character`},
		{"cv.docx", `{"op":"insert","after":"p3","text":"a\rb"}`, `Write a line break as \n`},
		{"cv.docx", `{"op":"insert","after":"p3","text":"` + strings.Repeat(`x\n`, 100) + `"}`, "at most 100 paragraphs, and this has 101"},
		{"cv.docx", `{"op":"insert","after":"p3","text":"` + strings.Repeat("x", 16001) + `"}`, "over 16000 characters"},
		{"cv.docx", `{"op":"comment","at":"p3","find":"four","text":"a\tb"}`, "a comment's text can't hold a tab"},
		{"cv.docx", `{"op":"comment","at":"p3","find":"four","text":"a","author":"` + strings.Repeat("x", 201) + `"}`, `"author" is over 200 characters`},
		{"deck.pptx", `{"op":"replace","at":"s1","find":"a","with":"a\nb"}`, "with set-text"},
	} {
		h := hash
		if c.file == "deck.pptx" {
			h = deck
		}
		in, _ := json.Marshal(map[string]any{"command": fmt.Sprintf("omni doc edit %s --hash %s --edit '%s'", c.file, h, c.edit)})
		pv, err := tools.PreviewBashEdit(context.Background(), tools.Call{ID: "c1", Name: "bash", Input: in}, env)
		var refused *tools.EditRefused
		if pv != nil || !errors.As(err, &refused) || !strings.Contains(refused.Reason, c.want) || !strings.Contains(refused.Reason, "edit 1: ") {
			t.Errorf("%.80s: preview %v, error %v", c.edit, pv != nil, err)
		}
		// The command itself, in a session that needn't ask, says the same.
		rep := call(t, svc, s, docwire.CLIRequest{Verb: "edit", Files: []string{c.file}, Hash: h, Edits: rawEdits(c.edit)})
		if rep.Exit != docwire.ExitUsage || !strings.Contains(rep.Error, c.want) {
			t.Errorf("%.80s: exit %d, %q", c.edit, rep.Exit, rep.Error)
		}
	}
}

// Text a document already holds can't pass for a paragraph this call added, whatever
// characters are in it: it would be restyled, and read back as new.
func TestAMarkInTheDocumentIsOnlyText(t *testing.T) {
	if testing.Short() {
		t.Skip("runs the document engine")
	}
	t.Parallel()
	const planted = "\uE000L0\uE001Planted words"
	cv := typedCV()
	cv[2].data = []byte(strings.Replace(string(cv[2].data), "References on request.", planted, 1))
	e := editDoc(t, "cv.docx", cv.zip(t), `{"op":"insert","after":"p3","text":"Plan events"}`)
	if e.after["p4"] != "\t•\tPlan events" || e.after["p8"] != planted {
		t.Fatalf("p4 is %q and p8 is %q", e.after["p4"], e.after["p8"])
	}
	if p := paraWith(t, e.partsAft["word/document.xml"], "Planted words"); strings.Contains(p, "w:ind") {
		t.Errorf("the document's own paragraph was restyled: %s", p)
	}
}

// A long line of punctuation beside the new one takes no longer than any other: a
// search that starts again at each character of it wouldn't end in time.
func TestALongLineOfPunctuationDoesntHoldUpAnInsert(t *testing.T) {
	if testing.Short() {
		t.Skip("runs the document engine")
	}
	t.Parallel()
	cv := typedCV()
	cv[2].data = []byte(strings.Replace(string(cv[2].data), "Shop manager, Green Door Books", strings.Repeat(".", 200_000)+"a", 1))
	e := editDoc(t, "cv.docx", cv.zip(t), `{"op":"insert","after":"p2","text":"Barista, Corner Cafe (2016)","like":"p5"}`,
		`{"op":"insert","after":"p2","text":"Baker, Mill Lane (2015)"}`)
	if !strings.Contains(string(e.partsAft["word/document.xml"]), "Mill Lane") {
		t.Fatal("the line wasn't added")
	}
}
