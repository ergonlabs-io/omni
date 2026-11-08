package pdftest

import (
	"fmt"
	"strings"
)

// The drawn check's cases (DOC-18): text layers that say something other
// than what the page draws. None is a real person's document.

// Drawn is the readable text every drawn case has around what it is about.
var Drawn = []string{
	"Invoice for consulting services rendered",
	"Payment is due within thirty days",
}

// LyingMap draws drawn in Helvetica, with a ToUnicode map that sends each
// byte of from to the character at the same place in to, so the text layer
// says something else: "AMOUNT DUE 900" read as 100, say. Every engine
// trusts the map, so only the render shows what a person sees.
func LyingMap(drawn, from, to string) []byte {
	w := &Writer{}
	var pairs strings.Builder
	for i := range from {
		fmt.Fprintf(&pairs, "<%02X> <%04X>\n", from[i], to[i])
	}
	cmap := "/CIDInit /ProcSet findresource begin\n12 dict begin\nbegincmap\n/CIDSystemInfo << /Registry (Adobe) /Ordering (UCS) /Supplement 0 >> def\n/CMapName /Adobe-Identity-UCS def\n/CMapType 2 def\n1 begincodespacerange\n<00> <FF>\nendcodespacerange\n" +
		fmt.Sprintf("1 beginbfrange\n<20> <7E> <0020>\nendbfrange\n%d beginbfchar\n%sendbfchar\n", len(from), pairs.String()) +
		"endcmap\nCMapName currentdict /CMap defineresource pop\nend\nend\n"
	tu := w.AddStream([]byte(cmap), "", false)
	plain := w.Add(helv)
	font := w.Add(fmt.Sprintf("<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica /Encoding /WinAnsiEncoding /ToUnicode %d 0 R >>", tu))
	content := strings.ReplaceAll(Line(Drawn[0], 700), "/F1", "/F2") + Text(drawn, 72, 670, 14, "") + strings.ReplaceAll(Line(Drawn[1], 640), "/F1", "/F2")
	_, cat := w.onePage(content, fmt.Sprintf("/Font << /F1 %d 0 R /F2 %d 0 R >>", font, plain), "", "")
	return w.Build(cat, false, "")
}

// WhiteText draws hidden in white on the white page, between two readable
// lines, and in the body of a third, as an injected instruction would be.
func WhiteText(hidden string) []byte {
	return Page("0 g "+Line(Drawn[0], 700)+"1 g "+Line(hidden, 680)+"0 g "+Line(Drawn[1], 660), "")
}

// AddedLayer is a scanner's page whose OCR layer says more than its picture:
// the readable lines are drawn, and added is in the layer only, drawn
// invisibly (render mode 3) where nothing is, as a forged layer would add a
// "PAID IN FULL".
func AddedLayer(added string) []byte {
	return Page("0 g "+Line(Drawn[0], 700)+Line(Drawn[1], 680)+Text(added, 72, 640, 14, "3 Tr"), "")
}

// Overprinted draws hidden invisibly exactly where a readable line is drawn,
// so that what OCR reads there is the readable line.
func Overprinted(hidden string) []byte {
	return Page("0 g "+Line(Drawn[0], 700)+Text(hidden, 72, 680, 12, "3 Tr")+Text(Drawn[1], 72, 680, 12, "0 Tr"), "")
}
