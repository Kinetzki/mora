// Skipped until built. Spec: docs/design/next-features.tests.md
package state

import "testing"

func TestWakeState(t *testing.T) {
	t.Run("T-WAKESTATE-01: it polls with ticket 0 → waiting with a ticket", func(t *testing.T) {
		// Given: agent W was denied a file
		// When: it polls with ticket 0
		// Then: `waiting` with a ticket
		// Covers: R2
		t.Skip("pending: T-WAKESTATE-01")
	})
	t.Run("T-WAKESTATE-02: the file is freed and W polls → ready with the path", func(t *testing.T) {
		// Given: W is waiting
		// When: the file is freed and W polls
		// Then: `ready` with the path
		// Probes (parametrize on implementation): release; commit; expiry; unlock; kick of the holder
		// Covers: R2, F1
		t.Skip("pending: T-WAKESTATE-02")
	})
	t.Run("T-WAKESTATE-03: it polls again → none", func(t *testing.T) {
		// Given: W was told `ready`
		// When: it polls again
		// Then: `none`
		// Covers: R4, A1
		t.Skip("pending: T-WAKESTATE-03")
	})
	t.Run("T-WAKESTATE-04: the older polls → superseded", func(t *testing.T) {
		// Given: two hooks of one agent
		// When: the older polls
		// Then: `superseded`; the newer goes on
		// Covers: R4, A6
		t.Skip("pending: T-WAKESTATE-04")
	})
	t.Run("T-WAKESTATE-05: another agent takes the file before W polls → waiting, not ready", func(t *testing.T) {
		// Given: an ended wait
		// When: another agent takes the file before W polls
		// Then: `waiting`, not `ready`
		// Covers: R2, R4
		t.Skip("pending: T-WAKESTATE-05")
	})
	t.Run("T-WAKESTATE-06: W claims the file, or EndWake runs, then W polls → none", func(t *testing.T) {
		// Given: an ended wait
		// When: W claims the file, or `EndWake` runs, then W polls
		// Then: `none`
		// Covers: R4, A1
		t.Skip("pending: T-WAKESTATE-06")
	})
	t.Run("T-WAKESTATE-07: the file frees within 10 s of that poll, or later → not ended within", func(t *testing.T) {
		// Given: a wait a `mora agent wait` polled
		// When: the file frees within 10 s of that poll, or later
		// Then: not ended within; ended later
		// Probes (parametrize on implementation): 2 s; exactly 10 s; 60 s
		// Covers: R4, A15
		t.Skip("pending: T-WAKESTATE-07")
	})
	t.Run("T-WAKESTATE-08: the file frees → no ended wait is recorded", func(t *testing.T) {
		// Given: the developer was denied
		// When: the file frees
		// Then: no ended wait is recorded
		// Covers: R2, A19
		t.Skip("pending: T-WAKESTATE-08")
	})
	t.Run("T-WAKESTATE-09: time passes → that lease still lapses", func(t *testing.T) {
		// Given: W holds another file and polls for longer than `ActiveTTL`
		// When: time passes
		// Then: that lease still lapses
		// Covers: Q2, A17, CLAUDE
		t.Skip("pending: T-WAKESTATE-09")
	})
	t.Run("T-WAKESTATE-10: EndWake runs, the guest leaves, or nothing polls for WaiterTTL → the hook and ended waits are gone, and a blocked wait survi", func(t *testing.T) {
		// Given: waits and a waiting hook
		// When: `EndWake` runs, the guest leaves, or nothing polls for `WaiterTTL`
		// Then: the hook and ended waits are gone, and a blocked wait survives `EndWake`; polled waits outlive `WaiterTTL`
		// Covers: R2, A17, A21
		t.Skip("pending: T-WAKESTATE-10")
	})
	t.Run("T-WAKESTATE-11: one frees, W polls, then the other frees → waiting after the first", func(t *testing.T) {
		// Given: W was denied two files in one claim
		// When: one frees, W polls, then the other frees
		// Then: `waiting` after the first; `ready` with both after the second
		// Probes (parametrize on implementation): two separate claims give two wakes
		// Covers: R4, A22
		t.Skip("pending: T-WAKESTATE-11")
	})
}
