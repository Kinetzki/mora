package hub

import (
	"net/http"
	"strings"
	"testing"

	"mora/internal/api"
)

func TestStartTaskShowsOnTheBoard(t *testing.T) {
	th := newTestHub(t)
	bob := th.join("bob", "/home/bob/repo")
	alice, err := connectMCP(t, th, th.alice.token)
	if err != nil {
		t.Fatal(err)
	}
	bobMCP, err := connectMCP(t, th, bob.token)
	if err != nil {
		t.Fatal(err)
	}

	text, _ := callText(t, alice, "claim_scope", map[string]any{"paths": []string{"src/invite.ts"}, "intent": "expire invites"})
	if !strings.Contains(text, "Claimed") || !strings.Contains(text, "Call start_task") {
		t.Fatalf("a claim with no declared task = %q, want it granted with a reminder", text)
	}
	text, isErr := callText(t, alice, "start_task", map[string]any{"description": "invite expiry"})
	if isErr || !strings.Contains(text, "Task recorded") || strings.Contains(text, "still hold") || !strings.Contains(text, "No other session has said what it is working on") {
		t.Fatalf("start_task = %q (error %v)", text, isErr)
	}
	text, _ = callText(t, alice, "claim_scope", map[string]any{"paths": []string{"src/invite.ts"}, "intent": "expire invites"})
	if strings.Contains(text, "start_task") {
		t.Fatalf("a claim with a declared task still reminds: %q", text)
	}

	st := bob.status()
	if len(st.Tasks) != 1 || st.Tasks[0].Name != "alice" || st.Tasks[0].Task != "invite expiry" {
		t.Fatalf("status tasks = %+v, want alice's", st.Tasks)
	}
	text, _ = callText(t, bobMCP, "check_workspace_intents", map[string]any{})
	for _, want := range []string{"You haven't said what this session is working on", "What others are working on:\n- alice: \"invite expiry\""} {
		if !strings.Contains(text, want) {
			t.Errorf("bob's board lacks %q:\n%s", want, text)
		}
	}
	text, _ = callText(t, alice, "check_workspace_intents", map[string]any{})
	if !strings.Contains(text, `Your task: "invite expiry"`) || strings.Contains(text, "What others are working on") {
		t.Fatalf("alice's board = %q, want her own task and nobody else's", text)
	}

	text, _ = callText(t, alice, "start_task", map[string]any{"description": "rate limits"})
	if !strings.Contains(text, `You still hold files from your last task ("invite expiry"): src/invite.ts`) {
		t.Fatalf("a second task = %q, want the file held from the first named", text)
	}
	if _, isErr = callText(t, alice, "start_task", map[string]any{"description": "  "}); !isErr {
		t.Fatal("a task with no text should be a tool error")
	}
}

func TestMoraAgentTaskEndpoint(t *testing.T) {
	th := newTestHub(t)
	var resp api.TaskResponse
	if s := th.alice.do(http.MethodPost, "/v1/task", api.TaskRequest{Description: "invite expiry"}, &resp); s != http.StatusOK {
		t.Fatalf("status %d", s)
	}
	if got := th.alice.status().Tasks; len(got) != 1 || got[0].Task != "invite expiry" || got[0].Instance != "" {
		t.Fatalf("tasks = %+v", got)
	}
	if s, code := errorCode(t, th, th.alice.token, http.MethodPost, "/v1/task", api.TaskRequest{}); s != http.StatusBadRequest {
		t.Fatalf("an empty task: status %d (%s), want 400", s, code)
	}
}

func TestANewConversationStartsWithNoTask(t *testing.T) {
	starts := []struct {
		source, session string
		kept            bool
	}{
		{"compact", "conv-1", true},
		{"resume", "conv-1", true},
		{"resume", "conv-9", true}, // resumed under an id the hub hasn't seen
		{"compact", "conv-9", true},
		{"", "conv-1", true}, // an agent that names no source, same conversation
		{"startup", "conv-2", false},
		{"clear", "conv-2", false},
		{"", "conv-2", false},
	}
	for _, c := range starts {
		t.Run(c.source+" "+c.session, func(t *testing.T) {
			th := newTestHub(t)
			th.alice.hook("session-start", api.HookRequest{Session: "conv-1", Agent: "claude", Source: "startup"})
			th.alice.do(http.MethodPost, "/v1/task", api.TaskRequest{Description: "invite expiry"}, nil)

			brief := th.alice.hook("session-start", api.HookRequest{Session: c.session, Agent: "claude", Source: c.source}).Context
			if kept := len(th.alice.status().Tasks) == 1; kept != c.kept {
				t.Fatalf("task kept = %v, want %v", kept, c.kept)
			}
			if said := strings.Contains(brief, `Your task: "invite expiry"`); said != c.kept {
				t.Fatalf("briefing names the task = %v, want %v:\n%s", said, c.kept, brief)
			}
		})
	}
}
