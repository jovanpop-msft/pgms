package sshtest

import (
	"io"
	"sync"
	"sync/atomic"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"
)

// Counts is what a Server saw on the wire.
type Counts struct {
	// AuthRequested is set by the first userauth request of any method,
	// none included: a flag, not a count (BannerCallback runs once).
	AuthRequested bool
	Passwords     int            // PasswordCallback calls
	KIExchanges   int            // KeyboardInteractiveCallback calls
	KIResponses   int            // answers given inside those exchanges
	Verified      int            // VerifiedPublicKeyCallback calls: signed publickey requests
	AuthLog       map[string]int // AuthLogCallback decisions by method
	Opens         int            // direct-tcpip opens, refused ones included
	PGDials       int            // dials to a destination through the tunnel
	Cancels       int            // PostgreSQL CancelRequests through the tunnel
}

// Request is one request the client made: Kind is "channel", "global" or
// "channel-request"; Dest is a direct-tcpip destination, host:port.
type Request struct {
	Kind, Type, Dest string
}

// forbidden are the request types a tunnel never makes.
var forbidden = map[string]bool{
	"session": true, "direct-streamlocal@openssh.com": true, "tcpip-forward": true,
	"streamlocal-forward@openssh.com": true, "pty-req": true, "exec": true, "shell": true, "subsystem": true,
}

type counters struct {
	mu   sync.Mutex
	c    Counts
	reqs []Request
	open int
}

func (s *counters) add(f func(c *Counts)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.c.AuthLog == nil {
		s.c.AuthLog = map[string]int{}
	}
	f(&s.c)
}

func (s *counters) record(r Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reqs = append(s.reqs, r)
}

func (s *counters) opened(d int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.open += d
}

// Counts returns a copy of the counters.
func (s *counters) Counts() Counts {
	s.mu.Lock()
	defer s.mu.Unlock()
	c := s.c
	c.AuthLog = map[string]int{}
	for k, v := range s.c.AuthLog {
		c.AuthLog[k] = v
	}
	return c
}

// Requests returns every request recorded, in order.
func (s *counters) Requests() []Request {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Request(nil), s.reqs...)
}

// Forbidden returns the recorded requests a tunnel must never make: any
// channel but direct-tcpip, a session, PTY, exec or a remote forward.
func (s *counters) Forbidden() []Request {
	var out []Request
	for _, r := range s.Requests() {
		if forbidden[r.Type] || r.Kind == "channel" && r.Type != "direct-tcpip" {
			out = append(out, r)
		}
	}
	return out
}

// OpenChannels is the number of accepted channels the client has not closed.
func (s *counters) OpenChannels() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.open
}

// Signatures counts the signatures a client produced through the signers
// and agents it wraps. x/crypto probes a key unsigned first, so a key the
// server refuses at the probe leaves it at 0.
type Signatures struct{ n atomic.Int64 }

// Count returns the signatures made so far.
func (c *Signatures) Count() int { return int(c.n.Load()) }

// Signer wraps s, keeping its AlgorithmSigner and MultiAlgorithmSigner
// interfaces.
func (c *Signatures) Signer(s ssh.Signer) ssh.Signer {
	cs := countSigner{s, &c.n}
	a, ok := s.(ssh.AlgorithmSigner)
	if !ok {
		return cs
	}
	ca := countAlgSigner{cs, a}
	if m, ok := s.(ssh.MultiAlgorithmSigner); ok {
		return countMultiSigner{ca, m}
	}
	return ca
}

// Agent wraps a, counting Sign and SignWithFlags.
func (c *Signatures) Agent(a agent.ExtendedAgent) agent.ExtendedAgent {
	return countAgent{a, &c.n}
}

type countSigner struct {
	ssh.Signer
	n *atomic.Int64
}

func (s countSigner) Sign(r io.Reader, data []byte) (*ssh.Signature, error) {
	s.n.Add(1)
	return s.Signer.Sign(r, data)
}

type countAlgSigner struct {
	countSigner
	a ssh.AlgorithmSigner
}

func (s countAlgSigner) SignWithAlgorithm(r io.Reader, data []byte, alg string) (*ssh.Signature, error) {
	s.n.Add(1)
	return s.a.SignWithAlgorithm(r, data, alg)
}

type countMultiSigner struct {
	countAlgSigner
	m ssh.MultiAlgorithmSigner
}

func (s countMultiSigner) Algorithms() []string { return s.m.Algorithms() }

type countAgent struct {
	agent.ExtendedAgent
	n *atomic.Int64
}

func (a countAgent) Sign(k ssh.PublicKey, data []byte) (*ssh.Signature, error) {
	a.n.Add(1)
	return a.ExtendedAgent.Sign(k, data)
}

func (a countAgent) SignWithFlags(k ssh.PublicKey, data []byte, f agent.SignatureFlags) (*ssh.Signature, error) {
	a.n.Add(1)
	return a.ExtendedAgent.SignWithFlags(k, data, f)
}
