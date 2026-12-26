package config

// SecretKind is what a SecretHolder holds.
type SecretKind string

const (
	SecretSSHPassword   SecretKind = "ssh-password"
	SecretSSHPassphrase SecretKind = "ssh-passphrase"
	SecretDBPassword    SecretKind = "db-password"
	SecretSSLPassword   SecretKind = "ssl-password"
)

// SecretHolder is a password or passphrase in memory, never printed: String
// and GoString show "[redacted]". The value sits behind a func, so not even
// fmt's reflection, which calls no method of an unexported field, prints
// it. Drop zeroes it once used.
type SecretHolder struct {
	kind     SecretKind
	value    func() *[]byte
	remember bool
}

// NewSecret holds value (not copied); remember is the dialog's Remember box.
func NewSecret(kind SecretKind, value []byte, remember bool) *SecretHolder {
	return &SecretHolder{kind, func() *[]byte { return &value }, remember}
}

func (h *SecretHolder) Value() []byte    { return *h.value() }
func (h *SecretHolder) Kind() SecretKind { return h.kind }
func (h *SecretHolder) Remember() bool   { return h.remember }

// Drop zeroes the value and forgets it.
func (h *SecretHolder) Drop() {
	v := h.value()
	clear(*v)
	*v = nil
}

func (SecretHolder) String() string   { return "[redacted]" }
func (SecretHolder) GoString() string { return "[redacted]" }
