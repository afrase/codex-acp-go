package codexacp

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	acp "github.com/afrase/acp-go/unstable"

	"github.com/afrase/codex-acp-go/appserver"
	"github.com/afrase/codex-acp-go/appserver/appservertest"
)

const (
	tooLargeBody = `{"error":{"message":"The bread doesn't fit the oven.","type":"invalid_request_error","code":"request_too_large"}}`
	leftOut      = `{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"This conversation was too large to compact with its pictures, so they were left out of what Codex keeps.\n\n"}}`
	catalogJSON  = `{"models":[{"slug":"fake-model","input_modalities":["text","image"],"context_window":272000.50},{"slug":"other","new":{"a":1}}]}`
	asOpened     = `{"features":{"cwd_relative_turn_diffs":false},"projects":{"/w/proj":{"trust_level":"trusted"}}}`
)

// stuck is a fake Codex with a thread whose images are too large for the
// server, as 0.172.0 behaves: a compaction fails while the thread is open
// with images, a failed thread isn't loaded anew, and one opened with
// model_catalog_json compacts.
type stuck struct {
	*appservertest.Fake
	fails    map[string]any // the error a compaction with images ends with
	models   string         // what codex debug models prints
	textErr  map[string]any // the error one without images ends with, if any
	reached  chan string    // each phase, as it begins
	modeFail bool           // the thread doesn't take the session's mode
	hold     string         // the phase that waits for release
	release  chan struct{}

	mu       sync.Mutex
	status   string
	failed   bool // the thread's turn before this one did
	textOnly bool // open with the list of models
	turns    int
	goal     string
	backFail string // what it isn't opened with as it was
	sticks   bool   // open without images, a failed thread stays failed
	left     int    // thread/reads until Codex drops a failed thread no one listens to; 0: someone does
	takes    int    // how many that is
	kept     bool   // the first thread/resume finds a turn running
	catalog  string
	perm     os.FileMode
	log      []string // what became of the thread, in order
}

func newStuck() *stuck {
	k := &stuck{Fake: codex(), models: catalogJSON, status: "idle", reached: make(chan string, 16), release: make(chan struct{}),
		fails: map[string]any{"message": tooLargeBody, "codexErrorInfo": "other"}}
	k.On("thread/start", func(json.RawMessage) (any, error) {
		opened := appservertest.Opened(appservertest.Thread("thr_1", "/w/proj"))
		opened["model"] = appservertest.Model2 // takes images
		return opened, nil
	})
	k.On("thread/settings/update", func(params json.RawMessage) (any, error) {
		if strings.Contains(string(params), "sandboxPolicy") {
			if k.modeFail {
				return nil, &appserver.Error{Code: appserver.CodeInternal, Message: "no"}
			}
			k.note("mode")
		}
		return map[string]any{}, nil
	})
	k.On("thread/compact/start", func(json.RawMessage) (any, error) {
		k.mu.Lock()
		defer k.mu.Unlock()
		k.turns++
		k.failed, k.status = k.status == "systemError", "active"
		return map[string]any{}, nil
	})
	k.Then("thread/compact/start", func(json.RawMessage) { k.compact() })
	k.On("turn/interrupt", appservertest.Reply(map[string]any{}))
	k.Then("turn/interrupt", func(params json.RawMessage) {
		k.mu.Lock()
		early := strings.Contains(string(params), `"turnId":""`)
		stays := early || k.sticks && k.textOnly && k.failed
		k.mu.Unlock()
		if !stays {
			k.end("interrupted", nil)
			return
		}
		k.set("systemError") // of an early one, the compaction ends before it starts
		k.Notify("turn/completed", map[string]any{"threadId": "thr_1", "turn": appservertest.TurnOf(k.turnNow(), "interrupted")})
	})
	k.On("thread/read", func(json.RawMessage) (any, error) {
		k.mu.Lock()
		defer k.mu.Unlock()
		if k.left--; k.left == 0 {
			k.status = "notLoaded"
			k.log = append(k.log, "dropped")
		}
		k.left = max(k.left, 0)
		thread := appservertest.Thread("thr_1", "/w/proj")
		thread["status"] = map[string]any{"type": k.status}
		return map[string]any{"thread": thread}, nil
	})
	k.On("thread/unsubscribe", func(json.RawMessage) (any, error) {
		k.note("unsubscribe")
		k.mu.Lock()
		defer k.mu.Unlock()
		if k.status == "systemError" {
			k.left = k.takes
		}
		return map[string]any{}, nil
	})
	k.On("thread/resume", k.resume)
	k.On("thread/goal/get", func(json.RawMessage) (any, error) {
		k.mu.Lock()
		defer k.mu.Unlock()
		if k.goal == "" {
			return map[string]any{"goal": nil}, nil
		}
		return map[string]any{"goal": map[string]any{"status": k.goal}}, nil
	})
	k.On("thread/goal/set", func(params json.RawMessage) (any, error) {
		var p struct{ Status string }
		_ = json.Unmarshal(params, &p)
		k.mu.Lock()
		k.goal = p.Status
		k.mu.Unlock()
		k.note("goal " + p.Status)
		return map[string]any{}, nil
	})
	return k
}

