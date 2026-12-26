package tui

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/radix29/pgms/internal/config"
	"github.com/radix29/pgms/internal/db"
)

const entraUnsupportedMessage = "manual server Connect only for Entra; use server-root Disconnect/Connect; saved profiles, connection strings and external tools are unavailable"
const entraRecoveryMessage = "Sign-in required; disconnect and connect again from the server root, then open a new query tab. Copy SQL manually from old tabs if needed."

type entraConnectAttempt struct {
	cancel context.CancelFunc
	done   chan struct{}
}

func openEntraWorkspace(ctx context.Context, cfg *db.EntraConfig, prompt func(db.DeviceCodePrompt), phase func(string)) (*db.ServerConn, error) {
	token, err := db.AcquireEntra(ctx, cfg, prompt)
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	phase("Connecting...")
	return db.ConnectEntra(ctx, cfg, token, db.RoleExplorer)
}

func (a *App) connectEntra(parent context.Context, opts config.Connection, cfg *db.EntraConfig,
	done func(error) bool, phase func(string)) func() {
	if a.entraAttempt != nil || a.entraWorkspace != nil && a.entraWorkspace.EntraActive() {
		err := errors.New("disconnect the existing Entra workspace or cancel its sign-in before connecting again")
		if done == nil || done(err) {
			a.reportConnectError(connectTarget(opts), err, true)
		}
		return nil
	}
	ctx, cancel := context.WithCancel(parent)
	attempt := &entraConnectAttempt{cancel: cancel, done: make(chan struct{})}
	a.entraAttempt = attempt
	release := func() {
		if a.entraAttempt == attempt {
			a.entraAttempt = nil
			close(attempt.done)
		}
		if d, ok := builtDialog[*DeviceCodeDialog](a); ok {
			d.signInEnded(attempt)
		}
		cancel()
	}
	finish := func(sc *db.ServerConn, err error) {
		if a.entraAttempt != attempt {
			if sc != nil {
				a.safego("closing an abandoned Entra connection", sc.Close)
			}
			return
		}
		if err == nil {
			err = ctx.Err()
		}
		if err == nil && (sc == nil || !sc.EntraActive()) {
			err = errors.New("the Entra workspace is no longer active; try Connect again")
		}
		if err == nil {
			a.entraWorkspace = sc
		}
		wanted := true
		if done != nil {
			wanted = done(err)
		}
		release()
		if err != nil || !wanted {
			if a.entraWorkspace == sc {
				a.entraWorkspace = nil
			}
			if sc != nil {
				sc.InvalidateEntra()
				a.safego("closing an unsuccessful Entra connection", sc.Close)
			}
			if err != nil && wanted {
				a.reportConnectError(connectTarget(opts), err, true)
			}
			return
		}
		a.connections = append(a.connections, sc)
		a.explorer.ExpandNode(a.addServerRoot(sc))
		a.setStatus("Connected to " + sc.Label())
		a.connectStartupPanel(sc)
	}
	a.setStatus("Signing in to Microsoft Entra...")
	connecting := make(chan struct{})
	var phaseOnce sync.Once
	reportPhase := func(label string) {
		if label == "Connecting..." {
			phaseOnce.Do(func() { close(connecting) })
		}
		a.postAndWake(func() {
			if a.entraAttempt == attempt && ctx.Err() == nil {
				if label == "Connecting..." {
					if d, ok := builtDialog[*DeviceCodeDialog](a); ok {
						d.signInEnded(attempt)
					}
				}
				a.setStatus(label)
				if phase != nil {
					phase(label)
				}
			}
		})
	}
	prompt := func(m db.DeviceCodePrompt) {
		if opts.AuthMethod != config.AuthEntraDeviceCode {
			return
		}
		a.postAndWake(func() {
			if a.entraAttempt != attempt || ctx.Err() != nil {
				return
			}
			select {
			case <-connecting:
				return
			default:
			}
			a.deviceCodeDialog().showCode(m, func() {
				if a.entraAttempt != attempt {
					return
				}
				release()
				if done != nil {
					done(context.Canceled)
				}
				a.setStatus("Microsoft Entra sign-in cancelled")
			}, attempt)
		})
	}
	// Local deadlines release the slot even if a provider has not unwound yet.
	a.safego("waiting for Entra sign-in", func() {
		timer := time.NewTimer(5 * time.Minute)
		defer timer.Stop()
		message := "Microsoft Entra sign-in timed out; try Connect again"
		nextPhase := connecting
		for {
			select {
			case <-attempt.done:
				return
			case <-ctx.Done():
				a.postAndWake(func() { finish(nil, ctx.Err()) })
				return
			case <-nextPhase:
				nextPhase = nil
				timer.Reset(cfg.ConnectTimeout())
				message = "Database connection timed out; try Connect again"
			case <-timer.C:
				a.postAndWake(func() { finish(nil, errors.New(message)) })
				return
			}
		}
	})
	dial := a.entraDial
	if dial == nil {
		dial = openEntraWorkspace
	}
	a.safegoRepair("connecting with Microsoft Entra",
		func() { finish(nil, errors.New("the Microsoft Entra connection failed; try Connect again")) },
		func() {
			sc, err := dial(ctx, cfg, prompt, reportPhase)
			a.postAndWake(func() { finish(sc, err) })
		})
	return release
}

