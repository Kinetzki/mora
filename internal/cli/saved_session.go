package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"mora/internal/api"
	"mora/internal/client"
	"mora/internal/hub"
)

const (
	saveEvery = 10 * time.Second // what a crash can lose
	// savedFor is how long after its last sign of life a session can go on. What
	// it knew has run out by then.
	savedFor = 24 * time.Hour
)

// savedSession is what a clone's hub keeps on disk, so that a new one can go on
// with its session after a restart, a crash or a reboot.
type savedSession struct {
	SavedAt time.Time       `json:"savedAt"`
	Args    []string        `json:"args"` // the flags of its mora host
	Port    int             `json:"port"`
	Hub     json.RawMessage `json:"hub"`
	// HandedOver says that the hub wrote this as it stopped, so nothing is missing.
	HandedOver bool `json:"handedOver,omitempty"`
}

// hubFile is where the hub of the clone at root keeps something.
func hubFile(env *Env, root, ext string) string {
	base := strings.TrimSuffix(filepath.Base(client.ForRoot(env.Home, root).Path()), ".json")
	return filepath.Join(env.Home, "hubs", base+ext)
}

// loadSavedSession returns the session that never ended here, or nil when there
// is none or it is too old to go on with.
func loadSavedSession(env *Env, root string) (*savedSession, error) {
	path := hubFile(env, root, ".session.json")
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var s savedSession
	if err := json.Unmarshal(data, &s); err != nil {
		return nil, fmt.Errorf("%s is damaged: %w", path, err)
	}
	if env.Now().Sub(s.SavedAt) > savedFor {
		return nil, nil
	}
	return &s, nil
}

func dropSavedSession(env *Env, root string) {
	if err := client.RemoveFile(hubFile(env, root, ".session.json")); err != nil {
		warnf(env, "couldn't remove the saved session: %v\n", err)
	}
}

// sessionSaver writes the hub's session whenever it changed.
type sessionSaver struct {
	env     *Env
	h       *hub.Hub
	path    string
	keep    savedSession
	failing bool
}

// save writes the session unless what is on disk says the same. Now and then it
// writes it all the same, or an idle session would look abandoned.
func (s *sessionSaver) save() {
	s.write(false)
}

// handOver writes the session for the hub that comes next, once nothing can
// change it any more.
func (s *sessionSaver) handOver() { s.write(true) }

func (s *sessionSaver) write(handOver bool) {
	data, err := s.h.Save()
	now := s.env.Now()
	if err == nil && !handOver && bytes.Equal(data, s.keep.Hub) && now.Sub(s.keep.SavedAt) < time.Hour {
		return
	}
	if err == nil {
		next := s.keep
		next.SavedAt, next.Hub, next.HandedOver = now, data, handOver
		var file []byte
		if file, err = json.Marshal(next); err == nil {
			err = client.ReplaceFile(s.path, file)
		}
		if err == nil {
			s.keep = next
		}
	}
	if err != nil && !s.failing {
		warnf(s.env, "couldn't save the session (%v): it won't survive a restart of the hub\n", err)
	}
	s.failing = err != nil
}

func (s *sessionSaver) run(ctx context.Context) {
	tick := time.NewTicker(saveEvery)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			s.save()
		}
	}
}

// flagsGiven writes the flags that were set the way a command line gives them,
// without those that only concern one start of the hub, or that the clone's
// agent configs keep and may have changed since.
func flagsGiven(fs *flag.FlagSet) []string {
	var out []string
	fs.Visit(func(f *flag.Flag) {
		if !slices.Contains([]string{"foreground", "ready-file", "new", "claude-mcp", "claude-wake"}, f.Name) {
			out = append(out, "--"+f.Name+"="+f.Value.String())
		}
	})
	return out
}

// runRestart serves mora restart: a new hub takes over from the running one, or
// from one that died, and goes on with its session. Nobody has to join again.
func runRestart(ctx context.Context, env *Env, args []string) error {
	if _, err := parseFlags(newFlags(env, "restart", ""), args); err != nil {
		return err
	}
	repo, _, err := openRepo(env)
	if err != nil {
		return err
	}
	sess, err := client.Find(env.Home, repo.Root)
	switch {
	case errors.Is(err, client.ErrNoSession): // the hub may have died after its session file was cleared
	case err != nil:
		return err
	case !sess.Host:
		return fmt.Errorf("%s hosts this session, so only they can restart it", sess.HostName)
	default:
		if err := stopHub(ctx, env, sess.RepoRoot, sess); err != nil {
			return err
		}
		if repo.Root != sess.RepoRoot { // a work tree inside the clone, which hosts no session of its own
			repo.Root = sess.RepoRoot
			inClone := *env
			inClone.Getwd = func() (string, error) { return repo.Root, nil }
			env = &inClone
		}
	}
	last, err := loadSavedSession(env, repo.Root)
	if err != nil {
		return err
	}
	if last == nil {
		return errors.New("there is no session here to go on with. Start one with mora host")
	}
	return runHost(ctx, env, nil)
}

// stopHub has a running hub make way, and returns once it has written its session
// for the next one. A dead hub left what it saved last.
func stopHub(ctx context.Context, env *Env, root string, sess *client.Session) error {
	err := sess.Client(requestTimeout).Do(ctx, http.MethodPost, "/v1/admin/stop", api.Empty{}, nil)
	switch {
	case client.IsUnreachable(err) && !listening(ctx, sess.HubURL), client.IsSessionGone(err):
		return nil
	case errors.Is(olderHost(err), errOlderHost):
		return errors.New("the running hub is of an older mora, which can't hand its session over. End it once with mora end, then start a new one with mora host: from then on mora restart keeps everything")
	case err != nil:
		return err
	}
	for range 100 {
		// It stops listening before the last requests are answered, and only then
		// writes the session.
		if saved, err := loadSavedSession(env, root); err == nil && saved != nil && saved.HandedOver && !listening(ctx, sess.HubURL) {
			return nil
		}
		select {
		case <-ctx.Done():
			return errSilent
		case <-time.After(100 * time.Millisecond):
		}
	}
	return fmt.Errorf("the running hub was asked to stop but didn't hand its session over; see its log: %s", hubFile(env, root, ".log"))
}
