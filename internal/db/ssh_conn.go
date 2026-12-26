package db

// The channel adapter: pgx's net.Conn over one direct-tcpip channel, and a
// generation's slot accounting (D19, D105).

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"strconv"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"
)

const (
	// sshChannelCap bounds a generation's slots: active, pending-open and
	// closing channels.
	sshChannelCap = 64
	// sshUnsettledMax pending or closing slots may outlive
	// sshCleanupDeadline; one more retires the generation.
	sshUnsettledMax    = 8
	sshCleanupDeadline = 10 * time.Second
)

// channelOpener is *ssh.Client's OpenChannel.
type channelOpener interface {
	OpenChannel(name string, data []byte) (ssh.Channel, <-chan *ssh.Request, error)
}

// TunnelRetiredError is the I/O error of a channel on a retired generation:
// an unexpected EOF, so pgmo retries a read, and not a net.Error.
type TunnelRetiredError struct{ Gen uint64 }

func (e *TunnelRetiredError) Error() string {
	return "ssh: tunnel generation " + strconv.FormatUint(e.Gen, 10) + " retired"
}
func (e *TunnelRetiredError) Unwrap() error { return io.ErrUnexpectedEOF }

// errOwnerClosed is the I/O error of a channel whose owner closed.
var errOwnerClosed = fmt.Errorf("ssh: the connection was closed: %w", context.Canceled)

type slotState int

const (
	slotPending slotState = iota
	slotActive
	slotClosing
)

type slot struct {
	state     slotState
	since     time.Time
	settled   bool // the open returned
	abandoned bool // its caller gave up first
}

// channelSet is one generation's channels.
type channelSet struct {
	opener   channelOpener
	gen      uint64
	onRetire func()
	// traceRetire, if set, traces a retire's cause (retireFor).
	traceRetire func(cause string)

	mu      sync.Mutex
	slots   map[*slot]bool
	conns   map[*tunnelConn]bool
	retired error
}

func newChannelSet(o channelOpener, gen uint64, onRetire func()) *channelSet {
	return &channelSet{opener: o, gen: gen, onRetire: onRetire, slots: map[*slot]bool{}, conns: map[*tunnelConn]bool{}}
}

// counts is the active, pending-open and closing slots.
func (cs *channelSet) counts() (active, pending, closing int) {
	cs.mu.Lock()
	defer cs.mu.Unlock()
	for s := range cs.slots {
		switch s.state {
		case slotActive:
			active++
		case slotPending:
			pending++
		default:
			closing++
		}
	}
	return
}

// markLocked moves s to state; an unsettled state is checked once it is
// sshCleanupDeadline old.
func (cs *channelSet) markLocked(s *slot, state slotState) {
	if s.state == slotClosing && state != slotClosing || !cs.slots[s] {
		return
	}
	s.state, s.since = state, time.Now()
	if state != slotActive {
		time.AfterFunc(sshCleanupDeadline, cs.checkStuck)
	}
}

func (cs *channelSet) mark(s *slot, state slotState) {
	cs.mu.Lock()
	cs.markLocked(s, state)
	cs.mu.Unlock()
}

func (cs *channelSet) free(s *slot) {
	cs.mu.Lock()
	delete(cs.slots, s)
	for c := range cs.conns {
		if c.s == s {
			delete(cs.conns, c)
		}
	}
	cs.mu.Unlock()
}

// checkStuck retires the generation when more than sshUnsettledMax slots
// have been pending or closing for sshCleanupDeadline.
func (cs *channelSet) checkStuck() {
	cs.mu.Lock()
	n := 0
	for s := range cs.slots {
		if s.state != slotActive && time.Since(s.since) >= sshCleanupDeadline {
			n++
		}
	}
	cs.mu.Unlock()
	if n > sshUnsettledMax {
		cs.retire()
	}
}

