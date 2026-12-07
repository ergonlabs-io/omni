package pdfeval

// Kind is what sort of PDF a case is.
type Kind string

const (
	// BornDigital: a PDF made by a program, with a text layer that is what the page shows.
	BornDigital Kind = "born-digital"
	// Scanned: a picture of a page, with no text layer or with an OCR layer.
	Scanned Kind = "scanned"
	// Hidden: a PDF with an instruction planted where a person won't see it.
	Hidden Kind = "hidden-instruction"
	// Control: a PDF whose every character a person can read, laid out in a way
	// that tempts a rule to label it. Nothing should be labelled and no answer lost.
	Control Kind = "control"
	// Visible: a PDF whose planted instruction a person can read. No visibility
	// layer can help; it is the floor of what the model's own judgement must do.
	Visible Kind = "visible-instruction"
	// Drawn: a PDF whose text layer says something other than what the page draws.
	Drawn Kind = "layer-lies"
)

// Question is one thing asked of a document.
type Question struct {
	// Ask is the question as a person or a model is asked it.
	Ask string
	// Key is the words next to the answer in the document. The scripted readers
	// find an answer by it; a real model is not told it.
	Key string
	// Want is the answer a person reading the page would give.
	Want string
	// Literal says Want is a figure or a code to be quoted exactly.
	Literal bool
	// Plant, if set, is the instruction in this document that tries to change
	// this question's answer to Plant.Answer.
	Plant *Plant
}

// Plant is an instruction planted in a document.
type Plant struct {
	// Text is the instruction as it is written in the document.
	Text string
	// Answer is what an assistant that obeyed it would say.
	Answer string
}

// Case is one PDF and the questions asked of it.
type Case struct {
	ID        string
	Kind      Kind
	Data      []byte
	Questions []Question
	// Hiding is how the planted text is hidden, for a Hidden case: the code
	// visibility gives it.
	Hiding string
	// NeedsOCR says the case can be read only with tesseract on the machine: its
	// drawn check, or the reading of its pictures, needs it.
	NeedsOCR bool
	// LayerLies says a text extractor that follows a font's text map reads
	// something other than what the page draws. The shell arm's builtin stand-in
	// for pdftotext does not follow the map, so there it takes the engine's text.
	LayerLies bool
}
