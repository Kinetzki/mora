package cli

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"mora/internal/api"
	"mora/internal/client"
	"mora/internal/gitx"
	"mora/internal/hub"
)

// mcpCallTimeout bounds one forwarded tool call: connect, initialize, call.
const mcpCallTimeout = 10 * time.Second

// runMCP serves mora's MCP tools on stdin and stdout and forwards each call to
// this clone's hub. A project .mcp.json can then name one command for every
// developer: it holds no address or token, and because the session file is
// read on every call, rejoining a restarted host needs no agent restart.
// Stdout carries the protocol, so nothing else may print there.
func runMCP(ctx context.Context, env *Env, args []string) error {
	if _, err := parseFlags(newFlags(env, "mcp", ""), args); err != nil {
		return err
	}
	in := &stdinWithoutBOM{in: bufio.NewReader(env.Stdin), close: func() error { return nil }}
	if c, ok := env.Stdin.(io.Closer); ok {
		in.close = c.Close // unblocks the transport's reader when the session ends
	}
	err := serveMCP(ctx, env, &mcp.IOTransport{Reader: in, Writer: nopWriteCloser{env.Stdout}})
	if errors.Is(err, context.Canceled) {
		return nil // the agent closed the server
	}
	return err
}

// stdinWithoutBOM drops a UTF-8 byte order mark at the start of stdin:
// Windows PowerShell adds one when it pipes text to a program, and JSON
// rejects it.
type stdinWithoutBOM struct {
	in      *bufio.Reader
	close   func() error
	started bool
}

func (s *stdinWithoutBOM) Read(p []byte) (int, error) {
	if !s.started {
		s.started = true
		if r, _, err := s.in.ReadRune(); err == nil && r != 0xFEFF {
			s.in.UnreadRune()
		}
	}
	return s.in.Read(p)
}

func (s *stdinWithoutBOM) Close() error { return s.close() }

type nopWriteCloser struct{ io.Writer }

func (nopWriteCloser) Close() error { return nil }

func serveMCP(ctx context.Context, env *Env, t mcp.Transport) error {
	f := &mcpForwarder{env: env, agent: env.agentID()} // the agent that started this server, for its whole life
	return hub.NewMCPServer(hub.ToolHandlers{
		Claim:   forwardTool[hub.ClaimInput](f),
		Release: forwardTool[hub.ReleaseInput](f),
		Check:   forwardTool[hub.CheckInput](f),
		Plan:    forwardTool[hub.PlanInput](f),
		Task:    forwardTool[hub.StartTaskInput](f),
		Message: forwardTool[hub.MessageInput](f),
		Role:    forwardTool[hub.RoleInput](f),
	}).Run(ctx, t)
}

// mcpClone finds the clone the agent works in. Claude Code passes its project
// root in CLAUDE_PROJECT_DIR; other agents start the server inside the clone.
func mcpClone(env *Env) (string, error) {
	dir := env.Getenv("CLAUDE_PROJECT_DIR")
	if dir == "" {
		wd, err := env.Getwd()
		if err != nil {
			return "", err
		}
		dir = wd
	}
	repo, err := gitx.Open(dir)
	switch {
	case errors.Is(err, gitx.ErrNotRepo):
		return "", fmt.Errorf("%s isn't inside a git clone, so mora can't coordinate it", dir)
	case err != nil:
		return "", fmt.Errorf("can't tell which clone %s is in (%w), so this wasn't coordinated. Carry on, and try again with your next call", dir, err)
	}
	return repo.Root, nil
}

// forwardTool passes a call through to the hub as the agent sent it. In only
// declares the tool's input schema, which the hub checks again.
func forwardTool[In any](f *mcpForwarder) mcp.ToolHandlerFor[In, any] {
	return func(ctx context.Context, req *mcp.CallToolRequest, _ In) (*mcp.CallToolResult, any, error) {
		res, err := f.call(ctx, req.Params.Name, req.Params.Arguments)
		return res, nil, err
	}
}

type mcpForwarder struct {
	env   *Env
	agent string

	mu   sync.Mutex // an agent makes calls side by side
	root string     // of the work tree the agent was opened in; "" until git has said it
}

// opened finds that work tree on the first call that git answers. It can fail once,
// as on a machine that is still starting up.
func (f *mcpForwarder) opened() (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.root != "" {
		return f.root, nil
	}
	root, err := mcpClone(f.env)
	f.root = root
	return root, err
}

