package hub

import (
	"fmt"
	"net/http"
	"strings"
	"time"

	"mora/internal/api"
	"mora/internal/state"
)

// handleLane serves mora turn: one question of a command that waits for its turn
// or has it, or of an agent that takes a turn for itself. It is no sign of work,
// so a long test run doesn't keep its session's files.
func (h *Hub) handleLane(_ http.ResponseWriter, r *http.Request, m *member) (any, error) {
	var req api.LaneRequest
	if err := decode(r, &req); err != nil {
		return nil, err
	}
	res, err := h.st.TakeLane(h.cfg.Now(), state.LaneRequest{
		Guest:    m.id,
		Instance: h.callingAgent(m, r),
		Lane:     req.Lane,
		Ticket:   req.Ticket,
		What:     req.What,
		First:    req.First,
		Hold:     req.Hold,
		Within:   req.Within,
	})
	if err != nil {
		return nil, err
	}
	return api.LaneResponse{State: string(res.State), Ticket: res.Ticket, Ahead: res.Ahead, Now: toLaneUser(res.Now)}, nil
}

func (h *Hub) handleLeaveLane(_ http.ResponseWriter, r *http.Request, m *member) (any, error) {
	var req api.LaneLeaveRequest
	if err := decode(r, &req); err != nil {
		return nil, err
	}
	var run *state.LaneRun
	if req.Run != nil {
		run = &state.LaneRun{
			Exit:        req.Run.Exit,
			Took:        time.Duration(req.Run.TookSecs) * time.Second,
			Head:        req.Run.Head,
			Uncommitted: req.Run.Uncommitted,
			Changed:     req.Run.Changed,
		}
	}
	was, err := h.st.LeaveLane(h.cfg.Now(), m.id, h.callingAgent(m, r), req.Lane, req.Ticket, run)
	if err != nil {
		return nil, err
	}
	return toLaneUser(was), nil
}

func toLaneUser(u state.LaneUser) api.LaneUser {
	return api.LaneUser{Instance: u.Instance, What: u.What, Hold: u.Hold, ForSecs: secs(u.For)}
}

func toLanes(lanes []state.LaneInfo) []api.Lane {
	out := make([]api.Lane, 0, len(lanes))
	for _, l := range lanes {
		lane := api.Lane{Lane: l.Lane}
		if l.Now != nil {
			now := toLaneUser(*l.Now)
			lane.Now = &now
		}
		for _, u := range l.Waiting {
			lane.Waiting = append(lane.Waiting, toLaneUser(u))
		}
		if l.Last != nil {
			lane.Last = &api.LaneRun{
				Instance:    l.Last.Instance,
				What:        l.Last.What,
				Exit:        l.Last.Exit,
				TookSecs:    secs(l.Last.Took),
				AgoSecs:     secs(l.Last.Ago),
				Head:        l.Last.Head,
				Uncommitted: l.Last.Uncommitted,
				Changed:     l.Last.Changed,
				Ticket:      l.Last.Ticket,
			}
		}
		out = append(out, lane)
	}
	return out
}

// lanesText tells an agent how to take turns, and on what the user's sessions do.
// It is said with the board because the standing rules have no room left.
func lanesText(lanes []api.Lane) string {
	var b strings.Builder
	b.WriteString("Some things only one session can use at a time, such as a build, the full test run, an open editor or a device. Take turns on them. " +
		"Run the command as mora turn <lane> -- <command>, in the background if others may be ahead: it waits for its turn, runs, and passes the turn on. " +
		"Without a single command, run mora turn take <lane> \"what for\", and mora turn end <lane> when you are done. A lane is any short name, but the same one in every session.")
	for _, l := range lanes {
		b.WriteString("\n- " + l.Lane + ": ")
		if l.Now == nil {
			b.WriteString("free")
		} else {
			doing := "runs"
			if l.Now.Hold {
				doing = "has it for"
			}
			what := "something"
			if l.Now.What != "" {
				what = quote(l.Now.What)
			}
			fmt.Fprintf(&b, "%s %s %s, %s so far", laneUserName(l.Now.Instance), doing, what, ago(l.Now.ForSecs))
		}
		if n := len(l.Waiting); n > 0 {
			fmt.Fprintf(&b, "; %d waiting", n)
		}
		if r := l.Last; r != nil {
			fmt.Fprintf(&b, ". Last run, %s ago by %s: %s, %s", ago(r.AgoSecs), laneUserName(r.Instance), quote(r.What), laneRunOutcome(*r))
		}
	}
	if len(lanes) > 0 {
		b.WriteString("\nmora turn also says which files changed since a lane's last run.")
	}
	return b.String()
}

func laneRunOutcome(r api.LaneRun) string {
	return state.LaneRun{Exit: r.Exit, Took: time.Duration(r.TookSecs) * time.Second, Head: r.Head, Uncommitted: r.Uncommitted, Changed: r.Changed}.Outcome()
}

func laneUserName(instance string) string {
	if instance == "" {
		return "your user"
	}
	return instance
}
