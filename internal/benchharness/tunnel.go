package benchharness

import (
	"bufio"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"sync"
)

// The container has no network, so its way to the model is a stream of frames
// over the stdin and stdout of one `docker exec`. Listen runs in the container
// and Dial on this machine. Nothing can open a connection the other way: a frame
// that opens one is only honoured in that direction, and Dial only ever reaches
// the gate.

const (
	frameOpen byte = iota
	frameData
	frameClose
)

// maxFrame bounds one frame, which also bounds what a bad peer can make us hold.
const (
	maxFrame   = 64 << 10
	frameHead  = 9 // a stream ID, a type and a length
	readBuffer = 256 << 10
)

// tunnel carries streams over one reader and writer.
type tunnel struct {
	in  *bufio.Reader
	out io.Writer

	writeMu sync.Mutex
	mu      sync.Mutex
	conns   map[uint32]net.Conn
	closed  bool
}

func newTunnel(in io.Reader, out io.Writer) *tunnel {
	return &tunnel{in: bufio.NewReaderSize(in, readBuffer), out: out, conns: map[uint32]net.Conn{}}
}

func (t *tunnel) send(id uint32, kind byte, data []byte) error {
	head := make([]byte, frameHead, frameHead+len(data))
	binary.BigEndian.PutUint32(head, id)
	head[4] = kind
	binary.BigEndian.PutUint32(head[5:], uint32(len(data)))
	t.writeMu.Lock()
	defer t.writeMu.Unlock()
	_, err := t.out.Write(append(head, data...))
	return err
}

func (t *tunnel) add(id uint32, c net.Conn) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed {
		return false
	}
	t.conns[id] = c
	return true
}

func (t *tunnel) get(id uint32) net.Conn {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.conns[id]
}

func (t *tunnel) drop(id uint32) {
	t.mu.Lock()
	c := t.conns[id]
	delete(t.conns, id)
	t.mu.Unlock()
	if c != nil {
		c.Close()
	}
}

func (t *tunnel) closeAll() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.closed = true
	for id, c := range t.conns {
		c.Close()
		delete(t.conns, id)
	}
}

// pump copies a connection into the tunnel until it ends.
func (t *tunnel) pump(id uint32, c net.Conn) {
	buf := make([]byte, maxFrame)
	for {
		n, err := c.Read(buf)
		if n > 0 {
			if t.send(id, frameData, buf[:n]) != nil {
				break
			}
		}
		if err != nil {
			break
		}
	}
	_ = t.send(id, frameClose, nil)
	t.drop(id)
}

// read delivers frames until the stream ends. A stream that was closed here may
// still have frames on the way, and they're dropped.
func (t *tunnel) read(open func(id uint32) error) error {
	head := make([]byte, frameHead)
	buf := make([]byte, maxFrame)
	for {
		if _, err := io.ReadFull(t.in, head); err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
		id := binary.BigEndian.Uint32(head)
		kind := head[4]
		size := binary.BigEndian.Uint32(head[5:])
		if size > maxFrame {
			return fmt.Errorf("benchharness: tunnel frame of %d bytes", size)
		}
		if _, err := io.ReadFull(t.in, buf[:size]); err != nil {
			return err
		}
		switch kind {
		case frameOpen:
			if open == nil {
				return errors.New("benchharness: tunnel: the far side tried to open a connection")
			}
			if err := open(id); err != nil {
				_ = t.send(id, frameClose, nil)
			}
		case frameData:
			if c := t.get(id); c != nil {
				if _, err := c.Write(buf[:size]); err != nil {
					t.drop(id)
				}
			}
		case frameClose:
			t.drop(id)
		default:
			return fmt.Errorf("benchharness: tunnel frame of type %d", kind)
		}
	}
}

// Listen runs the container's end. It accepts connections on ln and carries them
// over in and out, until in ends.
func Listen(ln net.Listener, in io.Reader, out io.Writer) error {
	t := newTunnel(in, out)
	defer t.closeAll()
	defer ln.Close()
	go func() {
		for id := uint32(1); ; id++ {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			if !t.add(id, c) || t.send(id, frameOpen, nil) != nil {
				c.Close()
				return
			}
			go t.pump(id, c)
		}
	}()
	return t.read(nil)
}

// Dial runs this machine's end. Each connection the container makes becomes a
// call to dial.
func Dial(dial func() (net.Conn, error), in io.Reader, out io.Writer) error {
	t := newTunnel(in, out)
	defer t.closeAll()
	return t.read(func(id uint32) error {
		c, err := dial()
		if err != nil {
			return err
		}
		if !t.add(id, c) {
			c.Close()
			return errors.New("benchharness: tunnel closed")
		}
		go t.pump(id, c)
		return nil
	})
}