func (k *stuck) note(s string) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.log = append(k.log, s)
}

func (k *stuck) set(status string) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.status = status
}

func (k *stuck) story() string {
	k.mu.Lock()
	defer k.mu.Unlock()
	return strings.Join(k.log, ", ")
}

// phase says name begins, and waits if it is held.
func (k *stuck) phase(name string) {
	k.reached <- name
	if name == k.hold {
		<-k.release
	}
}

func (k *stuck) spawn(s appserver.Spec) (appserver.Proc, error) {
	if s.Args[0] != "debug" {
		return k.Spawn(s)
	}
	if got := strings.Join(append(s.Args, s.Dir, s.Path), " "); got != "debug models /w/proj /fake/codex" {
		return appserver.Proc{}, errors.New("started " + got)
	}
	k.phase("models")
	return appserver.Proc{Out: strings.NewReader(k.models)}, nil
}

func (k *stuck) turnNow() string {
	k.mu.Lock()
	defer k.mu.Unlock()
	return fmt.Sprint("turn_", k.turns)
}

func (k *stuck) compact() {
	k.mu.Lock()
	failed, textOnly := k.failed, k.textOnly
	k.mu.Unlock()
	turnNote(k.Fake, "turn/started", k.turnNow(), "inProgress")
	k.item("item/started")
	switch {
	case failed: // until it is interrupted
	case !textOnly:
		k.phase("fails")
		k.note("fails")
		k.end("failed", k.fails)
	default:
		k.phase("compact")
		if k.hold == "compact" { // interrupted by now
			return
		}
		if k.textErr != nil {
			k.end("failed", k.textErr)
			return
		}
		k.note("compacts")
		k.item("item/completed")
		k.end("completed", nil)
	}
}

func (k *stuck) item(method string) {
	turn := k.turnNow()
	k.Notify(method, map[string]any{"threadId": "thr_1", "turnId": turn, "item": map[string]any{"type": "contextCompaction", "id": "cc_" + strings.TrimPrefix(turn, "turn_")}})
}

func (k *stuck) end(status string, failure map[string]any) {
	turn := appservertest.TurnOf(k.turnNow(), status)
	k.mu.Lock()
	k.status = "idle"
	if failure != nil {
		turn["error"], k.status = failure, "systemError"
	}
	k.mu.Unlock()
	if failure != nil {
		k.Notify("error", map[string]any{"threadId": "thr_1", "turnId": turn["id"], "willRetry": false, "error": failure})
	}
	k.Notify("turn/completed", map[string]any{"threadId": "thr_1", "turn": turn})
}

