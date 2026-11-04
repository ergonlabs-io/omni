package docs_test

import (
	"archive/zip"
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/docs"
)

var formats = []string{"docx", "xlsx", "pptx"}

func check(t *testing.T, format string, data []byte) (*docs.Package, []byte, error) {
	t.Helper()
	var out bytes.Buffer
	pkg, err := docs.CheckPackage(data, docs.Format(format), &out)
	return pkg, out.Bytes(), err
}

func wantKind(t *testing.T, err error, kind docs.Kind, says string) {
	t.Helper()
	if !docs.IsKind(err, kind) {
		t.Fatalf("got %v, want a %s error", err, kind)
	}
	if !strings.Contains(err.Error(), says) {
		t.Fatalf("got %q, want it to say %q", err, says)
	}
}

func TestCheckPassesPlainDocumentsAndRebuildsThem(t *testing.T) {
	for _, f := range formats {
		t.Run(f, func(t *testing.T) {
			in := base(f).zip(t)
			pkg, out, err := check(t, f, in)
			if err != nil {
				t.Fatal(err)
			}
			if len(pkg.Parts) != len(base(f)) || pkg.Inflated <= 0 || len(pkg.Macros) != 0 || len(pkg.External) != 0 {
				t.Fatalf("package %+v", pkg)
			}
			was, now := readZip(t, in), readZip(t, out)
			if len(was) != len(now) {
				t.Fatalf("rebuilt copy has %d parts, want %d", len(now), len(was))
			}
			for name, data := range was {
				if !bytes.Equal(now[name], data) {
					t.Fatalf("%s changed in the rebuilt copy", name)
				}
			}
		})
	}
}

// DOC-01's DTD cases: a file entity, an HTTP entity, and a billion laughs. Each
// is refused before anything parses it, in every format.
func TestCheckRefusesDTDsAndEntities(t *testing.T) {
	laughs := `<!ENTITY l0 "lol">`
	for i := 1; i < 10; i++ {
		laughs += fmt.Sprintf(`<!ENTITY l%d "%s">`, i, strings.Repeat(fmt.Sprintf("&l%d;", i-1), 10))
	}
	cases := map[string][2]string{
		"xxe_file":       {`<!ENTITY x SYSTEM "file:///etc/hostname">`, "&x;"},
		"xxe_http":       {`<!ENTITY x SYSTEM "http://127.0.0.1:9/xxe">`, "&x;"},
		"billion_laughs": {laughs, "&l9;"},
		"doctype_only":   {``, "PROBE"},
	}
	for _, f := range formats {
		for name, c := range cases {
			t.Run(f+"/"+name, func(t *testing.T) {
				_, _, err := check(t, f, withDoctype(f, base(f), c[0], c[1]).zip(t))
				wantKind(t, err, docs.Refused, "DTD")
			})
		}
	}
	// In a relationships part, in [Content_Types].xml, and in a part whose content
	// type alone says XML.
	for _, name := range []string{"_rels/.rels", "[Content_Types].xml"} {
		t.Run("docx/"+name, func(t *testing.T) {
			p := base("docx")
			p = p.set(name, append([]byte(`<?xml version="1.0"?><!DOCTYPE x [<!ENTITY y "z">]>`), bytes.TrimPrefix(p.get(name), []byte(xmlHead))...))
			_, _, err := check(t, "docx", p.zip(t))
			wantKind(t, err, docs.Refused, "DTD")
		})
	}
	t.Run("docx/by content type", func(t *testing.T) {
		p := base("docx")
		ct := strings.Replace(string(p.get("[Content_Types].xml")), "</Types>", `<Override PartName="/word/odd.dat" ContentType="application/vnd.openxmlformats-officedocument.custom+xml"/></Types>`, 1)
		p = p.set("[Content_Types].xml", []byte(ct)).set("word/odd.dat", []byte(`<?xml version="1.0"?><!DOCTYPE a [<!ENTITY b SYSTEM "file:///etc/passwd">]><a>&b;</a>`))
		_, _, err := check(t, "docx", p.zip(t))
		wantKind(t, err, docs.Refused, "DTD")
	})
	// A DTD the scan would only see across a read boundary.
	t.Run("docx/across a boundary", func(t *testing.T) {
		p := base("docx")
		body := strings.Repeat(" ", 32<<10-3) + "<!DOCTYPE w:document>" + string(bytes.TrimPrefix(p.get("word/document.xml"), []byte(xmlHead)))
		_, _, err := check(t, "docx", p.set("word/document.xml", []byte(body)).zip(t))
		wantKind(t, err, docs.Refused, "DTD")
	})
}

// UTF-16 would hide a DTD from a byte scan, so XML must be UTF-8.
func TestCheckRefusesXMLThatIsntUTF8(t *testing.T) {
	p := base("docx")
	doc := `<?xml version="1.0" encoding="UTF-16"?><!DOCTYPE w:document [<!ENTITY x SYSTEM "file:///etc/hostname">]><w:document/>`
	var u16 []byte
	u16 = append(u16, 0xFF, 0xFE)
	for _, r := range doc {
		u16 = append(u16, byte(r), 0)
	}
	_, _, err := check(t, "docx", p.set("word/document.xml", u16).zip(t))
	wantKind(t, err, docs.Refused, "UTF-8")

	// Without a byte order mark too.
	_, _, err = check(t, "docx", p.set("word/document.xml", u16[2:]).zip(t))
	wantKind(t, err, docs.Refused, "UTF-8")

	// UTF-8 with a byte order mark is fine.
	bom := append([]byte{0xEF, 0xBB, 0xBF}, p.get("word/document.xml")...)
	if _, _, err := check(t, "docx", p.set("word/document.xml", bom).zip(t)); err != nil {
		t.Fatal(err)
	}
}

