package codexacp

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	acp "github.com/afrase/acp-go/unstable"

	"github.com/afrase/codex-acp-go/appserver/appservertest"
)

type note = appservertest.Note

func delta(method, item, text string) note {
	return note{Method: method, Params: map[string]any{"threadId": "thr_1", "turnId": "turn_1", "itemId": item, "delta": text}}
}

func usageNote(total, last map[string]int, window any) note {
	count := func(m map[string]int) map[string]any {
		return map[string]any{"totalTokens": m["total"], "inputTokens": m["input"], "cachedInputTokens": m["cached"],
			"cacheWriteInputTokens": 0, "outputTokens": m["output"], "reasoningOutputTokens": m["reasoning"]}
	}
	return note{Method: "thread/tokenUsage/updated", Params: map[string]any{"threadId": "thr_1", "turnId": "turn_1",
		"tokenUsage": map[string]any{"total": count(total), "last": count(last), "modelContextWindow": window}}}
}

func itemNote(method string, item map[string]any) note {
	return note{Method: method, Params: map[string]any{"threadId": "thr_1", "turnId": "turn_1", "item": item, "startedAtMs": 1, "completedAtMs": 2}}
}

// A prompt is a turn in the session's mode, model and effort; its text
// and thoughts stream as chunks whose message id is Codex's item, its
// title and context use come as Codex says them, and it ends at
// turn/completed with what it used.
func TestPrompt(t *testing.T) {
	f := codex()
	f.Turn("turn_1", "completed",
		itemNote("item/started", map[string]any{"type": "reasoning", "id": "rs_1", "summary": []string{}, "content": []string{}}),
		delta("item/reasoning/summaryTextDelta", "rs_1", "Looking"),
		note{Method: "item/reasoning/summaryPartAdded", Params: map[string]any{"threadId": "thr_1", "turnId": "turn_1", "itemId": "rs_1", "summaryIndex": 1}},
		itemNote("item/completed", map[string]any{"type": "reasoning", "id": "rs_1", "summary": []string{"Looking"}, "content": []string{}}),
		delta("item/agentMessage/delta", "msg_1", "Hello"),
		delta("item/agentMessage/delta", "msg_1", " there"),
		usageNote(map[string]int{"total": 150, "input": 120, "cached": 20, "output": 30, "reasoning": 5},
			map[string]int{"total": 150, "input": 120, "cached": 20, "output": 30, "reasoning": 5}, 1000),
		note{Method: "thread/name/updated", Params: map[string]any{"threadId": "thr_1", "threadName": "Say\n hello"}},
		note{Method: "turn/plan/updated", Params: map[string]any{"threadId": "thr_1", "turnId": "turn_1", "explanation": nil,
			"plan": []any{map[string]any{"step": "Look", "status": "completed"}, map[string]any{"step": "Say", "status": "inProgress"}}}},
	)
	h := initialized(t, f)
	sid := h.session()
	set := func(id, v string) {
		_, err := h.conn.SetSessionConfigOption(t.Context(), &acp.SetSessionConfigOptionRequest{SessionID: acp.SessionID(sid), ConfigID: acp.SessionConfigID(id),
			ValueID: &acp.SetSessionConfigOptionRequestValueID{Value: acp.SessionConfigValueID(v)}})
		if err != nil {
			t.Fatal(err)
		}
	}
	set("mode", "agent-full-access")
	set("reasoning_effort", "low")
	resp := h.prompt(sid, "hi")
	want := `{"threadId":"thr_1","input":[{"type":"text","text":"hi","text_elements":[]}],"approvalPolicy":"never","approvalsReviewer":"user",` +
		`"sandboxPolicy":{"type":"dangerFullAccess"},"model":"fake-model-1","effort":"low","summary":"auto"}`
	if got := string(f.Calls("turn/start")[0]); got != want {
		t.Errorf("turn/start\n%s\nwant\n%s", got, want)
	}
	if resp.StopReason != acp.StopReasonEndTurn || jsonOf(t, resp.Usage) != `{"totalTokens":150,"inputTokens":100,"outputTokens":30,"thoughtTokens":5,"cachedReadTokens":20,"cachedWriteTokens":0}` {
		t.Errorf("prompt answered %s", jsonOf(t, resp))
	}
	wantUpdates := strings.Join([]string{
		`{"sessionUpdate":"agent_thought_chunk","content":{"type":"text","text":"Looking"},"messageId":"rs_1"}`,
		`{"sessionUpdate":"agent_thought_chunk","content":{"type":"text","text":"\n\n"},"messageId":"rs_1"}`,
		`{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"Hello"},"messageId":"msg_1"}`,
		`{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":" there"},"messageId":"msg_1"}`,
		`{"sessionUpdate":"usage_update","used":150,"size":1000}`,
		`{"sessionUpdate":"session_info_update","title":"Say hello"}`,
		`{"sessionUpdate":"plan","entries":[{"content":"Look","priority":"medium","status":"completed"},{"content":"Say","priority":"medium","status":"in_progress"}]}`,
	}, "\n")
	if got := h.waitUpdates(7); got != wantUpdates {
		t.Errorf("updates\n%s\nwant\n%s", got, wantUpdates)
	}
}

// A second turn's usage is the thread's total less the first's; a
// reasoning that came whole is sent whole.
func TestSecondTurnUsage(t *testing.T) {
	f := codex()
	h := initialized(t, f)
	sid := h.session()
	f.Turn("turn_1", "completed", usageNote(map[string]int{"total": 100, "input": 80, "output": 20}, map[string]int{"total": 100, "input": 80, "output": 20}, nil))
	h.prompt(sid, "go")
	f.Turn("turn_1", "completed",
		itemNote("item/completed", map[string]any{"type": "reasoning", "id": "rs_2", "summary": []string{"One", "", "Two"}, "content": []string{}}),
		usageNote(map[string]int{"total": 130, "input": 100, "output": 30}, map[string]int{"total": 30, "input": 20, "output": 10}, nil))
	if u := h.prompt(sid, "go").Usage; u.TotalTokens != 30 || u.InputTokens != 20 || u.OutputTokens != 10 {
		t.Errorf("second turn's usage %s", jsonOf(t, u))
	}
	if got := h.updates(); got != `{"sessionUpdate":"session_info_update","title":"go"}`+"\n"+`{"sessionUpdate":"agent_thought_chunk","content":{"type":"text","text":"One\n\nTwo"},"messageId":"rs_2"}` {
		t.Errorf("updates %s", got)
	}
}