func (k *stuck) resume(params json.RawMessage) (any, error) {
	var p struct{ Config map[string]any }
	_ = json.Unmarshal(params, &p)
	path, textOnly := p.Config["model_catalog_json"].(string)
	name := "opened as it was"
	if textOnly {
		name = "opened without images"
	}
	k.phase(name)
	k.mu.Lock()
	defer k.mu.Unlock()
	if kept := k.kept; kept || k.status != "idle" && k.status != "notLoaded" {
		k.left, k.kept = 0, false
		k.log = append(k.log, "joined")
		return appservertest.Opened(appservertest.Thread("thr_1", "/w/proj")), nil // as it is loaded
	}
	k.Notify("thread/status/changed", map[string]any{"threadId": "thr_1", "status": map[string]any{"type": "notLoaded"}})
	k.status = "notLoaded"
	if textOnly {
		b, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		info, err := os.Stat(path)
		if err != nil {
			return nil, err
		}
		k.catalog, k.perm = string(b), info.Mode().Perm()
	} else if k.backFail != "" {
		return nil, &appserver.Error{Code: appserver.CodeInternal, Message: k.backFail}
	}
	k.status, k.textOnly = "idle", textOnly
	k.log = append(k.log, name)
	return appservertest.Opened(appservertest.Thread("thr_1", "/w/proj")), nil
}

// session starts the agent on k in a temporary folder of its own.
func (k *stuck) session(t *testing.T) (h *harness, sid string) {
	t.Helper()
	t.Setenv("TMPDIR", t.TempDir())
	h = initialized(t, k.Fake, func(c *Config) { c.Spawn = k.spawn })
	sid = h.session()
	return h, sid
}

// usable checks that the thread is open as it was, takes a prompt, and
// that the list of models is gone.
func (k *stuck) usable(t *testing.T, h *harness, sid string) {
	t.Helper()
	k.Turn("turn_99", "completed")
	h.prompt(sid, "Bake bread")
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.textOnly || k.status != "idle" {
		t.Errorf("the thread is open without images: %v, and %s", k.textOnly, k.status)
	}
	if files, err := os.ReadDir(os.TempDir()); err != nil || len(files) != 0 {
		t.Errorf("left behind %v, %v", files, err)
	}
}

const rescued = "fails, unsubscribe, opened without images, compacts, unsubscribe, opened as it was, mode"

// A compaction refused as too large goes on in the same prompt: the
// thread is opened with models that take text alone, compacted, and
// opened as it was. The user sees one compaction and a line on it. A
// second /compact is one as any.
func TestCompactTooLarge(t *testing.T) {
	k := newStuck()
	h, sid := k.session(t)
	if resp := h.prompt(sid, "/compact"); resp.StopReason != acp.StopReasonEndTurn {
		t.Errorf("stop %s", resp.StopReason)
	}
	check(t, h.updates(), compactStarted, compactDone, leftOut)
	if got := k.story(); got != rescued {
		t.Errorf("the thread: %s", got)
	}
	if want := `{"models":[{"context_window":272000.50,"input_modalities":["text"],"slug":"fake-model"},{"input_modalities":["text"],"new":{"a":1},"slug":"other"}]}`; strings.TrimSpace(k.catalog) != want || k.perm != 0o600 {
		t.Errorf("models %v %s", k.perm, k.catalog)
	}
	resumes := k.Calls("thread/resume")
	if len(resumes) != 2 || field(t, resumes[1], "config") != asOpened || field(t, resumes[1], "cwd") != `"/w/proj"` {
		t.Errorf("resumed with %s", resumes)
	}
	// Both compactions are the session's, in its model.
	if got := methods(k.Fake, "thread/settings/update"); strings.Count(got, `"model":"fake-model-2"`) != 2 {
		t.Errorf("settings\n%s", got)
	}
	k.usable(t, h, sid)
}

// A thread Codex keeps loaded, as it has just started a turn toward a
// goal, is opened again once more.
func TestCompactTooLargeKept(t *testing.T) {
	k := newStuck()
	k.kept = true
	h, sid := k.session(t)
	if resp := h.prompt(sid, "/compact"); resp.StopReason != acp.StopReasonEndTurn {
		t.Errorf("stop %s", resp.StopReason)
	}
	if got, want := k.story(), strings.Replace(rescued, "unsubscribe", "unsubscribe, joined, unsubscribe", 1); got != want {
		t.Errorf("the thread: %s", got)
	}
	k.usable(t, h, sid)
}

