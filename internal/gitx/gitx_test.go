package gitx

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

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
	if _, err := Open(t.TempDir()); err != ErrNotRepo {
		t.Fatalf("Open(non-repo) err = %v, want ErrNotRepo", err)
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

func TestFromWSL(t *testing.T) {
	if runtime.GOOS != "windows" {
		if got := fromWSL("/mnt/c/x"); got != "/mnt/c/x" {
			t.Fatalf("fromWSL changed a path on %s: %q", runtime.GOOS, got)
		}
		return
	}
	tests := map[string]string{
		"/mnt/c/work/repo/a.go": `C:\work\repo\a.go`,
		"/mnt/d/x":              `D:\x`,
		"/mnt/cc/x":             "/mnt/cc/x",
		"/home/me/a.go":         "/home/me/a.go",
	}
	for in, want := range tests {
		if got := fromWSL(in); got != want {
			t.Errorf("fromWSL(%q) = %q, want %q", in, got, want)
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
	if dir, err := r.GitDir(); err != nil || filepath.Base(dir) != ".git" {
		t.Fatalf("GitDir = %q, %v", dir, err)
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
	if err := fetcher.FetchBranch("origin", "feat/login", 5*time.Second); !errors.Is(err, ErrNoRemoteBranch) {
		t.Fatalf("fetching an unpushed branch: %v, want ErrNoRemoteBranch", err)
	}

	git(t, pusher.Root, "push", "-q", "origin", "feat/login")
	dirtyBefore, _ := fetcher.Dirty()
	if err := fetcher.FetchBranch("origin", "feat/login", 5*time.Second); err != nil {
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
