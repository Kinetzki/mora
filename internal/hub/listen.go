package hub

import (
	"net/http"

	"mora/internal/api"
	"mora/internal/state"
)

// handleListen serves mora agent listen, the command that waits for work in the
// background of a session with a role. A question is no sign of work: the files
// that session holds lapse as if nobody asked.
func (h *Hub) handleListen(_ http.ResponseWriter, r *http.Request, m *member) (any, error) {
	var req api.ListenRequest
	if err := decode(r, &req); err != nil {
		return nil, err
	}
	now, inst := h.cfg.Now(), h.callingAgent(m, r)
	res, err := h.st.Listen(now, m.id, inst, req.Ticket)
	if err != nil {
		return nil, err
	}
	resp := api.ListenResponse{State: string(res.State), Ticket: res.Ticket}
	if res.State == state.ListenWork {
		role, _ := h.st.RoleOf(now, m.id, inst)
		resp.Text = listenText(role.Role, res)
	}
	return resp, nil
}
