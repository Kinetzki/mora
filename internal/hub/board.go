package hub

import (
	"cmp"
	"fmt"
	"maps"
	"path"
	"slices"
	"strings"

	"mora/internal/api"
	"mora/internal/state"
)

// How many files, or folders, the board names for one session. A briefing nobody
// asked for gets fewer: Claude Code and Cursor drop a hook's text past 10,000
// characters, and a session that starts then learns nothing about the others.
const (
	briefFiles = 10
	boardFiles = 40
)

// onBoard are the kinds of event that say nothing the board doesn't.
var onBoard = []state.EventType{
	state.EventLockAcquired, state.EventLeaseParked, state.EventIntentUpdated, state.EventTaskStarted,
	state.EventRoleUpdated, state.EventLaneRun, state.EventGuestJoined, state.EventGuestLeft,
}

// briefing is what an agent reads when its session starts. me is the agent's
// own label, such as "claude 2", so files the developer's other agents hold
// are listed as off limits; "" when it isn't known.
func briefing(st api.StatusResponse, dirtyRecords map[string][]api.Record, me string) string {
	return protocolText + "\n\n" + boardText(st, dirtyRecords, me, briefFiles)
}

// boardText is the session as the agent me sees it. What the others do comes
// first, because an agent's adapter may cut the end.
func boardText(st api.StatusResponse, dirtyRecords map[string][]api.Record, me string, most int) string {
	var b strings.Builder
	fmt.Fprintf(&b, "You are %s in session %s hosted by %s. Cross-branch edits: %s. Integration branch: %s.",
		st.You, st.SessionID, st.HostName, st.CrossBranch, branchOr(st.IntegrationBranch))
	if me != "" {
		fmt.Fprintf(&b, " You are agent %s; %s may run other agents in this clone, and the files they hold are off limits to you too.", quote(me), st.You)
	}
	var people []string
	for _, g := range st.Guests {
		if g.Name != st.You {
			people = append(people, g.Name)
		}
	}
	if len(people) > 0 {
		b.WriteString(" Teammates here: " + strings.Join(people, ", ") + ".")
	}
	section := func(head string, lines []string) {
		if len(lines) > 0 {
			b.WriteString("\n\n" + head + "\n" + strings.Join(lines, "\n"))
		}
	}

	task, tasks := tasksOf(st, me)
	if task != "" {
		b.WriteString("\n\nYour task: " + quote(task))
	} else {
		b.WriteString("\n\n" + noTaskText)
	}
	section(tasksHead, tasks)
	theirs := heldByOthers(st, me, most)
	section(heldHead, theirs)
	if len(theirs) == 0 {
		b.WriteString("\n\nNo teammate holds any file right now.")
	}

	var roles []string
	for _, r := range st.Roles {
		if r.Name == st.You && r.Instance == me {
			b.WriteString("\n\n" + ownRoleText(r))
			continue
		}
		roles = append(roles, "- "+holderName(api.Holder{Name: r.Name, Agent: r.Instance, Self: r.Name == st.You})+" is "+roleLine(r))
	}
	section("What other sessions are for (message_session takes a role as well as a name):", roles)

	var mine, unnamed groups
	var leavers []string
	left := map[string][]string{} // files with uncommitted changes in this clone, by the agent that left them; "" for nobody's
	for _, l := range st.Leases {
		purpose := fmt.Sprintf("on %s, %s", branchOr(l.Branch), quote(l.Intent))
		switch {
		case isTheirs(st, l, me):
		case l.Parked:
			if left[l.Instance] == nil {
				leavers = append(leavers, l.Instance)
			}
			left[l.Instance] = append(left[l.Instance], l.Path)
		case l.Instance == "" && me != "":
			unnamed.add(purpose, l.Path)
		default:
			mine.add(purpose, l.Path)
		}
	}
	section("Files you hold:", mine.lines(boardFiles))
	section("Claimed in your user's name, from a terminal or by a session mora can't name. Leave them alone unless you claimed them:", unnamed.lines(most))
	if len(leavers) > 0 {
		b.WriteString("\n\nUncommitted changes in this clone that no session is working on. They block your teammates until they are committed. You can take these files: read one before you change it, and keep what is in it.")
		for _, by := range leavers {
			b.WriteString("\n- " + listed(left[by], 20))
			switch by {
			case "":
				b.WriteString(" (no session has said it made these changes)")
			case me:
				b.WriteString(" (left by you)")
			default:
				b.WriteString(" (left by " + by + ")")
			}
		}
	}

	b.WriteString("\n\n" + lanesText(st.Lanes))
	var plans []string
	for _, p := range st.Plans {
		if p.Name != st.You {
			plans = append(plans, fmt.Sprintf("- %s plans %s: %s", p.Name, filesText(p.Paths, most), quote(p.Summary)))
		}
	}
	section("Teammates' announced plans:", plans)
	var changed []string
	for _, p := range slices.Sorted(maps.Keys(dirtyRecords)) {
		for _, line := range recordLines(p, dirtyRecords[p]) {
			changed = append(changed, "- "+line)
		}
	}
	section("Teammates also changed files you have modified. Expect merge conflicts:", changed)
	return b.String()
}

