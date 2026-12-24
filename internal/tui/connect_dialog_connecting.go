package tui

// The Connect dialog's connection attempt, spinner and cancellation.

import (
	"context"
	"time"

	"github.com/radix29/pgms/internal/config"
	"github.com/radix29/pgms/internal/db"
	"github.com/radix29/tuikit/widgets"
)

// connectSpinner is the busy indicator (Braille: one cell wide, so the label
// after it never moves).
var connectSpinner = widgets.SpinnerBraille

// startConnect enters the connecting state and dials. The dialog closes on
// success; on failure it returns to normal with the fields as typed.
func (d *ConnectDialog) startConnect(opts config.Connection) {
	if d.connecting {
		return
	}
	var validated *db.EntraConfig
	if opts.AuthMethod != config.AuthPassword {
		if d.target != nil {
			d.app.setStatus(entraUnsupportedMessage)
			return
		}
		var err error
		draft := db.EntraDraft{
			Connection: opts, TenantID: d.fTenant.Value(), ClientID: d.fClient.Value(),
		}
		if d.fabricDraft() {
			draft.TokenScope = d.fScope.Value()
		}
		validated, err = db.ValidateEntra(draft)
		if err != nil {
			d.app.reportConnectError(connectTarget(opts), err, true)
			return
		}
	}
	d.stopConnecting()
	attempt := make(chan struct{})
	// Background: this dial makes the first ServerConn, so there is no
	// connection context to derive from. Cancel aborts through cancel.
	ctx, cancel := context.WithCancel(context.Background())
	d.connecting = true
	d.connectStarted = time.Now()
	d.connectAttempt = attempt
	d.connectCancel = cancel
	d.connectLabel = "Connecting..."
	// Cancel is the only live control from here, so focus is moved onto it.
	d.ButtonGroup().SetFocusedID(connectBtnCancel)

	d.app.animateUntil("animating the connect dialog spinner", connectSpinner.Period, attempt)

	done := func(err error) bool {
		if d.connectAttempt != attempt {
			// Cancelled or superseded: this attempt no longer owns the dialog.
			return false
		}
		d.stopConnecting()
		if err == nil {
			d.Hide()
			return true
		}
		// Back onto Connect, so the Enter dismissing the error alert does not
		// press Cancel.
		d.ButtonGroup().SetFocusedID(connectBtnConnect)
		return true
	}
	if validated != nil {
		d.connectLabel = "Signing in..."
		d.connectRelease = d.app.connectEntra(ctx, opts, validated, done, func(label string) {
			if d.connectAttempt == attempt {
				d.connectLabel = label
			}
		})
		return
	}
	if qp := d.target; qp != nil {
		then := d.targetThen
		d.app.dialQueryPanel(ctx, qp, opts, d.app.profileOf(opts), nil, done, func() {
			d.app.rememberConnection(opts)
			if then != nil {
				then()
			}
		})
		return
	}
	d.app.connectServer(ctx, opts, done)
}

// stopConnecting leaves the connecting state, stopping the spinner and
// aborting any attempt in flight. Idempotent.
func (d *ConnectDialog) stopConnecting() {
	if release := d.connectRelease; release != nil {
		d.connectRelease = nil
		release()
	}
	if d.connectAttempt != nil {
		close(d.connectAttempt)
		d.connectAttempt = nil
	}
	if d.connectCancel != nil {
		d.connectCancel()
		d.connectCancel = nil
	}
	d.connecting = false
}
