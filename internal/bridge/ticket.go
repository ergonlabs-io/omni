package bridge

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/mcp/firstparty"
)

const (
	// secretBytes is a secret's size before hex, the same as a first-party server's.
	secretBytes = 32
	// nameBytes makes a launch's server name unguessable. It is short because it is
	// part of every tool's name.
	nameBytes = 4
	dirBytes  = 8
	// maxTicket bounds reading a file a person may have pointed the relay at.
	maxTicket = 4 << 10

	// serverPrefix starts the name a launch's server goes by. A dot isn't allowed in a
	// name on the other side, so this can't be firstparty.Prefix.
	serverPrefix = "omni-"
	ticketFile   = "ticket"
)

// Ticket is everything the relay needs, and the only place the secret is written down.
type Ticket struct {
	Session event.SessionID `json:"session"`
	Secret  string          `json:"secret"`
	Socket  string          `json:"socket"`
}

// Issued is a launch's ticket, on disk until Close.
type Issued struct {
	// Dir is the launch's own directory, which only this user can enter. An agent that
	// reads its servers from a file gets that file here.
	Dir string
	// Path is the ticket file.
	Path string
	// Server is what the bridge is called in this launch. A repository can't declare a
	// server of that name in advance, so it can't stand in for this one.
	Server string
	// Key is what the daemon is told, which checks the secret and can't be used as it.
	Key string
}

// Issue makes a session's ticket, in a new directory under dir. socket is the daemon's
// bridge socket.
func Issue(dir, socket string, id event.SessionID) (*Issued, error) {
	secret, err := random(secretBytes)
	if err != nil {
		return nil, err
	}
	name, err := random(nameBytes)
	if err != nil {
		return nil, err
	}
	sub, err := random(dirBytes)
	if err != nil {
		return nil, err
	}
	data, err := json.Marshal(Ticket{Session: id, Secret: secret, Socket: socket})
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	launch := filepath.Join(dir, sub)
	if err := os.Mkdir(launch, 0o700); err != nil {
		return nil, err
	}
	path := filepath.Join(launch, ticketFile)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		os.RemoveAll(launch)
		return nil, err
	}
	return &Issued{Dir: launch, Path: path, Server: serverPrefix + name, Key: firstparty.Key(secret)}, nil
}

// Close removes the ticket. The secret stops working when the session's writer goes,
// whether or not this happens.
func (i *Issued) Close() error { return os.RemoveAll(i.Dir) }

// ReadTicket reads a ticket file. The reasons don't repeat anything in it.
func ReadTicket(path string) (Ticket, error) {
	f, err := os.Open(path)
	if err != nil {
		return Ticket{}, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxTicket))
	if err != nil {
		return Ticket{}, err
	}
	var t Ticket
	if err := json.Unmarshal(data, &t); err != nil {
		return Ticket{}, fmt.Errorf("%s isn't a bridge ticket", path)
	}
	if t.Session == "" || t.Secret == "" || t.Socket == "" {
		return Ticket{}, errors.New(path + " isn't a bridge ticket")
	}
	return t, nil
}

func random(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}
