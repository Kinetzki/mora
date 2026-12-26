// Skipped until built. Spec: docs/design/next-features.tests.md
package cli

import "testing"

func TestPostCommit(t *testing.T) {
	t.Run("T-POSTCOMMIT-01: a commit leaves some committed files changed → those are reported modified, the others not", func(t *testing.T) {
		// Given: a clone in a session
		// When: a commit leaves some committed files changed
		// Then: those are reported modified, the others not
		// Probes (parametrize on implementation): plain; `-a`; path commit with another file staged; a deleted file; a rename
		// Covers: R1, A4, F10
		t.Skip("pending: T-POSTCOMMIT-01")
	})
	t.Run("T-POSTCOMMIT-02: a commit → the old route is used and git succeeds", func(t *testing.T) {
		// Given: a hub without the new route
		// When: a commit
		// Then: the old route is used and git succeeds
		// Covers: R5
		t.Skip("pending: T-POSTCOMMIT-02")
	})
	t.Run("T-POSTCOMMIT-03: a commit → the old route is used", func(t *testing.T) {
		// Given: `git status` fails
		// When: a commit
		// Then: the old route is used
		// Covers: R5, A4
		t.Skip("pending: T-POSTCOMMIT-03")
	})
	t.Run("T-POSTCOMMIT-04: a commit → git succeeds with one warning", func(t *testing.T) {
		// Given: the hub unreachable
		// When: a commit
		// Then: git succeeds with one warning; later git calls skip the hub
		// Covers: R5
		t.Skip("pending: T-POSTCOMMIT-04")
	})
}