// A session that only reads who holds a file, and waits, is in nobody's line.
const (
	tasksHead = "What others are working on:"
	heldHead  = "Files others hold right now (don't edit these; to wait for one, claim it, and the denial says how you hear that it is free):"
)

// othersText answers start_task with who else is at work here, on what and in
// which files: what a session has to know before it plans its own task.
func othersText(st api.StatusResponse, me string) string {
	_, tasks := tasksOf(st, me)
	held := heldByOthers(st, me, briefFiles)
	if len(tasks) == 0 && len(held) == 0 {
		return "No other session has said what it is working on, and none holds a file."
	}
	var parts []string
	if len(tasks) > 0 {
		parts = append(parts, tasksHead+"\n"+strings.Join(tasks, "\n"))
	}
	if len(held) > 0 {
		parts = append(parts, heldHead+"\n"+strings.Join(held, "\n"))
	}
	return joinText(append(parts, "Plan around them. If one of them is already on your task, tell your user instead of doing it twice.")...)
}

// newTasksText tells an agent at a prompt what the others are working on, after
// one of them started something else.
func newTasksText(st api.StatusResponse, me string) string {
	_, tasks := tasksOf(st, me)
	if len(tasks) == 0 {
		return ""
	}
	return "mora: what others are working on now:\n" + strings.Join(tasks, "\n") +
		"\nIf your user asks for something one of them is already on, say so before you start."
}

// tasksOf splits the declared tasks into the reader's own and a line for each other.
func tasksOf(st api.StatusResponse, me string) (own string, others []string) {
	for _, t := range st.Tasks {
		if t.Name == st.You && t.Instance == me {
			own = t.Task
			continue
		}
		line := fmt.Sprintf("- %s: %s", holderName(api.Holder{Name: t.Name, Agent: t.Instance, Self: t.Name == st.You}), quote(t.Task))
		if t.IdleSecs > 0 {
			line += fmt.Sprintf(" (its last turn ended %s ago)", ago(t.IdleSecs))
		}
		others = append(others, line)
	}
	return own, others
}

// heldByOthers has one line for each session that holds files. What it holds them
// for is said only when it declared no task, or left them with changes in them.
func heldByOthers(st api.StatusResponse, me string, most int) []string {
	type agent struct{ name, instance string }
	declared := map[agent]bool{}
	for _, t := range st.Tasks {
		declared[agent{t.Name, t.Instance}] = true
	}
	var held groups
	for _, l := range st.Leases {
		if !isTheirs(st, l, me) {
			continue
		}
		who := fmt.Sprintf("%s on %s", holderName(api.Holder{Name: l.Name, Agent: l.Instance, Self: l.Name == st.You}), branchOr(l.Branch))
		if l.Parked || !declared[agent{l.Name, l.Instance}] {
			who += ", " + quote(l.Intent)
		}
		if l.Parked {
			who += " (parked: uncommitted changes nobody is working on)"
		}
		held.add(who, l.Path)
	}
	return held.lines(most)
}

// isTheirs reports whether a lease keeps the agent me off a file. Files with
// changes left in its own clone don't, and those held in its user's name are
// listed apart. Without a name of its own, any of its user's may be this one's.
func isTheirs(st api.StatusResponse, l api.Lease, me string) bool {
	if l.Name != st.You {
		return true
	}
	return !l.Parked && l.Instance != "" && me != "" && l.Instance != me
}

// groups collects files by what there is to say about them, because one task can
// hold a hundred for the same reason.
type groups struct {
	about []string // in the order they came up
	files map[string][]string
}

func (g *groups) add(about, file string) {
	if g.files == nil {
		g.files = map[string][]string{}
	}
	if g.files[about] == nil {
		g.about = append(g.about, about)
	}
	g.files[about] = append(g.files[about], file)
}

func (g *groups) lines(most int) []string {
	out := make([]string, 0, len(g.about))
	for _, about := range g.about {
		out = append(out, "- "+about+": "+filesText(g.files[about], most))
	}
	return out
}

// filesText names files, or past most of them the folders they are in: a reader
// plans around those, and claim_scope knows about each file.
func filesText(files []string, most int) string {
	if len(files) <= most {
		return strings.Join(files, ", ")
	}
	in := map[string]int{}
	for _, f := range files {
		in[path.Dir(f)]++
	}
	folders := slices.SortedFunc(maps.Keys(in), func(a, b string) int {
		return cmp.Or(cmp.Compare(in[b], in[a]), strings.Compare(a, b))
	})
	for i, dir := range folders {
		folders[i] = fmt.Sprintf("%s (%d)", dir, in[dir])
		if dir == "." {
			folders[i] = fmt.Sprintf("the repository root (%d)", in[dir])
		}
	}
	return fmt.Sprintf("%d files in %s", len(files), listed(folders, most))
}
