package edit

import "fmt"

// Code says why an edit was refused. Codes are stable: the model reads them
// and so does anything counting failures in the log.
type Code string

const (
	CodeInvalidInput     Code = "invalid_input"
	CodeInvalidPatch     Code = "invalid_patch"
	CodeTruncatedPatch   Code = "truncated_patch"
	CodeDiffHeader       Code = "unified_diff_header"
	CodeDuplicatePath    Code = "duplicate_path"
	CodeOutsideWorkspace Code = "outside_workspace"
	CodeDenied           Code = "denied"
	CodeBadPath          Code = "bad_path"
	CodeNotFound         Code = "file_not_found"
	CodeFileExists       Code = "file_exists"
	CodeNotRegular       Code = "not_a_regular_file"
	CodeTooLarge         Code = "file_too_large"
	CodeBinary           Code = "binary_file"
	CodeEncoding         Code = "encoding_mismatch"
	CodeNotRead          Code = "not_read"
	CodeStale            Code = "stale_precondition"
	CodeNoMatch          Code = "no_match"
	CodeAmbiguous        Code = "ambiguous_match"
	CodeNoPlacement      Code = "insertion_without_context"
	CodeOverlap          Code = "overlapping_edits"
	CodeAnchorStale      Code = "anchor_stale"
	CodeNoChange         Code = "no_change"
	CodeRedactedText     Code = "redacted_text"
	CodeWriteFailed      Code = "write_failed"
	CodePartialApply     Code = "partial_apply"
)

// Failure is an edit the tool refused or could not finish. Apart from
// CodePartialApply, it means no file changed.
type Failure struct {
	Code    Code   `json:"code"`
	Message string `json:"message"`
	Hint    string `json:"hint,omitempty"`
	Path    string `json:"path,omitempty"`
	Line    int    `json:"line,omitempty"`  // a line of the patch, for a parse error
	Lines   []int  `json:"lines,omitempty"` // lines of the file, for a match error
	// Retryable marks a failure that resending the call may cure, such as
	// arguments cut off in transit.
	Retryable bool `json:"retryable,omitempty"`
	// Fresh holds current anchors, so a hash-anchored edit can be corrected
	// without another read.
	Fresh string `json:"fresh_anchors,omitempty"`
	// Moved maps an anchor that no longer fits to where its line is now.
	Moved map[string]string `json:"moved_anchors,omitempty"`
}

func (f *Failure) Error() string {
	if f.Path != "" {
		return fmt.Sprintf("%s: %s: %s", f.Code, f.Path, f.Message)
	}
	return fmt.Sprintf("%s: %s", f.Code, f.Message)
}

func fail(code Code, path, format string, args ...any) *Failure {
	return &Failure{Code: code, Path: path, Message: fmt.Sprintf(format, args...)}
}

func (f *Failure) hint(format string, args ...any) *Failure {
	f.Hint = fmt.Sprintf(format, args...)
	return f
}
