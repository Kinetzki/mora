// Skipped until built. Spec: docs/design/next-features.tests.md
package cli

import "testing"

func TestWakeHookWithHub(t *testing.T) {
	t.Run("T-WAKEHOOK-01: the hook runs → exit 2", func(t *testing.T) {
		// Given: the hub answers `waiting` then `ready`
		// When: the hook runs
		// Then: exit 2; stderr names the files; stdout empty
		// Probes (parametrize on implementation): one path; several
		// Covers: R2, F3
		t.Skip("pending: T-WAKEHOOK-01")
	})
	t.Run("T-WAKEHOOK-05: the hook polls → exit 0, silent", func(t *testing.T) {
		// Given: the hub answers `none` or `superseded`
		// When: the hook polls
		// Then: exit 0, silent
		// Covers: R4, A6
		t.Skip("pending: T-WAKEHOOK-05")
	})
	t.Run("T-WAKEHOOK-06: polls fail → two failures then an answer goes on", func(t *testing.T) {
		// Given: a waiting hook
		// When: polls fail
		// Then: two failures then an answer goes on; three in a row exit 0
		// Covers: R5, A18
		t.Skip("pending: T-WAKEHOOK-06")
	})
	t.Run("T-WAKEHOOK-07: the session file is removed or its token changes → exit 0 at the next poll", func(t *testing.T) {
		// Given: a waiting hook
		// When: the session file is removed or its token changes
		// Then: exit 0 at the next poll
		// Probes (parametrize on implementation): leave; kick; rejoin
		// Covers: R5
		t.Skip("pending: T-WAKEHOOK-07")
	})
}