// Connection management: gossms's app_connections.go at 765e0891e2a3, the
// Object Explorer connections only (query panels and the Activity Monitor
// bring their own dials with P9 and P11).

// connectServer dials opts in the background and passes the outcome to done
// on the UI goroutine before acting on it. done may be nil; it reports
// whether the caller still wants the attempt. dial, when set, is the dial
// (an SSH submit's); nil is db.Connect.
//
// Cancelling ctx aborts the dial (the Connect dialog's Cancel does, then
// answers false). A cancelled attempt that connected anyway is closed rather
// than added to Object Explorer.
func (a *App) connectServer(ctx context.Context, opts config.Connection, dial func(context.Context) (*db.ServerConn, error), done func(err error) bool) {
	target := connectTarget(opts)
	a.setStatus(fmt.Sprintf("Connecting to %s...", target))
	if dial == nil {
		dial = func(ctx context.Context) (*db.ServerConn, error) { return db.Connect(ctx, opts, db.RoleExplorer) }
	}

	a.safego("connecting to the server", func() {
		sc, err := dial(ctx)
		a.postAndWake(func() {
			wanted := true
			if done != nil {
				wanted = done(err)
			}
			switch {
			case err != nil && !wanted && errors.Is(err, context.Canceled):
				a.setStatus(fmt.Sprintf("Cancelled connecting to %s", target))
			case err != nil:
				a.reportConnectError(target, err, wanted)
			case !wanted:
				// Nothing else references sc: close it so a cancelled attempt
				// does not leak a session.
				sc.Close()
				a.setStatus(fmt.Sprintf("Cancelled connecting to %s", target))
			default:
				a.connections = append(a.connections, sc)
				// Expanded immediately, as SSMS opens a new connection.
				a.explorer.ExpandNode(a.addServerRoot(sc))
				a.setStatus("Connected to " + sc.Label())
				a.rememberConnection(opts)
				a.connectStartupPanel(sc)
			}
		})
	})
}

// addServerRoot adds sc's root to Object Explorer, showing the explorer first
// if its [x] hid it: otherwise a connect lands in a tree nobody can see.
func (a *App) addServerRoot(sc *db.ServerConn) *explorerNode {
	a.showExplorer()
	return a.explorer.AddRoot(sc)
}

// connectTarget names opts in a status message: the host, or the service,
// or libpq's default.
func connectTarget(opts config.Connection) string {
	switch {
	case opts.Host != "":
		return opts.Host
	case opts.Service != "":
		return "service " + opts.Service
	}
	return "the default server"
}