// The errors that say a request was too large, by their code or status,
// as Codex 0.172.0 passes them on; and others, which say no such thing
// whatever their words.
func TestTooLarge(t *testing.T) {
	plain := func(info, message string) *appserver.TurnError {
		return &appserver.TurnError{Message: message, CodexErrorInfo: json.RawMessage(info)}
	}
	for _, e := range []*appserver.TurnError{
		plain(`"other"`, tooLargeBody),
		plain(`"other"`, remoteCompactWords+tooLargeBody),
		plain(`"other"`, `{"type":"error","status":400,"error":{"message":"No.","type":"invalid_request_error","code":"request_too_large"}}`),
		plain(`"other"`, `{"type":"error","status":413,"error":{"message":"No.","type":"invalid_request_error","code":null}}`),
		plain(`"other"`, `{"error":{"message":"No.","code":"context_length_exceeded"}}`),
		plain(`{"httpConnectionFailed":{"httpStatusCode":413}}`, "unexpected status 413 Payload Too Large: No."),
		plain(`{"responseTooManyFailedAttempts":{"httpStatusCode":413}}`, "exceeded retry limit, last status: 413 Payload Too Large"),
		plain(`"contextWindowExceeded"`, remoteCompactWords+"Codex ran out of room in the model's context window."),
	} {
		if !tooLarge(e) {
			t.Errorf("not too large: %s %s", e.CodexErrorInfo, e.Message)
		}
	}
	for _, e := range []*appserver.TurnError{
		nil,
		plain(`null`, ""),
		plain(`"unauthorized"`, "The request is too large for this login."),
		plain(`"usageLimitExceeded"`, "You've hit your usage limit. request_too_large"),
		plain(`"rateLimitExceeded"`, "Request too large for fake-model on tokens per min"),
		plain(`{"httpConnectionFailed":{"httpStatusCode":401}}`, "unexpected status 401 Unauthorized: request_too_large"),
		plain(`{"httpConnectionFailed":{"httpStatusCode":null}}`, "Connection failed"),
		plain(`{"responseTooManyFailedAttempts":{"httpStatusCode":429}}`, "exceeded retry limit, last status: 429"),
		plain(`"other"`, `{"error":{"message":"request_too_large","type":"invalid_request_error","code":"invalid_value"}}`),
		plain(`"other"`, "request_too_large"),
	} {
		if tooLarge(e) {
			t.Errorf("too large: %s %s", e.CodexErrorInfo, e.Message)
		}
	}
}

// A model is in Codex's list when Codex takes one of the list for it.
func TestListsModel(t *testing.T) {
	for _, c := range []struct {
		slug, model string
		want        bool
	}{
		{"fake-model", "fake-model", true},
		{"fake-model", "fake-model-2", true},
		{"fake-model", "bakery/fake-model-2", true},
		{"fake-model-2", "fake-model", false},
		{"fake-model", "eu.bakery/fake-model-2", false},
		{"fake-model", "bakery/fake-model/2", false},
		{"fake-model", "/fake-model", false},
		{"other", "fake-model", false},
		{"", "fake-model", false},
	} {
		if got := listsModel(c.slug, c.model); got != c.want {
			t.Errorf("listsModel(%q, %q) = %v", c.slug, c.model, got)
		}
	}
}

