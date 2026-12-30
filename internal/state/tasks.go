package state

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"

	"mora/internal/pathkey"
)

// Task is what one running agent of a guest says it is working on. A session
// does one task at a time, so the board can show who is on what.
type Task struct {
	Guest    GuestID
	Instance InstanceID // "" when the caller couldn't name its agent: the developer
	Text     string
	Since    time.Time
	Deadline time.Time // the task is dropped once its agent has been silent this long
}

// TaskResult tells an agent what its new task replaced.
type TaskResult struct {
	Previous string        // the task it had declared before; "" when none or the same
	Holding  []pathkey.Ref // files it still holds from that earlier task
}

// TaskInfo is one task as the board shows it.
type TaskInfo struct {
	Owner    GuestID
	Name     string
	Instance string // the agent's label, such as "claude 2"; "" for the developer
	Text     string
	For      time.Duration
	Idle     time.Duration // since that agent finished its turn; 0 while it is at work
}

// StartTask records what the guest's agent inst is working on, in place of
// whatever it declared before. Declaring the same task again only keeps it.
func (s *State) StartTask(now time.Time, guest GuestID, inst InstanceID, text string) (TaskResult, error) {
	s.advance(now)
	g, err := s.guest(guest)
	if err != nil {
		return TaskResult{}, err
	}
	if !validInstanceID(inst) {
		return TaskResult{}, fmt.Errorf("%w: bad agent instance id", ErrInvalidRequest)
	}
	if text = s.clean(text); text == "" {
		return TaskResult{}, fmt.Errorf("%w: say what the task is", ErrInvalidRequest)
	}
	s.ensureInstance(g.ID, inst)
	k := instanceKey{g.ID, inst}
	deadline := now.Add(s.cfg.MaxAge)
	var res TaskResult
	if old := s.tasks[k]; old != nil {
		if old.Text == text {
			old.Deadline = deadline
			return res, nil
		}
		res.Previous = old.Text
		for _, l := range s.leasesOf(g.ID) {
			if l.Instance == inst && !l.Parked {
				res.Holding = append(res.Holding, l.Path)
			}
		}
	}
	s.tasks[k] = &Task{Guest: g.ID, Instance: inst, Text: text, Since: now, Deadline: deadline}
	s.emit(now, Event{
		Type:          EventTaskStarted,
		Actor:         g.ID,
		ActorInstance: inst,
		Message:       fmt.Sprintf("%s is working on: %s", s.agentName(g.ID, inst), text),
	})
	return res, nil
}

// EndTask forgets what the guest's agent inst was working on, as when a new
// conversation starts in it.
func (s *State) EndTask(now time.Time, guest GuestID, inst InstanceID) {
	s.advance(now)
	delete(s.tasks, instanceKey{guest, inst})
}

// TaskOf is the task the guest's agent inst last declared; "" when none.
func (s *State) TaskOf(guest GuestID, inst InstanceID) string {
	if t := s.tasks[instanceKey{guest, inst}]; t != nil {
		return t.Text
	}
	return ""
}

// KnownSession reports whether the guest's agent conversation id has called
// in before and hasn't been forgotten since.
func (s *State) KnownSession(guest GuestID, id SessionID) bool {
	_, ok := s.sessions[sessionKey{guest, id}]
	return ok
}

func (s *State) taskInfos(now time.Time) []TaskInfo {
	out := make([]TaskInfo, 0, len(s.tasks))
	for k, t := range s.tasks {
		info := TaskInfo{Owner: k.guest, Name: s.name(k.guest), Instance: s.instances[k], Text: t.Text, For: now.Sub(t.Since)}
		if rested := s.restingSince(k); !rested.IsZero() {
			info.Idle = now.Sub(rested)
		}
		out = append(out, info)
	}
	slices.SortFunc(out, func(a, b TaskInfo) int {
		return cmp.Or(strings.Compare(a.Name, b.Name), strings.Compare(a.Instance, b.Instance))
	})
	return out
}

// agentName names a guest's running agent in event messages: "Ada", or
// "Ada (claude 2)" when the agent is known.
func (s *State) agentName(guest GuestID, inst InstanceID) string {
	if label := s.instances[instanceKey{guest, inst}]; label != "" {
		return s.name(guest) + " (" + label + ")"
	}
	return s.name(guest)
}
