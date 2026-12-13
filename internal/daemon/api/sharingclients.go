package api

import (
	"crypto/rand"
	"fmt"
	"maps"
	"slices"
	"time"

	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"github.com/ergonlabs-io/omni/internal/event"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// SharingClients is the owner's named local clients. Credentials authenticate an
// enrollment, not a self-reported hello name. The owner Unix socket remains a
// trusted OS-user boundary; these credentials do not sandbox processes of that user.
type SharingClients struct {
	mu   sync.Mutex
	path string

	// cached is the registry as last read or written, and stamp the file it came
	// from, so a call doesn't read the file unless it has changed.
	cached *sharingClientFile
	stamp  os.FileInfo

	// attached is when each client's attach to each session was last recorded.
	attached map[attachKey]time.Time
}

type attachKey struct {
	name    string
	session event.SessionID
}

type sharingClientRecord struct {
	Hash string `json:"hash"`
}
type sharingClientEvent struct {
	AtMs   int64  `json:"atMs"`
	Action string `json:"action"`
	Name   string `json:"name"`
	By     string `json:"by"`
}
type sharingClientFile struct {
	Clients map[string]sharingClientRecord `json:"clients"`
	Events  []sharingClientEvent           `json:"events"`
}

// sharingClientPrefix starts a named client's identity, and no other client's.
const sharingClientPrefix = "client:"

// sharingName says name is kept for named clients, in any case or with any padding.
func sharingName(name string) bool {
	return strings.HasPrefix(strings.ToLower(strings.TrimSpace(name)), sharingClientPrefix)
}

// NewSharingClients opens an owner-managed registry. No credential is stored raw.
func NewSharingClients(path string) *SharingClients { return &SharingClients{path: path} }

func (s *SharingClients) read() (sharingClientFile, error) {
	info, err := os.Stat(s.path)
	if errors.Is(err, os.ErrNotExist) {
		s.cached, s.stamp = nil, nil
		return sharingClientFile{Clients: map[string]sharingClientRecord{}}, nil
	}
	if err != nil {
		return sharingClientFile{}, err
	}
	if s.cached != nil && s.stamp != nil && os.SameFile(info, s.stamp) && info.ModTime().Equal(s.stamp.ModTime()) && info.Size() == s.stamp.Size() {
		return s.cached.clone(), nil
	}
	b, err := os.ReadFile(s.path)
	if err != nil {
		return sharingClientFile{}, err
	}
	var f sharingClientFile
	if err := json.Unmarshal(b, &f); err != nil {
		return f, err
	}
	if f.Clients == nil {
		return f, errors.New("invalid client registry")
	}
	s.cached, s.stamp = &f, info
	return f.clone(), nil
}

func (f sharingClientFile) clone() sharingClientFile {
	return sharingClientFile{Clients: maps.Clone(f.Clients), Events: slices.Clone(f.Events)}
}

// maxClientEvents is how many register and revoke events the registry keeps, the
// newest. Clients stay whatever happens: a revoked name is never reused.
const maxClientEvents = 1000

func (s *SharingClients) write(f sharingClientFile) error {
	if len(f.Events) > maxClientEvents {
		f.Events = slices.Clone(f.Events[len(f.Events)-maxClientEvents:])
	}
	b, err := json.Marshal(f)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(s.path), 0700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(s.path), ".clients-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err = tmp.Write(b); err == nil {
		err = tmp.Sync()
	}
	closeErr := tmp.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	s.cached, s.stamp = nil, nil
	if err := os.Rename(tmp.Name(), s.path); err != nil {
		return err
	}
	dir, err := os.Open(filepath.Dir(s.path))
	if err != nil {
		return err
	}
	return errors.Join(dir.Sync(), dir.Close())
}
func (s *SharingClients) lookup(name, credential string) (known, authenticated bool, err error) {
	if s == nil {
		return false, false, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	f, err := s.read()
	if err != nil {
		return false, false, err
	}
	r, known := f.Clients[name]
	hash := sha256.Sum256([]byte(credential))
	return known, known && credential != "" && r.Hash != "" && subtle.ConstantTimeCompare([]byte(r.Hash), []byte(hex.EncodeToString(hash[:]))) == 1, nil
}

type RegisterClientParams struct {
	Name string `json:"name"`
}
type RegisterClientResult struct {
	Name       string `json:"name"`
	Credential string `json:"credential"`
}

func (c *call) clientRegister(p RegisterClientParams) (RegisterClientResult, error) {
	s := c.s.cfg.SharingClients
	if s == nil {
		return RegisterClientResult{}, unavailable(CapSharing)
	}
	if p.Name == "" || strings.TrimSpace(p.Name) != p.Name || len(p.Name) > 128 || strings.ContainsAny(p.Name, "\x00\r\n:") || reservedClientName(p.Name) || p.Name == "my-devices" {
		return RegisterClientResult{}, invalidParams("invalid client name")
	}
	// A name one of the owner's own clients goes by would be confusing at best in a
	// decision's By, so it can't be enrolled while one is connected with it.
	if c.s.ownerClientNamed(p.Name) {
		return RegisterClientResult{}, invalidParams("a client on this device is connected as %q; choose another name", p.Name)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	f, err := s.read()
	if err != nil {
		return RegisterClientResult{}, err
	}
	// Names are never reused: stale sharing entries cannot authorize a new person.
	if _, exists := f.Clients[p.Name]; exists {
		return RegisterClientResult{}, invalidParams("client name already enrolled")
	}
	var token [32]byte
	if _, err := rand.Read(token[:]); err != nil {
		return RegisterClientResult{}, err
	}
	credential := hex.EncodeToString(token[:])
	hash := sha256.Sum256([]byte(credential))
	f.Clients[p.Name] = sharingClientRecord{Hash: hex.EncodeToString(hash[:])}
	f.Events = append(f.Events, sharingClientEvent{AtMs: c.s.now().UnixMilli(), Action: "register", Name: p.Name, By: c.c.identity})
	if err := s.write(f); err != nil {
		return RegisterClientResult{}, err
	}
	return RegisterClientResult{Name: p.Name, Credential: credential}, nil
}
func (c *call) clientRevoke(p RegisterClientParams) (Empty, error) {
	s := c.s.cfg.SharingClients
	if s == nil {
		return Empty{}, unavailable(CapSharing)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	f, err := s.read()
	if err != nil {
		return Empty{}, err
	}
	r, ok := f.Clients[p.Name]
	if !ok {
		return Empty{}, invalidParams("unknown client")
	}
	r.Hash = ""
	f.Clients[p.Name] = r
	f.Events = append(f.Events, sharingClientEvent{AtMs: c.s.now().UnixMilli(), Action: "revoke", Name: p.Name, By: c.c.identity})
	if err := s.write(f); err != nil {
		return Empty{}, err
	}
	c.s.sharingChanged()
	return Empty{}, nil
}

// ServeSharing serves credential-only local connections. An unknown name or a
// missing credential never falls back to the owner's Unix-socket privileges. A
// credential is no use to another user: see uidListener.
func (s *Server) ServeSharing(ln net.Listener) error {
	err := s.sharingHTTP.Serve(&uidListener{Listener: ln, s: s})
	if errors.Is(err, http.ErrServerClosed) || errors.Is(err, net.ErrClosed) {
		return nil
	}
	return err
}

func (s *SharingClients) current(name, hash string) bool {
	if s == nil || hash == "" {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	f, err := s.read()
	if err != nil {
		return false
	}
	r, ok := f.Clients[name]
	return ok && r.Hash != "" && subtle.ConstantTimeCompare([]byte(r.Hash), []byte(hash)) == 1
}

func (s *SharingClients) known(name string) (bool, error) {
	if s == nil {
		return false, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	f, err := s.read()
	if err != nil {
		return false, err
	}
	r, ok := f.Clients[name]
	return ok && r.Hash != "", nil
}

// ownerClientNamed says a client of the owner's is connected under name.
func (s *Server) ownerClientNamed(name string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for c := range s.conns {
		if c.ownerName != "" && strings.EqualFold(strings.TrimSpace(c.ownerName), name) {
			return true
		}
	}
	return false
}

// attachEvery is how often one client's attach to one session is recorded. A client
// that subscribes over and over is one line in the audit log, not one per call.
const attachEvery = 10 * time.Minute

// auditPath is the append-only record of named clients' attaches, beside the registry.
func (s *SharingClients) auditPath() string {
	return filepath.Join(filepath.Dir(s.path), "sharing-audit.jsonl")
}

// attach records that name opened session, at most once per attachEvery. It is kept
// apart from the session's log, which a client that only reads must never write to.
func (s *SharingClients) attach(name string, session event.SessionID, now time.Time) error {
	if s == nil {
		return errors.New("no client registry")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	k := attachKey{name, session}
	if at, ok := s.attached[k]; ok && now.Sub(at) < attachEvery {
		return nil
	}
	if s.attached == nil || len(s.attached) > 4096 {
		kept := map[attachKey]time.Time{}
		for k, at := range s.attached {
			if now.Sub(at) < attachEvery {
				kept[k] = at
			}
		}
		s.attached = kept
	}
	line, err := json.Marshal(sharingAttach{AtMs: now.UnixMilli(), Action: "attach", Name: name, Session: session})
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(s.path), 0700); err != nil {
		return err
	}
	f, err := os.OpenFile(s.auditPath(), os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0600)
	if err != nil {
		return err
	}
	_, err = f.Write(append(line, '\n'))
	if err = errors.Join(err, f.Close()); err != nil {
		return fmt.Errorf("sharing audit: %w", err)
	}
	s.attached[k] = now
	return nil
}

type sharingAttach struct {
	AtMs    int64           `json:"atMs"`
	Action  string          `json:"action"`
	Name    string          `json:"name"`
	Session event.SessionID `json:"session"`
}
