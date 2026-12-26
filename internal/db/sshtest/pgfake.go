package sshtest

import (
	"bytes"
	"context"
	"net"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"

	"github.com/jackc/pgx/v5/pgproto3"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/radix29/pgmo"
)

// PGFake is a scripted PostgreSQL peer for FakeServer: what an egress test
// needs the server to say on cue (a canary in a notice, an error, a FATAL),
// over the simple and the extended protocol. Every statement Answer leaves
// to it is answered as Reply's zero value says, except pgmo's version read
// and the query sessions' settings reads, which get a plausible row.
type PGFake struct {
	// Database is what current_database() answers.
	Database string

	// Password, when set, is the cleartext password every connection must
	// send; another fails 28P01.
	Password string

	// Startup is what connection n (from 0, in dial order; pgmo's version
	// read takes 0) sends after AuthenticationOk. An ErrorResponse ends the
	// connection there, as a server refusing a session does.
	Startup func(n int) []pgproto3.BackendMessage

	// Answer is statement sql's reply; ok false leaves it to the defaults.
	Answer func(sql string) (r Reply, ok bool)

	// Startups, when set, gets each connection's startup parameters.
	Startups func(map[string]string)

	// Bound, when set, answers an extended-protocol statement before
	// Answer, given its arguments as bound: as text, since every parameter
	// is described of unknown type.
	Bound func(sql string, args [][]byte) (r Reply, ok bool)

	conns atomic.Int32
}

// Column is one column of a Reply's rows.
type Column struct {
	Name string
	OID  uint32
}

// Reply is a statement's answer: Before (notices, say), then its rows, then
// Err or its command tag. A FATAL Err closes the connection after it.
type Reply struct {
	Before  []pgproto3.BackendMessage
	Columns []Column
	Rows    [][]any
	Err     *pgproto3.ErrorResponse
	// AtParse sends Err in answer to the Parse message, as a syntax or name
	// error is, rather than at Execute.
	AtParse bool
	// Tag is the command tag; "" is the statement's first word.
	Tag string
	// Tx is the transaction status after it: 'I', 'T' or 'E'; 0 follows
	// BEGIN, COMMIT and ROLLBACK, and an error inside a block.
	Tx byte
	// Drop closes the connection instead of answering: a lost session.
	Drop bool
	// CopyIn answers a COPY FROM STDIN: the data is read to its end, then
	// Err or the tag is sent.
	CopyIn bool
}

// Canary is the text an egress test plants where the server's words go.
const Canary = "CANARY-7f3a"

// Notice is a NOTICE NoticeResponse whose message is msg.
func Notice(msg string) *pgproto3.NoticeResponse {
	return &pgproto3.NoticeResponse{Severity: "NOTICE", SeverityUnlocalized: "NOTICE", Code: "00000", Message: msg}
}

// Error is an ERROR ErrorResponse; Fatal a FATAL one.
func Error(code, msg string) *pgproto3.ErrorResponse {
	return &pgproto3.ErrorResponse{Severity: "ERROR", SeverityUnlocalized: "ERROR", Code: code, Message: msg}
}

func Fatal(code, msg string) *pgproto3.ErrorResponse {
	return &pgproto3.ErrorResponse{Severity: "FATAL", SeverityUnlocalized: "FATAL", Code: code, Message: msg}
}

// reply is sql's Reply, Answer's or the default.
func (f *PGFake) reply(sql string) Reply {
	if f.Answer != nil {
		if r, ok := f.Answer(sql); ok {
			return r
		}
	}
	text := []Column{{"a", pgtype.TextOID}, {"b", pgtype.TextOID}}
	switch {
	case strings.Contains(sql, "'server_version_num'"):
		return Reply{Columns: []Column{{"v", pgtype.Int4OID}, {"d", pgtype.TextOID}}, Rows: [][]any{{int32(170000), f.Database}}}
	case strings.HasPrefix(sql, "SELECT pg_catalog.current_database(), pg_catalog.current_setting('search_path')"):
		cols := append([]Column{{"d", pgtype.TextOID}}, append(text, Column{"c", pgtype.TextArrayOID}, Column{"t", pgtype.TextArrayOID})...)
		return Reply{Columns: cols, Rows: [][]any{{f.Database, `"$user", public`, "0", []string{"public"}, []string{}}}}
	case strings.HasPrefix(sql, "SELECT pg_catalog.current_setting('search_path')"):
		cols := append(text, Column{"c", pgtype.TextArrayOID}, Column{"t", pgtype.TextArrayOID})
		return Reply{Columns: cols, Rows: [][]any{{`"$user", public`, "0", []string{"public"}, []string{}}}}
	}
	return Reply{}
}

