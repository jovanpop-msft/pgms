package cmd

import (
	"os"
	"strings"
	"testing"

	"github.com/radix29/pgms/internal/config"
	"github.com/radix29/pgms/internal/db"
)

// TestMain points os.UserConfigDir at a temp dir before any test runs: the
// profile commands read config.LoadMetadata directly, never the user's real
// configuration.
func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "pgms-cmd-test")
	if err != nil {
		panic(err)
	}
	for _, env := range []string{"XDG_CONFIG_HOME", "HOME", "AppData"} {
		os.Setenv(env, dir)
	}
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

// The client tools' connection helper refuses an SSH connection itself,
// behind the commands' earlier refusal: its error, never options.
func TestSSHToolConnectionRefuses(t *testing.T) {
	sc := &db.ServerConn{Opts: config.Connection{Host: "db.internal", Port: 5432, User: "u", AuthMethod: config.AuthPassword,
		SSH: &config.SSHSettings{Host: "bastion.example", Port: 22, User: "ops", Auth: config.SSHAuthAgent}}}
	co, err := toolConnection(sc)
	if err == nil || !strings.Contains(err.Error(), db.ErrToolsDirectOnly.Error()) || co.Host != "" {
		t.Errorf("toolConnection: %+v, %v; want the SSH refusal", co, err)
	}
}
