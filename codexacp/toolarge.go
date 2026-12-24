package codexacp

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"regexp"
	"strings"
	"time"

	acp "github.com/afrase/acp-go/unstable"

	"github.com/afrase/codex-acp-go/appserver"
)

// Codex sends every image of a thread again in each request, so a thread
// may pass the server's limit in bytes, and then Codex's compaction is
// refused as any request is. What frees the thread is a compaction in
// which Codex puts a line of text for each image, as it does for a model
// that takes text alone. Which models do is config, which Codex reads as
// it opens a thread: so the thread is opened again with such a list of
// models, compacted, and opened again as it was. Codex writes nothing of
// that config, and the thread's file stays where it is throughout: an
// agent that dies in between leaves a thread that opens as ever.

// imagesLeftOut tells the user what such a compaction left out.
const imagesLeftOut = "This conversation was too large to compact with its pictures, so they were left out of what Codex keeps.\n\n"

// reopenLimit is how long opening a thread again may take.
var reopenLimit = 30 * time.Second

// tooLarge says whether Codex ended a turn as its request was too large
// for the server, by the code or the status it passes on: its own
// contextWindowExceeded, the status of an HTTP error, or the code in the
// error's JSON body, which is all it has of some.
func tooLarge(e *appserver.TurnError) bool {
	if e == nil {
		return false
	}
	var info map[string]struct {
		Status int `json:"httpStatusCode"`
	}
	_ = json.Unmarshal(e.CodexErrorInfo, &info) // most are a plain string
	for _, i := range info {
		if i.Status == http.StatusRequestEntityTooLarge {
			return true
		}
	}
	var body struct {
		Status int `json:"status"`
		Error  struct {
			Code any `json:"code"`
		} `json:"error"`
	}
	_ = json.Unmarshal([]byte(strings.TrimPrefix(e.Message, remoteCompactWords)), &body)
	return e.ErrorInfo() == "contextWindowExceeded" || body.Status == http.StatusRequestEntityTooLarge ||
		body.Error.Code == "request_too_large" || body.Error.Code == "context_length_exceeded"
}