// Serve answers one connection; give it to FakeServer.
func (f *PGFake) Serve(c net.Conn) {
	defer c.Close()
	n := int(f.conns.Add(1)) - 1
	be := pgproto3.NewBackend(c, c)
	for {
		msg, err := be.ReceiveStartupMessage()
		if err != nil {
			return
		}
		if _, ok := msg.(*pgproto3.SSLRequest); ok {
			if _, err := c.Write([]byte{'N'}); err != nil {
				return
			}
			continue
		}
		if sm, ok := msg.(*pgproto3.StartupMessage); ok && f.Startups != nil {
			f.Startups(sm.Parameters)
		}
		break
	}
	if f.Password != "" {
		be.Send(&pgproto3.AuthenticationCleartextPassword{})
		if be.Flush() != nil || be.SetAuthType(pgproto3.AuthTypeCleartextPassword) != nil {
			return
		}
		msg, err := be.Receive()
		if pm, ok := msg.(*pgproto3.PasswordMessage); err != nil || !ok || pm.Password != f.Password {
			be.Send(Fatal("28P01", "password authentication failed"))
			_ = be.Flush()
			return
		}
	}
	be.Send(&pgproto3.AuthenticationOk{})
	if f.Startup != nil {
		for _, m := range f.Startup(n) {
			be.Send(m)
			if _, ok := m.(*pgproto3.ErrorResponse); ok {
				_ = be.Flush()
				return
			}
		}
	}
	for _, p := range [][2]string{{"server_version", "17.0"}, {"client_encoding", "UTF8"}, {"standard_conforming_strings", "on"}} {
		be.Send(&pgproto3.ParameterStatus{Name: p[0], Value: p[1]})
	}
	be.Send(&pgproto3.BackendKeyData{ProcessID: uint32(n + 1), SecretKey: []byte{0, 0, 0, 1}})
	tx := byte('I')
	be.Send(&pgproto3.ReadyForQuery{TxStatus: tx})
	types := pgtype.NewMap()
	statements := map[string]string{}
	var sql string
	var formats []int16
	var args [][]byte
	skip := false
	// finish sends r's outcome; false when the connection is to end.
	finish := func(r Reply) bool {
		if r.Err != nil {
			be.Send(r.Err)
			if r.Err.Severity == "FATAL" {
				_ = be.Flush()
				return false
			}
			if tx == 'T' {
				tx = 'E'
			}
		} else {
			tag := r.Tag
			if tag == "" {
				tag, _, _ = strings.Cut(strings.TrimSpace(sql), " ")
				tag = strings.ToUpper(tag)
			}
			be.Send(&pgproto3.CommandComplete{CommandTag: []byte(tag)})
			switch tag {
			case "BEGIN":
				tx = 'T'
			case "COMMIT", "ROLLBACK":
				tx = 'I'
			}
		}
		if r.Tx != 0 {
			tx = r.Tx
		}
		return true
	}
	rows := func(r Reply, format func(i int) int16) bool {
		for _, row := range r.Rows {
			values := make([][]byte, len(row))
			for i, v := range row {
				// Into an empty buffer: an empty value is not NULL.
				b, err := types.Encode(r.Columns[i].OID, format(i), v, []byte{})
				if err != nil {
					return false
				}
				values[i] = b
			}
			be.Send(&pgproto3.DataRow{Values: values})
		}
		return true
	}
	describe := func(r Reply) {
		if len(r.Columns) == 0 {
			be.Send(&pgproto3.NoData{})
			return
		}
		fields := make([]pgproto3.FieldDescription, len(r.Columns))
		for i, col := range r.Columns {
			fields[i] = pgproto3.FieldDescription{Name: []byte(col.Name), DataTypeOID: col.OID, DataTypeSize: -1, TypeModifier: -1}
		}
		be.Send(&pgproto3.RowDescription{Fields: fields})
	}
	// bound is the bound portal's reply: Bound's, else Answer's.
	bound := func() Reply {
		if f.Bound != nil {
			if r, ok := f.Bound(sql, args); ok {
				return r
			}
		}
		return f.reply(sql)
	}
	for be.Flush() == nil {
		msg, err := be.Receive()
		if err != nil {
			return
		}
		switch m := msg.(type) {
		case *pgproto3.Terminate:
			return
		case *pgproto3.Query:
			sql = strings.TrimSuffix(strings.TrimSpace(m.String), ";")
			r := f.reply(sql)
			if r.Drop {
				return
			}
			for _, b := range r.Before {
				be.Send(b)
			}
			if r.CopyIn && !copyIn(be) {
				return
			}
			if r.Err == nil && len(r.Columns) > 0 {
				describe(r)
				if !rows(r, func(int) int16 { return pgtype.TextFormatCode }) {
					return
				}
			}
			if !finish(r) {
				return
			}
			be.Send(&pgproto3.ReadyForQuery{TxStatus: tx})
		case *pgproto3.Parse:
			if skip {
				continue
			}
			sql = strings.TrimSuffix(strings.TrimSpace(m.Query), ";")
			statements[m.Name] = sql
			if r := f.reply(sql); r.Drop {
				return
			} else if r.Err != nil && r.AtParse {
				for _, b := range r.Before {
					be.Send(b)
				}
				if !finish(r) {
					return
				}
				skip = true
				continue
			}
			be.Send(&pgproto3.ParseComplete{})
		case *pgproto3.Describe:
			if skip {
				continue
			}
			if m.ObjectType == 'S' {
				sql = statements[m.Name]
				be.Send(&pgproto3.ParameterDescription{ParameterOIDs: params(sql)})
				describe(f.reply(sql))
			} else {
				describe(bound())
			}
		case *pgproto3.Bind:
			if skip {
				continue
			}
			sql, formats = statements[m.PreparedStatement], m.ResultFormatCodes
			// Copied: the next Receive reuses the message's buffer.
			args = make([][]byte, len(m.Parameters))
			for i, p := range m.Parameters {
				args[i] = bytes.Clone(p)
			}
			be.Send(&pgproto3.BindComplete{})
		case *pgproto3.Execute:
			if skip {
				continue
			}
			r := bound()
			if r.Drop {
				return
			}
			for _, b := range r.Before {
				be.Send(b)
			}
			if r.Err == nil && !rows(r, func(i int) int16 {
				switch len(formats) {
				case 0:
					return pgtype.TextFormatCode
				case 1:
					return formats[0]
				}
				return formats[i]
			}) {
				return
			}
			if !finish(r) {
				return
			}
			skip = r.Err != nil
		case *pgproto3.Close:
			if !skip {
				be.Send(&pgproto3.CloseComplete{})
			}
		case *pgproto3.Sync:
			skip = false
			be.Send(&pgproto3.ReadyForQuery{TxStatus: tx})
		}
	}
}

