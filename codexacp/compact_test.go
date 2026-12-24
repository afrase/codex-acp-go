package codexacp

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/afrase/acp-go/steering"
	acp "github.com/afrase/acp-go/unstable"

	"github.com/afrase/codex-acp-go/appserver"
	"github.com/afrase/codex-acp-go/appserver/appservertest"
)

const (
	compactStarted = `{"sessionUpdate":"tool_call","toolCallId":"cc_1","title":"Compact conversation","kind":"think","status":"in_progress"}`
	compactDone    = `{"sessionUpdate":"tool_call_update","toolCallId":"cc_1","status":"completed","title":"Compact conversation"}`
	compactFailed  = `{"sessionUpdate":"tool_call_update","toolCallId":"cc_1","status":"failed","title":"Compact conversation"}`
)

// compactCodex is a fake that compacts as Codex 0.172.0 does: it answers
// thread/compact/start with nothing, then sends what then sends.
func compactCodex(then func(f *appservertest.Fake)) *appservertest.Fake {
	f := codex()
	f.On("turn/interrupt", appservertest.Reply(map[string]any{}))
	f.On("thread/settings/update", appservertest.Reply(map[string]any{}))
	f.On("thread/compact/start", appservertest.Reply(map[string]any{}))
	f.Then("thread/compact/start", func(json.RawMessage) { then(f) })
	return f
}

func turnNote(f *appservertest.Fake, method, id, status string) {
	f.Notify(method, map[string]any{"threadId": "thr_1", "turn": appservertest.TurnOf(id, status)})
}

// compacting starts the compaction's turn and its item.
func compacting(f *appservertest.Fake) {
	turnNote(f, "turn/started", "turn_1", "inProgress")
	n := itemNote("item/started", map[string]any{"type": "contextCompaction", "id": "cc_1"})
	f.Notify(n.Method, n.Params)
}

// compacted ends them.
func compacted(f *appservertest.Fake) {
	n := itemNote("item/completed", map[string]any{"type": "contextCompaction", "id": "cc_1"})
	f.Notify(n.Method, n.Params)
	turnNote(f, "turn/completed", "turn_1", "completed")
}

func tokenNote(f *appservertest.Fake, total, last int) {
	n := usageNote(map[string]int{"total": total, "input": total}, map[string]int{"total": last, "input": last}, 1000)
	f.Notify(n.Method, n.Params)
}

// answer is what a prompt ended with.
type answer struct {
	resp *acp.PromptResponse
	err  error
}

func (a answer) String() string {
	if a.err != nil {
		return a.err.Error()
	}
	return string(a.resp.StopReason)
}

// ask prompts sid with blocks, or with text, and gives the answer once it
// ends.
func (h *harness) ask(ctx context.Context, sid string, blocks ...acp.ContentBlock) chan answer {
	done := make(chan answer, 1)
	go func() {
		resp, err := h.conn.Prompt(ctx, &acp.PromptRequest{SessionID: acp.SessionID(sid), Prompt: blocks})
		done <- answer{resp, err}
	}()
	return done
}

// ended waits for a prompt's answer.
func ended(t *testing.T, done <-chan answer) answer {
	t.Helper()
	select {
	case a := <-done:
		return a
	case <-bounded(t).Done():
		t.Fatal("the prompt didn't end")
		return answer{}
	}
}

// methods is the app-server calls of methods so far, in order, with their
// params.
func methods(f *appservertest.Fake, methods ...string) string {
	var out []string
	for _, c := range f.All() {
		for _, m := range methods {
			if c.Method == m {
				out = append(out, m+" "+string(c.Params))
			}
		}
	}
	return strings.Join(out, "\n")
}