// A reasoning streams its summary or its raw text, never both: a
// provider may send the same reasoning as both, and the reasoning shows
// the kind whose text came first. A blank line comes between a summary's
// parts, never before the first; a reasoning that showed nothing in
// pieces is sent whole at its end.
func TestReasoningPieces(t *testing.T) {
	sum := func(item, text string) note { return delta("item/reasoning/summaryTextDelta", item, text) }
	raw := func(item, text string) note { return delta("item/reasoning/textDelta", item, text) }
	part := func(item string, i int) note {
		return note{Method: "item/reasoning/summaryPartAdded", Params: map[string]any{"threadId": "thr_1", "turnId": "turn_1", "itemId": item, "summaryIndex": i}}
	}
	done := func(item string, summary, content []string) note {
		return itemNote("item/completed", map[string]any{"type": "reasoning", "id": item, "summary": summary, "content": content})
	}
	thought := func(item, text string) string {
		return `{"sessionUpdate":"agent_thought_chunk","content":{"type":"text","text":` + jsonOf(t, text) + `},"messageId":"` + item + `"}`
	}
	both := []string{"The user wants"}
	for _, c := range []struct {
		name  string
		notes []note
		want  []string
	}{
		{"summary only", []note{part("rs_1", 0), sum("rs_1", "The user"), sum("rs_1", " wants"), part("rs_1", 1), sum("rs_1", "Then"),
			done("rs_1", []string{"The user wants", "Then"}, []string{})},
			[]string{thought("rs_1", "The user"), thought("rs_1", " wants"), thought("rs_1", "\n\n"), thought("rs_1", "Then")}},
		{"raw only", []note{raw("rs_1", "The user"), raw("rs_1", " wants"), done("rs_1", []string{}, both)},
			[]string{thought("rs_1", "The user"), thought("rs_1", " wants")}},
		{"summary first", []note{part("rs_1", 0), sum("rs_1", "The"), raw("rs_1", "The"), sum("rs_1", " user wants"), raw("rs_1", " user wants"),
			done("rs_1", both, both)},
			[]string{thought("rs_1", "The"), thought("rs_1", " user wants")}},
		{"raw first", []note{raw("rs_1", "The"), part("rs_1", 0), sum("rs_1", "The"), raw("rs_1", " user wants"), sum("rs_1", " user wants"),
			part("rs_1", 1), sum("rs_1", "Then"), done("rs_1", []string{"The user wants", "Then"}, both)},
			[]string{thought("rs_1", "The"), thought("rs_1", " user wants")}},
		{"two reasonings", []note{part("rs_1", 0), sum("rs_1", "One"), raw("rs_1", "One"), done("rs_1", []string{"One"}, []string{"One"}),
			raw("rs_2", "Two"), part("rs_2", 0), sum("rs_2", "Two"), done("rs_2", []string{"Two"}, []string{"Two"})},
			[]string{thought("rs_1", "One"), thought("rs_2", "Two")}},
		{"empty pieces", []note{part("rs_1", 0), sum("rs_1", ""), raw("rs_1", ""), done("rs_1", []string{"Whole"}, []string{})},
			[]string{thought("rs_1", "Whole")}},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := codex()
			f.Turn("turn_1", "completed", c.notes...)
			h := initialized(t, f)
			h.prompt(h.session(), "go")
			want := strings.Join(append(c.want, `{"sessionUpdate":"session_info_update","title":"go"}`), "\n")
			if got := h.updates(); got != want {
				t.Errorf("updates\n%s\nwant\n%s", got, want)
			}
		})
	}
}

// A prompt's pieces become Codex input as codex-acp makes them.
func TestPromptInput(t *testing.T) {
	blocks := []acp.ContentBlock{
		textBlock("look"),
		{Type: "image", Image: &acp.ImageContent{Data: "AAA=", MimeType: "image/png"}},
		{Type: "image", Image: &acp.ImageContent{URI: "https://x/y.png", MimeType: "image/png", Data: "AAA="}},
		{Type: "resource_link", ResourceLink: &acp.ResourceLink{Name: "a.go", URI: "file:///w/proj/a.go"}},
		{Type: "resource_link", ResourceLink: &acp.ResourceLink{URI: "file:///w/proj/b.go"}},
		{Type: "resource", Resource: &acp.EmbeddedResource{Resource: acp.EmbeddedResourceResource{TextResourceContents: &acp.TextResourceContents{URI: "file:///w/c.txt", Text: "C"}}}},
		{Type: "resource", Resource: &acp.EmbeddedResource{Resource: acp.EmbeddedResourceResource{BlobResourceContents: &acp.BlobResourceContents{URI: "file:///w/d.png", MimeType: "image/png", Blob: "BB=="}}}},
		{Type: "audio", Audio: &acp.AudioContent{Data: "x", MimeType: "audio/wav"}},
	}
	want := `[{"type":"text","text":"look","text_elements":[]},{"type":"image","url":"data:image/png;base64,AAA="},{"type":"image","url":"https://x/y.png"},` +
		`{"type":"text","text":"[@a.go](file:///w/proj/a.go)","text_elements":[]},{"type":"text","text":"[@b.go](file:///w/proj/b.go)","text_elements":[]},` +
		`{"type":"text","text":"[@c.txt](file:///w/c.txt)\n\u003ccontext ref=\"file:///w/c.txt\"\u003e\nC\n\u003c/context\u003e","text_elements":[]},` +
		`{"type":"image","url":"data:image/png;base64,BB=="}]`
	if got := jsonOf(t, promptInput(blocks)); got != want {
		t.Errorf("input\n%s\nwant\n%s", got, want)
	}
}

// A prompt of an image alone, its text block empty (a client's message
// with no words), goes to Codex with the text it requires: without it
// turn/start is refused, "Invalid request: missing field `text`".
func TestPromptInputOfAnImageAlone(t *testing.T) {
	blocks := []acp.ContentBlock{textBlock(""), {Type: "image", Image: &acp.ImageContent{Data: "AAA=", MimeType: "image/png"}}}
	want := `[{"type":"text","text":"","text_elements":[]},{"type":"image","url":"data:image/png;base64,AAA="}]`
	if got := jsonOf(t, promptInput(blocks)); got != want {
		t.Errorf("input\n%s\nwant\n%s", got, want)
	}
}

// An image goes only to a model that takes images.
func TestImageNeedsAModelThatTakesIt(t *testing.T) {
	f := codex()
	h := initialized(t, f)
	sid := h.session()
	img := []acp.ContentBlock{{Type: "image", Image: &acp.ImageContent{Data: "AAA=", MimeType: "image/png"}}}
	_, err := h.conn.Prompt(t.Context(), &acp.PromptRequest{SessionID: acp.SessionID(sid), Prompt: img})
	var e *acp.Error
	if !errors.As(err, &e) || e.Code != acp.ErrorCodeInvalidRequest {
		t.Errorf("image to a text model: %v", err)
	}
	if _, err := h.conn.SetSessionConfigOption(t.Context(), &acp.SetSessionConfigOptionRequest{SessionID: acp.SessionID(sid), ConfigID: "model",
		ValueID: &acp.SetSessionConfigOptionRequestValueID{Value: appservertest.Model2}}); err != nil {
		t.Fatal(err)
	}
	f.Turn("turn_1", "completed")
	if _, err := h.conn.Prompt(t.Context(), &acp.PromptRequest{SessionID: acp.SessionID(sid), Prompt: img}); err != nil {
		t.Errorf("image to an image model: %v", err)
	}
}