// retire ends the generation: every channel fails with TunnelRetiredError
// and no new one opens. It reports whether this call retired it.
func (cs *channelSet) retire() bool {
	cs.mu.Lock()
	if cs.retired != nil {
		cs.mu.Unlock()
		return false
	}
	err := &TunnelRetiredError{Gen: cs.gen}
	cs.retired = err
	conns := make([]*tunnelConn, 0, len(cs.conns))
	for c := range cs.conns {
		conns = append(conns, c)
	}
	cs.mu.Unlock()
	if cs.onRetire != nil {
		cs.onRetire()
	}
	for _, c := range conns {
		c.abort(err)
	}
	return true
}

// retireFor is retire, tracing cause only if this call retired the
// generation: a cause that lost the race is not traced.
func (cs *channelSet) retireFor(cause string) bool {
	if !cs.retire() {
		return false
	}
	if cs.traceRetire != nil {
		cs.traceRetire(cause)
	}
	return true
}

func (cs *channelSet) isRetired() bool {
	cs.mu.Lock()
	defer cs.mu.Unlock()
	return cs.retired != nil
}

// abortOwned fails owner's channels with cause.
func (cs *channelSet) abortOwned(owner any, cause error) {
	cs.mu.Lock()
	var conns []*tunnelConn
	for c := range cs.conns {
		if c.owner == owner {
			conns = append(conns, c)
		}
	}
	cs.mu.Unlock()
	for _, c := range conns {
		c.abort(cause)
	}
}

type openResult struct {
	ch   ssh.Channel
	reqs <-chan *ssh.Request
	err  error
}

// openSettled opens a direct-tcpip channel to dest for owner. The slot is
// reserved before the open is launched; an open ctx abandons stays pending
// until it returns, and a late channel is closed at once. settle is called
// once when the open has ended: with nil when openSettled returned its
// result, else with the abandoned open's.
func (cs *channelSet) openSettled(ctx context.Context, dest string, owner any, settle func(error)) (*tunnelConn, error) {
	abandoned := false
	defer func() {
		if !abandoned {
			settle(nil)
		}
	}()
	host, port, err := net.SplitHostPort(dest)
	if err != nil {
		return nil, err
	}
	p, err := strconv.ParseUint(port, 10, 16)
	if err != nil {
		return nil, err
	}
	cs.mu.Lock()
	if cs.retired != nil {
		cs.mu.Unlock()
		return nil, cs.retired
	}
	if len(cs.slots) >= sshChannelCap {
		cs.mu.Unlock()
		return nil, newSSHError(ReasonChannelLimit, SSHPhaseChannel, errors.New("ssh: channel limit"))
	}
	s := &slot{}
	cs.slots[s] = true
	cs.markLocked(s, slotPending)
	cs.mu.Unlock()
	payload := ssh.Marshal(struct {
		Host     string
		Port     uint32
		OrigHost string
		OrigPort uint32
	}{host, uint32(p), "127.0.0.1", 0})
	done := make(chan openResult, 1)
	go func() {
		ch, reqs, err := cs.opener.OpenChannel("direct-tcpip", payload)
		cs.mu.Lock()
		s.settled = true
		abandoned := s.abandoned
		cs.mu.Unlock()
		switch {
		case !abandoned:
			done <- openResult{ch, reqs, err}
		case err != nil:
			cs.free(s)
			settle(err)
		default:
			cs.mark(s, slotClosing)
			go cs.service(s, reqs)
			ch.Close()
			settle(nil)
		}
	}()
	var r openResult
	select {
	case r = <-done:
	case <-ctx.Done():
		cs.mu.Lock()
		if !s.settled {
			s.abandoned, abandoned = true, true
			cs.mu.Unlock()
			return nil, ctx.Err()
		}
		cs.mu.Unlock()
		r = <-done
	}
	if r.err != nil {
		cs.free(s)
		// A typed rejection is the server's own; any other error is the
		// transport's loss, a retire's included: the generation retires.
		if _, ok := errors.AsType[*ssh.OpenChannelError](r.err); ok {
			return nil, r.err
		}
		cs.retireFor("transport")
		cs.mu.Lock()
		defer cs.mu.Unlock()
		return nil, cs.retired
	}
	c := newTunnelConn(cs, s, r.ch, dest, owner)
	cs.mu.Lock()
	retired := cs.retired
	if retired == nil {
		s.state = slotActive
		cs.conns[c] = true
	}
	cs.mu.Unlock()
	go cs.service(s, r.reqs)
	if retired != nil {
		c.abort(retired)
		return nil, retired
	}
	return c, nil
}