// call forwards one tool call. Its errors become tool errors the agent reads;
// they say to carry on, because coordination fails open.
func (f *mcpForwarder) call(ctx context.Context, name string, args json.RawMessage) (*mcp.CallToolResult, error) {
	root, err := f.opened()
	if err != nil {
		return nil, err
	}
	sess, err := client.Find(f.env.Home, root)
	switch {
	case errors.Is(err, client.ErrNoSession):
		return nil, errors.New("this clone isn't in a mora session, so nobody sees what you do here. Carry on without mora. If you haven't told your user yet, tell them once that mora init hosts or joins one")
	case err != nil:
		return nil, fmt.Errorf("can't read this clone's mora session: %w", err)
	case sess.Ended:
		return nil, errors.New("the mora session this clone joined has ended, so nobody sees what you do here. Carry on without mora. If you haven't told your user yet, tell them once that mora join <link> joins a new one")
	}

	clone := &gitx.Repo{Root: sess.RepoRoot}
	at, arguments := namedIn(clone, placeOf(clone, root), args)
	ctx, cancel := context.WithTimeout(ctx, mcpCallTimeout)
	defer cancel()
	transport := &mcp.StreamableClientTransport{
		Endpoint:             strings.TrimSuffix(sess.HubURL, "/") + "/mcp",
		HTTPClient:           &http.Client{Transport: hubAuth{token: sess.Token, agent: f.agent, tree: at.name, branch: at.repo.Branch(), wakes: f.env.startedAgain(clone, f.agent)}},
		MaxRetries:           -1,
		DisableStandaloneSSE: true, // one call per connection; the hub sends nothing unprompted
	}
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "mora-mcp", Version: Version}, nil).Connect(ctx, transport, nil)
	if err != nil {
		return nil, fmt.Errorf("can't reach the mora hub at %s (%v), so this wasn't coordinated. Carry on, and tell the user: mora doctor shows what's wrong", sess.HubURL, err)
	}
	defer cs.Close()
	res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: arguments})
	// The arguments passed the tool's schema here, and the hub reports a bad
	// value as a tool error, so invalid params means it has no such tool.
	var rpcErr *jsonrpc.Error
	if errors.As(err, &rpcErr) && rpcErr.Code == jsonrpc.CodeInvalidParams {
		return nil, fmt.Errorf("%s didn't run: %w", name, errOlderHost)
	}
	if err != nil {
		return nil, fmt.Errorf("the mora hub at %s didn't answer (%v), so this wasn't coordinated. Carry on, and tell the user", sess.HubURL, err)
	}
	return res, nil
}

// namedIn gives the files a call names the paths that the hooks give them, and
// returns the work tree they are in, or at when it names none. A session can move into
// a linked one after this server was started elsewhere, and then its absolute paths
// are all that says so. What names no file in the clone is for the hub to refuse.
func namedIn(clone *gitx.Repo, at place, args json.RawMessage) (place, any) {
	var call map[string]any
	if json.Unmarshal(args, &call) != nil || call == nil {
		return at, nil
	}
	cwd := at.repo.Root
	rename := func(arg any) any {
		p, _ := arg.(string)
		if p == "" || strings.HasSuffix(p, "/") || strings.HasSuffix(p, `\`) {
			return arg
		}
		tree, rel, ok := clone.Locate(cwd, p)
		if !ok {
			return arg
		}
		at = placeOf(clone, tree.Root)
		return rel
	}
	if paths, ok := call["paths"].([]any); ok {
		for i, p := range paths {
			paths[i] = rename(p)
		}
	}
	if file, ok := call["holder_of"]; ok {
		call["holder_of"] = rename(file)
	}
	return at, call
}

// hubAuth adds to every request to the hub the session token and what an MCP call
// can't say itself: the agent it is for, the work tree and its branch, and whether
// that agent is started again once files it was denied are free.
type hubAuth struct {
	token, agent, tree, branch string
	wakes                      bool
}

func (a hubAuth) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+a.token)
	if a.agent != "" {
		r.Header.Set(api.AgentHeader, a.agent)
	}
	if a.tree != "" {
		r.Header.Set(api.TreeHeader, url.PathEscape(a.tree))
	}
	if a.branch != "" {
		r.Header.Set(api.BranchHeader, url.PathEscape(a.branch))
	}
	if a.wakes {
		r.Header.Set(api.WakesHeader, "1")
	}
	return http.DefaultTransport.RoundTrip(r)
}