// "/compact", white space around it ignored, has Codex compact the thread
// in the session's model and effort, starts no turn with the text, and
// ends as the compaction's turn does: its call, the smaller context and
// the tokens it took, and no title from it.
func TestCompact(t *testing.T) {
	f := compactCodex(func(f *appservertest.Fake) {
		compacting(f)
		tokenNote(f, 500, 500) // the thread's, as it was
		tokenNote(f, 1010, 510)
		tokenNote(f, 1010, 80)
		compacted(f)
	})
	h := initialized(t, f)
	sid := h.session()
	if _, err := h.conn.SetSessionConfigOption(t.Context(), &acp.SetSessionConfigOptionRequest{SessionID: acp.SessionID(sid), ConfigID: optModel,
		ValueID: &acp.SetSessionConfigOptionRequestValueID{Value: appservertest.Model2}}); err != nil {
		t.Fatal(err)
	}
	resp := h.prompt(sid, " \n/compact\t\n")
	if resp.StopReason != acp.StopReasonEndTurn || resp.Usage == nil {
		t.Errorf("prompt ended %s", jsonOf(t, resp))
	}
	check(t, h.updates(), compactStarted,
		`{"sessionUpdate":"usage_update","used":500,"size":1000}`,
		`{"sessionUpdate":"usage_update","used":510,"size":1000}`,
		`{"sessionUpdate":"usage_update","used":80,"size":1000}`, compactDone)
	want := `thread/settings/update {"effort":"medium","model":"fake-model-2","threadId":"thr_1"}` + "\n" + `thread/compact/start {"threadId":"thr_1"}`
	if got := methods(f, "thread/settings/update", "thread/compact/start", "turn/start"); got != want {
		t.Errorf("calls\n%s\nwant\n%s", got, want)
	}
	f.Turn("turn_2", "completed")
	h.prompt(sid, "Bake bread")
	if got := h.updates(); !strings.HasSuffix(got, `{"sessionUpdate":"session_info_update","title":"Bake bread"}`) {
		t.Errorf("the first words aren't the title: %s", got)
	}
}

// In a resumed thread, whose total isn't known yet, a compaction counts
// what it took itself and not what the thread took before.
func TestCompactResumed(t *testing.T) {
	f := compactCodex(func(f *appservertest.Fake) {
		compacting(f)
		tokenNote(f, 500, 500)
		tokenNote(f, 1010, 510)
		tokenNote(f, 1010, 80)
		compacted(f)
	})
	f.On("thread/resume", appservertest.Reply(appservertest.Opened(appservertest.Thread("thr_1", "/w/proj"))))
	h := initialized(t, f)
	if _, err := h.conn.ResumeSession(t.Context(), &acp.ResumeSessionRequest{SessionID: "thr_1", Cwd: "/w/proj"}); err != nil {
		t.Fatal(err)
	}
	if got := h.waitOffer(); !strings.Contains(got, compactOffer) {
		t.Errorf("commands %s", got)
	}
	if resp := h.prompt("thr_1", "/compact"); resp.Usage == nil || resp.Usage.TotalTokens != 510 {
		t.Errorf("prompt ended %s", jsonOf(t, resp))
	}
}

// A Codex that can't set the thread's model compacts all the same.
func TestCompactWithoutSettings(t *testing.T) {
	f := compactCodex(func(f *appservertest.Fake) { compacting(f); compacted(f) })
	f.On("thread/settings/update", appservertest.Fail(appserver.CodeMethodNotFound, "no such method", nil))
	h := initialized(t, f)
	if resp := h.prompt(h.session(), "/compact"); resp.StopReason != acp.StopReasonEndTurn {
		t.Errorf("stop %s", resp.StopReason)
	}
}

