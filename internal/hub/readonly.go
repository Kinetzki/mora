package hub

import (
	"errors"
	"strings"

	"mora/internal/pathkey"
	"mora/internal/state"
)

// A session with a read-only role changes no files. mora denies its edit tools
// and its claims; what its shell does can only be reported afterwards. That
// guards against mistakes, not against an agent set on getting around it.

var errReadOnly = errors.New("nothing was claimed")

// readOnlyReason tells the agent inst why it may not change files; "" when its
// role doesn't forbid it.
func (h *Hub) readOnlyReason(m *member, inst state.InstanceID) string {
	role, ok := h.st.RoleOf(h.cfg.Now(), m.id, inst)
	if !ok || !role.ReadOnly {
		return ""
	}
	return "your role, the " + quote(role.Role) + ", is read-only. Report the change instead: which file, what to change and why. " +
		"Don't make it another way, such as through your shell. " + liftText(role.Instance)
}

// readOnlyShellText warns a read-only session about files that changed while its
// shell command ran and nobody else was at work, unless a session holds them:
// that one may have changed them earlier.
func (h *Hub) readOnlyShellText(m *member, sid state.SessionID, paths []pathkey.Ref) string {
	inst := h.st.InstanceOf(m.id, sid)
	role, ok := h.st.RoleOf(h.cfg.Now(), m.id, inst)
	if !ok || !role.ReadOnly {
		return ""
	}
	var changed []string
	for _, p := range paths {
		if !h.st.HeldElsewhere(m.id, inst, p) {
			changed = append(changed, p.Display())
		}
	}
	if len(changed) == 0 {
		return ""
	}
	return "mora: your role, the " + quote(role.Role) + ", is read-only, but these files changed while your command ran, and no other session holds them: " +
		strings.Join(changed, ", ") + ". If your command did that, tell your user, and change no more files."
}
