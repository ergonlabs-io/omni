package artifacts

import (
	"bytes"
	"fmt"
	"net/http"
	"path/filepath"
	"strings"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/tools"
)

// Kind is what a file is, as far as a model is concerned. The set is open.
type Kind string

const (
	KindOffice Kind = "office" // OOXML documents, delivered as files
	KindText   Kind = "text"   // text and code: anything the read tool can show
	KindImage  Kind = "image"
	KindPDF    Kind = "pdf"
	KindBinary Kind = "binary"
)

// Why a file was refused. The set is open, and a client shows Problem rather than
// switching on these.
const (
	ReasonTooLarge    = "too_large"
	ReasonTooMany     = "too_many"
	ReasonSessionFull = "session_full"
	ReasonUploadsFull = "uploads_full"
	ReasonImage       = "image_not_supported"
	ReasonPDF         = "pdf_not_supported" // no longer given; kept for clients that know it
	ReasonBinary      = "binary_not_supported"
	ReasonAgent       = "agent_not_supported"
)

const (
	nativeKind          = event.SessionKind("native")
	defaultName         = "attachment"
	sniffBytes          = 512 // what http.DetectContentType looks at
	mediaTypeOctet      = "application/octet-stream"
	mediaTypeTextPrefix = "text/"
)

// Target is what a file is meant for: a session's kind and model. The zero value is
// a new native session, on whatever model it turns out to run.
type Target struct {
	Kind  event.SessionKind
	Model string
	// Images says this session's model can be shown a picture. The daemon works it
	// out, as an old session can't, whatever its model.
	Images bool
	// ImageLongEdge is what a picture is scaled down to. Zero is the default.
	ImageLongEdge int
}

// Verdict is the daemon's word on what a file can do for a target. A client shows it
// and never works it out for itself.
type Verdict struct {
	Kind       Kind   `json:"kind"`
	Usable     bool   `json:"usable"`
	ReasonCode string `json:"reasonCode,omitempty"`
	Problem    string `json:"problem,omitempty"`
}

// verdict decides what kind can do for t. A native model reads text, and a picture if
// t says it can. An Office document or a PDF is delivered as a file for `omni doc` to
// read. A PDF is never sent to a provider: it refuses one it can't take, over pages or
// damage that can't be seen from here, and that would fail every later request.
func verdict(kind Kind, t Target) Verdict {
	v := Verdict{Kind: kind}
	if t.Kind != "" && t.Kind != nativeKind {
		v.ReasonCode, v.Problem = ReasonAgent, "This agent can't take attachments yet."
		return v
	}
	switch kind {
	case KindText, KindOffice, KindPDF:
		v.Usable = true
	case KindImage:
		v.Usable = t.Images
		if !v.Usable {
			v.ReasonCode, v.Problem = ReasonImage, "This session's model can't be shown images."
		}
	default:
		v.ReasonCode, v.Problem = ReasonBinary, "Attach text, code, PDFs, or Office documents (.docx, .xlsx, .pptx)."
	}
	return v
}

// byName is what a name says a file is. It is a guess, good for refusing early, and
// what counts is the bytes.
var byName = func() map[string]Kind {
	kinds := map[string]Kind{".pdf": KindPDF}
	for _, ext := range strings.Fields(".png .jpg .jpeg .gif .webp .heic .heif .avif .bmp .tif .tiff .ico .psd .jp2 .jxl") {
		kinds[ext] = KindImage
	}
	for _, ext := range strings.Fields(`.zip .gz .tgz .bz2 .xz .zst .tar .7z .rar .dmg .iso .exe .dll .so .dylib .bin
		.o .a .class .jar .wasm .doc .xls .ppt .pages .numbers .key
		.mp3 .wav .flac .aac .m4a .mp4 .mov .avi .mkv .webm .sqlite .db`) {
		kinds[ext] = KindBinary
	}
	for _, ext := range strings.Fields(".docx .xlsx .pptx .docm .xlsm .pptm") {
		kinds[ext] = KindOffice
	}
	return kinds
}()

// guess is what a file seems to be from what a client says about it.
func guess(name, mediaType string) Kind {
	if kind, ok := byName[strings.ToLower(filepath.Ext(name))]; ok {
		return kind
	}
	mediaType = strings.ToLower(mediaType)
	switch {
	case mediaType == "application/pdf":
		return KindPDF
	case strings.HasPrefix(mediaType, "image/") && !strings.HasPrefix(mediaType, "image/svg"):
		return KindImage
	case strings.HasPrefix(mediaType, "audio/"), strings.HasPrefix(mediaType, "video/"):
		return KindBinary
	}
	return KindText
}

// cameraTypes are the pictures the standard sniffer doesn't know.
var cameraTypes = map[string]string{
	"HEIC": "image/heic", "AVIF": "image/avif", "TIFF": "image/tiff",
	"PSD": "image/vnd.adobe.photoshop", "JPEG 2000": "image/jp2", "JPEG XL": "image/jxl",
}

// sniff is what a file is from its first bytes, and whether it holds a NUL anywhere,
// which is the read tool's own test. It returns the media type it settled on. A file
// of odd control characters with no NUL is still text, as the read tool sees it.
func sniff(head []byte, nul bool) (Kind, string) {
	detected := http.DetectContentType(head)
	switch {
	case strings.HasPrefix(detected, "image/"):
		return KindImage, detected
	case cameraTypes[tools.PictureFormat(head)] != "":
		return KindImage, cameraTypes[tools.PictureFormat(head)]
	case detected == "application/pdf":
		return KindPDF, detected
	case nul || bytes.IndexByte(head, 0) >= 0:
		return KindBinary, mediaTypeOctet
	case detected == mediaTypeOctet:
		return KindText, "text/plain"
	case strings.HasPrefix(detected, mediaTypeTextPrefix):
		return KindText, detected
	}
	return KindBinary, detected
}

// sizeText says a byte count the way a person would.
func sizeText(n int64) string {
	const unit = 1 << 10
	switch {
	case n < unit:
		return fmt.Sprintf("%d bytes", n)
	case n < unit*unit:
		return fmt.Sprintf("%.1f KiB", float64(n)/unit)
	}
	return fmt.Sprintf("%.1f MiB", float64(n)/(unit*unit))
}