// Only "/compact" is the command. With anything beside it the prompt, or
// the steered message, is refused and nothing is sent: Codex's compaction
// takes nothing.
func TestCompactPrompt(t *testing.T) {
	image := acp.ContentBlock{Type: "image", Image: &acp.ImageContent{MimeType: "image/png", Data: "AAA="}}
	file := acp.ContentBlock{Type: "resource_link", ResourceLink: &acp.ResourceLink{Name: "a.go", URI: "file:///w/a.go"}}
	text := func(s ...string) []acp.ContentBlock {
		var out []acp.ContentBlock
		for _, t := range s {
			out = append(out, textBlock(t))
		}
		return out
	}
	for _, c := range []struct {
		name            string
		blocks          []acp.ContentBlock
		compact, refuse bool
	}{
		{"alone", text("/compact"), true, false},
		{"white space", text("\n", " /compact\n", ""), true, false},
		{"words", text("/compact keep the recipe"), false, true},
		{"words on a line of their own", text("/compact\nkeep the recipe"), false, true},
		{"words in a block of their own", text("/compact", "keep the recipe"), false, true},
		{"an image", append(text("/compact"), image), false, true},
		{"a file first", append([]acp.ContentBlock{file}, text("/compact")...), false, true},
		{"another word", text("/compacted"), false, false},
		{"another case", text("/Compact"), false, false},
		{"in the text", text("What does /compact do?"), false, false},
		{"a skill", text("$compact"), false, false},
		{"an image alone", []acp.ContentBlock{image}, false, false},
		{"nothing", nil, false, false},
	} {
		got, err := compactPrompt(c.blocks)
		if got != c.compact || (err != nil) != c.refuse {
			t.Errorf("%s: %v, %v", c.name, got, err)
		}
	}
	f := codex()
	h := initialized(t, f)
	sid := h.session()
	h.waitOffer()
	before := len(f.All())
	refused := func(err error) {
		t.Helper()
		if e, ok := errors.AsType[*acp.Error](err); !ok || e.Code != acp.ErrorCodeInvalidRequest || !strings.Contains(e.Message, "send /compact alone") {
			t.Errorf("refused with %v", err)
		}
	}
	refused(ended(t, h.ask(t.Context(), sid, text("/compact keep the recipe")...)).err)
	_, err := steering.Steer(t.Context(), h.conn, sid, text("/compact keep the recipe"))
	refused(err)
	if calls := f.All()[before:]; len(calls) != 0 {
		t.Errorf("Codex heard %v", calls)
	}
}

// A compaction Codex ends with an error fails the prompt with its words,
// as any turn's does, and its call; so does one Codex refuses to start,
// with an error of a turn that never starts or, beside a turn it runs
// toward a goal, a warning.
func TestCompactFails(t *testing.T) {
	failure := map[string]any{"message": `{"error":{"message":"The request is too large. Try a smaller loaf.","type":"invalid_request_error","code":"request_too_large"}}`, "codexErrorInfo": "other"}
	refusal := map[string]any{"message": "Cannot start /compact. No bakery is open.", "codexErrorInfo": "badRequest"}
	errorNote := func(f *appservertest.Fake, turn string, e map[string]any) {
		f.Notify("error", map[string]any{"threadId": "thr_1", "turnId": turn, "willRetry": false, "error": e})
	}
	for _, c := range []struct {
		name    string
		then    func(*appservertest.Fake)
		data    string
		updates []string
	}{
		{"model error", func(f *appservertest.Fake) {
			compacting(f)
			errorNote(f, "turn_1", failure)
			turn := appservertest.TurnOf("turn_1", "failed")
			turn["error"] = failure
			f.Notify("turn/completed", map[string]any{"threadId": "thr_1", "turn": turn})
		}, `{"codexErrorInfo":"other","details":"The request is too large. Try a smaller loaf."}`, []string{compactStarted, compactFailed}},
		{"refused", func(f *appservertest.Fake) { errorNote(f, "turn_1", refusal) },
			`{"codexErrorInfo":"badRequest","details":"Cannot start /compact. No bakery is open."}`, nil},
		{"refused beside a goal's turn", func(f *appservertest.Fake) {
			f.Notify("warning", map[string]any{"threadId": "thr_1", "message": refusal["message"]})
		}, `{"codexErrorInfo":null,"details":"Cannot start /compact. No bakery is open."}`, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := initialized(t, compactCodex(c.then))
			got := ended(t, h.ask(t.Context(), h.session(), textBlock("/compact")))
			if e, ok := errors.AsType[*acp.Error](got.err); !ok || e.Code != acp.ErrorCodeInternalError || string(e.Data) != c.data {
				t.Errorf("prompt: %s, want the data %s", got, c.data)
			}
			if got, want := h.updates(), strings.Join(c.updates, "\n"); got != want {
				t.Errorf("updates\n%s\nwant\n%s", got, want)
			}
		})
	}
	t.Run("not taken", func(t *testing.T) {
		f := compactCodex(func(*appservertest.Fake) {})
		f.On("thread/compact/start", appservertest.Fail(appserver.CodeInternal, "failed to start compaction: closed", nil))
		h := initialized(t, f)
		got := ended(t, h.ask(t.Context(), h.session(), textBlock("/compact")))
		if e, ok := errors.AsType[*acp.Error](got.err); !ok || string(e.Data) != `{"details":"failed to start compaction: closed"}` {
			t.Errorf("prompt: %s", got)
		}
	})
}

