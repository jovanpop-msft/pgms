// Package sshtest is the offline harness of the SSH tunnel tests. It is an
// ordinary package so other packages' tests can import it; pgMS never does.
package sshtest

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"io"
	"math/big"
	"net"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgproto3"
)

// PGScript is how a PGStub answers a session's StartupMessage.
type PGScript int

const (
	// PGAnswer trusts every login and answers every query, simple or extended,
	// with one row, 170000 and the session's database, as a server answers
	// pgmo's version read.
	PGAnswer PGScript = iota
	// PGNeverAnswer reads the StartupMessage and never replies.
	PGNeverAnswer
	// PGFail refuses the login with 28P01, as a wrong password does.
	PGFail
)

// PGStub is the least of a PostgreSQL server the tunnel tests need: it
// speaks to a loopback listener (Start) or a connection handed to it
// (Serve), and records what the client sent. Set its fields before use.
type PGStub struct {
	Script PGScript
	TLS    *tls.Config // answers SSLRequest with S and this; nil refuses with N

	mu          sync.Mutex
	ln          net.Listener
	conns       map[net.Conn]bool
	closed      bool
	startups    []map[string]string
	sslRequests int
	tlsSessions int
}

// Start serves a loopback port until Close and returns its address. A stub
// starts once: a second Start, or one after Close, fails.
func (s *PGStub) Start() (string, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return "", err
	}
	s.mu.Lock()
	if s.ln != nil || s.closed {
		s.mu.Unlock()
		ln.Close()
		return "", errors.New("sshtest: PGStub started twice or after Close")
	}
	s.ln = ln
	s.mu.Unlock()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go s.Serve(c)
		}
	}()
	return ln.Addr().String(), nil
}

// Close stops the listener and ends every session, held ones included.
func (s *PGStub) Close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closed = true
	if s.ln != nil {
		s.ln.Close()
	}
	for c := range s.conns {
		c.Close()
	}
}

// Serve runs the script on c until the session ends or Close.
func (s *PGStub) Serve(c net.Conn) {
	raw := c
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		c.Close()
		return
	}
	if s.conns == nil {
		s.conns = map[net.Conn]bool{}
	}
	s.conns[raw] = true
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		delete(s.conns, raw)
		s.mu.Unlock()
		raw.Close()
	}()

	be := pgproto3.NewBackend(c, c)
	var params map[string]string
	for params == nil {
		msg, err := be.ReceiveStartupMessage()
		if err != nil {
			return
		}
		switch m := msg.(type) {
		case *pgproto3.SSLRequest:
			s.count(&s.sslRequests)
			if s.TLS == nil {
				if _, err := c.Write([]byte{'N'}); err != nil {
					return
				}
				continue
			}
			if _, err := c.Write([]byte{'S'}); err != nil {
				return
			}
			tc := tls.Server(c, s.TLS)
			if tc.Handshake() != nil {
				return
			}
			s.count(&s.tlsSessions)
			c, be = tc, pgproto3.NewBackend(tc, tc)
		case *pgproto3.StartupMessage:
			params = m.Parameters
		default:
			return
		}
	}
	s.mu.Lock()
	s.startups = append(s.startups, params)
	s.mu.Unlock()

	switch s.Script {
	case PGNeverAnswer:
		_, _ = io.Copy(io.Discard, c)
		return
	case PGFail:
		be.Send(&pgproto3.ErrorResponse{Severity: "FATAL", SeverityUnlocalized: "FATAL", Code: "28P01",
			Message: `password authentication failed for user "` + params["user"] + `"`})
		_ = be.Flush()
		return
	}
	be.Send(&pgproto3.AuthenticationOk{})
	for _, p := range [][2]string{
		{"server_version", "17.0"}, {"client_encoding", "UTF8"},
		{"standard_conforming_strings", "on"}, {"DateStyle", "ISO, MDY"},
	} {
		be.Send(&pgproto3.ParameterStatus{Name: p[0], Value: p[1]})
	}
	be.Send(&pgproto3.BackendKeyData{ProcessID: 1, SecretKey: []byte{1, 2, 3, 4}})
	be.Send(&pgproto3.ReadyForQuery{TxStatus: 'I'})
	// The extended protocol (pgx's default) answers the same row; a binary
	// int4 result is sent as 4 bytes.
	row := &pgproto3.RowDescription{Fields: []pgproto3.FieldDescription{
		{Name: []byte("current_setting"), DataTypeOID: 23, DataTypeSize: 4, TypeModifier: -1},
		{Name: []byte("current_database"), DataTypeOID: 19, DataTypeSize: 64, TypeModifier: -1},
	}}
	text := [][]byte{[]byte("170000"), []byte(params["database"])}
	values := text
	for be.Flush() == nil {
		msg, err := be.Receive()
		if err != nil {
			return
		}
		switch m := msg.(type) {
		case *pgproto3.Query:
			be.Send(row)
			be.Send(&pgproto3.DataRow{Values: text})
			be.Send(&pgproto3.CommandComplete{CommandTag: []byte("SELECT 1")})
			be.Send(&pgproto3.ReadyForQuery{TxStatus: 'I'})
		case *pgproto3.Parse:
			be.Send(&pgproto3.ParseComplete{})
		case *pgproto3.Describe:
			if m.ObjectType == 'S' {
				be.Send(&pgproto3.ParameterDescription{})
			}
			be.Send(row)
		case *pgproto3.Bind:
			values = text
			if f := m.ResultFormatCodes; len(f) > 0 && f[0] == 1 {
				values = [][]byte{{0, 2, 0x98, 0x10}, text[1]}
			}
			be.Send(&pgproto3.BindComplete{})
		case *pgproto3.Execute:
			be.Send(&pgproto3.DataRow{Values: values})
			be.Send(&pgproto3.CommandComplete{CommandTag: []byte("SELECT 1")})
		case *pgproto3.Close:
			be.Send(&pgproto3.CloseComplete{})
		case *pgproto3.Sync:
			be.Send(&pgproto3.ReadyForQuery{TxStatus: 'I'})
		case *pgproto3.Flush:
		default:
			return
		}
	}
}

func (s *PGStub) count(n *int) {
	s.mu.Lock()
	*n++
	s.mu.Unlock()
}

// Startups is the parameters of each StartupMessage received, in order.
func (s *PGStub) Startups() []map[string]string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]map[string]string(nil), s.startups...)
}

// SSLRequests is how many SSLRequests the stub received.
func (s *PGStub) SSLRequests() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.sslRequests
}

// TLSSessions is how many TLS handshakes the stub completed.
func (s *PGStub) TLSSessions() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.tlsSessions
}

// SelfSignedTLS is a server TLS config for 127.0.0.1 and localhost, and its
// certificate as PEM, for a client's sslrootcert.
func SelfSignedTLS() (*tls.Config, []byte, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, nil, err
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		DNSNames:              []string{"localhost"},
		IPAddresses:           []net.IP{net.IPv4(127, 0, 0, 1)},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(24 * time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		return nil, nil, err
	}
	cfg := &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}}
	return cfg, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), nil
}
