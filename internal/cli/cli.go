// Package cli is pgms's command-line mode: `pgms <command> …` runs one
// command and exits, and never starts the TUI. cmd/pgms dispatches here for
// any argument other than the version flags and a lone .sql file.
//
// Ported from gossms internal/cli (7fbc13e): Main, the envelope, help, the
// agent guide and schema, and the audit log are gossms's; the commands are
// the ones pgms has so far (tree.go).
//
// The package does no os.* I/O of its own: everything arrives through Env, so
// every test runs in-process.
package cli

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/signal"
	"runtime/debug"
	"slices"
	"strings"
	"time"

	"github.com/radix29/pgms/internal/cli/args"
	"github.com/radix29/pgms/internal/cli/audit"
	"github.com/radix29/pgms/internal/cli/connect"
	"github.com/radix29/pgms/internal/cli/output"
	"github.com/radix29/pgms/internal/cli/spec"
	"github.com/radix29/pgms/internal/config"
	"github.com/radix29/pgms/internal/db"
)

// Env is the process environment Main runs against.
type Env struct {
	Stdin          io.Reader
	Stdout, Stderr io.Writer
	// StdoutIsTerminal makes csv and tsv on stdout spell out control
	// characters (output.Options.Terminal).
	StdoutIsTerminal bool
	Getenv           func(string) string
	// LookupEnv also reports a variable set empty, for an SSH profile's
	// presence refusal (os.LookupEnv when nil).
	LookupEnv func(string) (string, bool)
	// ReadFile reads an @file response file (os.ReadFile). Nil refuses them.
	ReadFile func(string) ([]byte, error)
	// AuditPath is the audit log (audit.DefaultPath). Empty keeps no log:
	// for tests only, since the command line offers no way to turn it off.
	AuditPath string
}

// selector is the profile inv names: profile test's argument, else -p,
// else PGMS_PROFILE for a command taking -p; "" for none.
func selector(inv *spec.Invocation, env Env) string {
	if inv.Command == nil {
		return ""
	}
	if inv.Command.Name() == "profile test" {
		if len(inv.Args) > 0 {
			return inv.Args[0]
		}
		return ""
	}
	if !slices.ContainsFunc(inv.Command.Options, func(o spec.Option) bool { return o.Name == "profile" }) {
		return ""
	}
	if p, ok := inv.Values["profile"].(string); ok && inv.Given["profile"] {
		return p
	}
	p, _ := env.LookupEnv("PGMS_PROFILE")
	return p
}

// heldSSH is the error a parse error held for an SSH profile gives way to:
// the loader's checks that read no seal (connect.CheckSSH), when seen names
// an SSH profile and one fails; nil otherwise, so the parse error stands.
func heldSSH(seen *spec.Invocation, env Env) *output.Error {
	name := selector(seen, env)
	if name == "" {
		return nil
	}
	meta, err := config.LoadMetadata()
	if err != nil {
		return nil
	}
	c, err := meta.ProfileByName(name)
	if err != nil || c.SSH == nil {
		return nil
	}
	e, _ := connect.CheckSSH(seen, c).(*output.Error)
	return e
}

// Main runs the command line args (os.Args[1:]) and returns the process exit
// code: the result goes to stdout in the --output format, and an error also
// gets one line on stderr.
func Main(ctx context.Context, argv []string, env Env) int {
	defer db.CloseServiceStubs()
	return run(ctx, commandTree(), argv, env)
}