// interrupts has the fake end a compaction once it is interrupted.
func interrupts(f *appservertest.Fake) {
	f.Then("turn/interrupt", func(json.RawMessage) { turnNote(f, "turn/completed", "turn_1", "interrupted") })
}

const interruptTurn1 = `turn/interrupt {"threadId":"thr_1","turnId":"turn_1"}`

// A cancel interrupts the compaction, one whose turn hasn't started yet
// once it has, and the prompt ends cancelled.
func TestCompactCancel(t *testing.T) {
	cancel := func(t *testing.T, h *harness, sid string) {
		t.Helper()
		if err := h.conn.Cancel(t.Context(), &acp.CancelNotification{SessionID: acp.SessionID(sid)}); err != nil {
			t.Fatal(err)
		}
	}
	t.Run("running", func(t *testing.T) {
		f := compactCodex(compacting)
		interrupts(f)
		h := initialized(t, f)
		sid := h.session()
		done := h.ask(t.Context(), sid, textBlock("/compact"))
		h.waitUpdates(1)
		cancel(t, h, sid)
		if got := ended(t, done); got.String() != "cancelled" {
			t.Errorf("prompt: %s", got)
		}
		check(t, h.updates(), compactStarted, compactFailed)
		if got := methods(f, "turn/interrupt"); got != interruptTurn1 {
			t.Errorf("calls\n%s", got)
		}
	})
	t.Run("before its turn", func(t *testing.T) {
		settleAfter(t, 50*time.Millisecond) // the fake may end the turn before it sends the item
		release := make(chan struct{})
		f := compactCodex(func(f *appservertest.Fake) { <-release; compacting(f) })
		interrupts(f)
		var log logBuffer
		h := initialized(t, f, debugLog(&log))
		sid := h.session()
		done := h.ask(t.Context(), sid, textBlock("/compact"))
		if _, err := f.Await(bounded(t), "thread/compact/start", 0); err != nil {
			t.Fatal(err)
		}
		cancel(t, h, sid)
		waitLog(t, &log, "goal not read") // the cancel is through: this Codex has no goals
		close(release)
		if got := ended(t, done); got.String() != "cancelled" {
			t.Errorf("prompt: %s", got)
		}
		if got := methods(f, "turn/interrupt"); got != interruptTurn1 {
			t.Errorf("calls\n%s", got)
		}
	})
	t.Run("before it is asked for", func(t *testing.T) {
		release := make(chan struct{})
		f := compactCodex(compacting)
		f.On("thread/settings/update", func(json.RawMessage) (any, error) { <-release; return map[string]any{}, nil })
		var log logBuffer
		h := initialized(t, f, debugLog(&log))
		sid := h.session()
		done := h.ask(t.Context(), sid, textBlock("/compact"))
		if _, err := f.Await(bounded(t), "thread/settings/update", 0); err != nil {
			t.Fatal(err)
		}
		cancel(t, h, sid)
		waitLog(t, &log, "goal not read")
		close(release)
		if got := ended(t, done); got.String() != "cancelled" {
			t.Errorf("prompt: %s", got)
		}
		if n := len(f.Calls("thread/compact/start")); n != 0 {
			t.Errorf("%d compactions, want none", n)
		}
	})
}

