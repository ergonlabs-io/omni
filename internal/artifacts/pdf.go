package artifacts

import (
	"bytes"
	"io"
	"os"
)

// pdfTail is how much of the end of a PDF is looked at for /Encrypt. The trailer, or
// the dictionary of a cross-reference stream, sits there, left unencrypted so that a
// reader can find the rest.
const pdfTail = 64 << 10

// checkPDF says whether a staged PDF is encrypted. It reads the end of the file and
// nothing else: no object is parsed here, because only the sandboxed document worker
// (`omni doc read`) opens a PDF. The size limit is the store's own, which is far under
// the worker's input limit, and what a stream inflates to is bounded inside the engine
// by its memory cap, as for any PDF the agent reads.
//
// Encrypted is not "needs a password": most encrypted PDFs open with the empty one,
// which only the engine can tell. A file that does need one is asked for from the
// person when the agent reads it (DOC-21).
func checkPDF(file string) (encrypted bool, err error) {
	f, err := os.Open(file)
	if err != nil {
		return false, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return false, err
	}
	tail := make([]byte, min(info.Size(), pdfTail))
	if _, err := f.ReadAt(tail, info.Size()-int64(len(tail))); err != nil && err != io.EOF {
		return false, err
	}
	for rest := tail; ; {
		i := bytes.Index(rest, []byte("/Encrypt"))
		if i < 0 {
			return false, nil
		}
		rest = rest[i+len("/Encrypt"):]
		// /EncryptMetadata is a different key, and not a sign of encryption.
		if len(rest) == 0 || !isNameChar(rest[0]) {
			return true, nil
		}
	}
}

func isNameChar(b byte) bool {
	return b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= '0' && b <= '9'
}
