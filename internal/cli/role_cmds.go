package cli

import (
	"context"
	"net/http"
	"strings"

	"mora/internal/api"
)

// runAgentRole serves mora agent role, with which the agent whose shell runs it
// takes on a role or gives it up.
func runAgentRole(ctx context.Context, env *Env, args []string) error {
	fs := newFlags(env, "agent role", "\"<role>\" [--about \"one line\"] [--read-only] [--watch] [--json]\n       mora agent role --drop [--json]")
	about := fs.String("about", "", "one line on what others can ask of this session")
	readOnly := fs.Bool("read-only", false, "this session changes no files; only its user can lift that")
	watch := fs.Bool("watch", false, "start on work the user's other sessions finish")
	drop := fs.Bool("drop", false, "give the role up")
	asJSON := fs.Bool("json", false, "print JSON")
	pos, err := parseFlags(fs, args)
	if err != nil {
		return err
	}
	req := api.RoleRequest{Role: strings.TrimSpace(strings.Join(pos, " ")), About: *about, ReadOnly: *readOnly, Watch: *watch}
	if *drop && req != (api.RoleRequest{}) {
		return usagef("--drop gives the role up, so it goes with no other argument")
	}
	if !*drop && req.Role == "" {
		return usagef("say what this session is for: mora agent role \"test runner\". To give its role up: mora agent role --drop")
	}
	return changeRole(ctx, env, req, *asJSON)
}

// runRole serves mora role: people see who can be asked for what, and take back
// a role, which for a read-only one no agent can do.
func runRole(ctx context.Context, env *Env, args []string) error {
	fs := newFlags(env, "role", "[--json]\n       mora role drop <session> [--json]")
	asJSON := fs.Bool("json", false, "print JSON")
	pos, err := parseFlags(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		session := strings.TrimSpace(strings.Join(pos[1:], " "))
		switch {
		case pos[0] != "drop":
			return usagef("a session takes on a role when you ask its agent to. mora role lists the roles, and mora role drop \"claude 2\" takes one back")
		case session == "":
			return usagef("name the session as mora role lists it: mora role drop \"claude 2\"")
		}
		return changeRole(ctx, env, api.RoleRequest{Target: session}, *asJSON)
	}
	sess, _, _, err := joined(env)
	if err != nil {
		return err
	}
	var st api.StatusResponse
	if err := sess.Client(requestTimeout).Do(ctx, http.MethodGet, "/v1/status", nil, &st); err != nil {
		return err
	}
	if *asJSON {
		return printJSON(env, struct {
			Roles []api.Role `json:"roles"`
		}{st.Roles})
	}
	if len(st.Roles) == 0 {
		printf(env, "No session has a role. Give one of yours one by telling its agent, for example: you are the test runner.\n")
		return nil
	}
	printTable(env.Stdout, roleRows(env.out(), st))
	return nil
}

func changeRole(ctx context.Context, env *Env, req api.RoleRequest, asJSON bool) error {
	sess, _, _, err := joined(env)
	if err != nil {
		return err
	}
	c := sess.Client(requestTimeout)
	c.Agent = env.agentID() // tells an agent's shell from its user's own terminal
	var resp api.RoleResponse
	if err := c.Do(ctx, http.MethodPost, "/v1/role", req, &resp); err != nil {
		return olderHost(err)
	}
	if asJSON {
		return printJSON(env, resp)
	}
	printf(env, "%s\n", resp.Text)
	return nil
}

func roleRows(s style, st api.StatusResponse) [][]cell {
	var rows [][]cell
	for _, r := range st.Roles {
		who := cell{"  " + r.Name + " (" + r.Instance + ")", nil}
		if r.Name == st.You {
			who.paint = s.cyan
		}
		state := cell{"not waiting for work", s.dim}
		if r.Listening {
			state = cell{"waiting for work", s.green}
		}
		if r.Watch {
			state.text += ", watching"
			if r.Paused {
				state.text += " (paused: too many starts)"
			}
		}
		if r.ReadOnly {
			state.text += ", read-only"
		}
		rows = append(rows, []cell{who, {r.Role, s.bold}, state, {dur(r.ForSecs), s.dim}, {r.About, nil}})
	}
	return rows
}
