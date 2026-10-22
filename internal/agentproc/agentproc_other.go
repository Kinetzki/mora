//go:build !windows && !linux && !darwin

package agentproc

// newLookup knows no processes here, so ID is always "": the developer's
// agents share one identity, as they did before agents were told apart.
func newLookup() func(pid int) (proc, bool) {
	return func(int) (proc, bool) { return proc{}, false }
}