// params is an OID per parameter sql numbers, $1 up to its highest: an
// array cast's type, so a client can encode it, else unknown, so a client
// binds its argument as text.
func params(sql string) []uint32 {
	var oids []uint32
	for _, m := range paramRef.FindAllStringSubmatch(sql, -1) {
		i, err := strconv.Atoi(m[1])
		if err != nil {
			continue
		}
		for len(oids) < i {
			oids = append(oids, 0)
		}
		if t, ok := pgtype.NewMap().TypeForName("_" + m[2]); ok && m[3] != "" {
			oids[i-1] = t.OID
		}
	}
	return oids
}

var paramRef = regexp.MustCompile(`\$([0-9]+)(?:::(?:pg_catalog\.)?(\w+)(\[\])?)?`)

// copyIn takes a COPY FROM STDIN's data, to CopyDone or CopyFail; false
// when the connection is to end.
func copyIn(be *pgproto3.Backend) bool {
	be.Send(&pgproto3.CopyInResponse{})
	if be.Flush() != nil {
		return false
	}
	for {
		msg, err := be.Receive()
		if err != nil {
			return false
		}
		switch msg.(type) {
		case *pgproto3.CopyDone, *pgproto3.CopyFail:
			return true
		}
	}
}

// FakeServer connects a pgmo.Server in database whose every connection is
// served by serve. Transported, each is one end of a net.Pipe handed to
// serve through pgmo.WithTransport, as an SSH tunnel's channels are, and
// nothing listens; otherwise a loopback listener's, dialled directly. serve
// must answer pgmo's version read (PGStub.Serve does); opts are the
// Server's too (an SSH connection's error mapper). Close the Server, then
// call stop.
func FakeServer(ctx context.Context, database string, transported bool, serve func(net.Conn), opts ...pgmo.ServerOption) (srv *pgmo.Server, stop func(), err error) {
	co := pgmo.ConnectionOptions{Host: "fake", Port: 5432, Database: database, User: "u", SSLMode: pgmo.SSLModeDisable}
	stop = func() {}
	if transported {
		dial := func(context.Context, string, string) (net.Conn, error) {
			client, server := net.Pipe()
			go serve(server)
			return client, nil
		}
		lookup := func(_ context.Context, host string) ([]string, error) { return []string{host}, nil }
		opts = append(opts, pgmo.WithTransport(dial, lookup))
	} else {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			return nil, nil, err
		}
		go func() {
			for {
				c, err := ln.Accept()
				if err != nil {
					return
				}
				go serve(c)
			}
		}()
		stop = func() { ln.Close() }
		co.Host, co.Port = "127.0.0.1", ln.Addr().(*net.TCPAddr).Port
	}
	srv, err = pgmo.Connect(ctx, co, opts...)
	if err != nil {
		stop()
		return nil, nil, err
	}
	return srv, stop, nil
}
