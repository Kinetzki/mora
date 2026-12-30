package hub

import (
	"fmt"
	"net/http"
	"strings"

	"mora/internal/api"
	"mora/internal/state"
)

// handleWake serves mora hook claude wake, the command a finished turn leaves
// waiting for files that agent was denied.
func (h *Hub) handleWake(_ http.ResponseWriter, r *http.Request, m *member) (any, error) {
	var req api.WakeRequest
	if err := decode(r, &req); err != nil {
		return nil, err
	}
	res, err := h.st.Wake(h.cfg.Now(), m.id, h.callingAgent(m, r), req.Ticket)
	if err != nil {
		return nil, err
	}
	resp := api.WakeResponse{State: string(res.State), Ticket: res.Ticket, Text: wakeText(res.Freed)}
	for _, f := range res.Freed {
		resp.Files = append(resp.Files, displays(f.Files)...)
	}
	return resp, nil
}

// startedWhenFree reports whether the agent behind a call is started again once
// files it was denied are free.
func startedWhenFree(header http.Header) bool { return header.Get(api.WakesHeader) == "1" }

// wakeText is the prompt that starts an agent whose files are free. Nobody may be
// there to watch what it does, so it quotes nothing but what that agent said
// itself.
func wakeText(freed []state.Freed) string {
	if len(freed) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("mora: files you were waiting for are free now:\n")
	for _, f := range freed {
		fmt.Fprintf(&b, "- %s, denied to you %s ago", listed(displays(f.Files), 10), ago(int64(f.Waited.Seconds())))
		if f.Why != "" {
			b.WriteString(" when you wanted: " + quote(f.Why))
		}
		b.WriteString("\n")
	}
	b.WriteString("Call claim_scope for them, read them again because they may have changed, and finish what was left undone without them. " +
		"If nothing was, or your user has asked for something else since, change nothing and end your turn.")
	return b.String()
}
