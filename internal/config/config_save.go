package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"

	"github.com/radix29/gokit/fileutil"
	"github.com/radix29/gokit/secret"
)

// Save writes the config. Passwords are AES-256-GCM encrypted and base64-encoded
// (see secret.go) on disk only; c keeps plaintext.
//
// It re-reads the file and applies this process's own changes (connections
// added or removed, settings changed since Load) rather than writing c whole,
// since another instance may have saved meanwhile. Afterwards c.Connections is
// the merged list; c's settings are not replaced by the file's.
//
// An entry whose password could not be opened keeps its ciphertext
// (Connection.sealed). An unusable key file does not stop the save: stored
// ciphertexts are written back as they are, and only a password that needs the
// key to seal is left out, named in the returned error.
//
// Save is BeginSave, Run and EndSave on one goroutine; the UI calls them
// separately to keep the lock wait, key read and fsync off its goroutine.
func (c *Config) Save() error {
	j := c.BeginSave()
	err := j.Run()
	c.EndSave(j)
	return err
}

// SaveJob is one Save split so its file work runs off the Config's goroutine:
// BeginSave snapshots what to write, Run re-reads, merges and writes without
// touching the Config, EndSave adopts the result. Only one job per Config may be
// in flight: EndSave drops the job's ops by position.
type SaveJob struct {
	path       string
	unreadable error
	readOnly   bool
	// settings is the Config's settings when the job began (a deep copy, see
	// settingsSnapshot), and base the baseline they are compared with.
	settings, base *Config
	ops            []connOp

	// merged is the connection list written, set once Run has written the
	// file; adopted is set by EndSave.
	merged           []Connection
	written, adopted bool

	// sshOps are the SSH ops to replay on ssh_connections.json (none is
	// queued while the file could not be loaded); sshMerged is the record
	// list written there, once sshWritten, adopted by EndSave.
	sshOps                 []sshOp
	sshMerged              []sshRecord
	sshWritten, sshAdopted bool
}

// BeginSave snapshots c for a SaveJob. Call it on the goroutine that owns c.
func (c *Config) BeginSave() *SaveJob {
	c.saving = &SaveJob{
		path:       configPath(),
		unreadable: c.unreadable,
		readOnly:   c.readOnly,
		settings:   c.settingsSnapshot(),
		base:       c.base,
		ops:        slices.Clone(c.ops),
		sshOps:     slices.Clone(c.sshOps),
	}
	return c.saving
}

// Run writes the job's changes to the file, as Save describes. It reads
// nothing from the Config it came from, so it may run on any goroutine.
func (j *SaveJob) Run() error {
	if j.readOnly {
		return fmt.Errorf("config: not saving %s — loaded read-only", j.path)
	}
	if j.unreadable != nil {
		// Load never saw this file's contents; writing c would replace them
		// with emptiness.
		return fmt.Errorf("config: not saving over %s — it could not be read at startup: %w", j.path, j.unreadable)
	}
	dir := filepath.Dir(j.path)
	// 0700, as secret.LoadOrCreateKey creates it: MkdirAll doesn't chmod an existing
	// directory, so whichever runs first decides.
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}

	// Each file under its own lock; only an alias commit takes both
	// (runSSH, mergeAndWrite).
	sshErr := j.runSSH(dir)
	if len(j.sshOps) > 0 && len(j.ops) == 0 && j.base != nil && reflect.DeepEqual(j.settings, j.base) {
		return sshErr // nothing for config.json
	}

	// Beside an SSH file the key is only read (Load).
	var key []byte
	var keyErr error
	if sshFileExists(dir) {
		key, keyErr = secret.ReadKey(filepath.Join(dir, keyFileName))
	} else {
		key, keyErr = loadOrCreateKey(dir)
	}

	// Locked from the re-read to the write: the merge is only sound if no
	// other instance writes in between.
	return errors.Join(sshErr, fileutil.WithLock(j.path, func() error { return j.mergeAndWrite(key, keyErr) }))
}

