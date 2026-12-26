package db

import (
	"crypto/ed25519"
	"crypto/rand"
	"testing"

	"golang.org/x/crypto/ssh/agent"

	"github.com/radix29/pgms/internal/config"
	"github.com/radix29/pgms/internal/db/sshtest"
)

func TestWindowsAgentRefused(t *testing.T) {
	t.Run("core", func(t *testing.T) {
		_, k, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		ag := &sshtest.Agent{Keys: []agent.AddedKey{{PrivateKey: k}}}
		sock, err := ag.Start()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(ag.Close)
		t.Setenv("SSH_AUTH_SOCK", sock)
		creds, err := resolveSSHCredentials(&config.SSHSettings{Host: "bastion", Port: 22, User: "u", Auth: config.SSHAuthAgent}, nil, nil)
		if creds != nil || reasonOf(err) != ReasonUnsupported {
			t.Fatalf("creds %v, err = %v", creds, err)
		}
		if ag.Dials() != 0 {
			t.Fatalf("agent dialled %d times", ag.Dials())
		}
	})
}
