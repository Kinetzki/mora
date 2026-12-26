// Skipped until built. Spec: docs/design/next-features.tests.md
package cli

import "testing"

func TestClaudeWiring(t *testing.T) {
	t.Run("T-WIRING-03: the questions run → \"No\" is preselected", func(t *testing.T) {
		// Given: `mora init` with Claude Code chosen
		// When: the questions run
		// Then: "No" is preselected; "Yes" wires the hook; without Claude it is not asked
		// Probes (parametrize on implementation): host; join
		// Covers: R7, D5
		t.Skip("pending: T-WIRING-03")
	})
}