// reportConnectError puts a failed dial on the status bar and, when the
// attempt is still wanted, in an alert: an SSH error's own dialog.
func (a *App) reportConnectError(target string, err error, wanted bool) {
	if msg, ok := sshStatusOnly(err); ok && (!sshNeedsInput(err) || a.promptRaised(err)) {
		a.setStatus(msg)
		return
	}
	cause := err.Error()
	a.setStatus(fmt.Sprintf("Connection error [%s]: %s", target, errorLine(cause)))
	if strings.Contains(cause, "\n") {
		// The status bar has one line; the log and status history keep the rest.
		a.logStatus("connect to %s: %s", target, cause)
	}
	if se, ok := errors.AsType[*db.SSHError](err); ok && wanted {
		a.sshErrorDialog().ShowError(target, se)
	} else if wanted {
		a.alertDialog().ShowAlert("Connection Error",
			fmt.Sprintf("Could not connect to %s: %s", target, cause))
	}
}

// rememberConnection saves a connection the Connect dialog just made for its
// History pane (auto-named, most recent first, capped at
// config.MaxSavedConnections).
func (a *App) rememberConnection(opts config.Connection) {
	if opts.AuthMethod != config.AuthPassword {
		return
	}
	if opts.SSH != nil {
		// Saved by the Connect dialog (sshDone): a reconnect only touches it.
		if !a.cfg.TouchSSH(opts.RecordID) {
			return
		}
	} else {
		a.cfg.AddOrUpdate(opts)
	}
	a.saveConfig(func(err error) {
		if err != nil {
			a.logStatus("save config: %v", err)
		}
	})
}

// errorLine is an error's first non-blank line, for the one-row status bar. A
// failed connect that was tried more than once (sslmode=prefer, a host list)
// has only a heading there and each try's reason on a line of its own: its last
// is the answer, as a try the server refuses ends the rest.
func errorLine(msg string) string {
	first, last := "", ""
	for line := range strings.Lines(msg) {
		if line = strings.TrimSpace(line); line != "" {
			first, last = cmp.Or(first, line), line
		}
	}
	if strings.HasSuffix(first, "`:") {
		return last
	}
	return first
}

// disconnectActive runs File > Disconnect on the selected connection.
func (a *App) disconnectActive() {
	sc := a.selectedServerConn()
	if sc == nil {
		a.setStatus("Select a connected server in Object Explorer first")
		return
	}
	a.disconnect(sc)
}

// selectedServerConn is the connection owning the selected Object Explorer
// node, or nil.
func (a *App) selectedServerConn() *db.ServerConn {
	return a.explorer.selectedConn()
}

// activeServerConn is the selected node's connection, else the first open
// one, else nil: what a Tools item with no node of its own acts on.
func (a *App) activeServerConn() *db.ServerConn {
	if sc := a.selectedServerConn(); sc != nil {
		return sc
	}
	if len(a.connections) > 0 {
		return a.connections[0]
	}
	return nil
}

// connOrFirst is activeServerConn that reports a missing connection on the
// status bar: `sc := a.connOrFirst(); if sc == nil { return }`.
func (a *App) connOrFirst() *db.ServerConn {
	sc := a.activeServerConn()
	if sc == nil {
		a.setStatus(notConnectedMessage)
	}
	return sc
}

