// Spec: docs/design/next-features.tests.md
package adapters

import (
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"
)

// stopHooks returns the commands the clone's Claude Code runs at the end of a turn.
func stopHooks(t *testing.T, env Env) []string {
	t.Helper()
	var settings struct {
		Hooks map[string][]struct {
			Hooks []struct{ Command string }
		}
	}
	data, err := json.Marshal(readJSON(t, claudeSettings(env)))
	if err == nil {
		err = json.Unmarshal(data, &settings)
	}
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, group := range settings.Hooks["Stop"] {
		for _, h := range group.Hooks {
			out = append(out, h.Command)
		}
	}
	return out
}

func TestClaudeWiring(t *testing.T) {
	install := func(t *testing.T, env Env, wake string) {
		t.Helper()
		env.ClaudeWake = wake
		if _, err := (Claude{}).Install(env); err != nil {
			t.Fatal(err)
		}
	}

	t.Run("T-WIRING-01: the waiting hook runs on after the turn, for a day", func(t *testing.T) {
		env := testEnv(t)
		install(t, env, WakeOn)
		stop := readJSON(t, claudeSettings(env))["hooks"].(map[string]any)["Stop"].([]any)
		const want = `{"hooks":[{"asyncRewake":true,"command":"mora hook claude wake","timeout":86400,"type":"command"}]}`
		if len(stop) != 2 || string(mustJSON(stop[1])) != want {
			t.Fatalf("Stop = %s, want the hook for a finished turn and %s", mustJSON(stop), want)
		}
		if data, err := os.ReadFile(claudeSettings(env)); err != nil || strings.Count(string(data), "mora hook claude wake") != 1 {
			t.Fatalf("%v; another event runs it too:\n%s", err, data)
		}
	})

	t.Run("T-WIRING-02: a clone keeps what it was told", func(t *testing.T) {
		for _, tt := range []struct {
			before, again string
			want          bool
		}{
			{"", "", false}, {"", WakeOn, true},
			{WakeOn, "", true}, {WakeOn, WakeOn, true}, {WakeOn, WakeOff, false},
			{WakeOff, "", false}, {WakeOff, WakeOn, true},
		} {
			env := testEnv(t)
			mustWrite(t, claudeSettings(env), `{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"say done"}]}]}}`)
			install(t, env, tt.before)
			install(t, env, tt.again)
			want := []string{"say done", "mora hook claude stop"}
			if tt.want {
				want = append(want, "mora hook claude wake")
			}
			if got := stopHooks(t, env); !slices.Equal(got, want) || ClaudeWakes(env) != tt.want {
				t.Errorf("%q, then %q: %q and ClaudeWakes %v, want %q", tt.before, tt.again, got, ClaudeWakes(env), want)
			}
		}
	})

	t.Run("T-WIRING-04: checked, changed and removed", func(t *testing.T) {
		for _, wake := range []string{WakeOn, WakeOff} {
			env := testEnv(t)
			install(t, env, wake)
			if !HooksCurrent(Claude{}, env) {
				t.Errorf("%s: just installed, and said to be out of date", wake)
			}
			if _, err := (Claude{}).Uninstall(env); err != nil {
				t.Fatal(err)
			}
			if data, err := os.ReadFile(claudeSettings(env)); err != nil || strings.Contains(string(data), "mora hook") {
				t.Errorf("%s: uninstalling leaves %s, %v", wake, data, err)
			}
		}

		env := testEnv(t)
		install(t, env, WakeOn)
		data, err := os.ReadFile(claudeSettings(env))
		if err != nil {
			t.Fatal(err)
		}
		mustWrite(t, claudeSettings(env), strings.Replace(string(data), "86400", "600", 1))
		if HooksCurrent(Claude{}, env) {
			t.Error("Claude Code would end that hook after ten minutes, and it is said to be current")
		}

		env = testEnv(t)
		env.ClaudeWake = "maybe"
		if _, err := (Claude{}).Install(env); err == nil || !strings.Contains(err.Error(), `"maybe"; use on or off`) {
			t.Errorf("an unknown choice: %v", err)
		}
		if _, err := os.Stat(claudeSettings(env)); err == nil {
			t.Error("an unknown choice was installed all the same")
		}
	})
}
