// Skipped until built. Spec: docs/design/next-features.tests.md
package release

import "testing"

func TestReleaseWorkflow(t *testing.T) {
	t.Run("T-WORKFLOW-01: it runs → the check job fails", func(t *testing.T) {
		// Given: manual: a run started from a branch other than main
		// When: it runs
		// Then: the check job fails; no tag or release
		// Covers: R6, A9
		t.Skip("pending: T-WORKFLOW-01")
	})
	t.Run("T-WORKFLOW-02: it runs → nothing is published", func(t *testing.T) {
		// Given: manual: a failing test on any of the three systems
		// When: it runs
		// Then: nothing is published
		// Probes (parametrize on implementation): gofmt; vet; test; race
		// Covers: R6, A9
		t.Skip("pending: T-WORKFLOW-02")
	})
	t.Run("T-WORKFLOW-03: its files are downloaded → six archives and checksums.txt whose sums match", func(t *testing.T) {
		// Given: manual: a finished release
		// When: its files are downloaded
		// Then: six archives and checksums.txt whose sums match; each archive holds the binary, LICENSE and the modules' license files
		// Covers: R6, A10, A20
		t.Skip("pending: T-WORKFLOW-03")
	})
	t.Run("T-WORKFLOW-04: mora version runs → it prints the typed version", func(t *testing.T) {
		// Given: manual: the Windows binary from a release
		// When: `mora version` runs
		// Then: it prints the typed version
		// Covers: R6, D6
		t.Skip("pending: T-WORKFLOW-04")
	})
	t.Run("T-WORKFLOW-05: it runs → the check job fails and the draft is left as it was", func(t *testing.T) {
		// Given: manual: a draft release of the same version exists
		// When: it runs
		// Then: the check job fails and the draft is left as it was
		// Covers: R6, A16
		t.Skip("pending: T-WORKFLOW-05")
	})
}