// run is Main over any tree, so tests can add commands (a panicking handler).
func run(ctx context.Context, tree *spec.Tree, argv []string, env Env) int {
	// Packages below cmd log.Printf, and log's default output is stderr: that
	// chatter would land between the result and the summary line. The command
	// line never opens the TUI's log file (two processes would share it).
	verbose := hasFlag(argv, "--verbose")
	if verbose {
		log.SetOutput(env.Stderr)
	} else {
		log.SetOutput(io.Discard)
	}

	// Scanned before parsing, so a usage error is rendered as JSON when asked.
	format := scanOutput(argv)
	if env.LookupEnv == nil {
		env.LookupEnv = os.LookupEnv
	}
	inv, err := args.Parse(tree, argv, args.Options{ReadFile: env.ReadFile, Getenv: env.Getenv,
		LookupEnv: env.LookupEnv, PresenceEnv: connect.PresenceEnv, Defer: connect.Deferred})
	if err != nil {
		perr, _ := errors.AsType[*args.Error](err)
		if perr != nil && perr.Kind == args.KindNoCommand && hasFlag(argv, "--help", "-h") {
			return showHelp(env, tree, format, "", nil)
		}
		if perr != nil && perr.Seen != nil {
			if e := heldSSH(perr.Seen, env); e != nil {
				return finish(env, &output.Result{Command: perr.Command.Name(), Errors: []*output.Error{e}},
					output.DefaultOptions(format), nil)
			}
		}
		res := &output.Result{Errors: []*output.Error{output.NewError(output.CodeUsageError, err.Error(), "")}}
		if perr != nil {
			res.Errors[0].Hint = perr.Hint
			if perr.Command != nil {
				res.Command = perr.Command.Name()
			}
		}
		return finish(env, res, output.DefaultOptions(format), nil)
	}
	inv.Stdin, inv.Getenv, inv.ReadFile = env.Stdin, env.Getenv, env.ReadFile
	inv.LookupEnv, inv.Stderr = env.LookupEnv, env.Stderr
	if env.AuditPath != "" {
		inv.Audit.Check = func() error { return audit.Check(env.AuditPath) }
	}
	format = output.Format(inv.Values["output"].(string))
	cmd := inv.Command
	o, oerr := renderOptions(inv)
	if oerr != nil {
		o = output.DefaultOptions(format)
	}
	o.Quiet = inv.Values["quiet"].(bool)
	o.Terminal = env.StdoutIsTerminal

	if inv.Values[args.HelpOption].(bool) {
		return showHelp(env, tree, format, cmd.Name(), cmd)
	}
	if cmd == helpCommand(tree) {
		if len(inv.Args) == 0 {
			return showHelp(env, tree, format, cmd.Name(), nil)
		}
		target := tree.Lookup(inv.Args)
		if target == nil {
			return finish(env, &output.Result{Command: cmd.Name(), Errors: []*output.Error{unknownTopic(tree, cmd, inv.Args)}}, o, nil)
		}
		return showHelp(env, tree, format, cmd.Name(), target)
	}
	if cmd == guideCommand(tree) {
		return showGuide(ctx, env, tree, format, o, inv)
	}
	if cmd == schemaCommand(tree) {
		return showSchema(env, tree, format, o, inv)
	}
	if cmd.Run == nil {
		e := output.NewError(output.CodeGeneralError, cmd.Name()+": not implemented", "")
		if subs := tree.Children(cmd.Path); len(subs) > 0 {
			e = output.NewError(output.CodeUsageError, cmd.Name()+": a command is required",
				fmt.Sprintf("Commands: %s. Run `pgms help %s` for usage.", commandNames(subs), cmd.Name()))
		}
		return finish(env, &output.Result{Command: cmd.Name(), Errors: []*output.Error{e}}, o, nil)
	}
	if oerr != nil {
		return finish(env, &output.Result{Command: cmd.Name(), Errors: []*output.Error{oerr.(*output.Error)}}, o, nil)
	}
	// The Sink exists before the handler runs: an --out-file that cannot be
	// written fails before anything connects.
	sink, err := output.NewSink(env.Stdout, o)
	if err != nil {
		return finish(env, &output.Result{Command: cmd.Name(), Errors: []*output.Error{err.(*output.Error)}}, o, nil)
	}
	inv.Sink = sink

	// Ctrl+C (os.Interrupt is Ctrl+C on Windows too) cancels the context; the
	// first one only, so a second still kills a handler that ignores it.
	ctx, stop := signal.NotifyContext(ctx, os.Interrupt)
	defer stop()
	context.AfterFunc(ctx, stop)

	start := time.Now()
	res, err := call(ctx, inv, verbose, env.Stderr, inv.Command.Run)
	if res == nil {
		res = &output.Result{}
	}
	res.Command = cmd.Name()
	res.Duration = time.Since(start)
	switch {
	case ctx.Err() != nil:
		// Whatever the handler made of it: a cancelled query surfaces as a
		// driver or SQL error, and the exit code must still say "cancelled".
		res.Errors = []*output.Error{output.NewError(output.CodeCancelled, "cancelled by interrupt", "")}
	case err != nil:
		e, ok := errors.AsType[*output.Error](err)
		if !ok {
			e = output.NewError(output.CodeGeneralError, err.Error(), "")
		}
		res.Errors = append(res.Errors, e)
	}
	exit := settle(res, sink)
	if env.AuditPath != "" {
		logCall(env.AuditPath, tree, inv, res, exit, start)
	}
	return render(env, res, o, exit)
}

