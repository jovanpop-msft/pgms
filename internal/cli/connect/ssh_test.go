package connect

import (
	"testing"

	"github.com/radix29/pgms/internal/cli/output"
	"github.com/radix29/pgms/internal/config"
	"github.com/radix29/pgms/internal/db"
)

// A provisional SSHError reaches the envelope only through a missed
// settlement: it is classified with no reason and no attempt id.
func TestProvisionalSSHErrorNeverReported(t *testing.T) {
	t.Run("cli", func(t *testing.T) {
		for _, reason := range []string{db.ReasonUnreachable, db.ReasonAuthFailed, db.ReasonTimeout} {
			e := Classify(&db.SSHError{Reason: reason, AttemptID: "a7"}, false, nil)
			if e.Reason != "" || e.AttemptID != "" {
				t.Errorf("%s: reason %q, attemptId %q", reason, e.Reason, e.AttemptID)
			}
		}
	})
}

// The SSH reasons with an exit code of their own keep it.
func TestSSHReasonCodes(t *testing.T) {
	for reason, code := range map[string]output.Code{db.ReasonRouteNotAuthorized: output.CodeAuthFailed, db.ReasonUnsupported: output.CodeUsageError} {
		if e := Classify(&db.SSHError{Reason: reason}, false, nil); e.Code != code {
			t.Errorf("%s: %s, want %s", reason, e.Code, code)
		}
	}
}

// Step 5 reads the presence record alone, never the environment again.
func TestCheckSSHReadsPresenceRecord(t *testing.T) {
	i := inv(nil, "")
	i.Present = map[string]bool{"PGMS_SSLMODE": true}
	i.LookupEnv = func(string) (string, bool) { return "require", true }
	c := config.Connection{SSH: &config.SSHSettings{Auth: config.SSHAuthPassword}}
	if err := CheckSSH(i, c); err != nil {
		t.Error(err)
	}
}