// startsLate is a session whose compaction's turn starts once release is
// closed.
func startsLate(t *testing.T, log *logBuffer) (h *harness, sid string, release chan struct{}) {
	t.Helper()
	settleAfter(t, 50*time.Millisecond) // the fake may end the turn before it sends the item
	release = make(chan struct{})
	f := compactCodex(func(f *appservertest.Fake) { <-release; compacting(f) })
	interrupts(f)
	h = initialized(t, f, debugLog(log))
	sid = h.session()
	return h, sid, release
}

// A session closed before the compaction's turn has started waits for the
// turn, whose id comes only with turn/started, and interrupts it before it
// unsubscribes.
func TestCloseBeforeCompactsTurn(t *testing.T) {
	var log logBuffer
	h, sid, release := startsLate(t, &log)
	done := h.ask(t.Context(), sid, textBlock("/compact"))
	if _, err := h.fake.Await(bounded(t), "thread/compact/start", 0); err != nil {
		t.Fatal(err)
	}
	closed := make(chan error, 1)
	go func() {
		_, err := h.conn.CloseSession(t.Context(), &acp.CloseSessionRequest{SessionID: acp.SessionID(sid)})
		closed <- err
	}()
	h.waitSent("session/close", 1)
	close(release)
	select {
	case err := <-closed:
		if err != nil {
			t.Error(err)
		}
	case <-bounded(t).Done(): // well within the grace a turn that never starts gets
		t.Fatal("the session didn't close")
	}
	if got := ended(t, done); got.String() != "cancelled" {
		t.Errorf("prompt: %s", got)
	}
	if got, want := methods(h.fake, "turn/interrupt", "thread/unsubscribe"), interruptTurn1+"\n"+`thread/unsubscribe {"threadId":"thr_1"}`; got != want {
		t.Errorf("calls\n%s\nwant\n%s", got, want)
	}
}

// A prompt withdrawn before the compaction's turn has started holds the
// next one back until that turn has started and is interrupted.
func TestWithdrawnBeforeCompactsTurn(t *testing.T) {
	ctx, withdraw := context.WithCancel(t.Context())
	defer withdraw()
	var log logBuffer
	h, sid, release := startsLate(t, &log)
	done := h.ask(ctx, sid, textBlock("/compact"))
	if _, err := h.fake.Await(bounded(t), "thread/compact/start", 0); err != nil {
		t.Fatal(err)
	}
	h.fake.Turn("turn_2", "completed")
	withdraw()
	h.waitSent("$/cancel_request", 1)
	next := h.ask(t.Context(), sid, textBlock("Bake bread"))
	waitLog(t, &log, "a prompt waits for the turn before it")
	close(release)
	if got := ended(t, done); got.err == nil {
		t.Errorf("the withdrawn prompt: %s", got)
	}
	if got := ended(t, next); got.String() != "end_turn" {
		t.Errorf("next prompt: %s", got)
	}
	if got := methods(h.fake, "turn/interrupt", "turn/start"); !strings.HasPrefix(got, interruptTurn1+"\nturn/start ") {
		t.Errorf("calls\n%s", got)
	}
}