// When there is no compaction without images either, the prompt fails
// with what the first one failed with, and the thread goes on as it was.
func TestCompactTooLargeFails(t *testing.T) {
	for _, c := range []struct {
		name  string
		set   func(*stuck)
		story string
	}{
		{"another error", func(k *stuck) {
			k.fails = map[string]any{"message": "The bread doesn't fit the oven.", "codexErrorInfo": "serverOverloaded"}
		}, "fails"},
		{"no such model", func(k *stuck) { k.models = `{"models":[{"slug":"fake-model-1"}]}` }, "fails"},
		{"no models", func(k *stuck) { k.models = "error: unknown command" }, "fails"},
		{"too large without images", func(k *stuck) {
			k.textErr = map[string]any{"message": "Still no.", "codexErrorInfo": "contextWindowExceeded"}
		},
			"fails, unsubscribe, opened without images, unsubscribe, opened as it was, mode"},
		{"no login by then", func(k *stuck) { k.textErr = map[string]any{"message": "Who?", "codexErrorInfo": "unauthorized"} },
			"fails, unsubscribe, opened without images, unsubscribe, opened as it was, mode"},
	} {
		t.Run(c.name, func(t *testing.T) {
			k := newStuck()
			c.set(k)
			h, sid := k.session(t)
			got := ended(t, h.ask(t.Context(), sid, textBlock("/compact")))
			if e, ok := errors.AsType[*acp.Error](got.err); !ok || e.Code != acp.ErrorCodeInternalError || codexWords(e) != "The bread doesn't fit the oven." {
				t.Errorf("prompt: %s", got)
			}
			check(t, h.updates(), compactStarted, compactFailed)
			if got := k.story(); got != c.story {
				t.Errorf("the thread: %s", got)
			}
			k.mu.Lock()
			k.status = "idle" // the next turn's
			k.mu.Unlock()
			k.usable(t, h, sid)
		})
	}
	t.Run("a model that takes no images", func(t *testing.T) {
		k := newStuck()
		h, sid := k.session(t)
		if _, err := h.conn.SetSessionConfigOption(t.Context(), &acp.SetSessionConfigOptionRequest{SessionID: acp.SessionID(sid), ConfigID: optModel,
			ValueID: &acp.SetSessionConfigOptionRequestValueID{Value: appservertest.Model}}); err != nil {
			t.Fatal(err)
		}
		if got := ended(t, h.ask(t.Context(), sid, textBlock("/compact"))); got.err == nil || k.story() != "fails" {
			t.Errorf("prompt: %s; %s", got, k.story())
		}
	})
}

// Should the thread not open as it was, the prompt says so, and whether
// it was compacted; the session is closed, and no one listens to the
// thread, so that Codex drops it.
func TestCompactTooLargeLost(t *testing.T) {
	const noConfig, writer = "the config doesn't load", "thread thr_1 already has an active writer"
	still := map[string]any{"message": "Still no.", "codexErrorInfo": "contextWindowExceeded"}
	for _, c := range []struct {
		name, back string
		textErr    map[string]any
		want       string
	}{
		{"compacted", noConfig, nil, "Codex compacted this conversation, but didn't open it again. Nothing in it is lost: load it again to go on. " + noConfig},
		{"not compacted", noConfig, still, "The bread doesn't fit the oven.\n\nThis conversation wasn't compacted, and Codex didn't open it again after trying. Nothing in it is lost: load it again to go on. " + noConfig},
		{"in use", writer, still, writer},
	} {
		t.Run(c.name, func(t *testing.T) {
			k := newStuck()
			k.backFail, k.textErr = c.back, c.textErr
			h, sid := k.session(t)
			got := ended(t, h.ask(t.Context(), sid, textBlock("/compact")))
			if words := codexWords(got.err); words != c.want {
				t.Errorf("prompt: %s, %s", got, words)
			}
			if e, ok := errors.AsType[*acp.Error](got.err); !ok || strings.Contains(e.Message, "another Codex client") != (c.back == writer) {
				t.Errorf("prompt: %s", got)
			}
			if got := k.story(); !strings.HasSuffix(got, "unsubscribe") || strings.Contains(got, "opened as it was") {
				t.Errorf("the thread: %s", got)
			}
			if got := ended(t, h.ask(t.Context(), sid, textBlock("Bake bread"))); got.err == nil {
				t.Error("the session is still open")
			}
		})
	}
}

