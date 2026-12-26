package sshtest

import (
	"bufio"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"
)

// Stall is where a Server stops answering until Close.
type Stall int

const (
	StallNone      Stall = iota
	StallHandshake       // TCP accepted, no version line ever sent
	StallNoneReply       // the first userauth request read, never answered
	StallAuth            // password, publickey and keyboard-interactive requests never answered
)

// Faults scripts how a Server misbehaves; the zero value is none. A stock
// server cannot withhold the reply to a channel CLOSE (its mux answers it):
// held closes use FakeChannel.
type Faults struct {
	WithholdOpen      bool                // direct-tcpip opens neither accepted nor rejected; keep-alives still answered
	DropFirstOpen     bool                // the first direct-tcpip open closes its TCP connection, unanswered
	WithholdKeepAlive bool                // global requests recorded, never answered
	NeverRead         bool                // direct-tcpip accepted and never read; nothing dialled
	PeerEOF           bool                // direct-tcpip accepted, EOF sent at once; nothing dialled
	Reject            ssh.RejectionReason // non-zero: every direct-tcpip open rejected with it
	RejectMessage     string              // the rejection's message, a canary
	LateReject        time.Duration       // non-zero: direct-tcpip opens after the first rejected Prohibited this long after they arrive
	Banner            string              // a banner sent at the first userauth request, a canary
	// CloseAtAuth closes the TCP connection at the first userauth request:
	// after SERVICE_ACCEPT, before any reply.
	CloseAtAuth          bool
	RejectAfterSignature bool // VerifiedPublicKeyCallback refuses every signed key
	Stall                Stall
}

// Proxy forwards loopback connections to Target and counts them, so it can
// stand for a database address that counts direct dials. CorruptKEXInit
// forwards the server's version line, then rewrites the length of its
// first binary packet — the plaintext KEXINIT — above x/crypto's 256 KiB
// maxPacket.
type Proxy struct {
	Target         string
	CorruptKEXInit bool

	mu      sync.Mutex
	ln      net.Listener
	conns   map[net.Conn]bool
	accepts int
	closed  bool
	wg      sync.WaitGroup
}

// Start serves a loopback port until Close and returns its address.
func (p *Proxy) Start() (string, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return "", err
	}
	p.mu.Lock()
	if p.ln != nil || p.closed {
		p.mu.Unlock()
		ln.Close()
		return "", errors.New("sshtest: Proxy started twice or after Close")
	}
	p.ln, p.conns = ln, map[net.Conn]bool{}
	p.wg.Add(1)
	p.mu.Unlock()
	go func() {
		defer p.wg.Done()
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			p.mu.Lock()
			p.accepts++
			p.mu.Unlock()
			if up, err := net.Dial("tcp", p.Target); err != nil {
				c.Close()
			} else if p.track(c, up) {
				go p.pipe(c, up)
			}
		}
	}()
	return ln.Addr().String(), nil
}

// Accepts is the number of connections the proxy accepted.
func (p *Proxy) Accepts() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.accepts
}

// Close stops the listener, ends every connection and waits for them.
func (p *Proxy) Close() {
	p.mu.Lock()
	p.closed = true
	if p.ln != nil {
		p.ln.Close()
	}
	for c := range p.conns {
		c.Close()
	}
	p.mu.Unlock()
	p.wg.Wait()
}

func (p *Proxy) track(cs ...net.Conn) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		for _, c := range cs {
			c.Close()
		}
		return false
	}
	for _, c := range cs {
		p.conns[c] = true
	}
	p.wg.Add(1)
	return true
}

func (p *Proxy) pipe(c, up net.Conn) {
	defer p.wg.Done()
	defer func() {
		p.mu.Lock()
		delete(p.conns, c)
		delete(p.conns, up)
		p.mu.Unlock()
	}()
	go func() {
		io.Copy(up, c)
		up.Close()
	}()
	var src io.Reader = up
	if p.CorruptKEXInit {
		br := bufio.NewReader(up)
		line, err := br.ReadBytes('\n')
		var n [4]byte
		if err == nil {
			_, err = io.ReadFull(br, n[:])
		}
		binary.BigEndian.PutUint32(n[:], 1<<20)
		if err == nil {
			_, err = c.Write(append(line, n[:]...))
		}
		if err != nil {
			c.Close()
			up.Close()
			return
		}
		src = br
	}
	io.Copy(c, src)
	c.Close()
	up.Close()
}
