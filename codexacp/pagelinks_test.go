package codexacp

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	acp "github.com/afrase/acp-go/unstable"

	"github.com/afrase/codex-acp-go/appserver"
	"github.com/afrase/codex-acp-go/appserver/appservertest"
)

// visual is a reference to a page, by its JSON.
func visual(body string) string { return pageOpen + body + pageClose }

// Each message reads the same whole and in pieces, wherever it is cut: a
// reference to a page is a link, and all other text is as it came.
func TestPageLinks(t *testing.T) {
	cake := visual(`{"path":"/w/bakery/cake.html"}`)
	const link = `[cake\.html](</w/bakery/cake.html>)`
	long := func(n int) string { // a reference whose opening mark and JSON are n bytes
		const head, tail = `{"path":"/w/`, `"}`
		return visual(head + strings.Repeat("a", n-len(pageOpen)-len(head)-len(tail)) + tail)
	}
	fits := maxPageRef - len(pageClose)
	for _, tc := range []struct{ name, text, want string }{
		{"no reference", "Bake at 180 \uE000.\n", "Bake at 180 \uE000.\n"},
		{"empty", "", ""},
		{"file name", "Here it is:\n" + cake + "\nEnjoy.", "Here it is:\n" + link + "\nEnjoy."},
		{"title", visual(`{"path":"/w/cake.html","title":"The cake"}`), "[The cake](</w/cake.html>)"},
		{"blank title", visual(`{"path":"/w/cake.html","title":" "}`), `[cake\.html](</w/cake.html>)`},
		{"wide", visual(`{"mode":"wide", "path":"/w/cake.html","title":"The cake"}`), "[The cake](</w/cake.html>)"},
		{"two", cake + "\n\n" + visual(`{"path":"/w/garden.html"}`) + "\n", link + "\n\n[garden\\.html](</w/garden.html>)\n"},
		{"two on a line", cake + cake, link + link},
		{"spaces and brackets", visual(`{"path":"/w/My garden (new) [2]/a <b>.html"}`),
			`[a \<b\>\.html](</w/My garden (new) [2]/a %3Cb%3E.html>)`},
		{"path like an address", visual(`{"path":"/w/50% off #1? a&amp;b\\c.html","title":"Sale"}`),
			"[Sale](</w/50%25 off %231%3F a%26amp;b%5Cc.html>)"},
		{"line break in the path", visual(`{"path":"/w/a\nb.html"}`), `[a b\.html](</w/a%0Ab.html>)`},
		{"letters past ASCII", visual(`{"path":"/w/jardín/crème brûlée.html"}`), `[crème brûlée\.html](</w/jardín/crème brûlée.html>)`},
		{"title like Markdown", visual(`{"path":"/w/a.html","title":"*Cake*\n[1](x) \\ _a_ ` + "`b`" + ` ~c~ &lt; $d$"}`),
			`[\*Cake\* \[1\](x) \\ \_a\_ ` + "\\`b\\`" + ` \~c\~ \&lt; \$d\$](</w/a.html>)`},
		{"title like an address", visual(`{"path":"/w/a.html","title":"Visits to www.bakery.example, a@bakery.example"}`),
			`[Visits to www\.bakery\.example, a@bakery\.example](</w/a.html>)`},
		{"relative path", visual(`{"path":"pages/cake.html"}`), `[cake\.html](<pages/cake.html>)`},
		{"relative path like a scheme", visual(`{"path":"cakes:all.html"}`), `[cakes:all\.html](<./cakes:all.html>)`},
		{"Windows path", visual(`{"path":"C:\\garden\\bed 1.html"}`), `[bed 1\.html](<file:///C:/garden/bed 1.html>)`},
		{"after an exclamation mark", "Done!" + cake, "Done! " + link},
		{"in a list and a quote", "1. " + cake + "\n> " + cake, "1. " + link + "\n> " + link},
		{"after a code span", "See `a` and ``b`c``: " + cake, "See `a` and ``b`c``: " + link},
		{"after a code block", "```html\n<p>\n```\n" + cake, "```html\n<p>\n```\n" + link},
		{"after a code block in a list", "- ~~~\n  a\n  ~~~\n" + cake, "- ~~~\n  a\n  ~~~\n" + link},
		{"after a line that only looks like a code block", "```a```\n" + cake, "```a```\n" + link},
		{"broken, then whole", pageOpen + `{"path":"/w/` + cake, pageOpen + `{"path":"/w/` + link},
		{"begun, then whole", "\uE200visual" + cake, "\uE200visual" + link},
		{"as long as it may be", long(fits), "[" + strings.Repeat("a", 8160) + "](</w/" + strings.Repeat("a", 8160) + ">)"},

		// As they came.
		{"another kind", "Rye.\uE200cite\uE202turn0search1\uE201", ""},
		{"another kind that starts alike", "\uE200visualizer\uE202{}\uE201", ""},
		{"broken JSON", visual(`{"path":"/w/cake.html"`) + " x", ""},
		{"no JSON", visual(`cake`), ""},
		{"no path", visual(`{"title":"The cake"}`), ""},
		{"blank path", visual(`{"path":" "}`), ""},
		{"a folder", visual(`{"path":"/w/"}`), ""},
		{"path of another type", visual(`{"path":7}`), ""},
		{"an address", visual(`{"path":"https://bakery.example/cake.html"}`), ""},
		{"never closed", "Look:\n" + pageOpen + `{"path":"/w/cake.html"}`, ""},
		{"closed on the next line", pageOpen + `{"path":"/w/cake.html"}` + "\n" + pageClose, ""},
		{"too long", long(fits+1) + "\n", ""},
		{"code block", "```\n" + cake + "\n```\n", ""},
		{"code block in a list", "1. a\n\n   ````md\n   ```\n   " + cake + "\n", ""},
		{"code span", "`" + cake + "`", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			want := tc.want
			if want == "" {
				want = tc.text
			}
			if got := linkPages(tc.text); got != want {
				t.Fatalf("whole\n%q\nwant\n%q", got, want)
			}
			var bytes pageLinks
			var got strings.Builder
			for i := range len(tc.text) {
				got.WriteString(bytes.write(tc.text[i : i+1]))
			}
			got.WriteString(bytes.end())
			if got.String() != want {
				t.Errorf("a byte at a time\n%q\nwant\n%q", got.String(), want)
			}
			for i := range min(len(tc.text), 400) {
				var p pageLinks
				if got := p.write(tc.text[:i]) + p.write(tc.text[i:]) + p.end(); got != want {
					t.Fatalf("cut at %d\n%q\nwant\n%q", i, got, want)
				}
			}
		})
	}
}