// A thread that stays failed isn't loaded anew while it is loaded: Codex
// drops it before it is opened as it was, or by a load. Joined as it is,
// it would go on without images.
func TestCompactTooLargeStays(t *testing.T) {
	stays := func(takes int) *stuck {
		k := newStuck()
		k.sticks, k.takes = true, takes
		k.textErr = map[string]any{"message": "Still no.", "codexErrorInfo": "contextWindowExceeded"}
		return k
	}
	load := func(h *harness, sid string) error {
		_, err := h.conn.ResumeSession(t.Context(), &acp.ResumeSessionRequest{SessionID: acp.SessionID(sid), Cwd: "/w/proj"})
		return err
	}
	t.Run("a moment", func(t *testing.T) {
		k := stays(3)
		h, sid := k.session(t)
		got := ended(t, h.ask(t.Context(), sid, textBlock("/compact")))
		if codexWords(got.err) != "The bread doesn't fit the oven." {
			t.Errorf("prompt: %s", got)
		}
		if err := load(h, sid); err != nil { // at once
			t.Fatal(err)
		}
		if got, want := k.story(), "fails, unsubscribe, opened without images, unsubscribe, dropped, opened as it was, mode, opened as it was"; got != want {
			t.Errorf("the thread: %s", got)
		}
		k.usable(t, h, sid)
	})
	t.Run("too long", func(t *testing.T) {
		was := reopenLimit
		reopenLimit = time.Second
		t.Cleanup(func() { reopenLimit = was })
		k := stays(1 << 30)
		h, sid := k.session(t)
		got := ended(t, h.ask(t.Context(), sid, textBlock("/compact")))
		if words := codexWords(got.err); !strings.Contains(words, "wasn't compacted") || !strings.Contains(words, "still has the thread loaded") {
			t.Errorf("prompt: %s, %s", got, words)
		}
		if err := load(h, sid); !strings.Contains(codexWords(err), "Try again in a minute") {
			t.Errorf("load: %v", err)
		}
		k.mu.Lock()
		k.takes = 1
		k.mu.Unlock()
		if err := load(h, sid); err != nil {
			t.Fatal(err)
		}
		if got := k.story(); strings.Contains(got, "joined") {
			t.Errorf("the thread: %s", got)
		}
		k.usable(t, h, sid)
	})
}

// A cancel, a close, a load and a withdrawn prompt, at any time while the
// thread is compacted without images, end the prompt as they end a
// compaction's, once the thread is open as it was; a second prompt waits
// for it all.
func TestCompactTooLargeStopped(t *testing.T) {
	for _, phase := range []string{"models", "opened without images", "compact", "opened as it was"} {
		run := func(what string, stop func(t *testing.T, k *stuck, h *harness, sid string, done chan answer)) {
			t.Run(what+" at "+phase, func(t *testing.T) {
				k := newStuck()
				k.hold = phase
				h, sid := k.session(t)
				done := h.ask(t.Context(), sid, textBlock("/compact"))
				for got := ""; got != phase; {
					select {
					case got = <-k.reached:
					case <-bounded(t).Done():
						t.Fatalf("no %s; the thread: %s", phase, k.story())
					}
				}
				stop(t, k, h, sid, done)
			})
		}
		cancelled := func(t *testing.T, done chan answer) {
			t.Helper()
			if got := ended(t, done); got.String() != "cancelled" {
				t.Errorf("prompt: %s", got)
			}
		}
		run("cancel", func(t *testing.T, k *stuck, h *harness, sid string, done chan answer) {
			t.Helper()
			if err := h.conn.Cancel(t.Context(), &acp.CancelNotification{SessionID: acp.SessionID(sid)}); err != nil {
				t.Fatal(err)
			}
			asked := 1 // the goal, before the thread opened
			if phase == "models" {
				asked = 0
			}
			if _, err := k.Await(bounded(t), "thread/goal/get", asked); err != nil { // the cancel is taken
				t.Fatal(err)
			}
			close(k.release)
			cancelled(t, done)
			if strings.Contains(h.updates(), "pictures") && phase != "opened as it was" {
				t.Errorf("updates\n%s", h.updates())
			}
			k.usable(t, h, sid)
		})
		run("close", func(t *testing.T, k *stuck, h *harness, sid string, done chan answer) {
			t.Helper()
			closed := make(chan error, 1)
			go func() {
				_, err := h.conn.CloseSession(t.Context(), &acp.CloseSessionRequest{SessionID: acp.SessionID(sid)})
				closed <- err
			}()
			h.waitSent("session/close", 1)
			close(k.release)
			_ = ended(t, done)
			if err := <-closed; err != nil {
				t.Error(err)
			}
			if got := k.story(); !strings.HasSuffix(got, "unsubscribe") || k.textOnly {
				t.Errorf("the thread: %s", got)
			}
		})
		run("load", func(t *testing.T, k *stuck, h *harness, sid string, done chan answer) {
			t.Helper()
			loaded := make(chan error, 1)
			go func() {
				_, err := h.conn.ResumeSession(t.Context(), &acp.ResumeSessionRequest{SessionID: acp.SessionID(sid), Cwd: "/w/proj"})
				loaded <- err
			}()
			h.waitSent("session/resume", 1)
			close(k.release)
			_ = ended(t, done)
			if err := <-loaded; err != nil {
				t.Fatal(err)
			}
			k.usable(t, h, sid)
		})
		run("prompt", func(t *testing.T, k *stuck, h *harness, sid string, done chan answer) {
			t.Helper()
			if phase == "compact" {
				t.Skip("held until it is interrupted")
			}
			k.Turn("turn_99", "completed")
			next := h.ask(t.Context(), sid, textBlock("Bake bread"))
			h.waitSent("session/prompt", 2)
			if calls := k.Calls("turn/start"); len(calls) != 0 {
				t.Errorf("a turn started: %s", calls)
			}
			close(k.release)
			if a, b := ended(t, done), ended(t, next); a.String() != "end_turn" || b.String() != "end_turn" {
				t.Errorf("prompts: %s, %s", a, b)
			}
			if got := k.story(); got != rescued {
				t.Errorf("the thread: %s", got)
			}
		})
	}
}

