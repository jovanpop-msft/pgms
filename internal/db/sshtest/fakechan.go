package sshtest

import (
	"bytes"
	"io"
	"sync"

	"golang.org/x/crypto/ssh"
)

// FakeOpener opens FakeChannels. It has *ssh.Client's OpenChannel, so a
// channel adapter can run on it without a server.
type FakeOpener struct {
	Err error // when set, every open fails with it

	mu     sync.Mutex
	opened []*FakeChannel
}

// OpenChannel returns a new FakeChannel and its requests channel.
func (o *FakeOpener) OpenChannel(name string, data []byte) (ssh.Channel, <-chan *ssh.Request, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.Err != nil {
		return nil, nil, o.Err
	}
	c := &FakeChannel{reqs: make(chan *ssh.Request)}
	c.cond.L = &c.mu
	o.opened = append(o.opened, c)
	return c, c.reqs, nil
}

// Opened returns the channels opened so far.
func (o *FakeOpener) Opened() []*FakeChannel {
	o.mu.Lock()
	defer o.mu.Unlock()
	return append([]*FakeChannel(nil), o.opened...)
}

// FakeChannel is an ssh.Channel whose peer the test plays, each part on its
// own: Feed and SendEOF are the peer's data and EOF, BlockWrites holds the
// peer's window, PeerRequest sends a channel request, and ReplyClose is the
// peer's CLOSE — until it, Close leaves the requests channel open, as a
// real channel's slot stays held until the peer's CLOSE arrives.
type FakeChannel struct {
	mu                      sync.Mutex
	cond                    sync.Cond
	in, written             []byte
	eof, closed, peerClosed bool
	blocked                 bool
	sent                    []string
	reqs                    chan *ssh.Request
	stderr                  bytes.Buffer
}

func (c *FakeChannel) update(f func()) {
	c.mu.Lock()
	defer c.mu.Unlock()
	f()
	c.cond.Broadcast()
}

// Feed queues b for Read.
func (c *FakeChannel) Feed(b []byte) { c.update(func() { c.in = append(c.in, b...) }) }

// SendEOF ends Read once the queued data is read.
func (c *FakeChannel) SendEOF() { c.update(func() { c.eof = true }) }

// BlockWrites makes Write wait until ReleaseWrites, Close or ReplyClose.
func (c *FakeChannel) BlockWrites() { c.update(func() { c.blocked = true }) }

// ReleaseWrites lets held and later writes through.
func (c *FakeChannel) ReleaseWrites() { c.update(func() { c.blocked = false }) }

// ReplyClose is the peer's CLOSE: Read and Write end and the requests
// channel closes. Call it once.
func (c *FakeChannel) ReplyClose() {
	c.update(func() { c.peerClosed = true })
	close(c.reqs)
}

// PeerRequest sends a request the peer wants no reply to, and waits until
// it is received. Not after ReplyClose.
func (c *FakeChannel) PeerRequest(typ string) { c.reqs <- &ssh.Request{Type: typ} }

// Written returns the bytes written so far.
func (c *FakeChannel) Written() []byte {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]byte(nil), c.written...)
}

// Sent returns the names of the requests sent, in order.
func (c *FakeChannel) Sent() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string(nil), c.sent...)
}

// Closed reports whether Close was called.
func (c *FakeChannel) Closed() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.closed
}

func (c *FakeChannel) Read(b []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for len(c.in) == 0 && !c.eof && !c.closed && !c.peerClosed {
		c.cond.Wait()
	}
	if len(c.in) == 0 {
		return 0, io.EOF
	}
	n := copy(b, c.in)
	c.in = c.in[n:]
	return n, nil
}

func (c *FakeChannel) Write(b []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for c.blocked && !c.closed && !c.peerClosed {
		c.cond.Wait()
	}
	if c.closed || c.peerClosed {
		return 0, io.EOF
	}
	c.written = append(c.written, b...)
	return len(b), nil
}

// Close marks the channel closed; the requests channel stays open until
// ReplyClose.
func (c *FakeChannel) Close() error {
	c.update(func() { c.closed = true })
	return nil
}

func (c *FakeChannel) CloseWrite() error { return nil }

// SendRequest records name and answers false.
func (c *FakeChannel) SendRequest(name string, _ bool, _ []byte) (bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed || c.peerClosed {
		return false, io.EOF
	}
	c.sent = append(c.sent, name)
	return false, nil
}

func (c *FakeChannel) Stderr() io.ReadWriter { return &c.stderr }
