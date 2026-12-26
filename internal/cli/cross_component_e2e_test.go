// Skipped until built. Spec: docs/design/next-features.tests.md
package cli

import "testing"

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
	t.Run("T-E2E-03: the holder commits → the hook exits 2 within 5 s and W's edit is then allowed", func(t *testing.T) {
		// Given: W denied, its wake hook running
		// When: the holder commits
		// Then: the hook exits 2 within 5 s and W's edit is then allowed
		// Covers: R2, Q1
		t.Skip("pending: T-E2E-03")
	})
	t.Run("T-E2E-04: the hub ends → the hook exits 0 and nothing is woken", func(t *testing.T) {
		// Given: a waiting hook
		// When: the hub ends
		// Then: the hook exits 0 and nothing is woken
		// Covers: R5
		t.Skip("pending: T-E2E-04")
	})
	t.Run("T-MANUAL-01: it exits 2 after the turn has ended → a new turn starts by itself and shows the hook's text", func(t *testing.T) {
		// Given: manual: a throwaway `Stop` hook with `asyncRewake` in Claude Code in VS Code
		// When: it exits 2 after the turn has ended
		// Then: a new turn starts by itself and shows the hook's text
		// Covers: R2, F3
		t.Skip("pending: T-MANUAL-01")
	})
	t.Run("T-MANUAL-02: it waits 11 minutes, then exits 2 → the session still wakes", func(t *testing.T) {
		// Given: manual: a `Stop` hook with timeout 14400
		// When: it waits 11 minutes, then exits 2
		// Then: the session still wakes
		// Covers: A8, F4
		t.Skip("pending: T-MANUAL-02")
	})
}
