package hub

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"mora/internal/api"
	"mora/internal/state"
)

// handleRole serves mora agent role, which gives the agent it runs under a role
// or drops it, and mora role drop, with which people take one back. Which of the
// two is calling shows only in the agent the call names: an agent may not lift
// its own read-only mark, and its user may.
func (h *Hub) handleRole(_ http.ResponseWriter, r *http.Request, m *member) (any, error) {
	var req api.RoleRequest
	if err := decode(r, &req); err != nil {
		return nil, err
	}
	return h.role(m, h.callingAgent(m, r), req)
}

func (h *Hub) role(m *member, inst state.InstanceID, req api.RoleRequest) (api.RoleResponse, error) {
	now := h.cfg.Now()
	if err := h.st.AgentActive(now, m.id, inst, ""); err != nil {
		return api.RoleResponse{}, err
	}
	if req.Role == "" {
		was, err := h.st.DropRole(now, m.id, inst, req.Target)
		if err != nil {
			return api.RoleResponse{}, err
		}
		return api.RoleResponse{Text: droppedText(was)}, nil
	}
	if req.Target != "" {
		return api.RoleResponse{}, fmt.Errorf("%w: a session takes on a role itself, when its user asks it to", errBadRequest)
	}
	held, err := h.st.SetRole(now, state.RoleRequest{Guest: m.id, Instance: inst, Name: req.Role, About: req.About, ReadOnly: req.ReadOnly, Watch: req.Watch})
	if err != nil {
		return api.RoleResponse{}, err
	}
	role, _ := h.st.RoleOf(now, m.id, inst)
	resp := api.RoleResponse{Role: role.Role}
	if role.ReadOnly {
		resp.Holding = displays(held)
	}
	resp.Text = roleText(role, resp.Holding, h.cfg.State)
	return resp, nil
}

type RoleInput struct {
	Role     string `json:"role" jsonschema:"what this session is for, in your user's words and at most 40 characters, such as test runner; empty to drop the role it has"`
	About    string `json:"about,omitempty" jsonschema:"one line on what others can ask of it"`
	ReadOnly bool   `json:"read_only,omitempty" jsonschema:"your user wants this session to change no files"`
	Watch    bool   `json:"watch,omitempty" jsonschema:"start on work the user's other sessions finish, without being asked"`
}

func (h *Hub) toolRole(_ context.Context, req *mcp.CallToolRequest, in RoleInput) (*mcp.CallToolResult, any, error) {
	return h.tool(req, func(m *member) (string, error) {
		inst := mcpInstance(req)
		if inst == "" {
			return "", errors.New(`mora can't tell which session this call comes from, so nothing changed. Run it in your shell instead: mora agent role "<role>", with --about "<one line>", --read-only and --watch as needed, or mora agent role --drop`)
		}
		h.st.InstanceLabel(m.id, inst) // this may be the first the hub hears of an agent without hooks
		res, err := h.role(m, inst, api.RoleRequest{Role: in.Role, About: in.About, ReadOnly: in.ReadOnly, Watch: in.Watch})
		if err != nil {
			return "", err
		}
		return res.Text, nil
	})
}
