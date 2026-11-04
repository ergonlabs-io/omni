package nodebundle

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
)

// Check reads all of r and reports whether it is this archive. A download is used
// only once it has passed, so where it came from doesn't matter.
func (a Archive) Check(r io.Reader) error {
	hash := sha256.New()
	limit := a.Size
	if limit <= 0 {
		limit = maxUnpacked
	}
	n, err := io.Copy(hash, io.LimitReader(r, limit+1))
	if err != nil {
		return err
	}
	if a.Size > 0 && n != a.Size {
		return fmt.Errorf("%s isn't the download this build of omni pins: it is %d bytes, not %d", a.URL, n, a.Size)
	}
	if got := hex.EncodeToString(hash.Sum(nil)); got != a.SHA256 {
		return fmt.Errorf("%s isn't the download this build of omni pins: it hashes to %s, not %s", a.URL, got, a.SHA256)
	}
	return nil
}