// connectForActivityMonitor opens the Activity Monitor's own connection
// (RoleActivityMonitor, so pg_stat_activity names it) and starts the
// collector. The panel owns and closes it; its reads every few seconds
// mustn't queue behind Object Explorer's work.
func (a *App) connectForActivityMonitor(am *ActivityMonitor, sc *db.ServerConn) {
	if sc.IsEntra() && !sc.EntraActive() {
		am.act.status = entraRecoveryMessage
		return
	}
	if am.connecting {
		return
	}
	am.connecting = true
	if a.panelHosted(am) {
		am.buildTools()
	}
	opts := sc.Opts
	// Scoped to sc for the duration of the dial only, exactly as
	// connectForQueryPanel is.
	parent := sc.Server.Context()
	a.safego("connecting Activity Monitor", func() {
		newConn, err := db.ConnectChild(parent, sc, opts, db.RoleActivityMonitor)
		a.postAndWake(func() {
			if sc.IsEntra() && !sc.EntraActive() {
				if newConn != nil {
					a.safego("closing an abandoned monitoring connection", newConn.Close)
				}
				return
			}
			am.connecting = false
			if err != nil {
				// The collector will not start, so the header says why.
				am.act.status = "Connection failed: " + errorLine(err.Error())
				if a.panelHosted(am) {
					am.buildTools()
				}
				return
			}
			if !a.panelHosted(am) || sc.IsEntra() && !sc.EntraActive() {
				// Panel closed while connecting; close newConn here.
				a.safego("closing an abandoned monitoring connection", newConn.Close)
				return
			}
			am.startCollector(newConn)
			am.buildTools()
		})
	})
}

// disconnect closes sc and removes it from the connection list and tree.
func (a *App) disconnect(sc *db.ServerConn) {
	if sc.IsEntra() {
		a.detachEntraWorkspace(sc)
		a.safego("closing the Entra workspace", sc.Close)
	} else {
		sc.Close()
	}
	if i := slices.Index(a.connections, sc); i >= 0 {
		a.connections = slices.Delete(a.connections, i, i+1)
	}
	// Before the tree drops the nodes: PurgeConn finds them by connection.
	a.detailBrowser.PurgeConn(sc)
	a.purgeCompletion(sc)
	a.explorer.RemoveRootByConn(sc)
	a.setStatus("Disconnected")
}

func sameEntraWorkspace(root, child *db.ServerConn) bool {
	return child != nil && child.IsEntra() && connectionIdentity(root) == connectionIdentity(child)
}

func (a *App) detachEntraWorkspace(sc *db.ServerConn) {
	sc.InvalidateEntra()
	if sameEntraWorkspace(sc, a.entraWorkspace) {
		a.entraWorkspace = nil
	}
	for i := range a.panels.Count() {
		switch p := a.panels.PanelAt(i).(type) {
		case *QueryPanel:
			if !sameEntraWorkspace(sc, p.conn) && !sameEntraWorkspace(sc, p.connectSource) {
				continue
			}
			if p.conn == nil && p.connectSource != nil {
				// Keep an authentication marker, never a borrowed root connection.
				p.conn = &db.ServerConn{Opts: p.connectSource.Opts}
				p.database = p.connectingDB
			}
			p.connectSource = nil
			p.connectingTo, p.connectingDB = "", ""
			if p.cancel != nil {
				p.cancel()
			}
			p.closeConnection()
			p.executing, p.ending, p.cancel, p.progress = false, "", nil, nil
			p.editor.CloseCompletion()
		case *ActivityMonitor:
			if sameEntraWorkspace(sc, p.conn) {
				p.detachEntra()
			}
		}
	}
	a.purgeCompletion(sc)
	a.forgetEntraFilters(sc)
}

// closeConnections closes every Object Explorer connection, as the event
// loop ends: each pgmo.Server's Close ends its sessions on the server rather
// than leaving them to time out.
func (a *App) closeConnections() {
	if attempt := a.entraAttempt; attempt != nil {
		a.entraAttempt = nil
		close(attempt.done)
		attempt.cancel()
		if d, ok := builtDialog[*DeviceCodeDialog](a); ok {
			d.signInEnded(attempt)
		}
	}
	for _, sc := range a.connections {
		if sc.IsEntra() {
			a.detachEntraWorkspace(sc)
		}
		// The event loop has ended; shutdown can wait for root closure.
		sc.Close()
	}
	a.connections = nil
}

// promptRaised reports whether the Connect dialog raised a prompt for err:
// only then is the waiting text true.
func (a *App) promptRaised(err error) bool {
	d, ok := builtDialog[*ConnectDialog](a)
	return ok && d.sshPrompt != nil && d.sshPrompt.err == err
}
