// Skipped until built. Spec: docs/design/next-features.tests.md
package release

import "testing"

func TestVersionCheck(t *testing.T) {
	t.Run("T-VERSION-01: a higher version is checked → exit 0", func(t *testing.T) {
		// Given: tags v0.1.0
		// When: a higher version is checked
		// Then: exit 0
		// Probes (parametrize on implementation): v0.1.1; v0.2.0; v1.0.0; v0.10.0 above v0.9.0
		// Covers: R6, D6
		t.Skip("pending: T-VERSION-01")
	})
	t.Run("T-VERSION-02: a version that is not higher is checked → exit 1 naming the newest tag", func(t *testing.T) {
		// Given: tags v0.2.0
		// When: a version that is not higher is checked
		// Then: exit 1 naming the newest tag
		// Probes (parametrize on implementation): v0.2.0; v0.1.9; v0.1.10
		// Covers: R6, D6
		t.Skip("pending: T-VERSION-02")
	})
	t.Run("T-VERSION-03: a malformed version is checked → exit 1 showing the expected form", func(t *testing.T) {
		// Given: any tags
		// When: a malformed version is checked
		// Then: exit 1 showing the expected form
		// Probes (parametrize on implementation): empty; 0.1.0; v0.1; v01.0.0; v0.1.0-rc.1; v0.1.0 with a space; `v0.1.0;id`; a newline inside
		// Covers: R6, A13
		t.Skip("pending: T-VERSION-03")
	})
	t.Run("T-VERSION-04: any well-formed version is checked → exit 0", func(t *testing.T) {
		// Given: no tags
		// When: any well-formed version is checked
		// Then: exit 0
		// Probes (parametrize on implementation): v0.1.0; v3.0.0
		// Covers: R6, D6
		t.Skip("pending: T-VERSION-04")
	})
	t.Run("T-VERSION-05: v0.2.0 is checked → exit 0", func(t *testing.T) {
		// Given: tags that are not versions, beside v0.1.0
		// When: v0.2.0 is checked
		// Then: exit 0; the other tags are ignored
		// Probes (parametrize on implementation): `latest`; `v9`; `v9.0.0-rc.1`
		// Covers: R6, A13
		t.Skip("pending: T-VERSION-05")
	})
}