// Text is held back only from a reference's first mark on, and only while
// it may still be one.
func TestPageLinksHold(t *testing.T) {
	var p pageLinks
	for _, step := range []struct{ piece, want string }{
		{"Look:\n\uE200vis", "Look:\n"},
		{"ualize\uE202{\"path\":", ""},
		{"\"/w/cake.html\"}\uE201 ok", `[cake\.html](</w/cake.html>) ok`},
		{"\uE200", ""},
		{"cite", "\uE200cite"},
		{pageOpen + "{", ""},
		{"\nNext", pageOpen + "{\nNext"},
		{pageOpen + strings.Repeat("a", maxPageRef-len(pageOpen)-1), ""},
		{"b", pageOpen + strings.Repeat("a", maxPageRef-len(pageOpen)-1) + "b"},
	} {
		if got := p.write(step.piece); got != step.want {
			t.Errorf("%.40q gave %.80q, want %.80q", step.piece, got, step.want)
		}
	}
}

// said is the text of the agent's message id among updates, a JSON a line.
func said(t *testing.T, updates, id string) string {
	t.Helper()
	var out strings.Builder
	for line := range strings.Lines(updates) {
		var u struct {
			Kind    string `json:"sessionUpdate"`
			ID      string `json:"messageId"`
			Content struct {
				Text string `json:"text"`
			} `json:"content"`
		}
		_ = json.Unmarshal([]byte(line), &u) // a tool call's content is a list
		if u.Kind == "agent_message_chunk" && u.ID == id {
			out.WriteString(u.Content.Text)
		}
	}
	return out.String()
}

