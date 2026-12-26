package sshtest

import (
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"sync"

	"golang.org/x/crypto/ssh/agent"
)

// Agent is an ssh-agent stub on a temporary Unix socket: agent.ServeAgent
// over a keyring holding Keys or, with Stall, a socket that reads requests
// and never answers. Set its fields before Start.
type Agent struct {
	Keys  []agent.AddedKey
	Stall bool

	mu     sync.Mutex
	dir    string
	ln     net.Listener
	conns  map[net.Conn]bool
	dials  int
	closed bool
	wg     sync.WaitGroup
}

// Start serves the socket until Close and returns its path.
func (a *Agent) Start() (string, error) {
	kr := agent.NewKeyring()
	for _, k := range a.Keys {
		if err := kr.Add(k); err != nil {
			return "", err
		}
	}
	dir, err := os.MkdirTemp("", "sshtest-agent")
	if err != nil {
		return "", err
	}
	path := filepath.Join(dir, "agent.sock")
	ln, err := net.Listen("unix", path)
	if err != nil {
		os.RemoveAll(dir)
		return "", err
	}
	a.mu.Lock()
	if a.ln != nil || a.closed {
		a.mu.Unlock()
		ln.Close()
		os.RemoveAll(dir)
		return "", errors.New("sshtest: Agent started twice or after Close")
	}
	a.dir, a.ln, a.conns = dir, ln, map[net.Conn]bool{}
	a.wg.Add(1)
	a.mu.Unlock()
	go func() {
		defer a.wg.Done()
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			a.mu.Lock()
			a.dials++
			ok := !a.closed
			if ok {
				a.conns[c] = true
				a.wg.Add(1)
			}
			a.mu.Unlock()
			if !ok {
				c.Close()
				continue
			}
			go func() {
				defer a.wg.Done()
				if a.Stall {
					io.Copy(io.Discard, c)
				} else {
					agent.ServeAgent(kr, c)
				}
				c.Close()
			}()
		}
	}()
	return path, nil
}

// Dials is the number of connections the agent accepted.
func (a *Agent) Dials() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.dials
}

// Close ends every connection and removes the socket.
func (a *Agent) Close() {
	a.mu.Lock()
	a.closed = true
	if a.ln != nil {
		a.ln.Close()
	}
	for c := range a.conns {
		c.Close()
	}
	a.mu.Unlock()
	a.wg.Wait()
	if a.dir != "" {
		os.RemoveAll(a.dir)
	}
}