// A turn Codex ended before turn/start's answer still ends the prompt,
// and a missing login fails it as Authentication required.
func TestTurnEnds(t *testing.T) {
	f := codex()
	h := initialized(t, f)
	sid := h.session()
	prompt := func() (*acp.PromptResponse, error) {
		return h.conn.Prompt(t.Context(), &acp.PromptRequest{SessionID: acp.SessionID(sid), Prompt: []acp.ContentBlock{textBlock("go")}})
	}
	f.On("turn/start", func(json.RawMessage) (any, error) {
		f.Notify("turn/completed", map[string]any{"threadId": "thr_1", "turn": appservertest.TurnOf("turn_9", "completed")})
		return map[string]any{"turn": appservertest.TurnOf("turn_9", "inProgress")}, nil
	})
	replied := make(chan struct{}) // the next turn's script isn't this answer's
	f.Then("turn/start", func(json.RawMessage) { close(replied) })
	if resp, err := prompt(); err != nil || resp.StopReason != acp.StopReasonEndTurn {
		t.Errorf("ended before its answer: %v, %v", resp, err)
	}
	<-replied
	unauthorized := appservertest.TurnOf("turn_1", "failed")
	unauthorized["error"] = map[string]any{"message": "401", "codexErrorInfo": "unauthorized"}
	f.Turn("turn_1", "", note{Method: "turn/completed", Params: map[string]any{"threadId": "thr_1", "turn": unauthorized}})
	var e *acp.Error
	if _, err := prompt(); !errors.As(err, &e) || e.Code != acp.ErrorCodeAuthenticationRequired {
		t.Errorf("unauthorized turn: %v", err)
	}
}

// A turn Codex ended with an error fails the prompt, which alone has
// Codex's words; an error Codex retries shows nowhere, a spent limit's
// words are also agent text, and another turn's error is only that.
func TestFailedTurns(t *testing.T) {
	const words = "stream disconnected before completion: failed to parse ResponseCompleted: missing field `total_tokens`"
	failure := func(message, info string) map[string]any {
		return map[string]any{"message": message, "codexErrorInfo": info, "additionalDetails": nil}
	}
	errorNote := func(turn string, retry bool, e map[string]any) note {
		return note{Method: "error", Params: map[string]any{"threadId": "thr_1", "turnId": turn, "willRetry": retry, "error": e}}
	}
	ends := func(status any, e map[string]any) note {
		turn := appservertest.TurnOf("turn_1", "")
		turn["status"] = status
		if e != nil {
			turn["error"] = e
		}
		return note{Method: "turn/completed", Params: map[string]any{"threadId": "thr_1", "turn": turn}}
	}
	text := func(s string) string {
		return `{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"` + s + `\n\n"}}`
	}
	const titled = `{"sessionUpdate":"session_info_update","title":"go"}`
	other := failure(words, "other")
	details := `{"codexErrorInfo":"other","details":"` + words + `"}`
	tokens := map[string]int{"total": 150, "input": 120, "cached": 20, "output": 30, "reasoning": 5}
	tooLarge := failure(`{"error":{"message":"The request is too large. Try a smaller loaf.","type":"invalid_request_error","code":"request_too_large"}}`, "other")
	spent := failure(`{"error":{"message":"No flour left.","type":"insufficient_quota"}}`, "usageLimitExceeded")
	limit := failure("You've hit your usage limit.", "usageLimitExceeded")
	for _, c := range []struct {
		name  string
		notes []note
		data  string // the error's data, "" for a prompt that ends end_turn
		want  []string
	}{
		{"after retries", []note{errorNote("turn_1", true, failure("Reconnecting... 5/5", "other")), errorNote("turn_1", false, other), ends("failed", other)},
			details, []string{titled}},
		{"said by turn/completed alone", []note{ends("failed", other)}, details, []string{titled}},
		{"turn/completed not decoded", []note{errorNote("turn_1", false, other), ends(map[string]any{"type": "failed"}, nil)}, details, []string{titled}},
		{"interrupted by Codex", []note{ends("interrupted", other)}, details, []string{titled}},
		{"with its tokens", []note{usageNote(tokens, tokens, nil), errorNote("turn_1", false, other), ends("failed", other)},
			`{"codexErrorInfo":"other","details":"` + words + `","usage":{"totalTokens":150,"inputTokens":100,"outputTokens":30,"thoughtTokens":5,"cachedReadTokens":20,"cachedWriteTokens":0}}`,
			[]string{titled}},
		{"no reason", []note{ends("failed", nil)}, `{"details":"Codex ended the turn and gave no reason"}`, []string{titled}},
		{"a service's JSON", []note{ends("failed", failure(`{"type":"error","status":503,"error":{"type":"server_error","message":"Overloaded"}}`, "other"))},
			`{"codexErrorInfo":"other","details":"Overloaded"}`, []string{titled}},
		{"an HTTP error's body", []note{errorNote("turn_1", false, tooLarge), ends("failed", tooLarge)},
			`{"codexErrorInfo":"other","details":"The request is too large. Try a smaller loaf."}`, []string{titled}},
		{"a spent limit's body", []note{errorNote("turn_1", false, spent), ends("failed", spent)},
			`{"codexErrorInfo":"usageLimitExceeded","message":"No flour left."}`, []string{text("No flour left.")}},
		{"another turn's body", []note{errorNote("turn_0", false, tooLarge), ends("completed", nil)}, "",
			[]string{text("The request is too large. Try a smaller loaf."), titled}},
		{"a spent limit", []note{errorNote("turn_1", false, limit), ends("failed", limit)},
			`{"codexErrorInfo":"usageLimitExceeded","message":"You've hit your usage limit."}`, []string{text("You've hit your usage limit.")}},
		{"another turn's", []note{errorNote("turn_0", false, failure("boom", "other")), ends("completed", nil)}, "", []string{text("boom"), titled}},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := codex()
			f.Turn("turn_1", "", c.notes...)
			h := initialized(t, f)
			sid := h.session()
			resp, err := h.conn.Prompt(t.Context(), &acp.PromptRequest{SessionID: acp.SessionID(sid), Prompt: []acp.ContentBlock{textBlock("go")}})
			if c.data == "" {
				if err != nil || resp.StopReason != acp.StopReasonEndTurn {
					t.Errorf("prompt: %v, %v", resp, err)
				}
			} else if e, ok := errors.AsType[*acp.Error](err); !ok || e.Code != acp.ErrorCodeInternalError || string(e.Data) != c.data {
				t.Errorf("prompt: %v, %v; want the data %s", resp, err, c.data)
			}
			if got, want := h.updates(), strings.Join(c.want, "\n"); got != want {
				t.Errorf("updates\n%s\nwant\n%s", got, want)
			}
		})
	}
}