// A compaction that fails while its session is loaded again doesn't go
// on: the thread is the load's.
func TestCompactTooLargeAsItLoads(t *testing.T) {
	k := newStuck()
	k.hold = "fails"
	h, sid := k.session(t)
	done := h.ask(t.Context(), sid, textBlock("/compact"))
	compact := make(chan answer, 1)
	k.On("thread/resume", func(params json.RawMessage) (any, error) {
		close(k.release)
		compact <- ended(t, done)
		return k.resume(params)
	})
	if got := <-k.reached; got != "fails" {
		t.Fatalf("reached %s", got)
	}
	if _, err := h.conn.ResumeSession(t.Context(), &acp.ResumeSessionRequest{SessionID: acp.SessionID(sid), Cwd: "/w/proj"}); err != nil {
		t.Fatal(err)
	}
	if got := <-compact; codexWords(got.err) != "The bread doesn't fit the oven." || k.story() != "fails, joined" {
		t.Errorf("prompt: %s; %s", got, k.story())
	}
}

// A goal Codex would work on as the thread opens is paused until the
// thread is open as it was, and has the session's mode: Codex opens it
// with the sandbox of the user's config, and would work in that. When it
// doesn't take the mode, the goal stays paused.
func TestCompactTooLargeWithAGoal(t *testing.T) {
	for _, modeFail := range []bool{false, true} {
		k := newStuck()
		k.goal, k.modeFail = "active", modeFail
		h, sid := k.session(t)
		if _, err := h.conn.SetSessionMode(t.Context(), &acp.SetSessionModeRequest{SessionID: acp.SessionID(sid), ModeID: "workspace-write"}); err != nil {
			t.Fatal(err)
		}
		if resp := h.prompt(sid, "/compact"); resp.StopReason != acp.StopReasonEndTurn {
			t.Errorf("stop %s", resp.StopReason)
		}
		want := strings.Replace(rescued, "fails", "fails, goal paused", 1) + ", goal active"
		if modeFail {
			want = strings.Replace(want, ", mode, goal active", "", 1)
		}
		if got := k.story(); got != want {
			t.Errorf("the thread: %s", got)
		}
		sent := k.Calls("thread/settings/update")
		if got, want := string(sent[len(sent)-1]), `{"approvalPolicy":"on-request","approvalsReviewer":"user","sandboxPolicy":{"excludeSlashTmp":false,"excludeTmpdirEnvVar":false,"networkAccess":false,"type":"workspaceWrite","writableRoots":[]},"threadId":"thr_1"}`; got != want {
			t.Errorf("the mode sent: %s", got)
		}
	}
}
