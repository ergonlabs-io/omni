package artifacts

import (
	"archive/zip"
	"path"
	"path/filepath"
	"strings"
)

const (
	maxOfficeInflated uint64 = 512 << 20
	maxOfficeEntries         = 10000
	maxOfficeRatio    uint64 = 1000
)

// checkOffice inspects only the central directory. No parts are extracted or run.
func checkOffice(file, name string) (string, bool, error) {
	bad := func(problem string) (string, bool, error) { return "", false, refused(ReasonBinary, "%s", problem) }
	z, err := zip.OpenReader(file)
	if err != nil {
		return bad("This file isn't a valid Office Open XML document (.docx, .xlsx, or .pptx).")
	}
	defer z.Close()
	if len(z.File) > maxOfficeEntries {
		return bad("This document has too many ZIP entries (the limit is 10,000).")
	}
	var total uint64
	parts := map[string]bool{}
	ext := strings.ToLower(filepath.Ext(name))
	macros := ext == ".docm" || ext == ".xlsm" || ext == ".pptm"
	for _, f := range z.File {
		if f.UncompressedSize64 > maxOfficeInflated-total {
			return bad("This document would inflate past the 512 MiB limit.")
		}
		total += f.UncompressedSize64
		if f.UncompressedSize64 > 0 && (f.CompressedSize64 == 0 || (f.UncompressedSize64-1)/f.CompressedSize64 >= maxOfficeRatio) {
			return bad("This document has an excessive ZIP compression ratio (the limit is 1,000:1).")
		}
		if !f.FileInfo().IsDir() {
			parts[f.Name] = true
		}
		if strings.EqualFold(path.Base(f.Name), "vbaProject.bin") {
			macros = true
		}
	}
	if !parts["[Content_Types].xml"] {
		return bad("This file isn't an Office Open XML document: [Content_Types].xml is missing.")
	}
	formats := []struct{ part, suffix, mime string }{
		{"word/document.xml", "doc", "application/vnd.openxmlformats-officedocument.wordprocessingml.document"},
		{"xl/workbook.xml", "xls", "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet"},
		{"ppt/presentation.xml", "ppt", "application/vnd.openxmlformats-officedocument.presentationml.presentation"},
	}
	var mime string
	for _, f := range formats {
		if parts[f.part] {
			if mime != "" {
				return bad("This document contains conflicting Office main parts.")
			}
			if byName[ext] == KindOffice && ext != "."+f.suffix+"x" && ext != "."+f.suffix+"m" {
				return bad("This document's Office format doesn't match its extension.")
			}
			mime = f.mime
		}
	}
	if mime == "" {
		return bad("This Office document is missing its main document part.")
	}
	return mime, macros, nil
}