// A service's JSON error reads as its message, alone or after the words
// Codex puts before a compaction's.
func TestServiceMessage(t *testing.T) {
	const body = `{"error": {"message": "Too large.", "type": "invalid_request_error", "param": null, "code": "request_too_large"}}`
	for _, c := range []struct{ text, want string }{
		{body, "Too large."},
		{"\n" + body + "\n", "Too large."},
		{`{"type":"error","status":400,"error":{"type":"invalid_request_error","message":"Too large."}}`, "Too large."},
		{"Error running remote compact task: " + body, "Error running remote compact task: Too large."},
		{"Error running remote compact task: stream disconnected", ""},
		{body + " (retried)", ""},
		{`{"error":{"message":"Too large.","type":"invalid_request_error"},"request_id":"req_1"}`, ""},
		{`{"type":"error","error":{"type":"invalid_request_error","message":"Too large."}}`, ""},
		{`{"type":"error","status":200,"error":{"type":"invalid_request_error","message":"Too large."}}`, ""},
		{`{"error":{"message":"Too large."}}`, ""},
		{`{"error":{"message":" ","type":"invalid_request_error"}}`, ""},
		{`{"error":{"message":{"text":"Too large."},"type":"invalid_request_error"}}`, ""},
		{`{"error":"Too large."}`, ""},
		{`{"message":"Too large."}`, ""},
		{`{"error":null}`, ""},
		{"null", ""},
		{"stream disconnected", ""},
		{"", ""},
	} {
		want := c.want
		if want == "" {
			want = c.text
		}
		if got := serviceMessage(c.text); got != want {
			t.Errorf("%s: %q, want %q", c.text, got, want)
		}
	}
}

// An error that comes before the prompt's turn has an id is the prompt's
// only if it is that turn's: another turn's is agent text, and the prompt
// ends as its own turn does.
func TestErrorBeforeTurnID(t *testing.T) {
	for _, c := range []struct{ name, turn, data, updates string }{
		{"its own", "turn_1", `{"codexErrorInfo":"other","details":"boom"}`, `{"sessionUpdate":"session_info_update","title":"go"}`},
		{"another turn's", "turn_0", "", `{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"boom\n\n"}}` + "\n" + `{"sessionUpdate":"session_info_update","title":"go"}`},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := codex()
			h := initialized(t, f)
			sid := h.session()
			f.On("turn/start", func(json.RawMessage) (any, error) {
				failed := appservertest.TurnOf(c.turn, "failed")
				failed["error"] = map[string]any{"message": "boom", "codexErrorInfo": "other"}
				f.Notify("error", map[string]any{"threadId": "thr_1", "turnId": c.turn, "willRetry": false, "error": failed["error"]})
				f.Notify("turn/completed", map[string]any{"threadId": "thr_1", "turn": failed})
				// Answered after what was sent before it is read: both came
				// before the turn's id.
				_, err := f.Ask(bounded(t), "test/sync", map[string]any{"threadId": "none"})
				return map[string]any{"turn": appservertest.TurnOf("turn_1", "inProgress")}, err
			})
			f.Then("turn/start", func(json.RawMessage) {
				f.Notify("turn/completed", map[string]any{"threadId": "thr_1", "turn": appservertest.TurnOf("turn_1", "completed")})
			})
			resp, err := h.conn.Prompt(bounded(t), &acp.PromptRequest{SessionID: acp.SessionID(sid), Prompt: []acp.ContentBlock{textBlock("go")}})
			if c.data == "" {
				if err != nil || resp.StopReason != acp.StopReasonEndTurn {
					t.Errorf("prompt: %v, %v", resp, err)
				}
			} else if e, ok := errors.AsType[*acp.Error](err); !ok || string(e.Data) != c.data {
				t.Errorf("prompt: %v, %v; want the data %s", resp, err, c.data)
			}
			if got := h.updates(); got != c.updates {
				t.Errorf("updates\n%s\nwant\n%s", got, c.updates)
			}
		})
	}
}