// A page the model names is a link as it streams, with no piece of the
// reference shown before, and the same text when the thread is loaded.
func TestPageLiveAndLoaded(t *testing.T) {
	text := "Two pages:\n" + visual(`{"path":"/w/bakery/cake.html","title":"The cake","mode":"wide"}`) + "\n\n" +
		visual(`{"path":"/w/garden/bed 1.html"}`) + "\n```\n" + visual(`{"path":"/w/a.html"}`) + "\n```\n" + pageOpen + `{"path"`
	want := "Two pages:\n[The cake](</w/bakery/cake.html>)\n\n[bed 1\\.html](</w/garden/bed 1.html>)\n```\n" + visual(`{"path":"/w/a.html"}`) + "\n```\n" + pageOpen + `{"path"`
	message := map[string]any{"type": "agentMessage", "id": "msg_1", "text": text}
	notes := []note{itemNote("item/started", map[string]any{"type": "agentMessage", "id": "msg_1", "text": ""})}
	for _, r := range text {
		notes = append(notes, delta("item/agentMessage/delta", "msg_1", string(r)))
	}
	live := runTurn(t, append(notes, itemNote("item/completed", message))...)
	if got := said(t, live, "msg_1"); got != want {
		t.Errorf("live\n%q\nwant\n%q", got, want)
	}
	if !strings.Contains(live, `"text":"[The cake](\u003c/w/bakery/cake.html\u003e)"`) {
		t.Errorf("the link didn't come at once:\n%s", live)
	}

	f := codex()
	thread := appservertest.Thread("thr_7", "/w/proj")
	thread["historyMode"] = "legacy"
	f.On("thread/resume", appservertest.Reply(appservertest.Opened(thread)))
	read := appservertest.Thread("thr_7", "/w/proj")
	turn := appservertest.TurnOf("turn_1", "completed")
	turn["items"] = []any{message, map[string]any{"type": "plan", "id": "plan_1", "text": text}}
	read["turns"] = []any{turn}
	f.On("thread/read", appservertest.Reply(map[string]any{"thread": read}))
	h := initialized(t, f)
	if _, err := h.conn.LoadSession(t.Context(), &acp.LoadSessionRequest{SessionID: "thr_7", Cwd: "/w/proj", MCPServers: []acp.MCPServer{}}); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"msg_1", "plan_1"} {
		if got := said(t, h.updates(), id); got != want {
			t.Errorf("loaded %s\n%q\nwant\n%q", id, got, want)
		}
	}
}

// What is held back of a message goes out in its place: before what comes
// after it, and before the prompt ends, however the turn does.
func TestHeldTextIsTold(t *testing.T) {
	const begun = pageOpen + `{"path":"/w/`
	held := delta("item/agentMessage/delta", "msg_1", "Look: "+begun)
	want := []string{
		`{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"Look: "},"messageId":"msg_1"}`,
		`{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":` + jsonOf(t, begun) + `},"messageId":"msg_1"}`,
	}
	failed := appserver.TurnError{Message: "Out of flour"}
	for _, tc := range []struct {
		name  string
		end   string // how Codex ends the turn
		notes []note
		after []string
	}{
		{"the turn ends", "completed", nil, nil},
		{"the turn is interrupted", "interrupted", nil, nil},
		{"the message ends", "", []note{itemNote("item/completed", map[string]any{"type": "agentMessage", "id": "msg_1", "text": "Look: " + begun})}, nil},
		{"another message", "completed", []note{delta("item/agentMessage/delta", "msg_2", "More")},
			[]string{`{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"More"},"messageId":"msg_2"}`}},
		{"a thought", "completed", []note{delta("item/reasoning/textDelta", "rs_1", "Hm")},
			[]string{`{"sessionUpdate":"agent_thought_chunk","content":{"type":"text","text":"Hm"},"messageId":"rs_1"}`}},
		{"a tool call", "completed", []note{itemNote("item/started", map[string]any{"type": "contextCompaction", "id": "cc_1"}),
			itemNote("item/completed", map[string]any{"type": "contextCompaction", "id": "cc_1"})},
			[]string{`{"sessionUpdate":"tool_call","toolCallId":"cc_1","title":"Compact conversation","kind":"think","status":"in_progress"}`,
				`{"sessionUpdate":"tool_call_update","toolCallId":"cc_1","status":"completed","title":"Compact conversation"}`}},
		{"another turn's error", "completed", []note{{Method: "error", Params: map[string]any{"threadId": "thr_1", "turnId": "turn_0", "willRetry": false, "error": failed}}},
			[]string{`{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"Out of flour\n\n"}}`}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := codex()
			f.Turn("turn_1", tc.end, append([]note{held}, tc.notes...)...)
			h := initialized(t, f)
			sid := h.session()
			all := slices.Concat(want, tc.after)
			if tc.end == "" { // told while the turn runs on
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				go func() {
					_, _ = h.conn.Prompt(ctx, &acp.PromptRequest{SessionID: acp.SessionID(sid), Prompt: []acp.ContentBlock{textBlock("hi")}})
				}()
				check(t, h.waitUpdates(len(all)), all...)
				return
			}
			h.prompt(sid, "hi")
			if got := h.updates(); !strings.HasPrefix(got+"\n", strings.Join(all, "\n")+"\n") {
				t.Errorf("updates\n%s\nwant\n%s", got, strings.Join(all, "\n"))
			}
		})
	}
}