// logCall appends the call's line to the audit log at path when it is one
// the log keeps (audit.Logged). A failed append is a warning on the result:
// the call has already happened, and a change was only made after
// audit.Check found the log writable.
func logCall(path string, tree *spec.Tree, inv *spec.Invocation, res *output.Result, exit int, start time.Time) {
	class := inv.Audit.Class
	if class == "" && res.Status == output.StatusBlocked {
		// A refusal made without gating — query classify --allow — names
		// the class it detected.
		for _, f := range res.Fields {
			if f.Key == "detectedClass" {
				class = spec.Class(f.Value)
			}
		}
	}
	if class == "" {
		class = inv.Command.Class
	}
	if !audit.Logged(class, res.Status == output.StatusBlocked) {
		return
	}
	a := inv.Audit
	profile, _ := inv.Values["profile"].(string)
	dry, _ := inv.Values["dry-run"].(bool)
	r := audit.Record{
		TS:        audit.Timestamp(start),
		Profile:   cmp.Or(a.Profile, profile),
		Server:    cmp.Or(res.Server, a.Server),
		Database:  cmp.Or(res.Database, a.Database),
		Login:     a.Login,
		Command:   inv.Command.Name(),
		Class:     string(class),
		DryRun:    dry,
		Args:      audit.Args(tree, inv),
		SQLSha256: a.SQLSha256,
		Outcome:   string(res.Status),
		Exit:      exit,
	}
	if err := audit.Append(path, r); err != nil {
		res.Warnings = append(res.Warnings, "The audit log could not be written: "+err.Error())
	}
}

// call runs handler on inv, recovering a panic into GENERAL_ERROR. The stack
// goes to stderr only under --verbose: it is for a bug report, not for the
// agent reading stdout.
func call(ctx context.Context, inv *spec.Invocation, verbose bool, stderr io.Writer,
	handler func(context.Context, *spec.Invocation) (*output.Result, error)) (res *output.Result, err error) {
	defer func() {
		if r := recover(); r != nil {
			hint := "Re-run with --verbose for the stack trace."
			if verbose {
				fmt.Fprintf(stderr, "panic: %v\n%s", r, debug.Stack())
				hint = ""
			}
			res, err = nil, output.NewError(output.CodeGeneralError, fmt.Sprintf("internal error: %v", r), hint)
		}
	}()
	return handler(ctx, inv)
}

// finish completes the Sink (made from o when the command had none) with the
// sets the handler built itself, sets the result's status from its errors and
// renders it to stdout. stderr gets one line for an error — or, for csv and
// tsv, whose stdout is rows only, the whole summary. It returns the exit
// code: the first error's, else 0.
func finish(env Env, res *output.Result, o output.Options, sink *output.Sink) int {
	if sink == nil {
		o.OutFile = ""
		sink, _ = output.NewSink(env.Stdout, o)
	}
	return render(env, res, o, settle(res, sink))
}

// settle is finish up to rendering: the handler's own sets through sink,
// the result's status from its errors, and the exit code.
func settle(res *output.Result, sink *output.Sink) int {
	sink.Add(res.Sets)
	if err := sink.Finish(res, len(res.Errors) > 0); err != nil {
		e, ok := errors.AsType[*output.Error](err)
		if !ok {
			e = output.NewError(output.CodeGeneralError, err.Error(), "")
		}
		res.Errors = append(res.Errors, e)
	}
	exit := 0
	if len(res.Errors) > 0 {
		e := res.Errors[0]
		exit = e.Exit()
		if res.Status == "" || res.Status == output.StatusOK {
			res.Status = output.StatusError
			switch e.Code {
			case output.CodeCancelled:
				res.Status = output.StatusCancelled
			case output.CodeBlocked:
				res.Status = output.StatusBlocked
			}
		}
	} else if res.Status == "" {
		res.Status = output.StatusOK
	}
	return exit
}

// render is finish's last step: res on stdout, and stderr's line or
// summary. It returns exit, or 1 when stdout cannot be written.
func render(env Env, res *output.Result, o output.Options, exit int) int {
	if err := output.Render(env.Stdout, res, o); err != nil {
		fmt.Fprintf(env.Stderr, "pgms: %s: writing output: %v\n", output.CodeGeneralError, err)
		return max(exit, 1)
	}
	switch {
	case o.Format.RowsOnly():
		output.RenderSummary(env.Stderr, res, o)
	case len(res.Errors) > 0:
		fmt.Fprintf(env.Stderr, "pgms: %s: %s\n", res.Errors[0].Code, res.Errors[0].Message)
	}
	return exit
}

// hasFlag reports whether any of names appears as a token before "--". It is
// for decisions made before (or without) a successful parse.
func hasFlag(argv []string, names ...string) bool {
	for _, tok := range argv {
		if tok == "--" {
			return false
		}
		if slices.Contains(names, tok) {
			return true
		}
	}
	return false
}

// scanOutput is the -o/--output value the raw command line asks for, when it
// names an implemented format; text otherwise. It lets a parse error come out
// in the format the caller will parse.
func scanOutput(argv []string) output.Format {
	format := output.FormatText
	for i, tok := range argv {
		if tok == "--" {
			break
		}
		var v string
		switch tok {
		case "-o", "--output":
			if i+1 < len(argv) {
				v = argv[i+1]
			}
		default:
			for _, p := range []string{"-o=", "--output="} {
				if after, ok := strings.CutPrefix(tok, p); ok {
					v = after
				}
			}
		}
		if slices.Contains(output.Formats, v) {
			format = output.Format(v)
		}
	}
	return format
}
