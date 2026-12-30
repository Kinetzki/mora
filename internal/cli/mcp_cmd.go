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
	f.root, f.rootErr = mcpClone(env)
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
	if err != nil {
		return "", fmt.Errorf("%s isn't inside a git clone, so mora can't coordinate it: %w", dir, err)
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
	env     *Env
	agent   string
	root    string
	rootErr error
}

// call forwards one tool call. Its errors become tool errors the agent reads;
// they say to carry on, because coordination fails open.
func (f *mcpForwarder) call(ctx context.Context, name string, args json.RawMessage) (*mcp.CallToolResult, error) {
	if f.rootErr != nil {
		return nil, f.rootErr
	}
	sess, err := client.Find(f.env.Home, f.root)
	switch {
	case errors.Is(err, client.ErrNoSession):
		return nil, errors.New("this clone isn't in a mora session, so nobody sees what you do here. Carry on without mora. If you haven't told your user yet, tell them once that mora init hosts or joins one")
	case err != nil:
		return nil, fmt.Errorf("can't read this clone's mora session: %w", err)
	case sess.Ended:
		return nil, errors.New("the mora session this clone joined has ended, so nobody sees what you do here. Carry on without mora. If you haven't told your user yet, tell them once that mora join <link> joins a new one")
	}

	ctx, cancel := context.WithTimeout(ctx, mcpCallTimeout)
	defer cancel()
	transport := &mcp.StreamableClientTransport{
		Endpoint:             strings.TrimSuffix(sess.HubURL, "/") + "/mcp",
		HTTPClient:           &http.Client{Transport: hubAuth{token: sess.Token, agent: f.agent, branch: (&gitx.Repo{Root: f.root}).Branch(), wakes: f.env.startedAgain(f.root, f.agent)}},
		MaxRetries:           -1,
		DisableStandaloneSSE: true, // one call per connection; the hub sends nothing unprompted
	}
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "mora-mcp", Version: Version}, nil).Connect(ctx, transport, nil)
	if err != nil {
		return nil, fmt.Errorf("can't reach the mora hub at %s (%v), so this wasn't coordinated. Carry on, and tell the user: mora doctor shows what's wrong", sess.HubURL, err)
	}
	defer cs.Close()
	var arguments any // a nil RawMessage would go out as "arguments": null
	if len(args) > 0 {
		arguments = args
	}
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

// hubAuth adds the session token, the agent the calls are for, the clone's
// branch (MCP tool calls carry none) and whether that agent is started again once
// files it was denied are free to every request to the hub.
type hubAuth struct {
	token, agent, branch string
	wakes                bool
}

func (a hubAuth) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+a.token)
	if a.agent != "" {
		r.Header.Set(api.AgentHeader, a.agent)
	}
	if a.branch != "" {
		r.Header.Set(api.BranchHeader, url.PathEscape(a.branch))
	}
	if a.wakes {
		r.Header.Set(api.WakesHeader, "1")
	}
	return http.DefaultTransport.RoundTrip(r)
}
