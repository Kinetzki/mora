package cli

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/user"
	"runtime"
	"slices"
	"strconv"
	"time"

	"mora/internal/adapters"
	"mora/internal/api"
	"mora/internal/client"
	"mora/internal/gitx"
	"mora/internal/hub"
	"mora/internal/lanaddr"
	"mora/internal/state"
)

const defaultPort = 7420

// mora identifies a project by its first commit, so a repository needs one
// before it can host or join a session.
var (
	errNoCommitsHost = errors.New("this repository has no commits yet. mora identifies a project by its first commit, " +
		"and teammates clone from it. Make one and push it (git commit --allow-empty -m \"Initial commit\", then git push), then run this again")
	errNoCommitsJoin = errors.New("this clone has no commits, so it can't be the host's repository. " +
		"Clone the host's repository (git clone <url>), then join from inside that clone")
)

func runHost(ctx context.Context, env *Env, args []string) error {
	fs := newFlags(env, "host", "[flags]")
	name := fs.String("name", "", "your display name (default: git user.name)")
	listen := fs.String("listen", "", "address teammates connect to (default: your LAN address; 127.0.0.1 for this machine only)")
	port := fs.Int("port", defaultPort, "port to listen on (0 picks any free one). Without it, the next free port is used when this one is taken")
	crossBranch := fs.String("cross-branch", "deny", "files held on another branch: deny, or warn and allow")
	integration := fs.String("integration", "", "branch work merges into (default: the remote's default branch)")
	inviteTTL := fs.Duration("invite-ttl", hub.DefaultInviteTTL, "how long the invite link works")
	inviteUses := fs.Int("invite-uses", 0, "how many people may join with the link (0: any number)")
	idleTTL := fs.Duration("idle-ttl", state.DefaultConfig().ActiveTTL, "idle time before the files of an agent that is at work are let go")
	parkedTTL := fs.Duration("parked-ttl", state.DefaultConfig().ParkedTTL, "how long uncommitted changes nobody is working on keep a file blocked for teammates")
	agents := fs.String("agents", "auto", "agents to wire on this machine: auto, none, or a list like claude,codex")
	noRehydrate := fs.Bool("no-rehydrate", false, "don't protect the files you already have modified")
	claude := claudeFlags(fs)
	fresh := fs.Bool("new", false, "start a new session, even if the last one here never ended")
	foreground := fs.Bool("foreground", false, "run the hub in this terminal until Ctrl+C, instead of in the background")
	readyFile := fs.String("ready-file", "", "internal: where a background hub reports that it is up")
	if _, err := parseFlags(fs, args); err != nil {
		return err
	}
	repo, _, err := openRepo(env)
	if err != nil {
		return err
	}
	if err := refuseIfJoined(ctx, env, repo); err != nil {
		return err
	}
	var last *savedSession
	if !*fresh {
		if last, err = loadSavedSession(env, repo.Root); err != nil {
			warnf(env, "mora: can't go on with the last session here (%v), so this starts a new one\n", err)
		}
	}
	portPicked := false
	seesPort := func(f *flag.Flag) { portPicked = portPicked || f.Name == "port" }
	fs.Visit(seesPort)
	if last != nil { // as it was started, but for what is said anew
		portNow := portPicked
		for _, given := range [][]string{last.Args, args} {
			if _, err := parseFlags(fs, given); err != nil {
				return err
			}
		}
		// The links and everyone's clone name the port it had, so that is the one
		// to try first unless another is asked for now.
		if fs.Visit(seesPort); !portNow && (!portPicked || *port == 0) {
			*port, portPicked = last.Port, false
		}
	}
	if err := claude.check(); err != nil {
		return err
	}
	if err := cmp.Or(checkLasts("idle-ttl", *idleTTL), checkLasts("parked-ttl", *parkedTTL), checkLasts("invite-ttl", *inviteTTL), checkCount("invite-uses", *inviteUses)); err != nil {
		return err
	}
	cfg := state.DefaultConfig()
	switch *crossBranch {
	case "deny":
	case "warn":
		cfg.CrossBranch = state.CrossBranchWarn
	default:
		return usagef("--cross-branch must be deny or warn")
	}
	cfg.ActiveTTL, cfg.ParkedTTL = *idleTTL, *parkedTTL

	if !repo.HasCommits() {
		return errNoCommitsHost
	}
	fingerprint, err := repo.Fingerprint()
	if err != nil {
		return err
	}
	shared, ownShared, err := sharedFiles(repo.Root)
	if err != nil {
		return err
	}
	cfg.Shared = shared
	if *name == "" {
		*name = defaultName(repo)
	}
	if *integration == "" {
		*integration = repo.IntegrationBranch()
	}
	ip, err := listenIP(*listen)
	if err != nil {
		return err
	}
	if !*foreground {
		return hostInBackground(ctx, env, repo, args, *agents, *claude, *noRehydrate)
	}

	addrs := []string{ip.String()}
	if !ip.IsLoopback() {
		addrs = append(addrs, "127.0.0.1")
	}
	listeners, err := hubListeners(addrs, *port, portPicked)
	if err != nil {
		return err
	}
	actualPort := listeners[0].Addr().(*net.TCPAddr).Port

	publicURL := fmt.Sprintf("http://%s:%d", ip, actualPort)
	hubConfig := hub.Config{State: cfg, RepoFingerprint: fingerprint, IntegrationBranch: *integration, PublicURL: publicURL, Version: Version,
		Now: func() time.Time { return env.Now().Round(0) }}
	var h *hub.Hub
	var token string
	moved := false
	if last != nil {
		if h, moved, err = hub.Load(hubConfig, last.Hub); err != nil {
			warnf(env, "mora: can't go on with the last session here (%v), so this starts a new one\n", err)
			h, last = nil, nil
		}
	}
	if last != nil {
		if before, err := client.Find(env.Home, repo.Root); err == nil {
			token = before.Token
		}
		token, *name = h.HostToken(token), h.HostName()
		if env.AgentAlive != nil {
			h.EndHostAgents(func(id string) bool { return !env.AgentAlive(id) })
		}
	} else {
		h = hub.New(hubConfig)
		if token, err = h.AddHost(*name, repo.Root); err != nil {
			closeAll(listeners)
			return err
		}
	}
	srv := &http.Server{Handler: h.Handler(), ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second, WriteTimeout: 30 * time.Second, IdleTimeout: time.Minute}
	for _, ln := range listeners {
		go srv.Serve(ln) // returns http.ErrServerClosed on shutdown
	}

	sess := client.ForRoot(env.Home, repo.Root)
	sess.HubURL = fmt.Sprintf("http://127.0.0.1:%d", actualPort)
	sess.Token, sess.Name, sess.Host, sess.HostName = token, *name, true, *name
	sess.SessionID, sess.Fingerprint, sess.JoinedAt = h.SessionID(), fingerprint, env.Now()
	sess.CrossBranch, sess.IntegrationBranch = cfg.CrossBranch.String(), *integration
	if err := sess.Save(); err != nil {
		srv.Close()
		return err
	}

	code, expires := h.NewInvite(*inviteTTL, *inviteUses)
	info := hostInfo{
		SessionID: h.SessionID(), Name: *name, Root: repo.Root,
		PublicURL: publicURL, LocalPort: actualPort, LAN: !ip.IsLoopback(),
		CrossBranch: cfg.CrossBranch.String(), Integration: *integration, Shared: ownShared,
		InviteURL: h.InviteURL(code), InviteExpires: expires, WentOn: last != nil, Moved: moved,
	}
	saver := &sessionSaver{env: env, h: h, path: hubFile(env, repo.Root, ".session.json"), keep: savedSession{Args: flagsGiven(fs), Port: actualPort}}
	saver.save()
	if *readyFile != "" {
		// A background hub: the mora host that started it does the rest, in
		// the user's terminal.
		if err := writeReady(*readyFile, info); err != nil {
			srv.Close()
			sess.Remove()
			return err
		}
	} else {
		claimModified(ctx, env, sess, repo, *noRehydrate) // before anyone can have the invite link
		printHostBanner(env, info)
		installIntegrations(env, sess, repo, *agents, *claude, true)
		printf(env, "\n%s\n", env.out().dim("Press Ctrl+C to end the session. Activity:"))
	}

	sweepCtx, stopSweep := context.WithCancel(ctx)
	defer stopSweep()
	go h.Sweep(sweepCtx, 5*time.Second)
	saved := make(chan struct{})
	go func() { defer close(saved); saver.run(sweepCtx) }()

	_, seen := h.ConsoleFeed(0) // the banner already covers what happened so far
	printNew := func() {
		var events []api.Event
		events, seen = h.ConsoleFeed(seen)
		for _, e := range events {
			printf(env, "%s\n", eventLine(env.out(), e))
		}
	}
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	goesOn := false
wait:
	for {
		select {
		case <-ctx.Done():
			break wait
		case <-h.Done():
			break wait
		case <-h.Stopped():
			goesOn = true
			break wait
		case <-tick.C:
			printNew()
		}
	}
	if !goesOn {
		h.End()
	}
	printNew()
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = srv.Shutdown(shutdownCtx) // in-flight requests of an ended session get 410; nothing else to do on error
	stopSweep()
	<-saved
	if goesOn {
		saver.handOver()
		printf(env, "This hub stopped so that another can go on with the session.\n")
		return nil
	}
	dropSavedSession(env, repo.Root)
	if err := sess.Remove(); err != nil {
		warnf(env, "couldn't remove the session file %s: %v\n", sess.Path(), err)
	}
	printf(env, "Session ended. Teammates' agents now edit without coordination until a new session starts.\n")
	return nil
}

