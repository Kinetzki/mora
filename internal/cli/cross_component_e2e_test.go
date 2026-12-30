// What is skipped isn't built yet. Spec: docs/design/next-features.tests.md
package cli

import (
	"testing"
	"time"
)

func TestCrossComponentFlows(t *testing.T) {
	t.Run("T-SEAM-02: the release step runs → tag at the built commit, published release, generated notes", func(t *testing.T) {
		// Given: manual: a passing run
		// When: the release step runs
		// Then: tag at the built commit, published release, generated notes
		// Covers: R6, F11
		t.Skip("pending: T-SEAM-02")
	})
	t.Run("T-E2E-01: the workflow is run with v0.1.0 → a downloadable release whose Windows binary hosts a session", func(t *testing.T) {
		// Given: manual: `main` as merged
		// When: the workflow is run with v0.1.0
		// Then: a downloadable release whose Windows binary hosts a session
		// Covers: R6, D3
		t.Skip("pending: T-E2E-01")
	})
	t.Run("T-E2E-02: it edits and commits → a teammate's agent can claim the file at once", func(t *testing.T) {
		// Given: two clones, an agent holding a file in one
		// When: it edits and commits
		// Then: a teammate's agent can claim the file at once
		// Covers: R1, D1
		t.Skip("pending: T-E2E-02")
	})
	t.Run("T-E2E-04: the session ends, and nobody is started", func(t *testing.T) {
		t.Parallel()
		alice, bob := pair(t)
		openWindow(alice, "claude:1:1", "a1").edit("a1", "src/a.go")
		own, guest := openWindow(alice, "claude:2:2", "a2"), openWindow(bob, "claude:3:3", "b1")
		own.edit("a2", "src/a.go")
		guest.edit("b1", "src/a.go")
		owns, guests := startWake(t, own), startWake(t, guest)
		time.Sleep(200 * time.Millisecond)
		alice.mustRun("end")
		if r := waitFor(t, owns); r != (waitResult{}) {
			t.Errorf("a window of the host: %+v", r)
		}
		bob.mustRun("leave") // the hub was gone before bob's hook asked again, so it goes on until then
		if r := waitFor(t, guests); r != (waitResult{}) {
			t.Errorf("a guest's window: %+v", r)
		}
	})
}
