// Package gitx runs the git commands mora needs and turns OS paths into the
// repo-relative, slash-separated paths the hub keys leases by.
package gitx

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"mora/internal/pathkey"
)

// ErrNotRepo means the directory is not inside a git work tree.
var ErrNotRepo = errors.New("not inside a git repository")

// Timeout bounds every git command, so a hung git can't hang an agent hook.
var Timeout = 5 * time.Second

// FindRoot walks up from dir to the nearest directory containing .git without
// starting a process, so agent hooks can bail out fast outside a session.
func FindRoot(dir string) (string, error) {
	dir, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, ".git")); err == nil {
			return canonical(dir), nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", ErrNotRepo
		}
		dir = parent
	}
}

// Repo is a work tree. Root is canonical: absolute, long-named, symlinks resolved.
type Repo struct {
	Root string
}

// Open finds the work tree containing dir. Inside a submodule it returns the
// superproject, so paths are keyed the same in every clone.
func Open(dir string) (*Repo, error) {
	out, err := run(dir, "rev-parse", "--show-superproject-working-tree", "--show-toplevel")
	switch {
	case err == nil:
	case strings.Contains(err.Error(), "not a git repository"), strings.Contains(err.Error(), "must be run in a work tree"):
		return nil, ErrNotRepo
	default:
		return nil, err
	}
	lines := strings.Split(strings.TrimSpace(out), "\n")
	return &Repo{Root: canonical(filepath.FromSlash(lines[0]))}, nil
}

// Git runs a git command in the work tree and returns its standard output.
func (r *Repo) Git(args ...string) (string, error) { return run(r.Root, args...) }

// HasCommits reports whether HEAD points at a commit; a freshly initialized
// repository has none.
func (r *Repo) HasCommits() bool {
	_, err := r.Git("rev-parse", "--verify", "-q", "HEAD")
	return err == nil
}

// Fingerprint identifies the repository by its root commits. Clones of the
// same project share them whatever their remotes are called.
func (r *Repo) Fingerprint() (string, error) {
	out, err := r.Git("rev-list", "--max-parents=0", "HEAD")
	if err != nil {
		return "", fmt.Errorf("can't fingerprint the repository (does it have a commit yet?): %w", err)
	}
	roots := strings.Fields(out)
	slices.Sort(roots)
	sum := sha256.Sum256([]byte(strings.Join(roots, ",")))
	return hex.EncodeToString(sum[:8]), nil
}

// Branch names the line of work: the upstream branch's name when one is
// configured, else the local branch, else "detached@<sha>". Remote names are
// dropped, so origin/feat and upstream/feat count as one branch.
func (r *Repo) Branch() string {
	local, err := r.Git("symbolic-ref", "--short", "-q", "HEAD")
	local = strings.TrimSpace(local)
	if err != nil || local == "" {
		if head, err := r.Head(); err == nil {
			return "detached@" + head[:min(len(head), 7)]
		}
		return ""
	}
	if merge, err := r.Git("config", "--get", "branch."+local+".merge"); err == nil {
		if up := strings.TrimPrefix(strings.TrimSpace(merge), "refs/heads/"); up != "" {
			return up
		}
	}
	return local
}

// Head returns the commit HEAD points at.
func (r *Repo) Head() (string, error) {
	out, err := r.Git("rev-parse", "HEAD")
	return strings.TrimSpace(out), err
}

// litter is what tools and systems leave beside the code. Most repositories
// ignore it. In one that doesn't, nobody needs to know who holds it.
var litter = pathkey.MustParsePatterns("__pycache__/", "*.pyc", ".pytest_cache/", ".mypy_cache/", ".ruff_cache/", "node_modules/", ".DS_Store", "Thumbs.db")

// Dirty lists files modified relative to HEAD, including new untracked files
// but not ignored ones or litter, as repo-relative slash paths. A repository
// inside the clone, which git lists as a directory ("vendored/"), is left out:
// it is no file, and its own files aren't this repository's. With only, it looks
// at just those files, whichever case they are written in.
func (r *Repo) Dirty(only ...string) ([]string, error) {
	args := []string{"status", "--porcelain=v1", "-z", "--untracked-files=all"}
	if len(only) > 0 { // noglob: app/[id]/page.tsx is a file's name, not a pattern
		args = slices.Concat([]string{"--noglob-pathspecs", "--icase-pathspecs"}, args, []string{"--"}, only)
	}
	out, err := r.Git(args...)
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(parseStatus(out), func(p string) bool {
		ref, err := pathkey.Parse(p)
		return err == nil && litter.Match(ref)
	}), nil
}

