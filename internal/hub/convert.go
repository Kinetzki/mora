package hub

import (
	"time"

	"mora/internal/api"
	"mora/internal/pathkey"
	"mora/internal/state"
)

// The functions here turn state values into the api wire types. They run
// with h.mu held.

func toHolders(hs []state.Holder) []api.Holder {
	out := make([]api.Holder, 0, len(hs))
	for _, h := range hs {
		out = append(out, api.Holder{
			Name:     h.Name,
			Agent:    h.Agent,
			Self:     h.Self,
			Branch:   h.Branch,
			Intent:   h.Intent,
			Parked:   h.Parked,
			HeldSecs: secs(h.HeldFor),
			LeftSecs: secs(h.Left),
		})
	}
	return out
}

func toRecords(rs []state.Record) []api.Record {
	out := make([]api.Record, 0, len(rs))
	for _, r := range rs {
		out = append(out, api.Record{
			ID:       r.ID,
			Path:     r.Path.Display(),
			Name:     r.Name,
			Branch:   r.Branch,
			Summary:  r.Summary,
			Diffstat: r.Diffstat,
			Commit:   r.Commit,
			Blob:     r.Blob,
			Pushed:   r.Pushed,
			Settled:  r.Settled,
			At:       r.At,
		})
	}
	return out
}

func toPathResults(prs []state.PathResult) []api.PathResult {
	out := make([]api.PathResult, 0, len(prs))
	for _, pr := range prs {
		out = append(out, api.PathResult{
			Path:     pr.Path.Display(),
			Outcome:  pr.Outcome.String(),
			LeaseID:  pr.LeaseID,
			Holders:  toHolders(pr.Holders),
			Records:  toRecords(pr.Records),
			Warnings: pr.Warnings,
		})
	}
	return out
}

func (h *Hub) toEvents(es []state.Event) []api.Event {
	out := make([]api.Event, 0, len(es))
	for _, e := range es {
		ev := api.Event{Seq: e.Seq, Type: string(e.Type), Paths: e.Paths, Message: e.Message, At: e.At}
		if e.Actor != "" {
			ev.Actor = h.nameOf(e.Actor)
		}
		out = append(out, ev)
	}
	return out
}

func (h *Hub) toNotices(b state.NoticeBatch) api.Notices {
	return api.Notices{Events: h.toEvents(b.Events), More: b.More, Gap: b.Gap}
}

// notices reads the member's unread events on one channel, as their running
// agent inst ("" for the developer).
func (h *Hub) notices(m *member, channel string, inst state.InstanceID, paths []pathkey.Ref, peek bool, limit int) api.Notices {
	return h.toNotices(h.news(m, state.NoticeQuery{Instance: inst, Channel: channel, Paths: paths, Peek: peek, Limit: limit}))
}

// news asks for the member's unread events. A failure here only loses hints, so
// it yields none instead of failing the call.
func (h *Hub) news(m *member, q state.NoticeQuery) state.NoticeBatch {
	q.Guest = m.id
	b, err := h.st.Notices(h.cfg.Now(), q)
	if err != nil {
		return state.NoticeBatch{}
	}
	return b
}

func toLeases(ls []state.LeaseInfo) []api.Lease {
	out := make([]api.Lease, 0, len(ls))
	for _, l := range ls {
		source := "agent"
		if l.Source == state.SourceCLI {
			source = "cli"
		}
		out = append(out, api.Lease{
			Path:     l.Path.Display(),
			Name:     l.Name,
			Instance: l.Instance,
			Agent:    l.Agent,
			Branch:   l.Branch,
			Intent:   l.Intent,
			Auto:     l.Auto,
			Source:   source,
			Edited:   l.Edited,
			Parked:   l.Parked,
			HeldSecs: secs(l.HeldFor),
			LeftSecs: secs(l.Left),
			Waiting:  l.Waiting,
		})
	}
	return out
}

func toPlans(ps []state.Plan, now time.Time) []api.Plan {
	out := make([]api.Plan, 0, len(ps))
	for _, p := range ps {
		out = append(out, api.Plan{Name: p.Name, Paths: displays(p.Files), Summary: p.Summary, LeftSecs: secs(p.Deadline.Sub(now))})
	}
	return out
}

func toTasks(ts []state.TaskInfo) []api.Task {
	out := make([]api.Task, 0, len(ts))
	for _, t := range ts {
		out = append(out, api.Task{Name: t.Name, Instance: t.Instance, Task: t.Text, ForSecs: secs(t.For), IdleSecs: secs(t.Idle)})
	}
	return out
}

func toRoles(rs []state.RoleInfo) []api.Role {
	out := make([]api.Role, 0, len(rs))
	for _, r := range rs {
		out = append(out, api.Role{
			Name:      r.Name,
			Instance:  r.Instance,
			Agent:     r.Agent,
			Role:      r.Role,
			About:     r.About,
			ReadOnly:  r.ReadOnly,
			Watch:     r.Watch,
			Listening: r.Listening,
			Paused:    r.Paused,
			ForSecs:   secs(r.For),
		})
	}
	return out
}

func toRecipients(rs []state.Recipient) []api.Recipient {
	out := make([]api.Recipient, 0, len(rs))
	for _, r := range rs {
		out = append(out, api.Recipient{Name: r.Name, Open: r.Open, Role: r.Role, Own: r.Own, Listening: r.Listening, Idle: r.Idle})
	}
	return out
}

func toMessages(ms []state.Message) []api.Message {
	out := make([]api.Message, 0, len(ms))
	for _, m := range ms {
		out = append(out, api.Message{From: m.From, Own: m.Own, User: m.User, For: m.For, Path: m.Path, Text: m.Text, AgeSecs: secs(m.Age)})
	}
	return out
}

func displays(refs []pathkey.Ref) []string {
	out := make([]string, len(refs))
	for i, r := range refs {
		out[i] = r.Display()
	}
	return out
}