// EndSave adopts a finished job on c's goroutine: the merged connection list
// (ops made since BeginSave replayed onto it, still pending) and the written
// settings as the new baseline. A job that wrote nothing changes nothing, so its
// ops stay pending; ending a job twice is a no-op. Each file is adopted on its
// own: its write alone retires its ops.
func (c *Config) EndSave(j *SaveJob) {
	if c.saving == j {
		c.saving = nil
	}
	if j.sshWritten && !j.sshAdopted {
		j.sshAdopted = true
		done := min(len(j.sshOps), len(c.sshOps))
		for i := range done {
			c.sshOps[i].drop() // written: the re-entered secrets are sealed
		}
		later := slices.Clone(c.sshOps[done:])
		c.sshRecs = j.sshMerged
		for _, op := range later {
			c.sshRecs, _ = op.apply(c.sshRecs, nil, func(string, string) bool { return false })
		}
		c.sshOps = later
		c.relist(c.direct())
	}
	if !j.written || j.adopted {
		return
	}
	j.adopted = true
	later := slices.Clone(c.ops[min(len(j.ops), len(c.ops)):])
	conns := j.merged
	for _, op := range later {
		conns = op.applyTo(conns)
	}
	c.relist(conns)
	c.ops = later
	c.base = j.settings
}

// applyTo replays op on a connection list.
func (op connOp) applyTo(list []Connection) []Connection {
	if op.add != nil {
		return addOrUpdate(list, *op.add)
	}
	if op.profile != nil {
		return op.profile.applyTo(list)
	}
	list, _ = removeConnection(list, op.remove)
	return list
}

// mergeAndWrite is Run's re-read, merge and write, run under the file lock.
// key is nil when keyErr says why there is none.
func (j *SaveJob) mergeAndWrite(key []byte, keyErr error) error {
	path := j.path
	var merged *Config
	switch data, err := fileutil.ReadFile(path); {
	case errors.Is(err, fs.ErrNotExist):
		merged = defaultConfig()
	case err != nil:
		// As at Load: what's there is unknown, so writing would destroy it.
		return fmt.Errorf("config: not saving over %s — it could not be re-read: %w", path, err)
	default:
		if merged, err = parseConfig(path, data); err != nil {
			return fmt.Errorf("config: not saving over %s — %w", path, err)
		}
		if key != nil {
			merged.openPasswords(key, path)
		} else {
			merged.keepSealed()
		}
	}
	mergeSettings(j.settings, j.base, merged)
	ops := j.ops
	var taken []error
	if slices.ContainsFunc(ops, func(op connOp) bool { return op.profile != nil && op.profile.name != "" }) && sshFileExists(filepath.Dir(path)) {
		// An alias commit: checked against the SSH file's names under its
		// lock too, taken inside config.json's (the one lock order). An SSH
		// file that cannot be read refuses only the aliases.
		f, names, unread, err := lockSSHNames(filepath.Dir(path))
		if err != nil {
			return err
		}
		if f != nil {
			defer f.Close()
		}
		ops = slices.DeleteFunc(slices.Clone(ops), func(op connOp) bool {
			switch {
			case op.profile == nil || op.profile.name == "":
				return false
			case unread != nil:
				taken = append(taken, fmt.Errorf("config: profile name %q not saved: %w", op.profile.name, unread))
			case names[strings.ToLower(op.profile.name)]:
				taken = append(taken, &AliasTakenError{Alias: op.profile.name})
			default:
				return false
			}
			return true
		})
	}
	for _, op := range ops {
		if op.add != nil && key == nil && op.add.Password != "" && op.add.sealed == "" {
			// The new password can't be sealed, so the entry it replaces
			// keeps its old ciphertext rather than losing it.
			add := *op.add
			if i := slices.IndexFunc(merged.Connections, func(e Connection) bool {
				return e.Name == add.Name || e.GeneratedName() == add.Name
			}); i >= 0 {
				add.sealed = merged.Connections[i].sealed
			}
			op = connOp{add: &add}
		}
		merged.Connections = op.applyTo(merged.Connections)
	}

	onDisk := *merged
	onDisk.Connections = make([]Connection, len(merged.Connections))
	var unsealed []string
	for i, conn := range merged.Connections {
		if key == nil && conn.Password != "" {
			unsealed = append(unsealed, conn.Name)
			conn.Password = ""
		}
		if conn.Password == "" && conn.sealed != "" {
			// Couldn't open this one; write the original bytes back.
			conn.Password = conn.sealed
			onDisk.Connections[i] = conn
			continue
		}
		enc, err := encryptPassword(key, conn)
		if err != nil {
			return err
		}
		conn.Password = enc
		onDisk.Connections[i] = conn
	}

	data, err := json.MarshalIndent(&onDisk, "", "  ")
	if err != nil {
		return err
	}
	if err := fileutil.WriteAtomic(path, data, 0o600); err != nil {
		return err
	}
	j.merged = merged.Connections
	j.written = true
	if len(unsealed) > 0 {
		taken = append(taken, fmt.Errorf("config: saved, but not the password for %s: %w", strings.Join(unsealed, ", "), keyErr))
	}
	return errors.Join(taken...)
}
