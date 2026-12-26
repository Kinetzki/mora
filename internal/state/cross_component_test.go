// Skipped until built. Spec: docs/design/next-features.tests.md
package state

import "testing"

func TestCrossComponent(t *testing.T) {
	t.Run("T-SEAM-05: a commit frees it → W's next poll is ready", func(t *testing.T) {
		// Given: W waits on a file
		// When: a commit frees it
		// Then: W's next poll is `ready`
		// Covers: R1, R2
		t.Skip("pending: T-SEAM-05")
	})
}