// DOC-01's 1 GiB bomb, as it is and lying in its central directory. The lying
// one passes DOC-02's directory check, so only inflating finds it.
func TestCheckRefusesInflationBombs(t *testing.T) {
	if testing.Short() {
		t.Skip("makes a 600 MiB bomb")
	}
	for _, f := range formats {
		t.Run(f+"/honest", func(t *testing.T) {
			_, _, err := check(t, f, bomb(t, base(f), 600<<20, false))
			wantKind(t, err, docs.Refused, "512 MiB")
		})
		t.Run(f+"/lying", func(t *testing.T) {
			data := bomb(t, base(f), 600<<20, true)
			z, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
			if err != nil {
				t.Fatal(err)
			}
			var declared uint64
			for _, e := range z.File {
				declared += e.UncompressedSize64
			}
			if declared > 1<<20 {
				t.Fatalf("the directory says %d bytes: the lie didn't take", declared)
			}
			_, _, err = check(t, f, data)
			wantKind(t, err, docs.Refused, "misstates")
		})
	}
}

func TestCheckRefusesRatioEntriesAndNames(t *testing.T) {
	t.Run("ratio", func(t *testing.T) {
		// 20 MiB of one byte: under 512 MiB, far over 1,000:1.
		_, _, err := check(t, "docx", bomb(t, base("docx"), 20<<20, false))
		wantKind(t, err, docs.Refused, "1,000 times")
	})
	t.Run("ratio, lying", func(t *testing.T) {
		_, _, err := check(t, "docx", bomb(t, base("docx"), 20<<20, true))
		wantKind(t, err, docs.Refused, "")
	})
	t.Run("entries", func(t *testing.T) {
		p := base("docx")
		for i := range docs.MaxEntries {
			p = append(p, part{fmt.Sprintf("customXml/i%d.xml", i), []byte("<a/>")})
		}
		_, _, err := check(t, "docx", p.zip(t))
		wantKind(t, err, docs.Refused, "10,000")
	})
	for name, bad := range map[string]string{"duplicate": "word/Document.xml", "climbing": "../evil.xml", "absolute": "/etc/evil.xml", "backslash": `word\evil.xml`} {
		t.Run(name, func(t *testing.T) {
			p := append(base("docx"), part{bad, []byte("<a/>")})
			_, _, err := check(t, "docx", p.zip(t))
			wantKind(t, err, docs.Refused, "part name")
		})
	}
	t.Run("not a zip", func(t *testing.T) {
		_, _, err := check(t, "docx", []byte("PK\x03\x04 not really"))
		wantKind(t, err, docs.Unreadable, "ZIP package")
	})
	t.Run("wrong format", func(t *testing.T) {
		_, _, err := check(t, "xlsx", base("docx").zip(t))
		wantKind(t, err, docs.Unreadable, "extension")
	})
}

// Macros are listed, never run, and reach the engine byte for byte.
func TestCheckKeepsMacrosByteForByte(t *testing.T) {
	for _, f := range formats {
		t.Run(f, func(t *testing.T) {
			vba := make([]byte, 4096)
			rand.Read(vba)
			pkg, out, err := check(t, f, withMacros(f, base(f), vba).zip(t))
			if err != nil {
				t.Fatal(err)
			}
			sum := sha256.Sum256(vba)
			if len(pkg.Macros) != 1 || pkg.Macros[0].SHA256 != hex.EncodeToString(sum[:]) || pkg.Macros[0].Size != 4096 {
				t.Fatalf("macros %+v", pkg.Macros)
			}
			found := false
			for name, data := range readZip(t, out) {
				if strings.HasSuffix(name, "vbaProject.bin") {
					found = bytes.Equal(data, vba)
				}
			}
			if !found {
				t.Fatal("vbaProject.bin didn't reach the rebuilt copy unchanged")
			}
		})
	}
}

// External relationships are listed, and nothing here fetches them.
func TestCheckListsExternalRelationships(t *testing.T) {
	for _, f := range formats {
		t.Run(f, func(t *testing.T) {
			pkg, _, err := check(t, f, withExternal(f, base(f), "http://198.51.100.7/x").zip(t))
			if err != nil {
				t.Fatal(err)
			}
			want := 1
			if f == "docx" {
				want = 2 // the image and the template
			}
			if len(pkg.External) != want {
				t.Fatalf("external %+v", pkg.External)
			}
			for _, e := range pkg.External {
				if !strings.HasPrefix(e.Target, "http://198.51.100.7/x") {
					t.Fatalf("external %+v", e)
				}
			}
		})
	}
}

// A corrupt part is caught by its checksum.
func TestCheckRefusesCorruptParts(t *testing.T) {
	data := base("docx").zip(t)
	i := bytes.Index(data, []byte("PK\x01\x02"))
	// The first entry's CRC in the central directory.
	data[i+16] ^= 0xFF
	_, _, err := check(t, "docx", data)
	if err == nil {
		t.Fatal("a corrupt part passed")
	}
	if _, err := io.Copy(io.Discard, bytes.NewReader(data)); err != nil {
		t.Fatal(err)
	}
}
