package sshtest

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/rsa"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"strconv"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"
)

// Server is an offline SSH server (x/crypto/ssh) on a loopback TCP
// listener — never net.Pipe: both peers write their version line first.
// It forwards direct-tcpip channels to Targets, counts what it sees
// (Counts, Requests) and misbehaves as Faults script. Set its fields
// before Start.
type Server struct {
	HostKeys            []ssh.Signer // nil: one ed25519 and one rsa key, shared by the test binary
	Version             string       // the version line; "" is x/crypto's
	NoClientAuth        bool
	User                string // "" accepts any user
	Password            string // "" offers no password method
	AuthorizedKeys      []ssh.PublicKey
	KeyboardInteractive func(ask ssh.KeyboardInteractiveChallenge) error // nil offers no keyboard-interactive
	MaxAuthTries        int
	// Targets maps a direct-tcpip destination, host:port, to the address
	// dialled for it (a PGStub, a Proxy or a real server); any other
	// destination is rejected ConnectionFailed.
	Targets map[string]string
	Faults  Faults

	counters
	mu     sync.Mutex
	ln     net.Listener
	conns  map[string]net.Conn // by remote address, for BannerCallback
	done   chan struct{}       // closed by Close; stalls wait for it
	closed bool
	drops  int // connections DropFirstOpen closed
	wg     sync.WaitGroup
}

var errRefused = errors.New("sshtest: refused")

// hostKeys are the default host keys: an RSA key takes a while to make.
var hostKeys = sync.OnceValues(func() ([]ssh.Signer, error) {
	_, ek, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	rk, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		return nil, err
	}
	var out []ssh.Signer
	for _, k := range []any{ek, rk} {
		s, err := ssh.NewSignerFromKey(k)
		if err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, nil
})

// Start serves a loopback port until Close and returns its address.
func (s *Server) Start() (string, error) {
	keys := s.HostKeys
	if keys == nil {
		var err error
		if keys, err = hostKeys(); err != nil {
			return "", err
		}
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return "", err
	}
	s.mu.Lock()
	if s.ln != nil || s.closed {
		s.mu.Unlock()
		ln.Close()
		return "", errors.New("sshtest: Server started twice or after Close")
	}
	s.ln, s.done, s.conns = ln, make(chan struct{}), map[string]net.Conn{}
	s.wg.Add(1)
	s.mu.Unlock()
	cfg := s.config(keys)
	go func() {
		defer s.wg.Done()
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go s.serve(c, cfg)
		}
	}()
	return ln.Addr().String(), nil
}

// Close stops the listener, ends every connection and stall, and waits for
// the server's goroutines.
func (s *Server) Close() {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.closed = true
	if s.ln != nil {
		s.ln.Close()
		close(s.done)
	}
	for _, c := range s.conns {
		c.Close()
	}
	s.mu.Unlock()
	s.wg.Wait()
}

func (s *Server) config(keys []ssh.Signer) *ssh.ServerConfig {
	cfg := &ssh.ServerConfig{NoClientAuth: s.NoClientAuth, MaxAuthTries: s.MaxAuthTries, ServerVersion: s.Version}
	for _, k := range keys {
		cfg.AddHostKey(k)
	}
	userOK := func(m ssh.ConnMetadata) bool { return s.User == "" || m.User() == s.User }
	cfg.BannerCallback = func(m ssh.ConnMetadata) string {
		s.add(func(c *Counts) { c.AuthRequested = true })
		s.stall(StallNoneReply)
		if s.Faults.CloseAtAuth {
			s.mu.Lock()
			s.conns[m.RemoteAddr().String()].Close()
			s.mu.Unlock()
		}
		return s.Faults.Banner
	}
	cfg.AuthLogCallback = func(_ ssh.ConnMetadata, method string, _ error) {
		s.add(func(c *Counts) { c.AuthLog[method]++ })
	}
	if s.Password != "" {
		cfg.PasswordCallback = func(m ssh.ConnMetadata, pw []byte) (*ssh.Permissions, error) {
			s.add(func(c *Counts) { c.Passwords++ })
			s.stall(StallAuth)
			if userOK(m) && string(pw) == s.Password {
				return &ssh.Permissions{}, nil
			}
			return nil, errRefused
		}
	}
	if len(s.AuthorizedKeys) > 0 {
		cfg.PublicKeyCallback = func(m ssh.ConnMetadata, k ssh.PublicKey) (*ssh.Permissions, error) {
			s.stall(StallAuth)
			for _, a := range s.AuthorizedKeys {
				if userOK(m) && bytes.Equal(a.Marshal(), k.Marshal()) {
					return &ssh.Permissions{}, nil
				}
			}
			return nil, errRefused
		}
		cfg.VerifiedPublicKeyCallback = func(_ ssh.ConnMetadata, _ ssh.PublicKey, p *ssh.Permissions, _ string) (*ssh.Permissions, error) {
			s.add(func(c *Counts) { c.Verified++ })
			if s.Faults.RejectAfterSignature {
				return nil, errRefused
			}
			return p, nil
		}
	}
	if s.KeyboardInteractive != nil {
		cfg.KeyboardInteractiveCallback = func(m ssh.ConnMetadata, ask ssh.KeyboardInteractiveChallenge) (*ssh.Permissions, error) {
			s.add(func(c *Counts) { c.KIExchanges++ })
			s.stall(StallAuth)
			err := s.KeyboardInteractive(func(name, instr string, q []string, echo []bool) ([]string, error) {
				a, err := ask(name, instr, q, echo)
				s.add(func(c *Counts) { c.KIResponses += len(a) })
				return a, err
			})
			if err != nil || !userOK(m) {
				return nil, errRefused
			}
			return &ssh.Permissions{}, nil
		}
	}
	return cfg
}