// A session closed, and a cancelled turn Codex doesn't end, in the middle
// of a reference: what is held back is still told.
func TestHeldTextIsToldAtTheEnd(t *testing.T) {
	const begun = pageOpen + `{"path":"/w/`
	for _, tc := range []struct {
		name string
		stop func(h *harness, sid string)
	}{
		{"closed", func(h *harness, sid string) {
			if _, err := h.conn.CloseSession(h.t.Context(), &acp.CloseSessionRequest{SessionID: acp.SessionID(sid)}); err != nil {
				h.t.Error(err)
			}
		}},
		{"not interrupted", func(h *harness, sid string) {
			if err := h.conn.Cancel(h.t.Context(), &acp.CancelNotification{SessionID: acp.SessionID(sid)}); err != nil {
				h.t.Error(err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			shortGrace(t)
			f := codex()
			f.Turn("turn_1", "", delta("item/agentMessage/delta", "msg_1", "Look: "+begun))
			h := initialized(t, f)
			sid := h.session()
			done := make(chan error, 1)
			go func() {
				_, err := h.conn.Prompt(t.Context(), &acp.PromptRequest{SessionID: acp.SessionID(sid), Prompt: []acp.ContentBlock{textBlock("hi")}})
				done <- err
			}()
			h.waitUpdates(1)
			tc.stop(h, sid)
			if err := <-done; err != nil {
				t.Error(err)
			}
			if got := said(t, h.updates(), "msg_1"); got != "Look: "+begun {
				t.Errorf("told %q", got)
			}
		})
	}
}

// Codex gone in the middle of a reference: what is held back is told
// before the agent goes too.
func TestHeldTextIsToldAsCodexExits(t *testing.T) {
	const begun = pageOpen + `{"path":"/w/`
	f := codex()
	f.Turn("turn_1", "", delta("item/agentMessage/delta", "msg_1", "Look: "+begun))
	h := initialized(t, f)
	sid := h.session()
	go func() {
		_, _ = h.conn.Prompt(t.Context(), &acp.PromptRequest{SessionID: acp.SessionID(sid), Prompt: []acp.ContentBlock{textBlock("hi")}})
	}()
	h.waitUpdates(1)
	f.Exit()
	<-h.conn.Done()
	if err := <-h.done; err == nil {
		t.Error("Serve didn't say the app-server exited")
	}
	h.done <- nil // for the harness's cleanup
	if got := said(t, h.updates(), "msg_1"); got != "Look: "+begun {
		t.Errorf("told %q", got)
	}
}

// A warning in the middle of a reference goes ahead of it, and leaves it
// whole.
func TestWarningInsideAPage(t *testing.T) {
	got := runTurn(t,
		delta("item/agentMessage/delta", "msg_1", pageOpen+`{"path":"/w/`),
		note{Method: "warning", Params: map[string]any{"threadId": "thr_1", "message": "Low on flour"}},
		delta("item/agentMessage/delta", "msg_1", `cake.html"}`+pageClose))
	if text := said(t, got, "msg_1"); text != `[cake\.html](</w/cake.html>)` || said(t, got, "") != "Warning: Low on flour\n\n" {
		t.Errorf("updates\n%s", got)
	}
}