func parseStatus(out string) []string {
	var paths []string
	fields := strings.Split(out, "\x00")
	for i := 0; i < len(fields); i++ {
		entry := fields[i]
		if len(entry) < 4 {
			continue
		}
		if !strings.HasSuffix(entry, "/") {
			paths = append(paths, entry[3:])
		}
		if entry[0] == 'R' || entry[0] == 'C' {
			i++ // the next field is the rename's source path
			if i < len(fields) && fields[i] != "" {
				paths = append(paths, fields[i])
			}
		}
	}
	return paths
}

// ChangedBetween lists the files that differ between two commits.
func (r *Repo) ChangedBetween(a, b string) ([]string, error) {
	out, err := r.Git("diff", "--name-only", "-z", "--no-renames", a, b, "--")
	if err != nil {
		return nil, err
	}
	return strings.FieldsFunc(out, func(c rune) bool { return c == 0 }), nil
}

// Numstat returns "+added -removed" per tracked file changed relative to HEAD.
func (r *Repo) Numstat(paths []string) map[string]string {
	out := map[string]string{}
	if len(paths) == 0 {
		return out
	}
	// -z keeps names as they are: without it git quotes non-ASCII ones.
	// Renames would add a second name per entry, and mora reports per path.
	text, err := r.Git(append([]string{"diff", "--numstat", "-z", "--no-renames", "HEAD", "--"}, paths...)...)
	if err != nil {
		return out
	}
	for entry := range strings.SplitSeq(text, "\x00") {
		f := strings.SplitN(entry, "\t", 3)
		if len(f) != 3 {
			continue
		}
		if f[0] == "-" {
			out[f[2]] = "binary"
		} else {
			out[f[2]] = "+" + f[0] + " -" + f[1]
		}
	}
	return out
}

// BlobAt returns the blob id of path at rev, or "" when it doesn't exist there.
func (r *Repo) BlobAt(rev, path string) string {
	out, err := r.Git("rev-parse", "--verify", "-q", rev+":"+path)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(out)
}

// HasCommit reports whether the commit exists in this clone.
func (r *Repo) HasCommit(sha string) bool {
	_, err := r.Git("cat-file", "-e", sha+"^{commit}")
	return err == nil
}

// IsAncestor reports whether commit a is reachable from b.
func (r *Repo) IsAncestor(a, b string) bool {
	_, err := r.Git("merge-base", "--is-ancestor", a, b)
	return err == nil
}

// Ignored returns the subset of paths that .gitignore rules exclude.
func (r *Repo) Ignored(paths []string) map[string]bool {
	out := map[string]bool{}
	if len(paths) == 0 {
		return out
	}
	// check-ignore takes -z only with --stdin, so quoting of non-ASCII names
	// is turned off instead. Exit 1 just means none are ignored.
	text, _ := r.Git(append([]string{"-c", "core.quotePath=false", "check-ignore", "--"}, paths...)...)
	for line := range strings.Lines(text) {
		out[strings.TrimRight(line, "\r\n")] = true
	}
	return out
}

// ChangedFile is one file a commit touched, with its blob in the commit
// ("" when the commit deleted it).
type ChangedFile struct {
	Path string
	Blob string
}

// CommitFiles lists the files a commit changed. Of a merge, those are the ones
// that differ from every parent: it is the commit that made them, and what it
// took over unchanged is in another one.
func (r *Repo) CommitFiles(sha string) ([]ChangedFile, error) {
	out, err := r.Git("diff-tree", "-r", "-z", "-c", "--no-commit-id", "--root", sha)
	if err != nil {
		return nil, err
	}
	return parseDiffTree(out), nil
}

// parseDiffTree reads raw diff-tree -z output: ":old new oldblob newblob S\0path\0".
// For a merge, each parent has a colon, a mode and a blob of its own in front.
func parseDiffTree(out string) []ChangedFile {
	var files []ChangedFile
	fields := strings.Split(out, "\x00")
	for i := 0; i+1 < len(fields); i += 2 {
		meta := strings.Fields(strings.TrimPrefix(fields[i], ":"))
		if len(meta) < 5 {
			continue
		}
		blob := meta[len(meta)-2]
		if strings.Trim(blob, "0") == "" {
			blob = ""
		}
		files = append(files, ChangedFile{Path: fields[i+1], Blob: blob})
	}
	return files
}