// goesOn says whether the turn that ended is a prompt's compaction that
// failed as too large, and goes on without images. It doesn't when the
// session is being loaded again (see settled): the load ends the prompt.
func (s *session) goesOn(end appserver.Turn) bool {
	s.mu.Lock()
	t := s.turn
	m, listed := s.settings.current()
	s.mu.Unlock()
	if t == nil || listed && !takesImages(m) { // it had none to leave out
		return false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if !t.waits || end.ID != t.id || t.kind != kindCompact || t.again || t.cancelled || end.Status != "failed" {
		return false
	}
	s.a.mu.Lock()
	_, loading := s.a.early[s.id]
	s.a.mu.Unlock()
	t.again = !loading && tooLarge(cmp.Or(t.codexErr, end.Error))
	return t.again
}

// compactAgain has Codex compact the thread without its images, after the
// compaction that ended with first failed as too large, and gives how it
// ended; with first when this fails too. The thread is as it was opened
// once it returns, or else its session is closed, with an error.
func (s *session) compactAgain(ctx context.Context, t *turn, st settings, first appserver.Turn) (appserver.Turn, bool, error) {
	withdrawn := context.AfterFunc(ctx, func() { s.interrupt(t) })
	defer withdrawn()
	t.mu.Lock()
	first.Error = cmp.Or(t.codexErr, first.Error)
	t.id, t.kind, t.codexErr = "", kindUnknown, nil
	t.mu.Unlock()

	//nolint:contextcheck // a cancel ends the turn; the thread is still put back
	end, closed, why, lost := s.withoutImages(t, st)
	for _, u := range s.tools.turnEnded(false) { // of a call no compaction ended
		s.update(u)
	}
	if lost != nil {
		s.a.letGo(ctx, s.id)
		s.a.forget(s) // a load doesn't wait for this prompt from here
		return first, false, s.lost(first, why == nil && end.Status == "completed", cmp.Or(errorDetails(lost), lost.Error()))
	}
	if ctx.Err() != nil {
		return first, false, ctx.Err()
	}
	if why == nil && end.Status == "completed" {
		s.update(chunk("agent_message_chunk", "", imagesLeftOut))
		return end, closed, nil
	}
	s.a.log.Warn("the thread isn't compacted without its images either", "session", s.id, "err", why, "status", end.Status, "info", end.Error.ErrorInfo())
	t.mu.Lock()
	defer t.mu.Unlock()
	t.codexErr, t.failure = first.Error, nil
	return first, closed, nil
}

// lost is what the prompt fails with when the thread isn't open again,
// for the reason why. Its compaction ended with first, and the one
// without images may have worked.
func (s *session) lost(first appserver.Turn, compacted bool, why string) error {
	if activeWriter.MatchString(why) {
		return inUse(s.id, why)
	}
	words := "Codex compacted this conversation, but didn't open it again."
	if !compacted {
		words = serviceMessage(first.Error.Message) + "\n\nThis conversation wasn't compacted, and Codex didn't open it again after trying."
	}
	return &acp.Error{Code: acp.ErrorCodeInternalError, Message: "Internal error",
		Data: raw(map[string]any{"details": words + " Nothing in it is lost: load it again to go on. " + why})}
}

// withoutImages compacts the thread, opened with models that take text
// alone, and opens it again as it was. It gives how the compaction ended,
// why there was none, and lost, why the thread isn't open again.
func (s *session) withoutImages(t *turn, st settings) (end appserver.Turn, closed bool, why, lost error) {
	catalog, err := s.a.textOnlyModels(t.ctx, s.cwd, st.model)
	if err != nil {
		return end, false, err, nil
	}
	defer func() { _ = os.Remove(catalog) }()
	goal := s.pauseGoal(t.ctx) // Codex would work on it as soon as the thread opens
	if goal {
		s.interruptOwn(t.ctx)
	}
	// Should the thread not open again after, Codex drops it with these
	// models once no one listens to it.
	config := maps.Clone(s.config)
	config["model_catalog_json"], config["thread_unload_delay_secs"] = catalog, 1
	why = s.reopened(config)
	_ = os.Remove(catalog) // Codex has read it
	if why == nil {
		if why = s.startCompaction(s.a.ctx, t, st); why == nil { // a cancel interrupts it, as any
			end, closed, why = s.turnEnd(s.a.ctx, t)
		}
	}
	if s.a.isTextOnly(s.id) {
		lost = s.asItWas()
		if lost != nil {
			return end, closed, why, lost
		}
		if err := s.sendMode(); err != nil {
			s.a.log.Warn("the thread has the sandbox of the user's config, and its goal stays paused", "session", s.id, "err", err)
			return end, closed, why, nil
		}
	}
	if goal && t.ctx.Err() == nil {
		if err := s.a.call(t.ctx, "thread/goal/set", map[string]any{"threadId": s.id, "status": "active"}, nil); err != nil {
			s.a.log.Warn("the goal stays paused", "session", s.id, "err", err)
		}
	}
	return end, closed, why, nil
}

// asItWas opens the thread again as the session opened it, in the
// session's mode. When that doesn't work with the thread still loaded,
// Codex drops the thread first.
func (s *session) asItWas() error {
	err := s.reopened(s.config)
	if err != nil {
		s.a.log.Warn("the thread is opened again once Codex has dropped it", "session", s.id, "err", err)
		_, heard := s.hush()
		defer heard()
		if err = s.a.dropped(s.a.ctx, s.id); err == nil {
			ctx, cancel := context.WithTimeout(s.a.ctx, reopenLimit)
			defer cancel()
			err = s.a.call(ctx, "thread/resume", appserver.ThreadResumeParams{ThreadID: s.id, Cwd: s.cwd, Config: s.config, ExcludeTurns: true}, nil)
		}
	}
	return err
}

// sendMode gives the thread the session's mode, which goes with a
// prompt's turn/start: a thread opened again has the sandbox of the
// user's config, and Codex would work toward a goal in that one.
func (s *session) sendMode() error {
	s.mu.Lock()
	m, _ := modeByID(s.settings.mode)
	s.mu.Unlock()
	return s.a.call(s.a.ctx, "thread/settings/update", map[string]any{"threadId": s.id,
		"approvalPolicy": m.approval, "approvalsReviewer": m.reviewer, "sandboxPolicy": m.sandbox}, nil)
}

// quiet takes a thread's notifications while it is opened again: the
// client hears none of them.
type quiet struct {
	turns   chan string   // the id of a turn that started, or "" for one that ended
	dropped chan struct{} // Codex dropped the thread as it was loaded
}

func (q *quiet) notified(method string, params json.RawMessage) {
	var n struct {
		Status threadStatus `json:"status"`
	}
	id := ""
	switch method {
	case "thread/status/changed":
		if json.Unmarshal(params, &n) == nil && n.Status.Type == "notLoaded" {
			select {
			case q.dropped <- struct{}{}:
			default:
			}
		}
		return
	case "turn/started":
		id = turnID(params)
	case "turn/completed":
	default:
		return
	}
	select {
	case q.turns <- id:
	default:
	}
}

// wasDropped says whether Codex dropped the thread. It says so before it
// answers thread/resume, so little is left to wait for once it has.
func (q *quiet) wasDropped(answered bool) bool {
	if answered {
		select {
		case <-q.dropped:
			return true
		case <-time.After(time.Second):
		}
	}
	select {
	case <-q.dropped:
		return true
	default:
		return false
	}
}

// hush has a quiet take the thread's notifications until heard is called.
func (s *session) hush() (q *quiet, heard func()) {
	set := func(q *quiet) { s.mu.Lock(); s.quiet = q; s.mu.Unlock() }
	q = &quiet{turns: make(chan string, 8), dropped: make(chan struct{}, 1)}
	set(q)
	return q, func() { set(nil) }
}

// threadStatus is a thread's status as the app-server tells it.
type threadStatus struct {
	Type string `json:"type"`
}

// status asks Codex for the thread's status.
func (a *agent) status(ctx context.Context, thread string) (string, error) {
	var read struct {
		Thread struct {
			Status threadStatus `json:"status"`
		} `json:"thread"`
	}
	err := a.call(ctx, "thread/read", appserver.ThreadID{ThreadID: thread}, &read)
	return read.Thread.Status.Type, err
}

// errKept says Codex kept a thread loaded as it was, and ignored the
// config it was to open with.
var errKept = errors.New("the thread wasn't loaded anew")

// reopened has Codex load the thread anew with config, and tries again
// when it kept the thread: it may just have started a turn of its own,
// toward a goal.
func (s *session) reopened(config map[string]any) (err error) {
	for range 3 {
		if err = s.loadedAnew(config); !errors.Is(err, errKept) {
			break
		}
	}
	return err
}

// loadedAnew is a try of reopened. Codex reads a config only for a thread
// it loads. It loads one anew that no one listens to, but only an idle
// one (see idle). From where the thread is let go, agent.textOnly has it,
// until it is loaded anew as it was.
func (s *session) loadedAnew(config map[string]any) error {
	ctx, cancel := context.WithTimeout(s.a.ctx, reopenLimit)
	defer cancel()
	q, heard := s.hush()
	defer heard()
	status, err := s.idle(ctx, q)
	if err != nil {
		return err
	}
	_, textOnly := config["model_catalog_json"]
	if textOnly {
		s.a.setTextOnly(s.id, true)
	}
	if err := s.a.call(ctx, "thread/unsubscribe", appserver.ThreadID{ThreadID: s.id}, nil); err != nil {
		return err
	}
	err = s.a.call(ctx, "thread/resume", appserver.ThreadResumeParams{ThreadID: s.id, Cwd: s.cwd, Config: config, ExcludeTurns: true}, nil)
	if status != "notLoaded" && !q.wasDropped(err == nil) {
		return cmp.Or(err, errKept)
	}
	s.a.setTextOnly(s.id, textOnly)
	return err
}

// idle waits until the thread is idle, or not loaded, and says which. For
// one whose last turn failed Codex has no call but another turn: a
// compaction interrupted as soon as it has started. Interrupted before
// that, it starts no turn, and the thread stays as it is.
func (s *session) idle(ctx context.Context, q *quiet) (string, error) {
	for try := 0; ; {
		status, err := s.a.status(ctx, s.id)
		if err != nil || status == "idle" || status == "notLoaded" {
			return status, err
		}
		if status == "active" { // Codex's own turn, or one interrupted just now
			if id := s.a.runningTurn(s.id); id != "" {
				s.a.interruptTurn(ctx, s.id, id)
			}
			if err := pause(ctx); err != nil {
				return status, err
			}
			continue
		}
		if try++; try > 5 {
			return status, fmt.Errorf("the thread stays %s", status)
		}
		if err := s.a.call(ctx, "thread/compact/start", appserver.ThreadID{ThreadID: s.id}, nil); err != nil {
			return status, err
		}
		for ended := false; !ended; {
			select {
			case id := <-q.turns:
				if ended = id == ""; !ended {
					s.a.interruptTurn(ctx, s.id, id)
				}
			case <-ctx.Done():
				return status, ctx.Err()
			}
		}
	}
}

// pause waits a moment before Codex is asked again.
func pause(ctx context.Context) error {
	select {
	case <-time.After(50 * time.Millisecond):
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// setTextOnly notes whether Codex may have the thread open with models
// that take text alone.
func (a *agent) setTextOnly(thread string, is bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if is {
		a.textOnly[thread] = true
	} else {
		delete(a.textOnly, thread)
	}
}

func (a *agent) isTextOnly(thread string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.textOnly[thread]
}

// dropped lets go of a thread that may be open with models that take text
// alone, and waits until Codex has dropped it. Opened again before that,
// it would stay so, and Codex would leave out every image unsaid.
func (a *agent) dropped(ctx context.Context, thread string) error {
	if !a.isTextOnly(thread) {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, reopenLimit)
	defer cancel()
	a.letGo(ctx, thread)
	for {
		status, err := a.status(ctx, thread)
		if status == "notLoaded" {
			a.setTextOnly(thread, false)
			return nil
		}
		if err == nil {
			err = pause(ctx)
		}
		if err != nil {
			return fmt.Errorf("Codex still has the thread loaded: %w", err)
		}
	}
}

// textOnlyModels writes Codex's own list of models, or the one the user's
// config names, to a file only the user reads, each model taking text
// alone. It fails when the list has nothing for model: Codex would send
// that one images all the same.
func (a *agent) textOnlyModels(ctx context.Context, cwd, model string) (string, error) {
	proc, err := a.spawn(cwd, "debug", "models") // model/list leaves out most of what the file needs
	if err != nil {
		return "", err
	}
	if proc.Kill != nil {
		cancelled := context.AfterFunc(ctx, proc.Kill)
		defer cancelled()
		defer proc.Kill()
	}
	out, err := io.ReadAll(proc.Out)
	if err != nil {
		return "", err
	}
	var list map[string]json.RawMessage
	var models []map[string]json.RawMessage
	if err := cmp.Or(json.Unmarshal(out, &list), json.Unmarshal(list["models"], &models)); err != nil {
		return "", fmt.Errorf("codex debug models: %w", err)
	}
	found := false
	for _, m := range models {
		var slug string
		_ = json.Unmarshal(m["slug"], &slug)
		found = found || listsModel(slug, model)
		m["input_modalities"] = json.RawMessage(`["text"]`)
	}
	if !found {
		return "", fmt.Errorf("Codex's list of models has no %q", model)
	}
	list["models"] = raw(models)
	f, err := os.CreateTemp("", "codex-models-*.json")
	if err != nil {
		return "", err
	}
	if err := errors.Join(json.NewEncoder(f).Encode(list), f.Close()); err != nil {
		_ = os.Remove(f.Name())
		return "", err
	}
	return f.Name(), nil
}

// listsModel says whether Codex takes the model it lists as slug for
// model: one whose name starts so, after a provider's name if it has one
// and no more.
func listsModel(slug, model string) bool {
	name := model
	if m := providerModel.FindStringSubmatch(model); m != nil {
		name = m[1]
	}
	return slug != "" && (strings.HasPrefix(model, slug) || strings.HasPrefix(name, slug))
}

// providerModel is a model named after its provider, as Codex reads one.
var providerModel = regexp.MustCompile(`^[A-Za-z0-9_-]+/([^/]*)$`)

// settled ends a compaction without images, if one runs, and waits until
// the thread is open again as it was. A load calls it once it is noted in
// agent.early, so that none begins after.
func (s *session) settled(ctx context.Context) {
	t := s.running()
	if t == nil || !t.goingOn() {
		return
	}
	s.interrupt(t)
	select {
	case <-t.done:
	case <-ctx.Done():
	}
}

func (t *turn) goingOn() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.again
}
