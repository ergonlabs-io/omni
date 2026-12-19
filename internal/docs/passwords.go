package docs

import (
	"cmp"
	"context"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"unicode/utf8"
)

// WrongPassword: the password a person gave didn't open the PDF. Nothing was
// read, and they can try again.
const WrongPassword Kind = "wrong-password"

// minScrub is the shortest password taken out of what a PDF says. A shorter one
// would take every such letter out of the text with it, and says little anyway.
const minScrub = 4

// Passwords are the PDF passwords a person gave one session, and the PDFs that
// session found needing one. They are kept in this process's memory and nowhere
// else: never in the session's log, a file, the model's context or a reply.
//
// A password comes from a person, through the daemon's API, never from the model,
// a project file or anything the session can read or write. One is held for a
// file by its path and the hash of the bytes it opened, and goes to the worker
// for a call on that file only, in the job on its stdin. The worker uses it only
// if the file still has that hash.
type Passwords struct {
	mu   sync.Mutex
	keys map[string]pdfKey // by absolute path
	asks map[string]*Ask   // by hash
}

// Ask is a PDF that needs a password from a person.
type Ask struct {
	// Path is the file, absolute, as the session named it.
	Path string
	// Hash is the SHA-256 of the file that needed one, as "sha256:<hex>": what a
	// person's answer names.
	Hash string
	// Wrong says the last password given for it didn't open it.
	Wrong bool

	client *Client // the session's own, whose sandbox reads the file
}

// Name is the file's name, to show.
func (a Ask) Name() string { return filepath.Base(a.Path) }

// pdfKey is the password for one file, as the worker gets it.
type pdfKey struct {
	Hash     string `json:"hash"`
	Password string `json:"password"`
}

// NewPasswords returns an empty set.
func NewPasswords() *Passwords {
	return &Passwords{keys: map[string]pdfKey{}, asks: map[string]*Ask{}}
}

func (p *Passwords) key(path string) (pdfKey, bool) {
	if p == nil {
		return pdfKey{}, false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	k, ok := p.keys[path]
	return k, ok
}

// asked records that path, with hash, needs a password, and that client can try
// one on it.
func (p *Passwords) asked(c *Client, path, hash string, wrong bool) {
	if p == nil || hash == "" {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.asks[hash] = &Ask{Path: path, Hash: hash, Wrong: wrong, client: c}
}

// Asked is the PDF waiting for a password with that hash.
func (p *Passwords) Asked(hash string) (Ask, bool) {
	if p == nil {
		return Ask{}, false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	a, ok := p.asks[hash]
	if !ok {
		return Ask{}, false
	}
	return *a, true
}

// Asks are the PDFs waiting for a password, by path.
func (p *Passwords) Asks() []Ask {
	if p == nil {
		return nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make([]Ask, 0, len(p.asks))
	for _, a := range p.asks {
		out = append(out, *a)
	}
	slices.SortFunc(out, func(a, b Ask) int { return cmp.Or(cmp.Compare(a.Path, b.Path), cmp.Compare(a.Hash, b.Hash)) })
	return out
}

// Give tries a person's password on the PDF waiting for one with that hash, in
// the worker, and keeps it for that file if it opens it. A wrong one is an
// *Error of kind WrongPassword with a sentence to show; the PDF still waits.
// No error holds the password.
func (p *Passwords) Give(ctx context.Context, hash, password string) error {
	a, ok := p.Asked(hash)
	if !ok {
		return errorf(Invalid, "No document in this session is waiting for a password.")
	}
	if password == "" {
		return errorf(WrongPassword, "Type the password for %s.", a.Name())
	}
	res, err := a.client.pdfCall(ctx, Request{Op: OpInventory, Engine: BetterOffice, Input: a.Path}, &pdfKey{Hash: hash, Password: password})
	if err != nil {
		var e *Error
		if errors.As(err, &e) && (e.Kind == NeedsPassword || e.Kind == WrongPassword) && e.Hash != hash {
			return errorf(Stale, "%s has changed since it asked for a password. Ask the agent to read it again.", a.Name())
		}
		return err
	}
	res.RemoveOutput()
	if res.Hash != hash {
		return errorf(Stale, "%s has changed since it asked for a password. Ask the agent to read it again.", a.Name())
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.keys[a.Path] = pdfKey{Hash: hash, Password: password}
	delete(p.asks, hash)
	return nil
}

// Forget drops every password and ask.
func (p *Passwords) Forget() {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	clear(p.keys)
	clear(p.asks)
}

// IsPasswordAsk reports whether err is a PDF needing a password from a person,
// or a password that didn't open it.
func IsPasswordAsk(err error) bool { return IsKind(err, NeedsPassword) || IsKind(err, WrongPassword) }

// scrubber takes a password out of what a document says, so that a PDF that
// holds its own password, or an engine made to repeat it, can't hand it on. It
// puts as many asterisks as the password has runes, so text stays the length
// it was, rune for rune.
type scrubber string

func (s scrubber) text(t string) string {
	if utf8.RuneCountInString(string(s)) < minScrub {
		return t
	}
	return strings.ReplaceAll(t, string(s), strings.Repeat("*", utf8.RuneCountInString(string(s))))
}

func (s scrubber) all(ts []string) []string {
	for i := range ts {
		ts[i] = s.text(ts[i])
	}
	return ts
}

func (s scrubber) signatures(sigs []PDFSignature) []PDFSignature {
	for i := range sigs {
		sigs[i].SubFilter, sigs[i].Time, sigs[i].Reason = s.text(sigs[i].SubFilter), s.text(sigs[i].Time), s.text(sigs[i].Reason)
	}
	return sigs
}

func (s scrubber) fields(fs []PDFField) []PDFField {
	for i := range fs {
		fs[i].Name, fs[i].Value = s.text(fs[i].Name), s.text(fs[i].Value)
		fs[i].Options = s.all(fs[i].Options)
	}
	return fs
}
