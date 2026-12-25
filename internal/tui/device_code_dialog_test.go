package tui

import (
	"context"
	"errors"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/gdamore/tcell/v3"
	"github.com/radix29/pgms/internal/config"
	"github.com/radix29/pgms/internal/db"
	"github.com/radix29/tuikit/core"
)

var testDeviceCode = db.DeviceCodePrompt{URL: "https://microsoft.com/devicelogin", Code: "FIXTURE-CODE"}

func TestDeviceCodeDialogCopyAndAttemptIsolation(t *testing.T) {
	a := newFrameApp(100, 30)
	d := a.deviceCodeDialog()
	first, next := &entraConnectAttempt{}, &entraConnectAttempt{}
	cancelled := false
	d.showCode(testDeviceCode, func() { cancelled = true }, first)
	canvas := core.NewBuffer(100, 30)
	d.Draw(canvas)
	rows := strings.Join(canvas.Rows(), "\n")
	if !strings.Contains(rows, testDeviceCode.Code) || !strings.Contains(rows, testDeviceCode.URL) {
		t.Fatal("provider URL/code was not rendered")
	}
	previous := clipboardWriter
	defer func() { clipboardWriter = previous }()
	copies := make(chan string, 1)
	clipboardWriter = func(s string) bool { copies <- s; return true }
	d.HandleKey(key(tcell.KeyEnter))
	var copied string
	select {
	case copied = <-copies:
	case <-time.After(uiTimeout):
		t.Fatal("Copy Code did not reach the clipboard")
	}
	if copied != testDeviceCode.Code || cancelled || !d.Visible() || strings.Contains(a.statusText, copied) {
		t.Fatal("Copy Code failed, ended sign-in, or logged the code")
	}
	later := testDeviceCode
	later.Code = "NEW-FIXTURE"
	d.showCode(later, nil, next)
	d.signInEnded(first)
	if !d.Visible() || d.prompt.Code != later.Code {
		t.Fatal("an old attempt closed a later prompt")
	}
	d.signInEnded(next)
	if d.Visible() || d.prompt.Code != "" || d.prompt.URL != "" || d.cancel != nil {
		t.Fatal("completed prompt retained its code or callback")
	}
}

func TestDeviceCodeDialogCancelAndEscape(t *testing.T) {
	for _, escape := range []bool{false, true} {
		a := newFrameApp(100, 30)
		d := a.deviceCodeDialog()
		cancelled := 0
		d.showCode(testDeviceCode, func() { cancelled++ }, &entraConnectAttempt{})
		if escape {
			d.HandleKey(key(tcell.KeyEscape))
		} else {
			d.HandleKey(key(tcell.KeyTab))
			d.HandleKey(key(tcell.KeyEnter))
		}
		if cancelled != 1 || d.Visible() || d.prompt.Code != "" {
			t.Fatal("Cancel/Escape did not end its sign-in and clear the prompt")
		}
	}
}

func TestDeviceCodePromptReturnsForPollingAndOldCallbacksCannotAffectRetry(t *testing.T) {
	a, connect := entraConnectDialog(t)
	connect.setAuthentication(config.AuthEntraDeviceCode)
	type providerHooks struct {
		prompt func(db.DeviceCodePrompt)
		phase  func(string)
	}
	hooks := make(chan providerHooks, 2)
	finished := make(chan struct{}, 2)
	a.entraDial = func(ctx context.Context, _ *db.EntraConfig, prompt func(db.DeviceCodePrompt), phase func(string)) (*db.ServerConn, error) {
		defer func() { finished <- struct{}{} }()
		prompt(testDeviceCode)
		hooks <- providerHooks{prompt, phase}
		<-ctx.Done()
		return nil, ctx.Err()
	}
	receive := func() providerHooks {
		t.Helper()
		select {
		case h := <-hooks:
			return h
		case <-time.After(uiTimeout):
			t.Fatal("prompt blocked polling before the UI processed it")
			return providerHooks{}
		}
	}
	opts, _ := connect.currentOptions()
	connect.startConnect(opts)
	first := receive()
	if d, ok := builtDialog[*DeviceCodeDialog](a); ok && d.Visible() {
		t.Fatal("background prompt manipulated the UI directly")
	}
	a.drainPending()
	d := a.deviceCodeDialog()
	if !d.Visible() || !connect.connecting {
		t.Fatal("provider prompt did not reach the active sign-in")
	}
	d.HandleKey(key(tcell.KeyEscape))
	if a.entraAttempt != nil || connect.connecting || !connect.Visible() || a.alertDialog().Visible() {
		t.Fatal("Device Code cancellation did not immediately restore Connect without an error alert")
	}
	connect.startConnect(opts)
	second := receive()
	current := a.entraAttempt
	a.drainPending()
	first.prompt(db.DeviceCodePrompt{URL: testDeviceCode.URL, Code: "STALE"})
	first.phase("Connecting...")
	a.drainPending()
	if a.entraAttempt != current || !d.Visible() || d.prompt.Code != testDeviceCode.Code {
		t.Fatal("an old callback displayed, closed or replaced the new prompt")
	}
	second.phase("Connecting...")
	a.drainPending()
	second.prompt(db.DeviceCodePrompt{URL: testDeviceCode.URL, Code: "TOO-LATE"})
	a.drainPending()
	if d.Visible() || d.prompt.Code != "" || !connect.connecting || connect.connectLabel != "Connecting..." {
		t.Fatal("prompt remained or reappeared after the acquisition/dial handoff")
	}
	connect.Hide()
	for range 2 {
		select {
		case <-finished:
		case <-time.After(uiTimeout):
			t.Fatal("cancel did not reach the provider")
		}
	}
	a.drainPending()
	if a.entraAttempt != nil || len(a.connections) != 0 {
		t.Fatal("cancelled provider attached a workspace")
	}
}