// A second prompt waits for the compaction. A message steered into one
// isn't sent to Codex, which would refuse it: the client is told to
// prompt, or it gets a turn of its own once the compaction has ended.
func TestPromptDuringCompact(t *testing.T) {
	release := make(chan struct{})
	f := compactCodex(func(f *appservertest.Fake) { compacting(f); <-release; compacted(f) })
	f.Turn("turn_2", "completed")
	var log logBuffer
	h := initialized(t, f, debugLog(&log))
	sid := h.session()
	first := h.ask(t.Context(), sid, textBlock("/compact"))
	h.waitUpdates(1)
	if out, err := steering.Steer(t.Context(), h.conn, sid, []acp.ContentBlock{textBlock("and rolls")}); err != nil || out != steering.PromptRequired {
		t.Errorf("steered: %s, %v", out, err)
	}
	second := h.ask(t.Context(), sid, textBlock("Bake bread"))
	waitLog(t, &log, "a prompt waits for the turn before it")
	var resp steering.Response
	if err := h.conn.Call(t.Context(), steering.Method, steering.Request[acp.ContentBlock]{SessionID: sid, Prompt: []acp.ContentBlock{textBlock("and rolls")}}, &resp); err != nil || resp.Outcome != steering.StartedNewTurn {
		t.Errorf("steered with no idle behaviour: %v, %v", resp, err)
	}
	if got := methods(f, "turn/start", "turn/steer"); got != "" {
		t.Errorf("during the compaction, Codex heard\n%s", got)
	}
	close(release)
	for _, done := range []<-chan answer{first, second} {
		if got := ended(t, done); got.String() != "end_turn" {
			t.Errorf("prompt: %s", got)
		}
	}
	if _, err := f.Await(bounded(t), "turn/start", 1); err != nil { // the steered message's
		t.Fatal(err)
	}
}

// "/compact" steered into a prompt's turn isn't words for the model: it
// compacts once that turn has ended.
func TestSteerCompact(t *testing.T) {
	f := compactCodex(func(f *appservertest.Fake) { compacting(f); compacted(f) })
	release := make(chan struct{})
	f.On("turn/start", appservertest.Reply(map[string]any{"turn": appservertest.TurnOf("turn_0", "inProgress")}))
	f.Then("turn/start", func(json.RawMessage) { <-release; turnNote(f, "turn/completed", "turn_0", "completed") })
	h := initialized(t, f)
	sid := h.session()
	first := h.ask(t.Context(), sid, textBlock("Bake bread"))
	if _, err := f.Await(bounded(t), "turn/start", 0); err != nil {
		t.Fatal(err)
	}
	compact := []acp.ContentBlock{textBlock("/compact")}
	if out, err := steering.Steer(t.Context(), h.conn, sid, compact); err != nil || out != steering.PromptRequired {
		t.Errorf("steered: %s, %v", out, err)
	}
	var resp steering.Response
	if err := h.conn.Call(t.Context(), steering.Method, steering.Request[acp.ContentBlock]{SessionID: sid, Prompt: compact}, &resp); err != nil || resp.Outcome != steering.StartedNewTurn {
		t.Errorf("steered with no idle behaviour: %v, %v", resp, err)
	}
	if got := methods(f, "turn/steer", "thread/compact/start"); got != "" {
		t.Errorf("during the turn, Codex heard\n%s", got)
	}
	close(release)
	if got := ended(t, first); got.String() != "end_turn" {
		t.Errorf("prompt: %s", got)
	}
	if _, err := f.Await(bounded(t), "thread/compact/start", 0); err != nil {
		t.Fatal(err)
	}
	check(t, h.waitUpdates(3), `{"sessionUpdate":"session_info_update","title":"Bake bread"}`, compactStarted, compactDone)
}

// Codex interrupts the turn it runs toward a goal to compact: the prompt
// is the compaction's, and that turn's end and error aren't its own.
func TestCompactDuringAGoalsTurn(t *testing.T) {
	f := compactCodex(func(f *appservertest.Fake) {
		f.Notify("error", map[string]any{"threadId": "thr_1", "turnId": "turn_0", "willRetry": false, "error": map[string]any{"message": "boom", "codexErrorInfo": "other"}})
		turnNote(f, "turn/completed", "turn_0", "interrupted")
		compacting(f)
		compacted(f)
	})
	h := initialized(t, f)
	sid := h.session()
	ownTurn(t, f, "turn_0")
	if resp := h.prompt(sid, "/compact"); resp.StopReason != acp.StopReasonEndTurn {
		t.Errorf("stop %s", resp.StopReason)
	}
	check(t, h.updates(), `{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"boom\n\n"}}`, compactStarted, compactDone)
}

