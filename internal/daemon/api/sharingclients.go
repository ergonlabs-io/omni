package api

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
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

// NewSharingClients opens an owner-managed registry. No credential is stored raw.
func NewSharingClients(path string) *SharingClients { return &SharingClients{path: path} }

func (s *SharingClients) read() (sharingClientFile, error) {
	b, err := os.ReadFile(s.path)
	if errors.Is(err, os.ErrNotExist) {
		return sharingClientFile{Clients: map[string]sharingClientRecord{}}, nil
	}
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
	return f, nil
}
func (s *SharingClients) write(f sharingClientFile) error {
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
		return RegisterClientResult{}, invalidParams("named clients are unavailable")
	}
	if p.Name == "" || strings.TrimSpace(p.Name) != p.Name || len(p.Name) > 128 || strings.ContainsAny(p.Name, "\x00\r\n:") || reservedClientName(p.Name) || p.Name == "my-devices" {
		return RegisterClientResult{}, invalidParams("invalid client name")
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
		return Empty{}, invalidParams("named clients are unavailable")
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
	c.s.cutSharingClients()
	return Empty{}, nil
}

// ServeSharing serves credential-only local connections. An unknown name or a
// missing credential never falls back to the owner's Unix-socket privileges.
func (s *Server) ServeSharing(ln net.Listener) error {
	err := s.sharingHTTP.Serve(ln)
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