// hostInfo is what a starting hub tells whoever shows its banner: the same
// process, or the mora host that started it in the background.
type hostInfo struct {
	SessionID     string    `json:"sessionId"`
	Name          string    `json:"name"`
	Root          string    `json:"root"`
	PublicURL     string    `json:"publicUrl"`
	LocalPort     int       `json:"localPort"`
	LAN           bool      `json:"lan"`
	CrossBranch   string    `json:"crossBranch"`
	Integration   string    `json:"integration"`
	Shared        int       `json:"shared"` // how many patterns .mora.json added
	InviteURL     string    `json:"inviteUrl"`
	InviteExpires time.Time `json:"inviteExpires"`
	WentOn        bool      `json:"wentOn"` // with the session that was here before
	Moved         bool      `json:"moved"`  // to another address than that one had
}

func printHostBanner(env *Env, info hostInfo) {
	s := env.out()
	printf(env, "%s\n", s.green("mora session "+info.SessionID+" is running."))
	if info.WentOn {
		printf(env, "  It goes on where it was: people, files, tasks, roles, turns and messages are kept.\n")
	}
	if info.Moved {
		printf(env, "  %s\n", s.yellow("Its address changed, so teammates have to join again with the link below."))
	}
	printf(env, "  Host:          %s (%s)\n", s.bold(info.Name), info.Root)
	printf(env, "  Listening on:  %s", info.PublicURL)
	if info.LAN {
		printf(env, " (LAN) and http://127.0.0.1:%d (this machine)", info.LocalPort)
	}
	printf(env, "\n  Cross-branch:  %s    Integration branch: %s\n", info.CrossBranch, info.Integration)
	printf(env, "  Never locked:  lockfiles and generated files")
	if info.Shared > 0 {
		printf(env, ", adjusted by %d pattern(s) in %s", info.Shared, repoConfigName)
	}
	printf(env, "\n\n")
	printf(env, "Share this invite link with teammates (works until %s):\n  %s\n", info.InviteExpires.Local().Format("Jan 2 15:04"), s.bold(s.cyan(info.InviteURL)))
	printf(env, "Each teammate runs this inside their clone of the repo:\n  %s\n\n", s.cyan("mora join "+info.InviteURL))
	printf(env, "%s\n", s.yellow("This is plain HTTP: use it only on a network you trust, or over a VPN."))
	if runtime.GOOS == "windows" && info.LAN {
		printf(env, "%s\n", s.yellow("If teammates can't connect, allow mora through Windows Defender Firewall for Private networks."))
	}
}

