// Skipped until built. Spec: docs/design/next-features.tests.md
package cli

import "testing"

func TestWakeHook(t *testing.T) {
	t.Run("T-WAKEHOOK-02: the hook runs → exit 0 without calling the hub", func(t *testing.T) {
		// Given: no session, an ended one, or a headless run
		// When: the hook runs
		// Then: exit 0 without calling the hub
		// Probes (parametrize on implementation): `sdk-cli`; `sdk-ts`
		// Covers: R5, A14
		t.Skip("pending: T-WAKEHOOK-02")
	})
	t.Run("T-WAKEHOOK-03: the hook runs → it polls", func(t *testing.T) {
		// Given: the extension or a terminal
		// When: the hook runs
		// Then: it polls
		// Probes (parametrize on implementation): `claude-vscode`; unset
		// Covers: R2, F7, A14
		t.Skip("pending: T-WAKEHOOK-03")
	})
	t.Run("T-WAKEHOOK-04: the hook runs → exit 0", func(t *testing.T) {
		// Given: no agent id can be found
		// When: the hook runs
		// Then: exit 0
		// Covers: R5
		t.Skip("pending: T-WAKEHOOK-04")
	})
	t.Run("T-WAKEHOOK-08: the hook runs → exit 0, never 2", func(t *testing.T) {
		// Given: an old hub, a gone session, a panic or bad stdin
		// When: the hook runs
		// Then: exit 0, never 2
		// Probes (parametrize on implementation): 404; 401; panic; empty payload; BOM
		// Covers: R5, F3
		t.Skip("pending: T-WAKEHOOK-08")
	})
	t.Run("T-WAKEHOOK-09: 4 h pass → exit 0", func(t *testing.T) {
		// Given: a hub that keeps answering `waiting`
		// When: 4 h pass
		// Then: exit 0; calls are at least 2 s apart
		// Covers: A8, Q2
		t.Skip("pending: T-WAKEHOOK-09")
	})
}
