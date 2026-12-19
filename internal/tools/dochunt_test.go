package tools

import "testing"

func TestDocHuntIsTheSearchForAnotherProgram(t *testing.T) {
	for _, c := range []string{
		"pip install python-docx", "pip3 install --break-system-packages openpyxl", "brew install poppler",
		"cd x && python3 -m pip install xlsxwriter", `python3 -c "import openpyxl; print(openpyxl.__version__)"`,
		"which libreoffice", "npm install docx", "uv pip install pypdf", "env pip install x", "mdfind -name soffice",
	} {
		if !DocHunt(c) {
			t.Errorf("%q wasn't taken for a hunt", c)
		}
	}
	for _, c := range []string{
		"ls", "omni doc read book.xlsx", "omni doc help workbook", "python3 build.py", "cat notes.txt | head",
		"echo 'pip install is what the note says' > note.txt", "go test ./...", "npm test",
	} {
		if DocHunt(c) {
			t.Errorf("%q was taken for a hunt", c)
		}
	}
}
