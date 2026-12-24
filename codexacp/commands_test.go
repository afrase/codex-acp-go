package codexacp

import (
	"strings"
	"testing"

	"github.com/afrase/codex-acp-go/appserver"
	"github.com/afrase/codex-acp-go/appserver/appservertest"
)

// compactOffer is compact as the client gets it.
const compactOffer = `{"name":"compact","description":"Summarize the conversation to free up context"}`

func skill(name, description, short string) map[string]any {
	s := map[string]any{"name": name, "description": description, "path": "/w/proj/.agents/skills/" + name + "/SKILL.md",
		"scope": "repo", "enabled": true, "pluginId": nil}
	if short != "" {
		s["shortDescription"] = short
	}
	return s
}

func skills(list ...any) map[string]any {
	return map[string]any{"data": []any{map[string]any{"cwd": "/w/proj", "errors": []any{}, "skills": list}}}
}

// A new session's commands are compact and its folder's skills as
// `$<name>`, one named compact too, sent once its answer is out; a turn
// that leaves them as they were sends none.
func TestCommands(t *testing.T) {
	f := codex()
	f.On("skills/list", appservertest.Reply(skills(skill("lint", "Lints the code", "Lint"), skill("compact", "Makes the code compact", ""))))
	f.Turn("turn_1", "completed")
	h := initialized(t, f)
	sid := h.session()
	want := `{"sessionUpdate":"available_commands_update","availableCommands":[` + compactOffer + `,{"name":"$lint","description":"Lint"},{"name":"$compact","description":"Makes the code compact"}]}`
	if got := h.waitOffer(); got != want {
		t.Errorf("commands %s", got)
	}
	if got := string(f.Calls("skills/list")[0]); got != `{"cwds":["/w/proj"]}` {
		t.Errorf("skills/list %s", got)
	}
	h.prompt(sid, "$compact")
	if got := string(f.Calls("turn/start")[0]); !strings.Contains(got, `"input":[{"type":"text","text":"$compact","text_elements":[]}]`) {
		t.Errorf("a skill named compact: turn/start %s", got)
	}
	if n := h.offered(); n != 1 {
		t.Errorf("%d lists of commands, want 1", n)
	}
}

// Compact is offered with no skills, and when they can't be listed; a
// list that fails after a turn takes no skill away.
func TestCommandsWithoutSkills(t *testing.T) {
	const alone = `{"sessionUpdate":"available_commands_update","availableCommands":[` + compactOffer + `]}`
	fails := appservertest.Fail(appserver.CodeInternal, "no skills today", nil)
	for _, c := range []struct {
		name string
		list appservertest.Handler
	}{
		{"none", appservertest.Reply(skills())},
		{"not listed", fails},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := codex()
			f.On("skills/list", c.list)
			h := initialized(t, f)
			h.session()
			if got := h.waitOffer(); got != alone {
				t.Errorf("commands %s", got)
			}
		})
	}
	t.Run("not listed after a turn", func(t *testing.T) {
		f := codex()
		f.On("skills/list", appservertest.Reply(skills(skill("lint", "Lints the code", ""))))
		f.Turn("turn_1", "completed")
		h := initialized(t, f)
		sid := h.session()
		h.waitOffer()
		f.On("skills/list", fails)
		h.prompt(sid, "go")
		if n := h.offered(); n != 1 {
			t.Errorf("%d lists of commands, want 1", n)
		}
	})
}
