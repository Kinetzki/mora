// Spec: docs/design/next-features.tests.md
package state

import (
	"testing"
	"time"
)

func TestCrossComponent(t *testing.T) {
	t.Run("T-SEAM-05: a commit starts the agent that waits for the file", func(t *testing.T) {
		f := newMessageFixture(t)
		f.edit("bob", "b1", "main", "a.go")
		f.agentClaim(alice1, "the discount field", "a.go")
		w := f.turnEnds("alice", alice1)
		f.closeWindow("bob", "b1")
		f.tick(f.s.cfg.Grace)
		w.wants("bob's window left it changed", "waiting")
		f.tick(time.Second)
		f.commit("bob", "abc1234", "a.go")
		w.wants("committed", "a.go")
	})
}
