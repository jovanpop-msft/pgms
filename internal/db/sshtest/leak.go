package sshtest

import (
	"runtime"
	"testing"
	"time"
)

// leakWait is how long the leak check lets goroutines and channels end.
var leakWait = 3 * time.Second

// NoLeaks checks, when t ends, that the goroutine count is back to what it
// was at this call and that no server holds an open channel. Call it once
// the harness runs: the harness's goroutines count in the base, and the
// check runs before the earlier cleanups that close it. Only in a
// non-parallel test: goroutines are counted process-wide.
func NoLeaks(t testing.TB, servers ...*Server) {
	t.Helper()
	base := runtime.NumGoroutine()
	t.Cleanup(func() {
		var n, open int
		for end := time.Now().Add(leakWait); ; time.Sleep(10 * time.Millisecond) {
			n, open = runtime.NumGoroutine(), 0
			for _, s := range servers {
				open += s.OpenChannels()
			}
			if n <= base && open == 0 || time.Now().After(end) {
				break
			}
		}
		if n > base || open > 0 {
			buf := make([]byte, 64<<10)
			buf = buf[:runtime.Stack(buf, true)]
			t.Errorf("leak: %d goroutines over %d at start, %d open channels\n%s", n-base, base, open, buf)
		}
	})
}