// ErrNoRemoteBranch means the remote has no such branch: it was never pushed.
var ErrNoRemoteBranch = errors.New("the remote has no such branch")

// RemoteFor returns the remote the current branch tracks, else origin, else
// the first remote; "" when the clone has none.
func (r *Repo) RemoteFor() string {
	if local, err := r.Git("symbolic-ref", "--short", "-q", "HEAD"); err == nil {
		if remote, err := r.Git("config", "--get", "branch."+strings.TrimSpace(local)+".remote"); err == nil && strings.TrimSpace(remote) != "" && strings.TrimSpace(remote) != "." {
			return strings.TrimSpace(remote)
		}
	}
	out, err := r.Git("remote")
	if err != nil {
		return ""
	}
	remotes := strings.Fields(out)
	if slices.Contains(remotes, "origin") {
		return "origin"
	}
	if len(remotes) > 0 {
		return remotes[0]
	}
	return ""
}

// FetchBranch downloads one branch from remote into its remote-tracking ref.
// It changes no files and no local branch, so it is safe while an agent
// works. Branch names usually come from a teammate: check them with
// ValidBranchName first.
func (r *Repo) FetchBranch(remote, branch string, timeout time.Duration) error {
	if !ValidBranchName(branch) || !ValidBranchName(remote) {
		return fmt.Errorf("refusing to fetch %q from %q: not a plain branch name", branch, remote)
	}
	refspec := "refs/heads/" + branch + ":refs/remotes/" + remote + "/" + branch
	_, err := runTimeout(r.Root, timeout, "fetch", "--quiet", "--no-tags", remote, refspec)
	if err != nil && strings.Contains(err.Error(), "couldn't find remote ref") {
		return ErrNoRemoteBranch
	}
	return err
}

// ValidBranchName accepts plain branch names (feat/login-v2) and rejects
// anything git could read as an option, a range or a revision expression.
func ValidBranchName(b string) bool {
	if b == "" || len(b) > 200 || strings.HasPrefix(b, "-") || strings.HasPrefix(b, "/") || strings.HasSuffix(b, "/") ||
		strings.HasSuffix(b, ".") || strings.HasSuffix(b, ".lock") || strings.Contains(b, "..") || strings.Contains(b, "//") {
		return false
	}
	return !strings.ContainsFunc(b, func(c rune) bool {
		return !('a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9' || strings.ContainsRune("._/-", c))
	})
}

// IntegrationBranch guesses the branch work merges into: the remote's
// default branch (origin/main), else the current branch.
func (r *Repo) IntegrationBranch() string {
	if out, err := r.Git("symbolic-ref", "-q", "--short", "refs/remotes/origin/HEAD"); err == nil {
		if b := strings.TrimSpace(out); b != "" {
			return b
		}
	}
	return r.Branch()
}

// UserName is git's user.name, used as the default display name.
func (r *Repo) UserName() string {
	out, _ := r.Git("config", "--get", "user.name")
	return strings.TrimSpace(out)
}

// Staged lists the files staged for the next commit; for a rename, both names.
func (r *Repo) Staged() ([]string, error) {
	out, err := r.Git("diff", "--cached", "--name-only", "--no-renames", "-z")
	if err != nil {
		return nil, err
	}
	return nonEmpty(strings.Split(out, "\x00")), nil
}

// RevList lists the commits in rangeArgs (e.g. "abc..def" or "def --not --remotes"), newest first, at most limit.
func (r *Repo) RevList(limit int, rangeArgs ...string) ([]string, error) {
	out, err := r.Git(append([]string{"rev-list", fmt.Sprintf("--max-count=%d", limit)}, rangeArgs...)...)
	if err != nil {
		return nil, err
	}
	return strings.Fields(out), nil
}

func nonEmpty(ss []string) []string {
	return slices.DeleteFunc(ss, func(s string) bool { return s == "" })
}

// HooksPath returns core.hooksPath if the repository sets one (husky,
// lefthook), in which case mora must not write into .git/hooks.
func (r *Repo) HooksPath() string {
	out, err := r.Git("config", "--get", "core.hooksPath")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(out)
}

