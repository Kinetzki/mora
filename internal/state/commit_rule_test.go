// Skipped until built. Spec: docs/design/next-features.tests.md
package state

import "testing"

func TestCommitRule(t *testing.T) {
	t.Run("T-COMMITRULE-01: that agent commits the file clean → freed", func(t *testing.T) {
		// Given: a working agent's edited lease
		// When: that agent commits the file clean
		// Then: freed; event names file and commit
		// Probes (parametrize on implementation): hook lease; MCP claim then edit
		// Covers: R1, D1
		t.Skip("pending: T-COMMITRULE-01")
	})
	t.Run("T-COMMITRULE-02: a commit reports the file still modified → it stays parked and marked edited", func(t *testing.T) {
		// Given: a parked lease
		// When: a commit reports the file still modified
		// Then: it stays parked and marked edited
		// Probes (parametrize on implementation): developer commit; agent commit
		// Covers: R1, A4, F9
		t.Skip("pending: T-COMMITRULE-02")
	})
	t.Run("T-COMMITRULE-03: that agent commits the file and it still has changes → it stays held and marked edited", func(t *testing.T) {
		// Given: a working agent's lease
		// When: that agent commits the file and it still has changes
		// Then: it stays held and marked edited
		// Covers: R1, A4
		t.Skip("pending: T-COMMITRULE-03")
	})
	t.Run("T-COMMITRULE-04: a clean commit → freed, as today", func(t *testing.T) {
		// Given: a parked lease, or one whose agent has no live conversation
		// When: a clean commit
		// Then: freed, as today
		// Covers: R1, F1
		t.Skip("pending: T-COMMITRULE-04")
	})
	t.Run("T-COMMITRULE-05: the developer commits both files clean → both freed", func(t *testing.T) {
		// Given: two working agents' edited leases
		// When: the developer commits both files clean
		// Then: both freed
		// Probes (parametrize on implementation): no agent id; an id the hub has never seen
		// Covers: R1, D4
		t.Skip("pending: T-COMMITRULE-05")
	})
	t.Run("T-COMMITRULE-06: the agent commits other files → that lease stays", func(t *testing.T) {
		// Given: a working agent's claimed, unedited lease and a commit that does not include it
		// When: the agent commits other files
		// Then: that lease stays
		// Covers: R1, D1
		t.Skip("pending: T-COMMITRULE-06")
	})
	t.Run("T-COMMITRULE-07: agent B of the same guest commits the file clean → it stays with A", func(t *testing.T) {
		// Given: agent A's working lease
		// When: agent B of the same guest commits the file clean
		// Then: it stays with A
		// Covers: R1, D4
		t.Skip("pending: T-COMMITRULE-07")
	})
	t.Run("T-COMMITRULE-08: a clean commit → freed for that session's agent and for the developer", func(t *testing.T) {
		// Given: a lease with no agent named, attached to a live session
		// When: a clean commit
		// Then: freed for that session's agent and for the developer; kept for another agent
		// Covers: R1, D1
		t.Skip("pending: T-COMMITRULE-08")
	})
	t.Run("T-COMMITRULE-09: a clean commit sent with that id → treated as the developer's: freed", func(t *testing.T) {
		// Given: agent A's lease and an unknown agent id
		// When: a clean commit sent with that id
		// Then: treated as the developer's: freed
		// Covers: R1, D4
		t.Skip("pending: T-COMMITRULE-09")
	})
	t.Run("T-COMMITRULE-10: anyone commits it clean → it stays until released", func(t *testing.T) {
		// Given: a `mora agent claim` lease
		// When: anyone commits it clean
		// Then: it stays until released
		// Covers: R1, CLAUDE, F1
		t.Skip("pending: T-COMMITRULE-10")
	})
	t.Run("T-COMMITRULE-11: a clean or dirty commit → the same result as before this change", func(t *testing.T) {
		// Given: a request without status
		// When: a clean or dirty commit
		// Then: the same result as before this change
		// Probes (parametrize on implementation): live agent; parked; CLI lease
		// Covers: R5
		t.Skip("pending: T-COMMITRULE-11")
	})
	t.Run("T-COMMITRULE-12: the guest commits clean → only the committer's guest's lease can be freed", func(t *testing.T) {
		// Given: a teammate's lease on the same path on another branch
		// When: the guest commits clean
		// Then: only the committer's guest's lease can be freed
		// Covers: R1, D4
		t.Skip("pending: T-COMMITRULE-12")
	})
	t.Run("T-COMMITRULE-13: each commit is applied → I1 and I2 hold after every step", func(t *testing.T) {
		// Given: random operation sequences
		// When: each commit is applied
		// Then: I1 and I2 hold after every step
		// Probes (parametrize on implementation): runSimulation and the fuzz target
		// Covers: R1, A4, D4
		t.Skip("pending: T-COMMITRULE-13")
	})
}
