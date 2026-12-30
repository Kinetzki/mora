package client

import (
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

// Hooks read the session file all the time, also while another process replaces or
// removes it, and Windows lets only one of them at it.
func TestASessionFileInUseIsWaitedFor(t *testing.T) {
	t.Parallel()
	for name, use := range map[string]func(home string, s *Session) error{
		"read":   func(home string, s *Session) error { _, err := Find(home, s.RepoRoot); return err },
		"remove": func(_ string, s *Session) error { return s.Remove() },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			home := t.TempDir()
			s := ForRoot(home, t.TempDir())
			if err := s.Save(); err != nil {
				t.Fatal(err)
			}
			path, err := windows.UTF16PtrFromString(s.Path())
			if err != nil {
				t.Fatal(err)
			}
			const nobodyElse = 0
			inUse, err := windows.CreateFile(path, windows.GENERIC_READ, nobodyElse, nil, windows.OPEN_EXISTING, 0, 0)
			if err != nil {
				t.Fatal(err)
			}
			time.AfterFunc(50*time.Millisecond, func() { windows.CloseHandle(inUse) })
			if err := use(home, s); err != nil {
				t.Errorf("%s: %v", name, err)
			}
		})
	}
}