func (s *Server) stall(at Stall) {
	if s.Faults.Stall == at {
		<-s.done
	}
}

// drop reports whether this is DropFirstOpen's open.
func (s *Server) drop() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.drops++
	return s.drops == 1
}

// track registers c, or reports false once the server is closed.
func (s *Server) track(c net.Conn) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return false
	}
	s.conns[c.RemoteAddr().String()] = c
	s.wg.Add(1)
	return true
}

func (s *Server) serve(c net.Conn, cfg *ssh.ServerConfig) {
	if !s.track(c) {
		c.Close()
		return
	}
	defer func() {
		s.mu.Lock()
		delete(s.conns, c.RemoteAddr().String())
		s.mu.Unlock()
		c.Close()
		s.wg.Done()
	}()
	if s.Faults.Stall == StallHandshake {
		<-s.done
		return
	}
	sc, chans, reqs, err := ssh.NewServerConn(c, cfg)
	if err != nil {
		return
	}
	defer sc.Close()
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		for r := range reqs {
			s.record(Request{Kind: "global", Type: r.Type})
			if !s.Faults.WithholdKeepAlive {
				r.Reply(false, nil)
			}
		}
	}()
	for nc := range chans {
		s.channel(c, nc)
	}
}

// channel answers one channel open. A withheld open is left pending: its
// connection's end releases it.
func (s *Server) channel(c net.Conn, nc ssh.NewChannel) {
	r := Request{Kind: "channel", Type: nc.ChannelType()}
	if r.Type == "direct-tcpip" {
		var d struct {
			Host     string
			Port     uint32
			OrigHost string
			OrigPort uint32
		}
		if ssh.Unmarshal(nc.ExtraData(), &d) == nil {
			r.Dest = net.JoinHostPort(d.Host, strconv.FormatUint(uint64(d.Port), 10))
		}
		s.add(func(c *Counts) { c.Opens++ })
	}
	s.record(r)
	f := s.Faults
	switch {
	case r.Type != "direct-tcpip":
		nc.Reject(ssh.UnknownChannelType, "")
		return
	case f.WithholdOpen:
		return
	case f.DropFirstOpen && r.Type == "direct-tcpip" && s.drop():
		c.Close()
		return
	case f.Reject != 0:
		nc.Reject(f.Reject, f.RejectMessage)
		return
	case f.LateReject != 0 && s.Counts().Opens > 1:
		select {
		case <-time.After(f.LateReject):
		case <-s.done:
		}
		nc.Reject(ssh.Prohibited, f.RejectMessage)
		return
	}
	var target net.Conn
	if !f.NeverRead && !f.PeerEOF {
		addr, ok := s.Targets[r.Dest]
		if !ok {
			nc.Reject(ssh.ConnectionFailed, "")
			return
		}
		var err error
		if target, err = net.Dial("tcp", addr); err != nil {
			nc.Reject(ssh.ConnectionFailed, "")
			return
		}
		s.add(func(c *Counts) { c.PGDials++ })
	}
	ch, reqs, err := nc.Accept()
	if err != nil {
		if target != nil {
			target.Close()
		}
		return
	}
	s.opened(1)
	s.wg.Add(1)
	go s.pipe(ch, reqs, target)
}

// pipe runs an accepted channel until the client closes it: requests are
// recorded and refused, data is copied to and from target.
func (s *Server) pipe(ch ssh.Channel, reqs <-chan *ssh.Request, target net.Conn) {
	defer s.wg.Done()
	defer s.opened(-1)
	if s.Faults.PeerEOF {
		ch.CloseWrite()
	}
	if target != nil {
		s.wg.Add(2)
		go func() {
			defer s.wg.Done()
			s.forward(target, ch)
		}()
		go func() {
			defer s.wg.Done()
			io.Copy(ch, target)
			ch.Close()
		}()
	}
	for r := range reqs {
		s.record(Request{Kind: "channel-request", Type: r.Type})
		r.Reply(false, nil)
	}
	ch.Close()
	if target != nil {
		target.Close()
	}
}

// forward copies ch to dst, counting a PostgreSQL CancelRequest (length
// 16, code 80877102) at its start.
func (s *Server) forward(dst net.Conn, ch ssh.Channel) {
	var hdr [8]byte
	n, err := io.ReadFull(ch, hdr[:])
	if err == nil && binary.BigEndian.Uint32(hdr[:4]) == 16 && binary.BigEndian.Uint32(hdr[4:]) == 80877102 {
		s.add(func(c *Counts) { c.Cancels++ })
	}
	if _, werr := dst.Write(hdr[:n]); werr == nil && err == nil {
		io.Copy(dst, ch)
	}
	if hc, ok := dst.(interface{ CloseWrite() error }); ok {
		hc.CloseWrite()
	}
}
