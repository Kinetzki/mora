// Skipped until built. Spec: docs/design/next-features.tests.md
package cli

import "testing"

func TestCrossComponentSeams(t *testing.T) {
	t.Run("T-SEAM-01: the check job's command runs with a taken version → it fails with VersionCheck's message", func(t *testing.T) {
		// Given: the repository's tags
		// When: the check job's command runs with a taken version
		// Then: it fails with VersionCheck's message
		// Covers: R6
		t.Skip("pending: T-SEAM-01")
	})
	t.Run("T-SEAM-03: PostCommit posts a commit → the hub frees what CommitRule says", func(t *testing.T) {
		// Given: a real hub and clone
		// When: PostCommit posts a commit
		// Then: the hub frees what CommitRule says
		// Covers: R1, F10
		t.Skip("pending: T-SEAM-03")
	})
	t.Run("T-SEAM-04: the hub handles it → the state receives that agent and StatusKnown", func(t *testing.T) {
		// Given: a commit posted with an agent header
		// When: the hub handles it
		// Then: the state receives that agent and `StatusKnown`
		// Covers: R1, F2
		t.Skip("pending: T-SEAM-04")
	})
	t.Run("T-SEAM-06: the hook's requests are decoded → every field is accepted and answered", func(t *testing.T) {
		// Given: a real hub
		// When: the hook's requests are decoded
		// Then: every field is accepted and answered
		// Covers: R2
		t.Skip("pending: T-SEAM-06")
	})
	t.Run("T-SEAM-07: one polls → it never sees the other's waits", func(t *testing.T) {
		// Given: two guests
		// When: one polls
		// Then: it never sees the other's waits
		// Covers: R2
		t.Skip("pending: T-SEAM-07")
	})
	t.Run("T-SEAM-08: it is run as mora arguments → it reaches the wake hook", func(t *testing.T) {
		// Given: the installed command string
		// When: it is run as `mora` arguments
		// Then: it reaches the wake hook
		// Covers: R7, CLAUDE
		t.Skip("pending: T-SEAM-08")
	})
}
