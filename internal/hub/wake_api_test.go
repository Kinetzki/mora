// Skipped until built. Spec: docs/design/next-features.tests.md
package hub

import "testing"

func TestWakeAPI(t *testing.T) {
	t.Run("T-WAKEAPI-01: /v1/wake with its agent header → the state's answer as JSON", func(t *testing.T) {
		// Given: a denied agent
		// When: `/v1/wake` with its agent header
		// Then: the state's answer as JSON
		// Covers: R2
		t.Skip("pending: T-WAKEAPI-01")
	})
	t.Run("T-WAKEAPI-02: that agent's prompt, session-start or session-end hook arrives, then it polls → superseded or none", func(t *testing.T) {
		// Given: a polling hook
		// When: that agent's `prompt`, `session-start` or `session-end` hook arrives, then it polls
		// Then: `superseded` or `none`
		// Covers: R4, A6
		t.Skip("pending: T-WAKEAPI-02")
	})
	t.Run("T-WAKEAPI-03: a bad request is posted → 400 or 401", func(t *testing.T) {
		// Given: a session
		// When: a bad request is posted
		// Then: 400 or 401; no header gives `none`
		// Probes (parametrize on implementation): bad session id; unknown field; no token; no header; malformed header
		// Covers: R5
		t.Skip("pending: T-WAKEAPI-03")
	})
}