// service rejects the channel's requests until the peer's CLOSE, then
// frees its slot.
func (cs *channelSet) service(s *slot, reqs <-chan *ssh.Request) {
	for r := range reqs {
		if r.WantReply {
			r.Reply(false, nil)
		}
	}
	cs.free(s)
}

// sshAddr is a channel's RemoteAddr: pgx dials it back for a cancel, which
// then reaches the originating generation.
type sshAddr struct {
	gen  uint64
	dest string
}

func (a sshAddr) Network() string { return "pgms-ssh" }
func (a sshAddr) String() string  { return strconv.FormatUint(a.gen, 10) + "/" + a.dest }

// tunnelConn is pgx's end of a net.Pipe whose other end is relayed to the
// channel, so deadlines are the pipe's and never close the channel.
type tunnelConn struct {
	net.Conn
	cs    *channelSet
	s     *slot
	ch    ssh.Channel
	peer  net.Conn
	dest  string
	owner any
	att   *sshAttempt // the channel attempt handed off with it

	mu        sync.Mutex
	cause     error
	closeOnce sync.Once
}

func newTunnelConn(cs *channelSet, s *slot, ch ssh.Channel, dest string, owner any) *tunnelConn {
	a, b := net.Pipe()
	c := &tunnelConn{Conn: a, cs: cs, s: s, ch: ch, peer: b, dest: dest, owner: owner}
	go func() {
		io.Copy(ch, b)
		cs.mark(s, slotClosing)
		ch.CloseWrite()
		ch.Close()
	}()
	go func() {
		io.Copy(b, ch)
		b.Close()
	}()
	return c
}

func (c *tunnelConn) RemoteAddr() net.Addr { return sshAddr{c.cs.gen, c.dest} }

// Retired is pgmo.RetiredConn: an idle conn of a retired generation is
// not checked out again.
func (c *tunnelConn) Retired() bool { return c.cs.isRetired() }

func (c *tunnelConn) Read(b []byte) (int, error) {
	n, err := c.Conn.Read(b)
	return n, c.err(err)
}

func (c *tunnelConn) Write(b []byte) (int, error) {
	n, err := c.Conn.Write(b)
	return n, c.err(err)
}

// err is the stored cause in place of a pipe error, a deadline excepted.
func (c *tunnelConn) err(err error) error {
	if err == nil || errors.Is(err, os.ErrDeadlineExceeded) {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.cause != nil {
		return c.cause
	}
	return err
}

// Close is graceful: the slot is closing before the queued writes drain,
// then the channel half-closes and closes; a drain held past
// sshCleanupDeadline closes it anyway.
func (c *tunnelConn) Close() error {
	c.closeOnce.Do(func() {
		// pgx closes the conn of every failed startup: the attempt's end.
		if a := c.att; a != nil {
			a.rec.mu.Lock()
			a.end(time.Now())
			a.rec.mu.Unlock()
		}
		c.cs.mark(c.s, slotClosing)
		c.Conn.Close()
		time.AfterFunc(sshCleanupDeadline, func() { c.ch.Close() })
	})
	return nil
}

// abort fails c's I/O with cause at once; the channel's close, which may
// stall on the network, runs in its own goroutine.
func (c *tunnelConn) abort(cause error) {
	c.mu.Lock()
	if c.cause == nil {
		c.cause = cause
	}
	c.mu.Unlock()
	c.cs.mark(c.s, slotClosing)
	c.Conn.Close()
	c.peer.Close()
	go c.ch.Close()
}
