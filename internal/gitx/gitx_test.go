package gitx

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

// On a busy machine git can take longer than mora waits for it.
func init() { Timeout = time.Minute }

// newRepo makes a git repository with one commit containing a.go and b.go.
func newRepo(t *testing.T) *Repo {
	t.Helper()
	dir := t.TempDir()
	git(t, dir, "init", "-q", "-b", "main")
	write(t, dir, "a.go", "package a\n")
	write(t, dir, "b.go", "package b\n")
	git(t, dir, "add", ".")
	git(t, dir, "commit", "-q", "-m", "first")
	r, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	full := append([]string{"-c", "user.name=Test", "-c", "user.email=test@example.com", "-c", "commit.gpgsign=false"}, args...)
	out, err := run(dir, full...)
	if err != nil {
		t.Fatalf("git %v: %v", args, err)
	}
	return strings.TrimSpace(out)
}

func write(t *testing.T, dir, name, content string) {
	t.Helper()
	p := filepath.Join(dir, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestOpenAndFindRoot(t *testing.T) {
	r := newRepo(t)
	sub := filepath.Join(r.Root, "deep", "er")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}

	fromSub, err := Open(sub)
	if err != nil || fromSub.Root != r.Root {
		t.Fatalf("Open(sub) = %v, %v; want %s", fromSub, err, r.Root)
	}
	if root, err := FindRoot(sub); err != nil || root != r.Root {
		t.Fatalf("FindRoot = %q, %v; want %q", root, err, r.Root)
	}
	for _, dir := range []string{t.TempDir(), filepath.Join(r.Root, ".git")} {
		if _, err := Open(dir); err != ErrNotRepo {
			t.Fatalf("Open(%s) err = %v, want ErrNotRepo", dir, err)
		}
	}
	// Anything else that goes wrong is another problem, and has to say so.
	if _, err := Open(filepath.Join(r.Root, "gone")); err == nil || errors.Is(err, ErrNotRepo) {
		t.Fatalf("Open of a directory that isn't there: %v", err)
	}
}

func TestFingerprintMatchesAcrossClones(t *testing.T) {
	r := newRepo(t)
	cloneDir := filepath.Join(t.TempDir(), "clone")
	git(t, filepath.Dir(cloneDir), "clone", "-q", r.Root, cloneDir)
	clone, err := Open(cloneDir)
	if err != nil {
		t.Fatal(err)
	}

	a, errA := r.Fingerprint()
	b, errB := clone.Fingerprint()

	if errA != nil || errB != nil || a != b || len(a) != 16 {
		t.Fatalf("fingerprints %q (%v) and %q (%v), want equal", a, errA, b, errB)
	}
	otherDir := t.TempDir()
	git(t, otherDir, "init", "-q")
	write(t, otherDir, "unrelated.txt", "different history\n")
	git(t, otherDir, "add", ".")
	git(t, otherDir, "commit", "-q", "-m", "unrelated")
	other, err := Open(otherDir)
	if err != nil {
		t.Fatal(err)
	}
	if c, _ := other.Fingerprint(); c == a {
		t.Fatal("an unrelated repository has the same fingerprint")
	}
}

func TestFingerprintNeedsACommit(t *testing.T) {
	dir := t.TempDir()
	git(t, dir, "init", "-q")
	r, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if r.HasCommits() {
		t.Fatal("a fresh repository reports commits")
	}
	if _, err := r.Fingerprint(); err == nil {
		t.Fatal("fingerprinted a repository with no commits")
	}
	git(t, dir, "commit", "-q", "--allow-empty", "-m", "first")
	if !r.HasCommits() {
		t.Fatal("HasCommits is false after a commit")
	}
	if _, err := r.Fingerprint(); err != nil {
		t.Fatalf("an empty first commit should be enough to fingerprint: %v", err)
	}
}

func TestBranch(t *testing.T) {
	r := newRepo(t)
	if got := r.Branch(); got != "main" {
		t.Fatalf("branch = %q, want main", got)
	}

	git(t, r.Root, "checkout", "-q", "-b", "local-name")
	git(t, r.Root, "config", "branch.local-name.merge", "refs/heads/feat-a")
	if got := r.Branch(); got != "feat-a" {
		t.Fatalf("branch = %q, want the upstream's name feat-a", got)
	}

	git(t, r.Root, "checkout", "-q", "--detach")
	head, _ := r.Head()
	if got := r.Branch(); got != "detached@"+head[:7] {
		t.Fatalf("branch = %q, want detached@%s", got, head[:7])
	}
}

func TestDirtyAndNumstat(t *testing.T) {
	r := newRepo(t)
	write(t, r.Root, "a.go", "package a\n\nfunc A() {}\n")
	write(t, r.Root, "new/c.go", "package c\n")
	write(t, r.Root, ".gitignore", "build/\n")
	write(t, r.Root, "build/out.bin", "x")
	git(t, r.Root, "mv", "b.go", "renamed.go")

	dirty, err := r.Dirty()
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(dirty)
	if want := []string{".gitignore", "a.go", "b.go", "new/c.go", "renamed.go"}; !slices.Equal(dirty, want) {
		t.Fatalf("dirty = %v, want %v", dirty, want)
	}
	if got := r.Numstat([]string{"a.go"})["a.go"]; got != "+2 -0" {
		t.Fatalf("numstat = %q, want +2 -0", got)
	}
	if ign := r.Ignored([]string{"build/out.bin", "a.go"}); !ign["build/out.bin"] || ign["a.go"] {
		t.Fatalf("ignored = %v", ign)
	}
}

func TestCommitInspection(t *testing.T) {
	r := newRepo(t)
	first, _ := r.Head()
	write(t, r.Root, "a.go", "package a // changed\n")
	git(t, r.Root, "rm", "-q", "b.go")
	git(t, r.Root, "commit", "-qam", "second")
	second, _ := r.Head()

	files, err := r.CommitFiles(second)
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 2 || files[0].Path != "a.go" || files[0].Blob == "" || files[1].Path != "b.go" || files[1].Blob != "" {
		t.Fatalf("files = %+v, want a.go with a blob and deleted b.go", files)
	}
	if blob := r.BlobAt("HEAD", "a.go"); blob != files[0].Blob {
		t.Fatalf("BlobAt = %q, want %q", blob, files[0].Blob)
	}
	if r.BlobAt("HEAD", "b.go") != "" {
		t.Fatal("deleted file still has a blob at HEAD")
	}
	if !r.IsAncestor(first, second) || r.IsAncestor(second, first) {
		t.Fatal("ancestry is wrong")
	}
	if !r.HasCommit(second) || r.HasCommit("0123456789abcdef0123456789abcdef01234567") {
		t.Fatal("HasCommit is wrong")
	}
	rootFiles, err := r.CommitFiles(first)
	if err != nil || len(rootFiles) != 2 {
		t.Fatalf("root commit files = %+v, %v", rootFiles, err)
	}
}

// What a merge took over unchanged from either side is in that side's commits.
func TestCommitFilesOfAMerge(t *testing.T) {
	const lines = "1\n2\n3\n4\n5\n6\n7\n8\n9\n"
	merge := func(t *testing.T, r *Repo, branches ...string) {
		t.Helper()
		args := append([]string{"-c", "user.name=Test", "-c", "user.email=test@example.com", "merge", "--no-commit", "--no-ff"}, branches...)
		_, _ = r.Git(args...)                                 // fails where the two sides conflict
		git(t, r.Root, "rev-parse", "--verify", "MERGE_HEAD") // a merge that never started would make the next commit an ordinary one
	}
	want := func(t *testing.T, r *Repo, paths ...string) {
		t.Helper()
		files, err := r.CommitFiles("HEAD")
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, f := range files {
			got = append(got, f.Path)
			if blob := r.BlobAt("HEAD", f.Path); f.Blob != blob {
				t.Errorf("%s has the blob %q, want %q", f.Path, f.Blob, blob)
			}
		}
		if !slices.Equal(got, paths) {
			t.Fatalf("CommitFiles = %q, want %q", got, paths)
		}
	}

	t.Run("of two branches", func(t *testing.T) {
		r := newRepo(t)
		write(t, r.Root, "both.txt", lines)
		write(t, r.Root, "doomed.go", "package d\n")
		write(t, r.Root, "side.go", "package s\n")
		git(t, r.Root, "add", ".")
		git(t, r.Root, "commit", "-qm", "before")
		git(t, r.Root, "checkout", "-q", "-b", "side")
		for name, text := range map[string]string{"a.go": "side", "b.go": "side", "doomed.go": "side", "side.go": "side", "both.txt": strings.Replace(lines, "1", "one", 1)} {
			write(t, r.Root, name, text)
		}
		git(t, r.Root, "commit", "-qam", "side")
		git(t, r.Root, "checkout", "-q", "main")
		for name, text := range map[string]string{"a.go": "main", "b.go": "main", "doomed.go": "main", "both.txt": strings.Replace(lines, "9", "nine", 1)} {
			write(t, r.Root, name, text)
		}
		git(t, r.Root, "commit", "-qam", "main")
		merge(t, r, "side")
		write(t, r.Root, "a.go", "both")
		write(t, r.Root, "b.go", "side") // resolved by taking one of the two
		git(t, r.Root, "rm", "-qf", "doomed.go")
		git(t, r.Root, "commit", "-qam", "merge side")

		want(t, r, "a.go", "both.txt", "doomed.go")
	})
	t.Run("of three", func(t *testing.T) {
		r := newRepo(t)
		for _, b := range []string{"one", "two"} {
			git(t, r.Root, "checkout", "-q", "-b", b, "main")
			write(t, r.Root, b+".go", "package x\n")
			git(t, r.Root, "add", ".")
			git(t, r.Root, "commit", "-qm", b)
		}
		git(t, r.Root, "checkout", "-q", "main")
		write(t, r.Root, "a.go", "package a // main\n")
		git(t, r.Root, "commit", "-qam", "main")
		merge(t, r, "one", "two")
		write(t, r.Root, "b.go", "package b // only in the merge\n")
		git(t, r.Root, "commit", "-qam", "merge both")

		want(t, r, "b.go")
	})
}

func TestRel(t *testing.T) {
	r := newRepo(t)
	outside := t.TempDir()
	tests := []struct {
		name   string
		cwd, p string
		want   string
		wantOK bool
	}{
		{name: "absolute inside", cwd: outside, p: filepath.Join(r.Root, "a.go"), want: "a.go", wantOK: true},
		{name: "relative to cwd", cwd: filepath.Join(r.Root, "src"), p: filepath.Join("..", "a.go"), want: "a.go", wantOK: true},
		{name: "new file in new dir", cwd: r.Root, p: filepath.Join("pkg", "new", "x.go"), want: "pkg/new/x.go", wantOK: true},
		{name: "outside the repo", cwd: r.Root, p: filepath.Join(outside, "x.go"), wantOK: false},
		{name: "inside .git", cwd: r.Root, p: filepath.Join(".git", "config"), wantOK: false},
		{name: "the root itself", cwd: r.Root, p: r.Root, wantOK: false},
	}
	if runtime.GOOS == "windows" {
		tests = append(tests, struct {
			name   string
			cwd, p string
			want   string
			wantOK bool
		}{name: "different case maps to the on-disk name", cwd: outside, p: strings.ToUpper(filepath.Join(r.Root, "a.go")), want: "a.go", wantOK: true})
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := r.Rel(tt.cwd, tt.p)
			if ok != tt.wantOK || got != tt.want {
				t.Fatalf("Rel(%q, %q) = %q, %v; want %q, %v", tt.cwd, tt.p, got, ok, tt.want, tt.wantOK)
			}
		})
	}
}

