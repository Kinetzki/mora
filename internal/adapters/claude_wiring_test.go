// Skipped until built. Spec: docs/design/next-features.tests.md
package adapters

import "testing"

func TestClaudeWiring(t *testing.T) {
	t.Run("T-WIRING-01: Claude is installed with on → Stop holds the old hook and the wake hook with asyncRewake and timeout 14400", func(t *testing.T) {
		// Given: a new clone
		// When: Claude is installed with `on`
		// Then: `Stop` holds the old hook and the wake hook with `asyncRewake` and timeout 14400
		// Covers: R7, D5, A8
		t.Skip("pending: T-WIRING-01")
	})
	t.Run("T-WIRING-02: it is reinstalled with no choice, on or off → no choice keeps it", func(t *testing.T) {
		// Given: a clone with the wake hook, or without
		// When: it is reinstalled with no choice, `on` or `off`
		// Then: no choice keeps it; `on` adds once; `off` removes it; other people's hooks stay
		// Covers: R7, D5
		t.Skip("pending: T-WIRING-02")
	})
	t.Run("T-WIRING-04: mora doctor, uninstall, and --claude-wake maybe → doctor reports no drift", func(t *testing.T) {
		// Given: a clone with the wake hook on or off
		// When: `mora doctor`, uninstall, and `--claude-wake maybe`
		// Then: doctor reports no drift; uninstall removes every mora hook; the bad value is a usage error
		// Covers: R7, D5
		t.Skip("pending: T-WIRING-04")
	})
}
