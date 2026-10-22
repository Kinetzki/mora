package cli

import (
	"bufio"
	"bytes"
	"strings"
	"testing"

	"vibe-team/internal/gitx"
)

// emptyRepo is a freshly initialized repository with no commits.
func emptyRepo(t *testing.T) *person {
	t.Helper()
	p := &person{t: t, name: "solo", root: t.TempDir(), home: t.TempDir()}
	gitCmd(t, p.root, "init", "-q", "-b", "main")
	configUser(t, p.root, "solo")
	return p
}

func TestHostAndJoinExplainAMissingFirstCommit(t *testing.T) {
	p := emptyRepo(t)

	code, _, errOut := p.run("", "host", "--listen", "127.0.0.1", "--port", "0", "--agents", "none")
	if code != ExitError || !strings.Contains(errOut, "no commits yet") || strings.Contains(errOut, "ambiguous argument") {
		t.Fatalf("host: exit %d, %q; want a plain explanation, not git's output", code, errOut)
	}
	code, _, errOut = p.run("", "join", "http://127.0.0.1:1/j/code", "--agents", "none")
	if code != ExitError || !strings.Contains(errOut, "Clone the host's repository") {
		t.Fatalf("join: exit %d, %q; want a hint to clone", code, errOut)
	}
}

func TestInitAsksAboutTheFirstCommitBeforeAnythingElse(t *testing.T) {
	t.Run("hosting, declined", func(t *testing.T) {
		p := emptyRepo(t)
		code, out, errOut := p.run("1\n2\n", "init")
		if code != ExitError || !strings.Contains(out, "no commits yet") || !strings.Contains(errOut, "no commits yet") {
			t.Fatalf("exit %d\nstdout: %s\nstderr: %s", code, out, errOut)
		}
		if strings.Contains(out, "Your name") {
			t.Fatal("init asked more questions before dealing with the missing commit")
		}
		if (&gitx.Repo{Root: p.root}).HasCommits() {
			t.Fatal("a commit was made although the user declined")
		}
	})
	t.Run("joining", func(t *testing.T) {
		p := emptyRepo(t)
		code, out, errOut := p.run("2\n", "init")
		if code != ExitError || !strings.Contains(errOut, "Clone the host's repository") || strings.Contains(out, "Paste the invite link") {
			t.Fatalf("exit %d\nstdout: %s\nstderr: %s", code, out, errOut)
		}
	})
}

func TestFirstCommitCreatesAnEmptyCommit(t *testing.T) {
	p := emptyRepo(t)
	repo := &gitx.Repo{Root: p.root}
	var out bytes.Buffer
	prompt := &linePrompter{in: bufio.NewReader(strings.NewReader("\n")), out: &out}
	var stdout syncBuffer

	if err := firstCommit(p.env("", &stdout, &syncBuffer{}), repo, prompt, true); err != nil {
		t.Fatal(err)
	}
	if !repo.HasCommits() {
		t.Fatal("no commit was created")
	}
	if dirty, _ := repo.Dirty(); len(dirty) != 0 {
		t.Fatalf("the first commit should be empty and touch nothing, dirty: %v", dirty)
	}
	if _, err := repo.Fingerprint(); err != nil {
		t.Fatalf("still can't fingerprint: %v", err)
	}
	if !strings.Contains(stdout.String(), "git push") {
		t.Fatalf("output %q should say to push the commit", stdout.String())
	}
}

func TestLinePrompterIgnoresABOM(t *testing.T) {
	var out bytes.Buffer
	p := &linePrompter{in: bufio.NewReader(strings.NewReader("\xef\xbb\xbf2\n")), out: &out}
	if i, err := p.Select("pick", []option{{Label: "a"}, {Label: "b"}}, 0); err != nil || i != 1 {
		t.Fatalf("Select = %d, %v; a BOM before the first answer must not make it invalid", i, err)
	}
}