// T-GITX-06: every name Windows has for a file gets the one lease there is on it.
func TestRelOfTheOtherNamesWindowsHasForAFile(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("streams and device paths are a Windows matter")
	}
	r := newRepo(t)
	write(t, r.Root, "src/a.go", "package a\n")
	file, vol := filepath.Join(r.Root, "src", "a.go"), filepath.VolumeName(r.Root)
	other := "Z:"
	if strings.EqualFold(vol, other) {
		other = "Y:"
	}
	for _, p := range []string{file + "::$DATA", file + ":notes", `src\a.go::$DATA`, "src/a.go::$data", `src::$INDEX_ALLOCATION\a.go`,
		`\\?\` + file, "//?/" + filepath.ToSlash(file), `\\.\` + file, `\\?\` + file + "::$DATA", vol + `src\a.go`} {
		if _, err := os.Stat(p); err != nil && filepath.IsAbs(p) && !strings.HasSuffix(p, ":notes") {
			t.Errorf("setup: Windows finds no file at %q: %v", p, err)
		}
		if got, ok := r.Rel(r.Root, p); !ok || got != "src/a.go" {
			t.Errorf("Rel(%q) = %q, %v; want src/a.go", p, got, ok)
		}
	}
	for _, p := range []string{other + `src\a.go`, `\\?\` + other + `\src\a.go`, ":", "::$DATA", vol} {
		if got, ok := r.Rel(r.Root, p); ok {
			t.Errorf("Rel(%q) = %q, but that is no file in the clone", p, got)
		}
	}
}

func TestRelResolvesSymlinks(t *testing.T) {
	r := newRepo(t)
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(r.Root, link); err != nil {
		t.Skipf("can't create symlinks here: %v", err)
	}
	if got, ok := r.Rel("", filepath.Join(link, "a.go")); !ok || got != "a.go" {
		t.Fatalf("Rel through a symlink = %q, %v; want a.go", got, ok)
	}
}

func TestNative(t *testing.T) {
	if runtime.GOOS != "windows" {
		if got := native("/mnt/c/x", "/home/me"); got != "/mnt/c/x" {
			t.Fatalf("native changed a path on %s: %q", runtime.GOOS, got)
		}
		return
	}
	tests := map[string]string{
		"/mnt/c/work/repo/a.go": `C:\work\repo\a.go`,
		"/mnt/d/x":              `D:\x`,
		"/c/work/repo/a.go":     `C:\work\repo\a.go`, // Git Bash
		"/d":                    `D:\`,
		"/mnt/cc/x":             `E:\mnt\cc\x`, // no drive named: the working directory's
		"/home/me/a.go":         `E:\home\me\a.go`,
		`\home\me\a.go`:         `E:\home\me\a.go`,
		`C:\work\a.go`:          `C:\work\a.go`,
		`\\server\share\a.go`:   `\\server\share\a.go`,

		`\\?\UNC\server\share\a.go`: `\\server\share\a.go`,
		`\\.\UNC\server\share\a.go`: `\\server\share\a.go`,
		`\\?\Volume{b1}\a.go`:       `\\?\Volume{b1}\a.go`,
		`e:a.go`:                    `a.go`,
		`f:a.go`:                    `f:a.go`,
		`src\a.go`:                  `src\a.go`,
		"":                          "",
	}
	for in, want := range tests {
		if got := native(in, `E:\clone\src`); got != want {
			t.Errorf("native(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestHooksPath(t *testing.T) {
	r := newRepo(t)
	if got := r.HooksPath(); got != "" {
		t.Fatalf("HooksPath = %q, want none", got)
	}
	git(t, r.Root, "config", "core.hooksPath", ".husky")
	if got := r.HooksPath(); got != ".husky" {
		t.Fatalf("HooksPath = %q, want .husky", got)
	}
}

// otherSpelling returns a second way to write dir: a symlink to it, or on
// Windows, where creating one needs a privilege, its Git Bash form.
func otherSpelling(t *testing.T, dir string) string {
	t.Helper()
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(dir, link); err == nil {
		return link
	}
	if vol := filepath.VolumeName(dir); runtime.GOOS == "windows" && len(vol) == 2 {
		return "/" + strings.ToLower(vol[:1]) + filepath.ToSlash(dir[2:])
	}
	t.Skip("can't create a symlink here")
	return ""
}

// T-GITX-01
func TestHooksDirIsWhereGitRunsHooks(t *testing.T) {
	r := newRepo(t)
	want := filepath.Join(r.Root, ".git", "hooks")
	if dir, err := r.HooksDir(); err != nil || canonical(dir) != canonical(want) {
		t.Fatalf("HooksDir = %q, %v; want %q", dir, err, want)
	}

	// A linked worktree has its own git directory but runs the main one's hooks.
	wtDir := filepath.Join(t.TempDir(), "wt")
	git(t, r.Root, "worktree", "add", "-q", "-b", "side", wtDir)
	wt, err := Open(wtDir)
	if err != nil {
		t.Fatal(err)
	}
	dir, err := wt.HooksDir()
	if err != nil || !filepath.IsAbs(dir) || canonical(dir) != canonical(want) {
		t.Fatalf("worktree HooksDir = %q, %v; want the main repository's %q", dir, err, want)
	}
}

// T-GITX-02
func TestRelRootedPathsWithoutADriveLetter(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("drive letters are a Windows matter")
	}
	r := newRepo(t)
	vol := filepath.VolumeName(r.Root) // "C:"
	rooted := filepath.ToSlash(r.Root[len(vol):])
	drive := strings.ToLower(vol[:1])
	tests := []struct {
		name, p, want string
		wantOK        bool
	}{
		{name: "Git Bash spelling of the clone", p: "/" + drive + rooted + "/a.go", want: "a.go", wantOK: true},
		{name: "WSL spelling of the clone", p: "/mnt/" + drive + rooted + "/a.go", want: "a.go", wantOK: true},
		{name: "rooted on the working directory's drive", p: rooted + "/a.go", want: "a.go", wantOK: true},
		{name: "the same with backslashes", p: filepath.FromSlash(rooted) + `\a.go`, want: "a.go", wantOK: true},
		{name: "rooted, elsewhere on the drive", p: "/Users/nobody/elsewhere/a.go"},
		{name: "Git Bash spelling, elsewhere", p: "/" + drive + "/elsewhere/a.go"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := r.Rel(r.Root, tt.p)
			if ok != tt.wantOK || got != tt.want {
				t.Fatalf("Rel(%q) = %q, %v; want %q, %v: a path outside the clone must never become a key inside it", tt.p, got, ok, tt.want, tt.wantOK)
			}
		})
	}
}

// T-GITX-03
func TestCanonicalFindsTheRootHoweverItIsSpelled(t *testing.T) {
	r := newRepo(t)
	link := otherSpelling(t, r.Root)

	if got := Canonical(link); got != r.Root {
		t.Fatalf("Canonical(%q) = %q, want the root %q", link, got, r.Root)
	}
	if got, want := Canonical(filepath.Join(link, "new", "x.go")), filepath.Join(r.Root, "new", "x.go"); got != want {
		t.Fatalf("Canonical of a file that doesn't exist yet = %q, want %q", got, want)
	}
}

// T-GITX-04
func TestGitStopsAtItsTimeoutWhenAChildHoldsTheOutput(t *testing.T) {
	r := newRepo(t)
	start := time.Now()
	_, err := runTimeout(r.Root, time.Second, "-c", "alias.linger=!sleep 8", "linger")
	took := time.Since(start)
	if took < 900*time.Millisecond {
		t.Skipf("git's shell has no sleep here (%v)", err)
	}
	if err == nil || took > 4*time.Second {
		t.Fatalf("returned after %s with %v; want an error soon after the 1 s timeout", took.Round(100*time.Millisecond), err)
	}
}

// Whoever reads the error has to be able to tell a slow machine from a broken
// repository.
func TestAGitCommandThatTookTooLongSaysSo(t *testing.T) {
	r := newRepo(t)
	_, err := runTimeout(r.Root, 50*time.Millisecond, "-c", "alias.linger=!sleep 5", "--no-pager", "linger")
	if err == nil || err.Error() != "git linger: timed out after 50ms" {
		t.Fatalf("err = %v, want it to name the command and the time it had", err)
	}
	if _, err := r.Git("-c", "core.quotePath=false", "no-such-command"); err == nil || !strings.HasPrefix(err.Error(), "git no-such-command: ") {
		t.Fatalf("err = %v, want the command's own name in it", err)
	}
}

// T-GITX-07: Claude Code makes its work trees inside the clone. A file has the same
// path in all of them, or two people could change it side by side.
func TestLocateFindsTheWorkTreeAFileIsIn(t *testing.T) {
	for name, prepare := range map[string][]string{
		"absolute links":          {"config", "worktree.useRelativePaths", "false"},
		"relative links":          {"config", "worktree.useRelativePaths", "true"}, // since git 2.48
		"git directory elsewhere": {"init", "-q", "--separate-git-dir", filepath.Join(t.TempDir(), "x.git")},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRepo(t)
			git(t, r.Root, prepare...)
			for _, dir := range []string{".claude/worktrees/feat", ".claude/worktrees/feat/inner"} {
				git(t, r.Root, "worktree", "add", "-q", "-b", filepath.Base(dir), filepath.FromSlash(dir))
			}
			feat := filepath.Join(r.Root, ".claude", "worktrees", "feat")
			other := newRepo(t)
			foreign := filepath.Join(r.Root, "vendored")
			git(t, other.Root, "worktree", "add", "-q", "-b", "side", foreign)
			nested := filepath.Join(feat, "nested")
			write(t, nested, "x.go", "package x\n")
			git(t, nested, "init", "-q")

			for _, tt := range []struct{ p, tree, rel string }{
				{"a.go", r.Root, "a.go"},
				{".claude/settings.json", r.Root, ".claude/settings.json"},
				{".claude/worktrees/feat", r.Root, ".claude/worktrees/feat"},
				{".claude/worktrees/feat/a.go", feat, "a.go"},
				{".claude/worktrees/feat/new/dir/b.go", feat, "new/dir/b.go"},
				{".claude/worktrees/feat/inner/b.go", filepath.Join(feat, "inner"), "b.go"},
				{".claude/worktrees/feat/nested/x.go", feat, "nested/x.go"}, // another repository, but in that work tree
				{"vendored/a.go", r.Root, "vendored/a.go"},                  // a work tree of another repository
			} {
				tree, rel, ok := r.Locate(r.Root, filepath.FromSlash(tt.p))
				if !ok || rel != tt.rel || tree.Root != tt.tree {
					t.Errorf("Locate(%s) = %+v, %q, %v; want %q in %s", tt.p, tree, rel, ok, tt.rel, tt.tree)
				}
			}
			if _, rel, ok := r.Locate(feat, ".git"); ok {
				t.Errorf("the file .git of a work tree is %q", rel)
			}
			if tree, rel, ok := (&Repo{Root: feat}).Locate(feat, "inner/a.go"); !ok || rel != "a.go" || filepath.Base(tree.Root) != "inner" {
				t.Errorf("seen from a work tree that joined by itself: %+v, %q, %v", tree, rel, ok)
			}
			for dir, want := range map[string]string{r.Root: r.Root, feat: feat, filepath.Join(feat, "src"): feat, t.TempDir(): r.Root} {
				if got := r.Tree(dir).Root; got != want {
					t.Errorf("Tree(%s) = %s, want %s", dir, got, want)
				}
			}
		})
	}
}

func TestLocateInASubmodule(t *testing.T) {
	lib, r := newRepo(t), newRepo(t)
	git(t, r.Root, "-c", "protocol.file.allow=always", "submodule", "--quiet", "add", lib.Root, "lib")
	git(t, r.Root, "commit", "-qam", "lib")
	if tree, rel, ok := r.Locate(r.Root, filepath.Join("lib", "a.go")); !ok || tree.Root != r.Root || rel != "lib/a.go" {
		t.Fatalf("Locate = %+v, %q, %v; want lib/a.go of the clone around it", tree, rel, ok)
	}
}

// T-GITX-05
func TestNonASCIINamesAreNotQuoted(t *testing.T) {
	const ignored, tracked = "caf\xc3\xa9.log", "\xe6\x96\x87\xe6\xa1\xa3.txt"
	r := newRepo(t)
	write(t, r.Root, ".gitignore", "*.log\n")
	write(t, r.Root, tracked, "one\n")
	git(t, r.Root, "add", ".")
	git(t, r.Root, "commit", "-q", "-m", "names")
	write(t, r.Root, ignored, "x\n")
	write(t, r.Root, tracked, "one\ntwo\n")

	if ign := r.Ignored([]string{ignored, "a.go"}); !ign[ignored] || ign["a.go"] {
		t.Fatalf("ignored = %v, want only %s", ign, ignored)
	}
	if got := r.Numstat([]string{tracked, "a.go"})[tracked]; got != "+1 -0" {
		t.Fatalf("numstat = %q, want +1 -0", got)
	}
}

// remoteAndClone makes a bare remote holding newRepo's history, plus two
// clones of it: one to push from and one to fetch into.
func remoteAndClone(t *testing.T) (pusher, fetcher *Repo) {
	t.Helper()
	src := newRepo(t)
	remote := filepath.Join(t.TempDir(), "remote.git")
	git(t, filepath.Dir(remote), "clone", "-q", "--bare", src.Root, remote)
	open := func(name string) *Repo {
		dir := filepath.Join(t.TempDir(), name)
		git(t, filepath.Dir(dir), "clone", "-q", remote, dir)
		r, err := Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	return open("pusher"), open("fetcher")
}

func TestFetchBranch(t *testing.T) {
	pusher, fetcher := remoteAndClone(t)
	git(t, pusher.Root, "checkout", "-q", "-b", "feat/login")
	write(t, pusher.Root, "a.go", "package a // login\n")
	git(t, pusher.Root, "commit", "-qam", "login")
	sha, _ := pusher.Head()

	if fetcher.HasCommit(sha) {
		t.Fatal("setup: the commit shouldn't be in the fetching clone yet")
	}
	if err := fetcher.FetchBranch("origin", "feat/login", Timeout); !errors.Is(err, ErrNoRemoteBranch) {
		t.Fatalf("fetching an unpushed branch: %v, want ErrNoRemoteBranch", err)
	}

	git(t, pusher.Root, "push", "-q", "origin", "feat/login")
	dirtyBefore, _ := fetcher.Dirty()
	if err := fetcher.FetchBranch("origin", "feat/login", Timeout); err != nil {
		t.Fatal(err)
	}
	if !fetcher.HasCommit(sha) || !fetcher.IsAncestor(sha, "origin/feat/login") {
		t.Fatal("the fetched commit isn't in the clone or its remote-tracking ref")
	}
	head, _ := fetcher.Head()
	dirtyAfter, _ := fetcher.Dirty()
	if head == sha || len(dirtyAfter) != len(dirtyBefore) {
		t.Fatal("a fetch must not move HEAD or touch files")
	}
	if got := fetcher.RemoteFor(); got != "origin" {
		t.Fatalf("RemoteFor = %q, want origin", got)
	}
}

func TestFetchRefusesUnsafeNames(t *testing.T) {
	_, fetcher := remoteAndClone(t)
	for _, bad := range []string{"--upload-pack=evil", "main..HEAD", "a b", "x:y", "HEAD@{1}", "-x"} {
		if err := fetcher.FetchBranch("origin", bad, time.Second); err == nil || errors.Is(err, ErrNoRemoteBranch) {
			t.Errorf("FetchBranch(%q) = %v, want a refusal", bad, err)
		}
	}
}

func TestValidBranchName(t *testing.T) {
	good := []string{"main", "feat/login-v2", "release/1.2", "fix_bug.3"}
	bad := []string{"", "-x", "/a", "a/", "a..b", "a//b", "a.lock", "a.", "a b", "a~1", "a^", "a:b", "a@{0}", "détail"}
	for _, b := range good {
		if !ValidBranchName(b) {
			t.Errorf("ValidBranchName(%q) = false", b)
		}
	}
	for _, b := range bad {
		if ValidBranchName(b) {
			t.Errorf("ValidBranchName(%q) = true", b)
		}
	}
}

func TestRemoteForWithoutRemotes(t *testing.T) {
	if got := newRepo(t).RemoteFor(); got != "" {
		t.Fatalf("RemoteFor = %q, want none", got)
	}
}

func TestParseStatus(t *testing.T) {
	out := " M a.go\x00R  new.go\x00old.go\x00?? dir/x.go\x00"
	if got := parseStatus(out); !slices.Equal(got, []string{"a.go", "new.go", "old.go", "dir/x.go"}) {
		t.Fatalf("parseStatus = %v", got)
	}
}

func TestDirtyLeavesOutARepositoryInsideTheClone(t *testing.T) {
	r := newRepo(t)
	write(t, r.Root, "mine.txt", "x\n")
	write(t, r.Root, "nested/x.txt", "x\n")
	nested := filepath.Join(r.Root, "nested")
	git(t, nested, "init", "-q")
	git(t, nested, "-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-q", "--allow-empty", "-m", "x")

	dirty, err := r.Dirty()
	if err != nil || !slices.Equal(dirty, []string{"mine.txt"}) {
		t.Fatalf("Dirty = %q, %v; want only the file", dirty, err)
	}
}

func TestDirtyLeavesOutLitter(t *testing.T) {
	r := newRepo(t)
	for _, name := range []string{"a.py", "pycache.py", "tools/__pycache__/a.cpython-313.pyc", "old.pyc", ".pytest_cache/v/x", "web/node_modules/pkg/index.js", ".DS_Store", "docs/Thumbs.db"} {
		write(t, r.Root, name, "x\n")
	}
	dirty, err := r.Dirty()
	if err != nil || !slices.Equal(dirty, []string{"a.py", "pycache.py"}) {
		t.Fatalf("Dirty = %q, %v; want only the code", dirty, err)
	}
}

func TestDirtyOfSomeFiles(t *testing.T) {
	r := newRepo(t)
	for _, name := range []string{"Src/Api.ts", "app/[id]/page.tsx", "app/i/page.tsx", "clean.ts", "gone.ts", "other.ts"} {
		write(t, r.Root, name, "one\n")
	}
	git(t, r.Root, "add", "-A")
	git(t, r.Root, "commit", "-q", "-m", "one")
	for _, name := range []string{"Src/Api.ts", "app/[id]/page.tsx", "app/i/page.tsx", "other.ts", "new.ts"} {
		write(t, r.Root, name, "two\n")
	}
	if err := os.Remove(filepath.Join(r.Root, "gone.ts")); err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct{ only, want []string }{
		{[]string{"src/api.ts", "clean.ts"}, []string{"Src/Api.ts"}}, // as one agent wrote it, and as git has it
		{[]string{"app/[id]/page.tsx"}, []string{"app/[id]/page.tsx"}},
		{[]string{"gone.ts", "new.ts", "never.ts"}, []string{"gone.ts", "new.ts"}},
		{[]string{"clean.ts"}, nil},
	} {
		if got, err := r.Dirty(tt.only...); err != nil || !slices.Equal(got, tt.want) {
			t.Errorf("Dirty(%q) = %q, %v; want %q", tt.only, got, err, tt.want)
		}
	}
}

// Hooks list files while the agent or the user runs git. Refreshing the index
// takes its lock, and a commit at that moment would fail.
func TestDirtyDoesNotTouchTheIndex(t *testing.T) {
	r := newRepo(t)
	write(t, r.Root, "a.txt", "x\n")
	git(t, r.Root, "add", "a.txt")
	git(t, r.Root, "commit", "-q", "-m", "a")
	later := time.Now().Add(-time.Hour)
	if err := os.Chtimes(filepath.Join(r.Root, "a.txt"), later, later); err != nil { // stale stat data is what makes git refresh
		t.Fatal(err)
	}
	index := filepath.Join(r.Root, ".git", "index")
	before, err := os.ReadFile(index)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := r.Dirty(); err != nil {
		t.Fatal(err)
	}
	if after, _ := os.ReadFile(index); !bytes.Equal(before, after) {
		t.Fatal("listing modified files rewrote the index")
	}
}