// writeReady reports a background hub's details to the mora host that
// started it. The rename makes the file appear complete or not at all.
func writeReady(path string, info hostInfo) error {
	data, err := json.Marshal(info)
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func listenIP(listen string) (net.IP, error) {
	if listen != "" {
		ip := net.ParseIP(listen)
		if ip == nil || ip.To4() == nil {
			return nil, usagef("--listen must be an IPv4 address such as 192.168.1.20 or 127.0.0.1")
		}
		if ip.IsUnspecified() {
			return nil, usagef("--listen 0.0.0.0 would expose the hub on every network; give the one address teammates use")
		}
		return ip.To4(), nil
	}
	cands, err := lanaddr.Candidates()
	if err != nil {
		return nil, err
	}
	best, err := lanaddr.Pick(cands)
	if err != nil {
		return nil, err
	}
	return best.IP, nil
}

// hubListeners opens the hub's port on every address. Each session on a
// machine needs a port of its own, so unless the user picked this one, a taken
// port means the next free one.
func hubListeners(addrs []string, port int, picked bool) ([]net.Listener, error) {
	listeners, err := listenOn(addrs, port)
	if err == nil {
		return listeners, nil
	}
	if picked {
		return nil, fmt.Errorf("%w; pick another --port, or leave it out to get a free one", err)
	}
	for next := port + 1; next <= port+20; next++ {
		if listeners, nextErr := listenOn(addrs, next); nextErr == nil {
			return listeners, nil
		}
	}
	return nil, fmt.Errorf("%w, nor on the 20 ports after it; pick one with mora host --port", err)
}

// listenOn opens the same port on every address, or on none.
func listenOn(addrs []string, port int) ([]net.Listener, error) {
	var listeners []net.Listener
	for _, addr := range addrs {
		ln, err := net.Listen("tcp", net.JoinHostPort(addr, strconv.Itoa(port)))
		if err != nil {
			closeAll(listeners)
			return nil, fmt.Errorf("can't listen on %s:%d (%w)", addr, port, err)
		}
		listeners = append(listeners, ln)
		port = ln.Addr().(*net.TCPAddr).Port // port 0 became a real one, which the next address must share
	}
	return listeners, nil
}

func closeAll(ls []net.Listener) {
	for _, l := range ls {
		l.Close()
	}
}

func defaultName(repo *gitx.Repo) string {
	if n := repo.UserName(); n != "" {
		return n
	}
	if u, err := user.Current(); err == nil && u.Username != "" {
		return u.Username
	}
	return "host"
}

// refuseIfJoined stops a second host or join in a clone whose session is
// still alive; a dead one is simply replaced.
func refuseIfJoined(ctx context.Context, env *Env, repo *gitx.Repo) error {
	sess, err := client.Find(env.Home, repo.Root)
	if err != nil || sess.Ended {
		return nil
	}
	var st api.StatusResponse
	if err := sess.Client(2*time.Second).Do(ctx, http.MethodGet, "/v1/status", nil, &st); err != nil {
		return nil
	}
	if sess.Host {
		return fmt.Errorf("this clone is already hosting session %s. To restart its hub and keep everything: mora restart. To end it for everyone: mora end", st.SessionID)
	}
	return fmt.Errorf("this clone already joined session %s hosted by %s; run mora leave first", st.SessionID, st.HostName)
}

func runJoin(ctx context.Context, env *Env, args []string) error {
	fs := newFlags(env, "join", "<invite-link> [flags]")
	name := fs.String("name", "", "your display name (default: git user.name)")
	agents := fs.String("agents", "auto", "agents to wire: auto, none, or a list like claude,codex")
	noRehydrate := fs.Bool("no-rehydrate", false, "don't protect the files you already have modified")
	claude := claudeFlags(fs)
	pos, err := parseFlags(fs, args)
	if err != nil {
		return err
	}
	if err := claude.check(); err != nil {
		return err
	}
	if len(pos) != 1 {
		return usagef("usage: mora join <invite-link>")
	}
	base, code, err := client.ParseInvite(pos[0])
	if err != nil {
		return usagef("%v", err)
	}
	repo, _, err := openRepo(env)
	if err != nil {
		return err
	}
	if !repo.HasCommits() {
		return errNoCommitsJoin
	}
	fingerprint, err := repo.Fingerprint()
	if err != nil {
		return err
	}
	if err := refuseIfJoined(ctx, env, repo); err != nil {
		return err
	}
	if *name == "" {
		*name = defaultName(repo)
	}

	var resp api.JoinResponse
	req := api.JoinRequest{Invite: code, Name: *name, RepoFingerprint: fingerprint, RepoRoot: repo.Root, ClientVersion: Version}
	if err := client.New(base, "", requestTimeout).Do(ctx, http.MethodPost, "/v1/join", req, &resp); err != nil {
		var apiErr *client.Error
		if errors.As(err, &apiErr) && apiErr.Code == api.ErrorCodeConflict {
			return fmt.Errorf("%s (try --name if the name is taken)", apiErr.Message)
		}
		return err
	}
	sess := client.ForRoot(env.Home, repo.Root)
	sess.HubURL, sess.Token, sess.Name, sess.SessionID = base, resp.Token, resp.Name, resp.SessionID
	sess.RepoRoot, sess.Fingerprint, sess.HostName, sess.JoinedAt = repo.Root, fingerprint, resp.HostName, env.Now()
	sess.CrossBranch, sess.IntegrationBranch = resp.CrossBranch, resp.IntegrationBranch
	if err := sess.Save(); err != nil {
		return err
	}
	dropSavedSession(env, repo.Root) // one hosted here before is over with this
	printf(env, "%s hosted by %s as %s.\n", env.out().green("Joined session "+resp.SessionID), env.out().bold(resp.HostName), env.out().bold(resp.Name))
	printf(env, "Cross-branch edits: %s. Integration branch: %s.\n", resp.CrossBranch, resp.IntegrationBranch)

	claimModified(ctx, env, sess, repo, *noRehydrate)
	installIntegrations(env, sess, repo, *agents, *claude, true)
	printf(env, "\nRestart any agent sessions that are already running so they load the new MCP server and hooks.\n")
	return nil
}

// claimModified claims the files this clone already has modified, and those
// edited while an earlier hub was unreachable, so work in progress is protected
// from the moment of hosting or joining (or rejoining after the host
// restarted). With skip it claims nothing and forgets the offline edits, or
// the first hook would claim them after all.
func claimModified(ctx context.Context, env *Env, sess *client.Session, repo *gitx.Repo, skip bool) {
	offline, err := sess.Offline(client.MaxOffline)
	if err != nil {
		warnf(env, "couldn't read the files edited while the hub was unreachable: %v\n", err)
	}
	if skip || rehydrate(ctx, env, sess, repo, offline.Paths) {
		if err := sess.DropOffline(offline); err != nil {
			warnf(env, "couldn't clear the files edited while the hub was unreachable: %v\n", err)
		}
	}
}

// rehydrate reports whether the hub took all of them.
func rehydrate(ctx context.Context, env *Env, sess *client.Session, repo *gitx.Repo, extra []string) bool {
	dirty, err := repo.Dirty()
	if err != nil {
		warnf(env, "couldn't list modified files: %v\n", err)
		return false
	}
	// What mora install wrote shows up as modified too; it isn't the
	// developer's work, and every teammate's clone has the same files.
	dirty = slices.DeleteFunc(dirty, adapters.Managed)
	work := []filesAt{{place{repo: repo}, dirty}}
	for _, at := range locate(repo, repo.Root, extra) {
		if at.name == "" {
			work[0].paths = append(work[0].paths, slices.DeleteFunc(at.paths, func(p string) bool { return slices.Contains(dirty, p) })...)
		} else {
			work = append(work, at)
		}
	}
	total, claimed, conflicts := 0, 0, 0
	for _, at := range work {
		total += len(at.paths)
	}
	for _, at := range work {
		branch := at.repo.Branch()
		for chunk := range slices.Chunk(at.paths, maxHookPaths) {
			var resp api.HookResponse
			if resp, err = at.post(ctx, sess.Client(requestTimeout), "post-edit", api.HookRequest{Agent: "rehydrate", Branch: branch, Paths: chunk}); err != nil {
				break
			}
			for _, pr := range resp.Paths {
				switch pr.Outcome {
				case "conflict":
					conflicts++
					for _, h := range pr.Holders {
						printf(env, "  %s %s is modified here but %s holds it on %s (%q)\n", env.out().red("CONFLICT:"), pr.Path, h.Name, h.Branch, h.Intent)
					}
				case "shared": // nobody can hold it
				default:
					claimed++
				}
			}
		}
		if err != nil {
			warnf(env, "couldn't claim all of your %d modified files: %v\n", total, err)
			break
		}
	}
	if err == nil && claimed+conflicts == 0 {
		return true
	}
	printf(env, "%d file(s) you already have modified are off limits to teammates until you commit them.", claimed)
	if conflicts > 0 {
		printf(env, " %d conflict(s) above: coordinate with the holder before continuing.", conflicts)
	}
	printf(env, "\n")
	return err == nil
}

func runLeave(ctx context.Context, env *Env, args []string) error {
	if _, err := parseFlags(newFlags(env, "leave", ""), args); err != nil {
		return err
	}
	sess, _, _, err := joined(env)
	if err != nil {
		return err
	}
	if sess.Host {
		return fmt.Errorf("you are hosting; end the session with mora end")
	}
	err = sess.Client(requestTimeout).Do(ctx, http.MethodPost, "/v1/leave", nil, nil)
	left := "Left the session. Your files were released."
	switch {
	case client.IsUnreachable(err):
		left = "Left the session."
		warnf(env, "The hub is unreachable; your leases there will expire on their own.\n")
	case client.IsSessionGone(err):
		left = "That session was over already. This clone has left it."
	case err != nil:
		return err
	}
	if err := sess.Remove(); err != nil {
		return err
	}
	printf(env, "%s\n", left)
	return nil
}

func runKick(ctx context.Context, env *Env, args []string) error {
	pos, err := parseFlags(newFlags(env, "kick", "<name>"), args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return usagef("usage: mora kick <name>")
	}
	sess, _, _, err := joined(env)
	if err != nil {
		return err
	}
	var resp api.KickResponse
	if err := sess.Client(requestTimeout).Do(ctx, http.MethodPost, "/v1/admin/kick", api.KickRequest{Name: pos[0]}, &resp); err != nil {
		return err
	}
	printf(env, "Removed %s; their files were released.\n", pos[0])
	if resp.InvitesRevoked > 0 {
		printf(env, "Open invite links were revoked, so the one they joined with no longer works. Make a new one with: %s\n", env.out().cyan("mora invite"))
	}
	return nil
}

func runEnd(ctx context.Context, env *Env, args []string) error {
	if _, err := parseFlags(newFlags(env, "end", ""), args); err != nil {
		return err
	}
	sess, _, _, err := joined(env)
	if err != nil {
		return err
	}
	err = sess.Client(requestTimeout).Do(ctx, http.MethodPost, "/v1/admin/end", nil, nil)
	died := client.IsUnreachable(err) && !listening(ctx, sess.HubURL) && ctx.Err() == nil
	if sess.Host && (died || client.IsSessionGone(err)) {
		// The hub is gone (killed, or the machine restarted): only its
		// session file is left, and it would make this clone look joined.
		// Another project's hub may have its port by now, and doesn't know
		// this token. A hub that is slow, or a request cut short by Ctrl+C,
		// keeps the file: removing it would leave a running hub nothing can stop.
		dropSavedSession(env, sess.RepoRoot)
		if err := sess.Remove(); err != nil {
			return err
		}
		printf(env, "The hub wasn't running any more; cleared this clone's session.\n")
		return nil
	}
	if err != nil {
		return err
	}
	printf(env, "%s\n", env.out().green("Session ended."))
	return nil
}

// listening reports whether anything accepts connections at hubURL: a hub
// that answers too slowly still does, a dead one doesn't.
func listening(ctx context.Context, hubURL string) bool {
	u, err := url.Parse(hubURL)
	if err != nil {
		return false
	}
	conn, err := (&net.Dialer{Timeout: time.Second}).DialContext(ctx, "tcp", u.Host)
	if err != nil {
		return false
	}
	conn.Close()
	return true
}

func runInvite(ctx context.Context, env *Env, args []string) error {
	fs := newFlags(env, "invite", "[--expires 8h] [--uses N] [--revoke ID|all]")
	expires := fs.Duration("expires", hub.DefaultInviteTTL, "how long the link works")
	uses := fs.Int("uses", 0, "how many people may join with it (0: any number)")
	revoke := fs.String("revoke", "", "revoke an invite by its code or first 6 characters, or all")
	if _, err := parseFlags(fs, args); err != nil {
		return err
	}
	if err := cmp.Or(checkLasts("expires", *expires), checkCount("uses", *uses)); err != nil {
		return err
	}
	sess, _, _, err := joined(env)
	if err != nil {
		return err
	}
	c := sess.Client(requestTimeout)
	if *revoke != "" {
		if err := c.Do(ctx, http.MethodPost, "/v1/admin/invite", api.InviteRequest{Revoke: *revoke}, nil); err != nil {
			return err
		}
		printf(env, "Revoked.\n")
		return nil
	}
	var resp api.InviteResponse
	if err := c.Do(ctx, http.MethodPost, "/v1/admin/invite", api.InviteRequest{ExpiresSecs: int64(expires.Seconds()), Uses: *uses}, &resp); err != nil {
		return err
	}
	printf(env, "%s\n(works until %s; revoke with: mora invite --revoke %s)\n", resp.URL, resp.ExpiresAt.Local().Format("Jan 2 15:04"), resp.Code[:min(len(resp.Code), 6)])
	return nil
}

func runWhoami(_ context.Context, env *Env, args []string) error {
	fs := newFlags(env, "whoami", "[--json] [--token]")
	asJSON := fs.Bool("json", false, "print JSON")
	token := fs.Bool("token", false, "print only your token, for configuring an agent by hand")
	if _, err := parseFlags(fs, args); err != nil {
		return err
	}
	sess, _, _, err := joined(env)
	if err != nil {
		return err
	}
	switch {
	case *token:
		printf(env, "%s\n", sess.Token)
	case *asJSON:
		out := map[string]any{"name": sess.Name, "host": sess.Host, "hostName": sess.HostName, "sessionId": sess.SessionID,
			"hubUrl": sess.HubURL, "clone": sess.RepoRoot, "crossBranch": sess.CrossBranch, "integrationBranch": sess.IntegrationBranch}
		data, _ := json.MarshalIndent(out, "", "  ")
		printf(env, "%s\n", data)
	default:
		role := "guest of " + sess.HostName
		if sess.Host {
			role = "host"
		}
		printf(env, "%s (%s) in session %s\nHub:   %s\nClone: %s\n", sess.Name, role, sess.SessionID, sess.HubURL, sess.RepoRoot)
	}
	return nil
}
