// Skipped until built. Spec: docs/design/next-features.tests.md
package hub

import "testing"

func TestCommitAPI(t *testing.T) {
	t.Run("T-COMMITAPI-01: its commit is posted with modified:false → 200 with the path in released", func(t *testing.T) {
		// Given: an agent's lease
		// When: its commit is posted with `modified:false`
		// Then: 200 with the path in `released`
		// Covers: R1, D1
		t.Skip("pending: T-COMMITAPI-01")
	})
	t.Run("T-COMMITAPI-02: a bad request is posted → 400 and no state change", func(t *testing.T) {
		// Given: a session
		// When: a bad request is posted
		// Then: 400 and no state change
		// Probes (parametrize on implementation): bad sha; bad blob; unknown field; not JSON
		// Covers: R1, R5
		t.Skip("pending: T-COMMITAPI-02")
	})
	t.Run("T-COMMITAPI-03: the route is called → 401", func(t *testing.T) {
		// Given: no token or a kicked guest's
		// When: the route is called
		// Then: 401
		// Covers: R5
		t.Skip("pending: T-COMMITAPI-03")
	})
	t.Run("T-COMMITAPI-04: it is posted → it is skipped, the others are handled", func(t *testing.T) {
		// Given: a path outside the clone among valid ones
		// When: it is posted
		// Then: it is skipped, the others are handled
		// Covers: R1, F2
		t.Skip("pending: T-COMMITAPI-04")
	})
	t.Run("T-COMMITAPI-05: its commit is posted to the old route → it stays, as today", func(t *testing.T) {
		// Given: an agent's lease
		// When: its commit is posted to the old route
		// Then: it stays, as today
		// Covers: R5
		t.Skip("pending: T-COMMITAPI-05")
	})
}