// A turn Codex runs by itself, toward a goal, that ends with an error
// shows Codex's words as agent text; one that a cancel interrupted
// doesn't.
func TestAGoalsTurnFails(t *testing.T) {
	f := goalCodex("complete")
	h := initialized(t, f)
	sid := h.session()
	fails := func(id string, retry bool, words string) {
		f.Notify("error", map[string]any{"threadId": "thr_1", "turnId": id, "willRetry": retry, "error": map[string]any{"message": words, "codexErrorInfo": "other"}})
	}
	ownTurn(t, f, "turn_2")
	if err := h.conn.Cancel(t.Context(), &acp.CancelNotification{SessionID: acp.SessionID(sid)}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Await(bounded(t), "turn/interrupt", 0); err != nil {
		t.Fatal(err)
	}
	fails("turn_2", false, "stopped")
	f.Notify("turn/completed", map[string]any{"threadId": "thr_1", "turn": appservertest.TurnOf("turn_2", "interrupted")})
	ownTurn(t, f, "turn_3")
	fails("turn_3", true, "Reconnecting... 1/5")
	fails("turn_3", false, "boom")
	want := `{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"boom\n\n"}}`
	if got := h.waitUpdates(1); got != want {
		t.Errorf("updates\n%s\nwant\n%s", got, want)
	}
}

// A prompt the client cancelled ends cancelled, though its turn failed as
// the cancel came.
func TestCancelOfAFailingTurn(t *testing.T) {
	f := codex()
	f.Turn("turn_1", "")
	f.On("turn/interrupt", appservertest.Reply(map[string]any{}))
	f.Then("turn/interrupt", func(json.RawMessage) {
		failed := appservertest.TurnOf("turn_1", "failed")
		failed["error"] = map[string]any{"message": "boom", "codexErrorInfo": "other"}
		f.Notify("error", map[string]any{"threadId": "thr_1", "turnId": "turn_1", "willRetry": false, "error": failed["error"]})
		f.Notify("turn/completed", map[string]any{"threadId": "thr_1", "turn": failed})
	})
	h := initialized(t, f)
	sid := h.session()
	done := make(chan struct{})
	go func() {
		defer close(done)
		resp, err := h.conn.Prompt(context.Background(), &acp.PromptRequest{SessionID: acp.SessionID(sid), Prompt: []acp.ContentBlock{textBlock("go")}})
		if err != nil || resp.StopReason != acp.StopReasonCancelled {
			t.Errorf("prompt: %v, %v", resp, err)
		}
	}()
	if _, err := f.Await(t.Context(), "turn/start", 0); err != nil {
		t.Fatal(err)
	}
	if err := h.conn.Cancel(t.Context(), &acp.CancelNotification{SessionID: acp.SessionID(sid)}); err != nil {
		t.Fatal(err)
	}
	<-done
	if got := h.updates(); got != "" {
		t.Errorf("updates %s", got)
	}
}

// A warning is agent text without a message id.
func TestWarnings(t *testing.T) {
	f := codex()
	f.Turn("turn_1", "completed",
		note{Method: "warning", Params: map[string]any{"threadId": "thr_1", "message": "Careful"}},
		note{Method: "configWarning", Params: map[string]any{"summary": "Bad key", "details": "line 3"}})
	h := initialized(t, f)
	sid := h.session()
	h.prompt(sid, "go")
	want := `{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"Warning: Careful\n\n"}}` + "\n" +
		`{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"Config warning: Bad key\n\nline 3\n\n"}}` + "\n" +
		`{"sessionUpdate":"session_info_update","title":"go"}`
	if got := h.waitUpdates(3); got != want {
		t.Errorf("updates\n%s\nwant\n%s", got, want)
	}
}

// A live item that doesn't decode is logged and skipped, one of a kind
// the agent doesn't know shows nothing, and the turn goes on to its end,
// even when turn/completed's own items don't decode.
func TestPromptSkipsBadItems(t *testing.T) {
	f := codex()
	completed := appservertest.TurnOf("turn_1", "completed")
	completed["items"] = []any{map[string]any{"type": "agentMessage", "id": "msg_1", "text": 7}}
	f.Turn("turn_1", "",
		itemNote("item/started", map[string]any{"type": "commandExecution", "id": "call_bad", "command": []string{"secret-word"}, "status": "inProgress"}),
		itemNote("item/started", map[string]any{"type": "somethingNew", "id": "new_1"}),
		delta("item/agentMessage/delta", "msg_1", "Done"),
		note{Method: "turn/completed", Params: map[string]any{"threadId": "thr_1", "turn": completed}})
	h := initialized(t, f)
	sid := h.session()
	resp, err := h.conn.Prompt(t.Context(), &acp.PromptRequest{SessionID: acp.SessionID(sid), Prompt: []acp.ContentBlock{textBlock("go")}})
	if err != nil || resp.StopReason != acp.StopReasonEndTurn {
		t.Fatalf("prompt: %v, %v", resp, err)
	}
	want := `{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"Done"},"messageId":"msg_1"}` + "\n" +
		`{"sessionUpdate":"session_info_update","title":"go"}`
	if got := h.waitUpdates(2); got != want {
		t.Errorf("updates\n%s\nwant\n%s", got, want)
	}
	logs := h.logs.String()
	if !strings.Contains(logs, "method=item/started") || !strings.Contains(logs, "commandExecution") || strings.Contains(logs, "secret-word") {
		t.Errorf("log\n%s", logs)
	}
}

// A message that doesn't decode is logged by its method, never its
// content; a turn/completed that doesn't still ends the prompt by its
// turn's id.
func TestUndecodableMessages(t *testing.T) {
	f := codex()
	completed := appservertest.TurnOf("turn_1", "completed")
	completed["status"] = map[string]any{"type": "completed"}
	f.Turn("turn_1", "",
		note{Method: "item/agentMessage/delta", Params: map[string]any{"threadId": "thr_1", "turnId": "turn_1", "itemId": "msg_1", "delta": []string{"secret-word"}}},
		note{Method: "turn/completed", Params: map[string]any{"threadId": "thr_1", "turn": completed}})
	h := initialized(t, f)
	sid := h.session()
	resp, err := h.conn.Prompt(t.Context(), &acp.PromptRequest{SessionID: acp.SessionID(sid), Prompt: []acp.ContentBlock{textBlock("go")}})
	if err != nil || resp.StopReason != acp.StopReasonEndTurn {
		t.Fatalf("prompt: %v, %v", resp, err)
	}
	logs := h.logs.String()
	if !strings.Contains(logs, "method=item/agentMessage/delta") || !strings.Contains(logs, "method=turn/completed") || strings.Contains(logs, "secret-word") {
		t.Errorf("log\n%s", logs)
	}
}

// shortGrace has interrupted turns end interruptGrace sooner, for the
// test.
func shortGrace(t *testing.T) {
	t.Helper()
	old := interruptGrace
	interruptGrace = 50 * time.Millisecond
	t.Cleanup(func() { interruptGrace = old })
}

// A cancelled prompt whose turn/completed never comes ends cancelled
// after the grace period, the turn interrupted once.
func TestCancelWithoutTurnCompleted(t *testing.T) {
	shortGrace(t)
	f := codex()
	f.On("turn/interrupt", appservertest.Reply(map[string]any{}))
	f.Turn("turn_1", "")
	h := initialized(t, f)
	sid := h.session()
	type result struct {
		resp *acp.PromptResponse
		err  error
	}
	done := make(chan result, 1)
	go func() {
		resp, err := h.conn.Prompt(context.Background(), &acp.PromptRequest{SessionID: acp.SessionID(sid), Prompt: []acp.ContentBlock{textBlock("go")}})
		done <- result{resp, err}
	}()
	if _, err := f.Await(t.Context(), "turn/start", 0); err != nil {
		t.Fatal(err)
	}
	if err := h.conn.Cancel(t.Context(), &acp.CancelNotification{SessionID: acp.SessionID(sid)}); err != nil {
		t.Fatal(err)
	}
	select {
	case r := <-done:
		if r.err != nil || r.resp.StopReason != acp.StopReasonCancelled {
			t.Errorf("prompt: %v, %v", r.resp, r.err)
		}
	case <-time.After(5 * time.Second): // bounds a hang, orders nothing
		t.Fatal("the prompt still waits for turn/completed")
	}
	if got := f.Calls("turn/interrupt"); len(got) != 1 || string(got[0]) != `{"threadId":"thr_1","turnId":"turn_1"}` {
		t.Errorf("turn/interrupt %s", got)
	}
	if !strings.Contains(h.logs.String(), "an interrupted turn didn't end") {
		t.Errorf("log\n%s", h.logs.String())
	}
}

// A cancel before Codex has said the turn's id interrupts the turn once
// it has, and the prompt ends cancelled at its turn/completed.
func TestCancelBeforeTurnID(t *testing.T) {
	f := codex()
	release := make(chan struct{})
	f.On("turn/start", func(json.RawMessage) (any, error) {
		<-release
		return map[string]any{"turn": appservertest.TurnOf("turn_1", "inProgress")}, nil
	})
	f.On("turn/interrupt", appservertest.Reply(map[string]any{}))
	f.Then("turn/interrupt", func(json.RawMessage) {
		f.Notify("turn/completed", map[string]any{"threadId": "thr_1", "turn": appservertest.TurnOf("turn_1", "interrupted")})
	})
	h := initialized(t, f)
	sid := h.session()
	done := make(chan *acp.PromptResponse, 1)
	go func() {
		resp, err := h.conn.Prompt(context.Background(), &acp.PromptRequest{SessionID: acp.SessionID(sid), Prompt: []acp.ContentBlock{textBlock("go")}})
		if err != nil {
			t.Error(err)
		}
		done <- resp
	}()
	if _, err := f.Await(t.Context(), "turn/start", 0); err != nil {
		t.Fatal(err)
	}
	if err := h.conn.Cancel(t.Context(), &acp.CancelNotification{SessionID: acp.SessionID(sid)}); err != nil {
		t.Fatal(err)
	}
	// The cancel is a notification: a call after it is handled after it.
	if _, err := h.conn.SetSessionMode(t.Context(), &acp.SetSessionModeRequest{SessionID: acp.SessionID(sid), ModeID: "read-only"}); err != nil {
		t.Fatal(err)
	}
	if n := len(f.Calls("turn/interrupt")); n != 0 {
		t.Errorf("interrupted before the turn's id: %d", n)
	}
	close(release)
	if resp := <-done; resp == nil || resp.StopReason != acp.StopReasonCancelled {
		t.Errorf("prompt %v", resp)
	}
	if got := f.Calls("turn/interrupt"); len(got) != 1 || string(got[0]) != `{"threadId":"thr_1","turnId":"turn_1"}` {
		t.Errorf("turn/interrupt %s", got)
	}
}

// A turn/start answer that doesn't decode fails the prompt, and the turn
// Codex started is interrupted by the id turn/started gives.
func TestUnreadTurnStart(t *testing.T) {
	f := codex()
	f.On("turn/start", appservertest.Reply(map[string]any{"turn": "turn_1"}))
	f.Then("turn/start", func(json.RawMessage) {
		f.Notify("turn/started", map[string]any{"threadId": "thr_1", "turn": appservertest.TurnOf("turn_1", "inProgress")})
	})
	f.On("turn/interrupt", appservertest.Reply(map[string]any{}))
	f.Then("turn/interrupt", func(json.RawMessage) {
		f.Notify("turn/completed", map[string]any{"threadId": "thr_1", "turn": appservertest.TurnOf("turn_1", "interrupted")})
	})
	h := initialized(t, f)
	sid := h.session()
	_, err := h.conn.Prompt(t.Context(), &acp.PromptRequest{SessionID: acp.SessionID(sid), Prompt: []acp.ContentBlock{textBlock("go")}})
	var e *acp.Error
	if !errors.As(err, &e) || e.Code != acp.ErrorCodeInternalError {
		t.Errorf("prompt: %v", err)
	}
	if got := f.Calls("turn/interrupt"); len(got) != 1 || string(got[0]) != `{"threadId":"thr_1","turnId":"turn_1"}` {
		t.Errorf("turn/interrupt %s", got)
	}
}

// A cancel doesn't wait for Codex to answer turn/interrupt: the client's
// next request is answered while the interrupt is still unanswered.
func TestCancelDoesNotWaitForInterrupt(t *testing.T) {
	f := codex()
	release := make(chan struct{})
	f.On("turn/interrupt", func(json.RawMessage) (any, error) {
		<-release
		return map[string]any{}, nil
	})
	f.Then("turn/interrupt", func(json.RawMessage) {
		f.Notify("turn/completed", map[string]any{"threadId": "thr_1", "turn": appservertest.TurnOf("turn_1", "interrupted")})
	})
	f.Turn("turn_1", "", delta("item/agentMessage/delta", "msg_1", "Hi")) // the update says turn/started was handled
	h := initialized(t, f)
	released := false
	t.Cleanup(func() {
		if !released {
			close(release)
		}
	})
	sid := h.session()
	done := make(chan *acp.PromptResponse, 1)
	go func() {
		resp, err := h.conn.Prompt(context.Background(), &acp.PromptRequest{SessionID: acp.SessionID(sid), Prompt: []acp.ContentBlock{textBlock("go")}})
		if err != nil {
			t.Error(err)
		}
		done <- resp
	}()
	if _, err := f.Await(t.Context(), "turn/start", 0); err != nil {
		t.Fatal(err)
	}
	h.waitUpdates(1)
	if err := h.conn.Cancel(t.Context(), &acp.CancelNotification{SessionID: acp.SessionID(sid)}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Await(t.Context(), "turn/interrupt", 0); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second) // bounds a hang, orders nothing
	defer cancel()
	if _, err := h.conn.SetSessionMode(ctx, &acp.SetSessionModeRequest{SessionID: acp.SessionID(sid), ModeID: "read-only"}); err != nil {
		t.Fatalf("a request after the cancel: %v", err)
	}
	released = true
	close(release)
	if resp := <-done; resp == nil || resp.StopReason != acp.StopReasonCancelled {
		t.Errorf("prompt %v", resp)
	}
}

// The client going mid-turn ends Serve though Codex never answers
// turn/interrupt.
func TestDisconnectDoesNotWaitForInterrupt(t *testing.T) {
	f := codex()
	release := make(chan struct{})
	f.On("turn/interrupt", func(json.RawMessage) (any, error) {
		<-release
		return map[string]any{}, nil
	})
	f.Turn("turn_1", "", delta("item/agentMessage/delta", "msg_1", "Hi")) // the update says turn/started was handled
	h := initialized(t, f)
	t.Cleanup(func() { close(release) })
	sid := h.session()
	go func() {
		_, _ = h.conn.Prompt(context.Background(), &acp.PromptRequest{SessionID: acp.SessionID(sid), Prompt: []acp.ContentBlock{textBlock("go")}})
	}()
	if _, err := f.Await(t.Context(), "turn/start", 0); err != nil {
		t.Fatal(err)
	}
	h.waitUpdates(1)
	h.close()
	select {
	case err := <-h.done:
		h.done <- err // for the harness's cleanup
	case <-time.After(5 * time.Second): // bounds a hang, orders nothing
		t.Fatal("Serve still waits on turn/interrupt")
	}
}

// A cancel stops a prompt waiting for the running turn too: it ends
// cancelled without starting a turn.
func TestCancelQueuedPrompt(t *testing.T) {
	f := codex()
	f.Turn("turn_1", "", delta("item/agentMessage/delta", "msg_1", "Hi"))
	f.On("turn/interrupt", appservertest.Reply(map[string]any{}))
	f.Then("turn/interrupt", func(json.RawMessage) {
		f.Notify("turn/completed", map[string]any{"threadId": "thr_1", "turn": appservertest.TurnOf("turn_1", "interrupted")})
	})
	h := initialized(t, f)
	sid := h.session()
	type result struct {
		resp *acp.PromptResponse
		err  error
	}
	prompt := func() chan result {
		done := make(chan result, 1)
		go func() {
			resp, err := h.conn.Prompt(context.Background(), &acp.PromptRequest{SessionID: acp.SessionID(sid), Prompt: []acp.ContentBlock{textBlock("go")}})
			done <- result{resp, err}
		}()
		return done
	}
	first := prompt()
	h.waitUpdates(1) // the first prompt's turn runs
	second := prompt()
	h.waitSent("session/prompt", 2) // the second waits for it
	if err := h.conn.Cancel(t.Context(), &acp.CancelNotification{SessionID: acp.SessionID(sid)}); err != nil {
		t.Fatal(err)
	}
	for i, done := range []chan result{first, second} {
		select {
		case r := <-done:
			if r.err != nil || r.resp.StopReason != acp.StopReasonCancelled {
				t.Errorf("prompt %d: %v, %v", i+1, r.resp, r.err)
			}
		case <-time.After(5 * time.Second): // bounds a hang, orders nothing
			t.Fatalf("prompt %d didn't end", i+1)
		}
	}
	if n := len(f.Calls("turn/start")); n != 1 {
		t.Errorf("%d turns started, want 1", n)
	}
}

// A prompt waiting for the running turn when the session closes, or is
// loaded again, ends cancelled and starts no turn on it.
func TestQueuedPromptAfterClose(t *testing.T) {
	for _, how := range []string{"close", "load"} {
		t.Run(how, func(t *testing.T) {
			f := codex()
			f.Turn("turn_1", "", delta("item/agentMessage/delta", "msg_1", "Hi"))
			f.On("turn/interrupt", appservertest.Reply(map[string]any{}))
			f.Then("turn/interrupt", func(json.RawMessage) {
				f.Notify("turn/completed", map[string]any{"threadId": "thr_1", "turn": appservertest.TurnOf("turn_1", "interrupted")})
			})
			f.On("thread/resume", appservertest.Reply(appservertest.Opened(appservertest.Thread("thr_1", "/w/proj"))))
			f.On("thread/items/list", appservertest.Reply(map[string]any{"data": []any{}, "nextCursor": nil}))
			var log logBuffer
			h := initialized(t, f, debugLog(&log))
			sid := h.session()
			type result struct {
				resp *acp.PromptResponse
				err  error
			}
			prompt := func() chan result {
				done := make(chan result, 1)
				go func() {
					resp, err := h.conn.Prompt(context.Background(), &acp.PromptRequest{SessionID: acp.SessionID(sid), Prompt: []acp.ContentBlock{textBlock("go")}})
					done <- result{resp, err}
				}()
				return done
			}
			first := prompt()
			h.waitUpdates(1) // the first prompt's turn runs
			second := prompt()
			waitLog(t, &log, "a prompt waits for the turn before it")
			var err error
			if how == "close" {
				_, err = h.conn.CloseSession(t.Context(), &acp.CloseSessionRequest{SessionID: acp.SessionID(sid)})
			} else {
				_, err = h.conn.LoadSession(t.Context(), &acp.LoadSessionRequest{SessionID: acp.SessionID(sid), Cwd: "/w/proj", MCPServers: []acp.MCPServer{}})
			}
			if err != nil {
				t.Fatal(err)
			}
			for i, done := range []chan result{first, second} {
				select {
				case r := <-done:
					if r.err != nil || r.resp.StopReason != acp.StopReasonCancelled {
						t.Errorf("prompt %d: %v, %v", i+1, r.resp, r.err)
					}
				case <-time.After(5 * time.Second): // bounds a hang, orders nothing
					t.Fatalf("prompt %d didn't end", i+1)
				}
			}
			if n := len(f.Calls("turn/start")); n != 1 {
				t.Errorf("%d turns started, want 1", n)
			}
		})
	}
}

// A prompt withdrawn while turn/start is unanswered ends at once, and the
// turn Codex then starts is interrupted.
func TestWithdrawnDuringTurnStart(t *testing.T) {
	f := codex()
	release := make(chan struct{})
	var starts, answered atomic.Int32
	f.On("turn/start", func(json.RawMessage) (any, error) {
		if starts.Add(1) == 1 {
			<-release
			return map[string]any{"turn": appservertest.TurnOf("turn_1", "inProgress")}, nil
		}
		return map[string]any{"turn": appservertest.TurnOf("turn_2", "inProgress")}, nil
	})
	f.Then("turn/start", func(json.RawMessage) {
		if answered.Add(1) == 1 { // turn_2's: turn_1's is answered last
			f.Notify("turn/completed", map[string]any{"threadId": "thr_1", "turn": appservertest.TurnOf("turn_2", "completed")})
		}
	})
	f.On("turn/interrupt", appservertest.Reply(map[string]any{}))
	h := initialized(t, f)
	sid := h.session()
	ctx, cancel := context.WithCancel(t.Context())
	withdrawn := make(chan error, 1)
	go func() {
		_, err := h.conn.Prompt(ctx, &acp.PromptRequest{SessionID: acp.SessionID(sid), Prompt: []acp.ContentBlock{textBlock("go")}})
		withdrawn <- err
	}()
	if _, err := f.Await(t.Context(), "turn/start", 0); err != nil {
		t.Fatal(err)
	}
	cancel()
	if err := <-withdrawn; err == nil {
		t.Fatal("the withdrawn prompt answered")
	}
	// The next prompt starts its turn once the withdrawn one has ended.
	if resp, err := h.conn.Prompt(t.Context(), &acp.PromptRequest{SessionID: acp.SessionID(sid), Prompt: []acp.ContentBlock{textBlock("go")}}); err != nil || resp.StopReason != acp.StopReasonEndTurn {
		t.Fatalf("next prompt: %v, %v", resp, err)
	}
	close(release)
	ctx, stop := context.WithTimeout(t.Context(), 5*time.Second) // bounds a hang, orders nothing
	defer stop()
	got, err := f.Await(ctx, "turn/interrupt", 0)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != `{"threadId":"thr_1","turnId":"turn_1"}` {
		t.Errorf("turn/interrupt %s", got)
	}
}

// goalCodex is a fake whose thread thr_1 has a goal in status: Codex
// works on it by itself, in turns no prompt started.
func goalCodex(status string) *appservertest.Fake {
	f := codex()
	f.On("turn/interrupt", appservertest.Reply(map[string]any{}))
	f.On("thread/goal/get", appservertest.Reply(map[string]any{"goal": map[string]any{"threadId": "thr_1", "objective": "bake ten loaves", "status": status}}))
	f.On("thread/goal/set", appservertest.Reply(map[string]any{}))
	return f
}

// ownTurn has the fake start turn id by itself; the agent has read that
// once it returns.
func ownTurn(t *testing.T, f *appservertest.Fake, id string) {
	t.Helper()
	f.Notify("turn/started", map[string]any{"threadId": "thr_1", "turn": appservertest.TurnOf(id, "inProgress")})
	// Answered after what was sent before it is read.
	if _, err := f.Ask(bounded(t), "test/sync", map[string]any{"threadId": "none"}); err != nil {
		t.Error(err)
	}
}

// A cancel with no prompt running interrupts the turn Codex runs by
// itself toward a goal, refuses what that turn still asks, and pauses the
// goal, so Codex starts no other: one that starts before the goal is
// paused is interrupted too. A later prompt runs.
func TestCancelStopsAGoal(t *testing.T) {
	f := goalCodex("active")
	f.On("thread/goal/set", func(json.RawMessage) (any, error) { // Codex was between two turns
		ownTurn(t, f, "turn_3")
		return map[string]any{}, nil
	})
	h := initialized(t, f)
	sid := h.session()
	ownTurn(t, f, "turn_2")
	if err := h.conn.Cancel(t.Context(), &acp.CancelNotification{SessionID: acp.SessionID(sid)}); err != nil {
		t.Fatal(err)
	}
	for i, id := range []string{"turn_2", "turn_3"} {
		got, err := f.Await(bounded(t), "turn/interrupt", i)
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != `{"threadId":"thr_1","turnId":"`+id+`"}` {
			t.Errorf("turn/interrupt %s, want %s", got, id)
		}
		approval := map[string]any{"threadId": "thr_1", "turnId": id, "itemId": "call_1", "reason": nil}
		if got, err := f.Ask(bounded(t), "item/fileChange/requestApproval", approval); err != nil || string(got) != `{"decision":"cancel"}` {
			t.Errorf("asked by %s: %s, %v", id, got, err)
		}
	}
	if got := f.Calls("thread/goal/set"); len(got) != 1 || string(got[0]) != `{"status":"paused","threadId":"thr_1"}` {
		t.Errorf("thread/goal/set %s", got)
	}
	f.Notify("turn/completed", map[string]any{"threadId": "thr_1", "turn": appservertest.TurnOf("turn_3", "interrupted")})
	f.Turn("turn_4", "completed")
	if resp := h.prompt(sid, "hello"); resp.StopReason != acp.StopReasonEndTurn {
		t.Errorf("a later prompt ended %s", resp.StopReason)
	}
	if n := len(f.Calls("turn/interrupt")); n != 2 {
		t.Errorf("%d interrupts, want 2", n)
	}
}

// A cancel leaves a goal that isn't active as it is.
func TestCancelLeavesAFinishedGoal(t *testing.T) {
	f := goalCodex("complete")
	h := initialized(t, f)
	sid := h.session()
	if err := h.conn.Cancel(t.Context(), &acp.CancelNotification{SessionID: acp.SessionID(sid)}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Await(bounded(t), "thread/goal/get", 0); err != nil {
		t.Fatal(err)
	}
	f.Turn("turn_1", "completed")
	h.prompt(sid, "hello")
	if got := f.Calls("thread/goal/set"); len(got) != 0 {
		t.Errorf("thread/goal/set %s", got)
	}
}

// A session closed while Codex works on a goal by itself interrupts that
// turn before it unsubscribes: the thread would work on unheard. So does
// one whose load fails after the resume set Codex to work again.
func TestCloseInterruptsAGoalsTurn(t *testing.T) {
	const want = `turn/interrupt {"threadId":"thr_1","turnId":"turn_2"}, thread/unsubscribe {"threadId":"thr_1"}`
	sent := func(f *appservertest.Fake) string {
		var order []string
		for _, c := range f.All() {
			if c.Method == "turn/interrupt" || c.Method == "thread/unsubscribe" {
				order = append(order, c.Method+" "+string(c.Params))
			}
		}
		return strings.Join(order, ", ")
	}
	t.Run("close", func(t *testing.T) {
		f := goalCodex("active")
		h := initialized(t, f)
		sid := h.session()
		ownTurn(t, f, "turn_2")
		if _, err := h.conn.CloseSession(t.Context(), &acp.CloseSessionRequest{SessionID: acp.SessionID(sid)}); err != nil {
			t.Fatal(err)
		}
		if got := sent(f); got != want {
			t.Errorf("sent %s", got)
		}
	})
	t.Run("failed load", func(t *testing.T) {
		f := goalCodex("active")
		f.On("thread/resume", appservertest.Reply(appservertest.Opened(appservertest.Thread("thr_1", "/w/proj"))))
		f.On("model/list", func(json.RawMessage) (any, error) {
			ownTurn(t, f, "turn_2")
			return nil, errors.New("models unavailable")
		})
		h := initialized(t, f)
		if _, err := h.conn.LoadSession(t.Context(), &acp.LoadSessionRequest{SessionID: "thr_1", Cwd: "/w/proj", MCPServers: []acp.MCPServer{}}); err == nil {
			t.Fatal("a load without models")
		}
		if got := sent(f); got != want {
			t.Errorf("sent %s", got)
		}
	})
}

// A goal's turn that Codex starts at the resume, before the session is
// open here, is still a cancel's to stop.
func TestCancelAfterLoadStopsAGoal(t *testing.T) {
	f := goalCodex("active")
	f.On("thread/resume", appservertest.Reply(appservertest.Opened(appservertest.Thread("thr_1", "/w/proj"))))
	f.On("model/list", func(json.RawMessage) (any, error) {
		ownTurn(t, f, "turn_2")
		return appservertest.Models(), nil
	})
	h := initialized(t, f)
	if _, err := h.conn.LoadSession(t.Context(), &acp.LoadSessionRequest{SessionID: "thr_1", Cwd: "/w/proj", MCPServers: []acp.MCPServer{}}); err != nil {
		t.Fatal(err)
	}
	if err := h.conn.Cancel(t.Context(), &acp.CancelNotification{SessionID: "thr_1"}); err != nil {
		t.Fatal(err)
	}
	if got, err := f.Await(bounded(t), "turn/interrupt", 0); err != nil || string(got) != `{"threadId":"thr_1","turnId":"turn_2"}` {
		t.Errorf("turn/interrupt %s, %v", got, err)
	}
}