// settleAfter has a turn's end that may not be the compaction's stand
// after d, for the test.
func settleAfter(t *testing.T, d time.Duration) {
	t.Helper()
	old := compactSettle
	compactSettle = d
	t.Cleanup(func() { compactSettle = old })
}

// goalNext starts the goal's next turn, turn_0, after the compaction was
// asked for, as Codex does when the prompt before has just ended.
func goalNext(f *appservertest.Fake) { turnNote(f, "turn/started", "turn_0", "inProgress") }

// goalItem starts an item of the goal's turn.
func goalItem(f *appservertest.Fake, item map[string]any) {
	f.Notify("item/started", map[string]any{"threadId": "thr_1", "turnId": "turn_0", "item": item})
}

// A turn Codex starts toward a goal between the request and the
// compaction isn't the compaction: the prompt goes on to the compaction's
// end, and the prompt after it waits for that.
func TestCompactAfterAGoalsTurn(t *testing.T) {
	fails := func(f *appservertest.Fake) {
		e := map[string]any{"message": "The oven is cold.", "codexErrorInfo": "other"}
		f.Notify("error", map[string]any{"threadId": "thr_1", "turnId": "turn_0", "willRetry": false, "error": e})
		turn := appservertest.TurnOf("turn_0", "failed")
		turn["error"] = e
		f.Notify("turn/completed", map[string]any{"threadId": "thr_1", "turn": turn})
	}
	stopped := func(f *appservertest.Fake) { turnNote(f, "turn/completed", "turn_0", "interrupted") }
	const words = `{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"The oven is cold.\n\n"}}`
	auto := map[string]any{"type": "contextCompaction", "id": "cc_0"}
	other := func(s string) string { return strings.ReplaceAll(s, "cc_1", "cc_0") }
	settleAfter(t, time.Hour) // the compaction comes: no wait runs out
	for _, c := range []struct {
		name    string
		goal    func(*appservertest.Fake)
		updates []string
	}{
		{"interrupted", stopped, []string{compactStarted, compactDone}},
		{"ended", func(f *appservertest.Fake) { turnNote(f, "turn/completed", "turn_0", "completed") }, []string{compactStarted, compactDone}},
		{"failed", fails, []string{compactStarted, compactDone, words}},
		{"interrupted as it compacts by itself", func(f *appservertest.Fake) { goalItem(f, auto); stopped(f) },
			[]string{other(compactStarted), other(compactFailed), compactStarted, compactDone}},
		{"ended once it had compacted by itself", func(f *appservertest.Fake) {
			goalItem(f, auto)
			f.Notify("item/completed", map[string]any{"threadId": "thr_1", "turnId": "turn_0", "item": auto})
			goalItem(f, map[string]any{"type": "agentMessage", "id": "m_1", "text": ""})
			turnNote(f, "turn/completed", "turn_0", "completed")
		}, []string{other(compactStarted), other(compactDone), compactStarted, compactDone}},
	} {
		t.Run(c.name, func(t *testing.T) {
			release := make(chan struct{})
			f := compactCodex(func(f *appservertest.Fake) { goalNext(f); c.goal(f); compacting(f); <-release; compacted(f) })
			f.Turn("turn_2", "completed")
			var log logBuffer
			h := initialized(t, f, debugLog(&log))
			sid := h.session()
			first := h.ask(t.Context(), sid, textBlock("/compact"))
			if _, err := f.Await(bounded(t), "thread/compact/start", 0); err != nil {
				t.Fatal(err)
			}
			second := h.ask(t.Context(), sid, textBlock("Bake bread"))
			waitLog(t, &log, "a prompt waits for the turn before it")
			if !h.until(5*time.Second, func(cl *client) bool { return slices.Contains(cl.updates, compactStarted) }) {
				t.Errorf("no compaction:\n%s", h.updates())
			}
			select {
			case a := <-first:
				t.Errorf("the prompt ended %s before the compaction", a)
				first <- a
			default:
			}
			if got := methods(f, "turn/start"); got != "" {
				t.Errorf("during the compaction, Codex heard\n%s", got)
			}
			close(release)
			for _, done := range []<-chan answer{first, second} {
				if got := ended(t, done); got.String() != "end_turn" {
					t.Errorf("prompt: %s", got)
				}
			}
			check(t, h.updates(), append(c.updates, `{"sessionUpdate":"session_info_update","title":"Bake bread"}`)...)
		})
	}
}

