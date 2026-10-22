//go:build !windows

package gitx

func longPath(p string) string { return p }
