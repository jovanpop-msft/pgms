package dump

import (
	"runtime"
	"strings"

	"github.com/radix29/gokit/slicex"
)

// quote.go quotes a command line for the user to read and paste
// (Client.commandLine); a run passes its arguments directly, through no shell.

// shellLine is words as one command line of this platform's shell: a POSIX
// one's, or on Windows cmd's.
func shellLine(words []string) string {
	quote := posixQuote
	if runtime.GOOS == "windows" {
		quote = cmdQuote
	}
	out := slicex.Map(words, quote)
	return strings.Join(out, " ")
}

// posixQuote quotes s for a POSIX shell when it needs it.
func posixQuote(s string) string {
	if s != "" && !strings.ContainsAny(s, " \t\n'\"\\$`*?[]{}()<>|&;#~!") {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// cmdMeta are the characters cmd reads as its own outside double quotes, all
// escaped by a caret; inside them only % still is one.
const cmdMeta = `()%!^"<>&|`

// cmdQuote quotes s for a cmd prompt when it needs it, in two layers. The
// program splits its own command line (CommandLineToArgvW's rules): an
// argument with a space goes in double quotes, a quote inside it is \", and
// the backslashes before a quote are doubled, the others not. cmd reads the
// line first, and knows no \": a quote inside an argument would end its own
// quoting, and % is a variable's even within quotes. Such an argument has
// every cmdMeta escaped, its quotes included, so that cmd quotes nothing.
//
// PowerShell takes the plain and the double-quoted arguments as well, after
// "& " when the program's path is quoted.
func cmdQuote(s string) string {
	if s != "" && !strings.ContainsAny(s, " \t\n'`,;"+cmdMeta) {
		return s
	}
	var b strings.Builder
	b.WriteByte('"')
	slashes := 0
	for _, r := range s {
		switch r {
		case '\\':
			slashes++
		case '"':
			b.WriteString(strings.Repeat(`\`, slashes+1))
			slashes = 0
		default:
			slashes = 0
		}
		b.WriteRune(r)
	}
	b.WriteString(strings.Repeat(`\`, slashes))
	b.WriteByte('"')
	if !strings.ContainsAny(s, `"%`) {
		return b.String()
	}
	var out strings.Builder
	for _, r := range b.String() {
		if strings.ContainsRune(cmdMeta, r) {
			out.WriteByte('^')
		}
		out.WriteRune(r)
	}
	return out.String()
}