// A cancel during the goal's turn reaches the compaction Codex starts
// after it all the same.
func TestCancelCompactAfterAGoalsTurn(t *testing.T) {
	f := compactCodex(goalNext)
	f.Then("turn/interrupt", func(params json.RawMessage) {
		if strings.Contains(string(params), "turn_0") {
			turnNote(f, "turn/completed", "turn_0", "interrupted")
			turnNote(f, "turn/started", "turn_1", "inProgress")
		} else {
			turnNote(f, "turn/completed", "turn_1", "interrupted")
		}
	})
	settleAfter(t, 50*time.Millisecond) // no item: Codex was stopped before it
	h := initialized(t, f)
	sid := h.session()
	done := h.ask(t.Context(), sid, textBlock("/compact"))
	if _, err := f.Await(bounded(t), "thread/compact/start", 0); err != nil {
		t.Fatal(err)
	}
	if err := h.conn.Cancel(t.Context(), &acp.CancelNotification{SessionID: acp.SessionID(sid)}); err != nil {
		t.Fatal(err)
	}
	if got := ended(t, done); got.String() != "cancelled" {
		t.Errorf("prompt: %s", got)
	}
	want := strings.ReplaceAll(interruptTurn1, "turn_1", "turn_0") + "\n" + interruptTurn1
	if got := methods(f, "turn/interrupt"); got != want {
		t.Errorf("calls\n%s\nwant\n%s", got, want)
	}
}

// A compaction that ends before its item, as a hook of the user's stops
// it, ends the prompt, whether or not Codex then goes on with a goal; one
// Codex refuses after the goal's turn started fails it.
func TestCompactWithoutItsItem(t *testing.T) {
	stopped := func(f *appservertest.Fake) {
		turnNote(f, "turn/started", "turn_1", "inProgress")
		turnNote(f, "turn/completed", "turn_1", "interrupted")
	}
	const refusal = "Cannot start /compact. No bakery is open."
	for _, c := range []struct {
		name   string
		settle time.Duration
		then   func(*appservertest.Fake)
		want   string
	}{
		{"nothing after", 50 * time.Millisecond, stopped, "cancelled"},
		{"a goal's turn after", time.Hour, func(f *appservertest.Fake) {
			stopped(f)
			goalNext(f) // and it doesn't end
			goalItem(f, map[string]any{"type": "agentMessage", "id": "m_1", "text": ""})
		}, "cancelled"},
		{"refused with a warning", time.Hour, func(f *appservertest.Fake) {
			goalNext(f)
			f.Notify("warning", map[string]any{"threadId": "thr_1", "message": refusal})
		}, refusal},
		{"refused with an error", time.Hour, func(f *appservertest.Fake) {
			goalNext(f)
			turnNote(f, "turn/completed", "turn_0", "interrupted")
			f.Notify("error", map[string]any{"threadId": "thr_1", "turnId": "turn_1", "willRetry": false, "error": map[string]any{"message": refusal, "codexErrorInfo": "badRequest"}})
		}, refusal},
	} {
		t.Run(c.name, func(t *testing.T) {
			settleAfter(t, c.settle)
			h := initialized(t, compactCodex(c.then))
			got := ended(t, h.ask(t.Context(), h.session(), textBlock("/compact")))
			words := got.String()
			if got.err != nil {
				words = codexWords(got.err)
			}
			if words != c.want {
				t.Errorf("prompt: %s, want %s", got, c.want)
			}
		})
	}
}