func TestDeviceCodeDeadlineAndProviderFailureClearThePrompt(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a, connect := entraConnectDialog(t)
		connect.setAuthentication(config.AuthEntraDeviceCode)
		a.entraDial = func(ctx context.Context, _ *db.EntraConfig, prompt func(db.DeviceCodePrompt), _ func(string)) (*db.ServerConn, error) {
			prompt(testDeviceCode)
			<-ctx.Done()
			return nil, ctx.Err()
		}
		opts, _ := connect.currentOptions()
		connect.startConnect(opts)
		synctest.Wait()
		a.drainPending()
		d := a.deviceCodeDialog()
		if !d.Visible() {
			t.Fatal("Device Code prompt was not shown")
		}
		time.Sleep(5 * time.Minute)
		synctest.Wait()
		a.drainPending()
		if a.entraAttempt != nil || connect.connecting || d.Visible() || d.prompt.Code != "" {
			t.Fatal("five-minute cap did not clear the prompt and free the slot")
		}
		for _, reason := range []string{"provider rejected the code", "provider code expired early"} {
			a.entraDial = func(_ context.Context, _ *db.EntraConfig, prompt func(db.DeviceCodePrompt), _ func(string)) (*db.ServerConn, error) {
				prompt(testDeviceCode)
				return nil, errors.New(reason)
			}
			connect.startConnect(opts)
			synctest.Wait()
			a.drainPending()
			if a.entraAttempt != nil || connect.connecting || d.Visible() || d.prompt.Code != "" || !strings.Contains(a.statusText, reason) {
				t.Fatal("provider rejection/expiry did not release a retryable sign-in")
			}
		}
		connect.Hide()
		synctest.Wait()
		a.drainPending()
	})
}

// Ctrl+C and a right-click's Copy take the code wherever the focus is, as
// gossms's do; the dialog's text cannot be cut or pasted over, and no message
// repeats the code.
func TestDeviceCodeDialogIsACopyOnlyClipboardHost(t *testing.T) {
	a := newFrameApp(100, 30)
	d := a.deviceCodeDialog()
	d.showCode(testDeviceCode, nil, &entraConnectAttempt{})
	a.modals.Sync()
	copies := make(chan string, 1)
	previous := clipboardWriter
	defer func() { clipboardWriter = previous }()
	clipboardWriter = func(s string) bool { copies <- s; return true }

	target := a.activeClipboardTarget()
	if got := target.Cut(); got != "" {
		t.Errorf("Cut took %q", got)
	}
	target.Paste("other")
	a.copySelection()
	select {
	case got := <-copies:
		if got != testDeviceCode.Code {
			t.Errorf("Ctrl+C copied %q", got)
		}
	case <-time.After(uiTimeout):
		t.Fatal("Ctrl+C did not reach the clipboard")
	}
	if strings.Contains(a.statusText, testDeviceCode.Code) {
		t.Errorf("status %q repeats the code", a.statusText)
	}

	r := d.InnerRect()
	if a.openDialogClipboardMenu(r.X+2, d.ButtonRowY()) {
		t.Error("a right-click on the buttons opened the menu")
	}
	if !a.openDialogClipboardMenu(r.X+2, r.Y+2) || !a.contextMenu.OverlayActive() {
		t.Error("a right-click on the text opened no menu")
	}
	d.close()
	if d.FocusedClipboardTarget() != nil {
		t.Error("a closed prompt still offers a code")
	}
}