// HooksDir returns the directory git runs this work tree's hooks from. A
// linked worktree has a git directory of its own but shares the main
// repository's hooks, so this asks git rather than joining ".git/hooks".
func (r *Repo) HooksDir() (string, error) {
	out, err := r.Git("rev-parse", "--git-path", "hooks")
	if err != nil {
		return "", err
	}
	dir := filepath.FromSlash(strings.TrimSpace(out))
	if !filepath.IsAbs(dir) {
		dir = filepath.Join(r.Root, dir)
	}
	return dir, nil
}

// Rel is Locate for callers that only need the file's path.
func (r *Repo) Rel(cwd, p string) (rel string, ok bool) {
	_, rel, ok = r.Locate(cwd, p)
	return rel, ok
}

// Locate finds the file that an OS path (absolute, or relative to cwd) names: the
// work tree it is in (see Tree), and its slash path there. That path is what
// leases are keyed by, so a file has the same one in every work tree and clone. ok
// is false for paths outside this work tree or inside .git.
func (r *Repo) Locate(cwd, p string) (tree *Repo, rel string, ok bool) {
	p = native(p, cwd)
	if !filepath.IsAbs(p) {
		if filepath.VolumeName(p) != "" {
			return nil, "", false // the working directory of another drive
		}
		p = filepath.Join(cwd, p)
	}
	p = canonical(filepath.Clean(p))
	if !r.contains(p) {
		return nil, "", false
	}
	tree = r.Tree(filepath.Dir(p))
	rel = filepath.ToSlash(p[len(tree.Root)+1:])
	if rel == ".git" || strings.HasPrefix(rel, ".git/") {
		return nil, "", false
	}
	return tree, rel, true
}

// contains reports whether the canonical path p is below the work tree's root.
func (r *Repo) contains(p string) bool {
	return len(p) > len(r.Root) && samePath(p[:len(r.Root)], r.Root) && os.IsPathSeparator(p[len(r.Root)])
}

// Tree returns the work tree of this repository that the canonical directory dir
// is in: a linked one inside this one, which is where Claude Code makes them
// (.claude/worktrees/<name>), or else r itself. A submodule or another
// repository belongs to the work tree around it. Hooks ask on every edit, so this
// reads files and starts no git.
func (r *Repo) Tree(dir string) *Repo {
	for ; r.contains(dir); dir = filepath.Dir(dir) {
		if _, shared := linkedGitDir(dir); shared != "" {
			own, common := linkedGitDir(r.Root)
			if samePath(canonical(shared), canonical(cmp.Or(common, own, filepath.Join(r.Root, ".git")))) {
				return &Repo{Root: dir}
			}
		}
	}
	return r
}

// linkedGitDir returns the git directory of the work tree at root when that is
// elsewhere, which a file .git says, and the one it shares with the repository's
// other work trees when root is a linked one. A submodule shares none.
func linkedGitDir(root string) (own, shared string) {
	data, err := os.ReadFile(filepath.Join(root, ".git"))
	if err != nil {
		return "", "" // no top of a work tree, or .git is a directory
	}
	link, ok := strings.CutPrefix(string(data), "gitdir:")
	if !ok {
		return "", ""
	}
	own = below(root, link)
	if data, err = os.ReadFile(filepath.Join(own, "commondir")); err != nil {
		return own, ""
	}
	return own, below(own, string(data))
}

// below resolves a path that git wrote into a file, relative to dir or absolute.
func below(dir, p string) string {
	p = filepath.FromSlash(strings.TrimSpace(p))
	if filepath.IsAbs(p) {
		return p
	}
	return filepath.Join(dir, p)
}

// Canonical spells a directory the way Repo.Root is spelled, so the path an
// agent reports as its working directory (through a symlink, an 8.3 name, or
// in WSL or Git Bash form) finds the clone it is in. It only reads file
// metadata. Windows junctions are not resolved, here or in Root.
func Canonical(dir string) string { return canonical(native(dir, "")) }

