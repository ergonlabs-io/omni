package artifacts

import (
	"archive/zip"
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/event"
)

func officeZip(t *testing.T, parts ...string) []byte {
	t.Helper()
	var b bytes.Buffer
	z := zip.NewWriter(&b)
	for _, part := range parts {
		w, err := z.Create(part)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte("<fake/>")); err != nil {
			t.Fatal(err)
		}
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func TestOfficeAttachments(t *testing.T) {
	for _, tc := range []struct {
		name, part string
		macro      bool
	}{
		{"fake.docx", "word/document.xml", false},
		{"fake.xlsx", "xl/workbook.xml", false},
		{"fake.pptx", "ppt/presentation.xml", false},
		{"fake.docm", "word/document.xml", true},
		{"fake.xlsm", "xl/workbook.xml", true},
		{"fake.pptm", "ppt/presentation.xml", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, _ := open(t, DefaultLimits())
			body := officeZip(t, "[Content_Types].xml", tc.part)
			a := staged(t, s, alice, tc.name, string(body))
			if a.HasMacros != tc.macro {
				t.Fatalf("metadata: %+v", a)
			}
			got, err := s.Claim(alice, "ses_office", []event.ArtifactID{a.ID}, Target{})
			if err != nil {
				t.Fatal(err)
			}
			data, err := os.ReadFile(got[0].Path)
			if err != nil || !bytes.Equal(data, body) || got[0].Image != nil || !strings.Contains(got[0].Note(), got[0].Path) || strings.Contains(got[0].Note(), "<fake/>") {
				t.Fatalf("file delivery: %+v, %v", got, err)
			}
			again, err := s.Claim(alice, "ses_office", []event.ArtifactID{a.ID}, Target{})
			if err != nil || again[0].Artifact.HasMacros != tc.macro {
				t.Fatalf("persisted metadata: %+v %v", again, err)
			}
		})
	}
	s, _ := open(t, DefaultLimits())
	a := staged(t, s, alice, "fake.docx", string(officeZip(t, "[Content_Types].xml", "word/document.xml", "word/vbaProject.bin")))
	if !a.HasMacros {
		t.Fatal("unmarked VBA part")
	}
	if v := s.Check("fake.bin", 100, "", Target{}); v.Usable {
		t.Fatal("binary extension accepted")
	}
	for _, ext := range []string{"doc", "xls", "ppt", "pages", "numbers", "key"} {
		v := s.Check("fake."+ext, 10, "", Target{})
		if v.Usable || !strings.Contains(v.Problem, ".docx, .xlsx, or .pptx") {
			t.Fatalf("legacy verdict: %+v", v)
		}
	}
	started, err := s.Begin(alice, "text", "fake.docx", 4, "", Target{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Write(alice, started.ID, 0, []byte("text")); err != nil {
		t.Fatal(err)
	}
	_, err = s.Finish(alice, started.ID, "")
	wantRefused(t, err, ReasonBinary)
	if !strings.Contains(err.Error(), "Office Open XML") {
		t.Fatal(err)
	}
}

func TestOfficeContentValidation(t *testing.T) {
	for _, tc := range []struct {
		name   string
		parts  []string
		usable bool
	}{
		{"fake.docx", []string{"[Content_Types].xml", "word/document.xml"}, true},
		// Office content under a name that doesn't say Office stays refused, so a zip
		// read from the end of an executable or archive can't pass as a document.
		{"fake.data", []string{"[Content_Types].xml", "word/document.xml"}, false},
		{"fake.exe", []string{"[Content_Types].xml", "word/document.xml"}, false},
		{"fake.zip", []string{"[Content_Types].xml", "word/document.xml"}, false},
		{"fake.docx", []string{"word/document.xml"}, false},
		{"fake.docx", []string{"[Content_Types].xml"}, false},
		{"fake.docx", []string{"[Content_Types].xml", "xl/workbook.xml"}, false},
		{"fake.docx", []string{"[Content_Types].xml", "word/document.xml", "xl/workbook.xml"}, false},
	} {
		t.Run(fmt.Sprint(tc.name, tc.parts), func(t *testing.T) {
			s, _ := open(t, DefaultLimits())
			data := officeZip(t, tc.parts...)
			started, err := s.Begin(alice, "content", tc.name, int64(len(data)), "", Target{})
			if err != nil {
				if tc.usable {
					t.Fatal(err)
				}
				wantRefused(t, err, ReasonBinary) // refused by its name, before any bytes
				return
			}
			if _, err := s.Write(alice, started.ID, 0, data); err != nil {
				t.Fatal(err)
			}
			_, err = s.Finish(alice, started.ID, "")
			if tc.usable {
				if err != nil {
					t.Fatal(err)
				}
				if s.uploads[started.ID].kind != KindOffice {
					t.Fatal("not classified as Office")
				}
			} else {
				wantRefused(t, err, ReasonBinary)
			}
		})
	}
	s, _ := open(t, DefaultLimits())
	data := officeZip(t, "[Content_Types].xml", "word/document.xml")
	_, err := s.Begin(alice, "bin", "fake.bin", int64(len(data)), "", Target{})
	wantRefused(t, err, ReasonBinary)
	l := DefaultLimits()
	l.MaxFileBytes = int64(len(data) - 1)
	s, _ = open(t, l)
	_, err = s.Begin(alice, "large", "fake.docx", int64(len(data)), "", Target{})
	wantRefused(t, err, ReasonTooLarge)
}

func TestOfficeZIPLimits(t *testing.T) {
	for _, tc := range []struct {
		name             string
		count            int
		size, compressed uint64
		problem          string
	}{
		{"inflated", 1, maxOfficeInflated + 1, 1 << 20, "512 MiB"},
		{"aggregate inflated", 2, maxOfficeInflated/2 + 1, 1 << 20, "512 MiB"},
		{"ratio", 1, 10001, 1, "compression ratio"},
		{"entries", maxOfficeEntries + 1, 0, 0, "too many ZIP entries"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var b bytes.Buffer
			z := zip.NewWriter(&b)
			for i := 0; i < tc.count; i++ {
				_, err := z.CreateRaw(&zip.FileHeader{Name: fmt.Sprint(i), Method: zip.Deflate, UncompressedSize64: tc.size, CompressedSize64: tc.compressed})
				if err != nil {
					t.Fatal(err)
				}
			}
			if err := z.Close(); err != nil {
				t.Fatal(err)
			}
			s, _ := open(t, DefaultLimits())
			started, err := s.Begin(alice, "bomb", "fake.docx", int64(b.Len()), "", Target{})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := s.Write(alice, started.ID, 0, b.Bytes()); err != nil {
				t.Fatal(err)
			}
			_, err = s.Finish(alice, started.ID, "")
			wantRefused(t, err, ReasonBinary)
			if !strings.Contains(err.Error(), tc.problem) {
				t.Fatal(err)
			}
			if _, err := os.Stat(filepath.Join(s.staging, string(started.ID))); !os.IsNotExist(err) {
				t.Fatalf("refused file retained: %v", err)
			}
		})
	}
}

func TestPDFAttachments(t *testing.T) {
	plain := "%PDF-1.7\n1 0 obj<</Type/Catalog>>endobj\ntrailer<</Root 1 0 R>>\n%%EOF\n"
	locked := "%PDF-1.7\n1 0 obj<</Type/Catalog>>endobj\ntrailer<</Root 1 0 R/Encrypt 2 0 R>>\n%%EOF\n"
	meta := "%PDF-1.7\ntrailer<</Root 1 0 R/EncryptMetadata false>>\n%%EOF\n"
	for name, tc := range map[string]struct {
		body      string
		encrypted bool
	}{"plain": {plain, false}, "encrypted": {locked, true}, "EncryptMetadata alone": {meta, false}} {
		t.Run(name, func(t *testing.T) {
			s, _ := open(t, DefaultLimits())
			a := staged(t, s, alice, "doc.pdf", tc.body)
			if a.MediaType != "application/pdf" || a.Encrypted != tc.encrypted {
				t.Fatalf("metadata: %+v", a)
			}
			got, err := s.Claim(alice, "ses_pdf", []event.ArtifactID{a.ID}, Target{})
			if err != nil {
				t.Fatal(err)
			}
			data, err := os.ReadFile(got[0].Path)
			note := got[0].Note()
			if err != nil || string(data) != tc.body || got[0].Image != nil ||
				!strings.Contains(note, "omni doc read "+got[0].Path) || strings.Contains(note, "Trailer") ||
				strings.Contains(note, "needs a password") != tc.encrypted {
				t.Fatalf("delivery: %v %q", err, note)
			}
			again, err := s.Claim(alice, "ses_pdf", []event.ArtifactID{a.ID}, Target{})
			if err != nil || again[0].Artifact.Encrypted != tc.encrypted {
				t.Fatalf("persisted: %+v %v", again, err)
			}
		})
	}
	t.Run("sniffed by content", func(t *testing.T) {
		s, _ := open(t, DefaultLimits())
		if a := staged(t, s, alice, "notes.txt", plain); a.MediaType != "application/pdf" {
			t.Fatalf("%+v", a)
		}
	})
	t.Run("size limit", func(t *testing.T) {
		s, _ := open(t, tiny())
		if v := s.Check("big.pdf", 65, "", Target{}); v.Usable || v.ReasonCode != ReasonTooLarge {
			t.Fatalf("%+v", v)
		}
	})
}