// canonical resolves symlinks and short names on the longest existing prefix
// of p, so a file that doesn't exist yet still maps to its real directory.
func canonical(p string) string {
	p = filepath.Clean(p)
	var tail []string
	for cur := p; ; {
		if resolved, err := filepath.EvalSymlinks(cur); err == nil {
			resolved = longPath(resolved)
			if abs, err := filepath.Abs(resolved); err == nil {
				resolved = abs
			}
			slices.Reverse(tail)
			return filepath.Join(append([]string{resolved}, tail...)...)
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return p
		}
		tail = append(tail, filepath.Base(cur))
		cur = parent
	}
}

// samePath compares path prefixes the way the platform's filesystem does by default.
func samePath(a, b string) bool {
	if runtime.GOOS == "windows" || runtime.GOOS == "darwin" {
		return strings.EqualFold(a, b)
	}
	return a == b
}

// native turns the POSIX spellings a Windows build can be handed into a
// Windows path: /mnt/c/... from WSL and /c/... from Git Bash become C:\...,
// and any other rooted path with no drive letter lands on cwd's drive, as
// Windows itself reads it. Go doesn't count such a path as absolute, so
// without this it would be joined to cwd and look like a file in the clone.
func native(p, cwd string) string {
	if runtime.GOOS != "windows" || p == "" {
		return p
	}
	p = plainName(p, cwd)
	if p == "" || !os.IsPathSeparator(p[0]) || (len(p) > 1 && os.IsPathSeparator(p[1])) {
		return p // relative, has a drive letter, or UNC
	}
	rest := strings.TrimPrefix(filepath.ToSlash(p), "/mnt")
	if len(rest) >= 2 && isDriveLetter(rest[1]) && (len(rest) == 2 || rest[2] == '/') {
		return strings.ToUpper(rest[1:2]) + `:\` + filepath.FromSlash(strings.TrimPrefix(rest[2:], "/"))
	}
	return filepath.VolumeName(cwd) + filepath.FromSlash(p)
}

// plainName undoes the longer names Windows has for a file, each of which would
// get past the lease on it: \\?\C:\a.go, C:a.go from a working directory on C:, and
// a.go::$DATA or src::$INDEX_ALLOCATION\a.go, which name a stream.
func plainName(p, cwd string) string {
	if !strings.ContainsAny(p, ":?") && !strings.HasPrefix(filepath.ToSlash(p), "//./") {
		return p
	}
	full := filepath.FromSlash(p)
	for _, device := range []string{`\\?\`, `\\.\`} {
		rest, ok := strings.CutPrefix(full, device)
		switch {
		case !ok:
		case len(rest) > 1 && isDriveLetter(rest[0]) && rest[1] == ':':
			full = rest
		case len(rest) > 4 && strings.EqualFold(rest[:4], `UNC\`):
			full = `\\` + rest[4:]
		}
	}
	vol := filepath.VolumeName(full)
	names := strings.Split(full[len(vol):], `\`)
	for i, name := range names {
		names[i], _, _ = strings.Cut(name, ":")
	}
	rest := strings.Join(names, `\`)
	if vol != "" && !filepath.IsAbs(full) && strings.EqualFold(vol, filepath.VolumeName(cwd)) {
		return rest
	}
	return vol + rest
}

func isDriveLetter(c byte) bool { return 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' }

func run(dir string, args ...string) (string, error) { return runTimeout(dir, Timeout, args...) }

func runTimeout(dir string, timeout time.Duration, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	// mora runs git on its own account while the user or an agent works in the
	// clone. It must not hold the index lock they need (git status takes it to
	// save refreshed file times), or ask for a password in a window of its own.
	cmd.Env = append(os.Environ(), "GIT_OPTIONAL_LOCKS=0", "GIT_TERMINAL_PROMPT=0", "GCM_INTERACTIVE=0", "LC_ALL=C")
	// Killing git at the timeout isn't enough: a helper it started (ssh, a
	// credential manager) can hold the output pipes open, and Run would wait.
	cmd.WaitDelay = time.Second
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		switch {
		case ctx.Err() != nil:
			msg = fmt.Sprintf("timed out after %s", timeout)
		case msg == "":
			msg = err.Error()
		}
		return stdout.String(), fmt.Errorf("git %s: %s", subcommand(args), msg)
	}
	return stdout.String(), nil
}

// subcommand finds what git was asked to do behind its own options.
func subcommand(args []string) string {
	for i := 0; i < len(args); i++ {
		if args[i] == "-c" {
			i++
		} else if !strings.HasPrefix(args[i], "-") {
			return args[i]
		}
	}
	return ""
}
