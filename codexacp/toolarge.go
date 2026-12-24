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
const reopenLimit = 30 * time.Second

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
		s.a.forget(s)
		s.a.letGo(ctx, s.id) // Codex drops it, and the list of models with it
		return first, false, &acp.Error{Code: acp.ErrorCodeInternalError, Message: "Internal error",
			Data: raw(map[string]any{"details": "Codex didn't open the conversation again after compacting it. Nothing in it is lost: load it again to go on. " + cmp.Or(errorDetails(lost), lost.Error())})}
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

// withoutImages compacts the thread, opened with models that take text
// alone, and opens it again as it was. It gives how the compaction ended,
// why there was none, and lost, why the thread isn't open again.
func (s *session) withoutImages(t *turn, st settings) (end appserver.Turn, closed bool, why, lost error) {
	catalog, err := s.a.textOnlyModels(t.ctx, s.cwd, st.model)
	if err != nil {
		return end, false, err, nil
	}
	defer func() { _ = os.Remove(catalog) }()
	if s.pauseGoal(t.ctx) { // Codex would work on it as soon as the thread opens
		s.interruptOwn(t.ctx)
		defer func() {
			if t.ctx.Err() == nil && lost == nil {
				if err := s.a.call(t.ctx, "thread/goal/set", map[string]any{"threadId": s.id, "status": "active"}, nil); err != nil {
					s.a.log.Warn("the goal stays paused", "session", s.id, "err", err)
				}
			}
		}()
	}
	// Should the thread not open again after, Codex drops it with these
	// models once no one listens to it.
	config := maps.Clone(s.config)
	config["model_catalog_json"], config["thread_unload_delay_secs"] = catalog, 1
	left, why := s.reopened(config)
	_ = os.Remove(catalog) // Codex has read it
	if why == nil {
		if why = s.startCompaction(s.a.ctx, t, st); why == nil { // a cancel interrupts it, as any
			end, closed, why = s.turnEnd(s.a.ctx, t)
		}
	}
	if left {
		_, lost = s.reopened(s.config)
	}
	return end, closed, why, lost
}

// quiet takes a thread's notifications while it is opened again: the
// client hears none of them.
type quiet struct {
	ended   chan struct{} // a turn ended
	dropped chan struct{} // Codex dropped the thread as it was loaded
}

func (q *quiet) notified(method string, params json.RawMessage) {
	var n struct {
		Status threadStatus `json:"status"`
	}
	ch := q.ended
	if method == "thread/status/changed" && json.Unmarshal(params, &n) == nil && n.Status.Type == "notLoaded" {
		ch = q.dropped
	} else if method != "turn/completed" {
		return
	}
	select {
	case ch <- struct{}{}:
	default:
	}
}

// threadStatus is a thread's status as the app-server tells it.
type threadStatus struct {
	Type string `json:"type"`
}

// reopened has Codex load the thread anew with config, and says whether
// it left the thread as it was loaded, which it hasn't when it fails
// before that. Codex reads a config only for a thread it loads. It
// loads one anew that no one listens to, but only an idle one, and one
// whose last turn failed isn't. Codex has no call for that: a compaction
// interrupted as it starts, which sends no request, makes it so.
func (s *session) reopened(config map[string]any) (left bool, err error) {
	ctx, cancel := context.WithTimeout(s.a.ctx, reopenLimit)
	defer cancel()
	q := &quiet{ended: make(chan struct{}, 1), dropped: make(chan struct{}, 1)}
	hush := func(q *quiet) { s.mu.Lock(); s.quiet = q; s.mu.Unlock() }
	hush(q)
	defer hush(nil)
	var read struct {
		Thread struct {
			Status threadStatus `json:"status"`
		} `json:"thread"`
	}
	id := appserver.ThreadID{ThreadID: s.id}
	for try := 0; ; try++ {
		if err := s.a.call(ctx, "thread/read", id, &read); err != nil {
			return false, err
		}
		if status := read.Thread.Status.Type; status == "idle" || status == "notLoaded" {
			break
		} else if try == 3 {
			return false, fmt.Errorf("the thread stays %s", status)
		}
		if err := s.a.call(ctx, "thread/compact/start", id, nil); err != nil {
			return false, err
		}
		if err := s.a.call(ctx, "turn/interrupt", appserver.TurnInterruptParams{ThreadID: s.id}, nil); err != nil { // the turn starting, whichever
			return false, err
		}
		select {
		case <-q.ended:
		case <-ctx.Done():
			return false, ctx.Err()
		}
	}
	if err := s.a.call(ctx, "thread/unsubscribe", id, nil); err != nil {
		return true, err
	}
	if err := s.a.call(ctx, "thread/resume", appserver.ThreadResumeParams{ThreadID: s.id, Cwd: s.cwd, Config: config, ExcludeTurns: true}, nil); err != nil {
		return true, err
	}
	if read.Thread.Status.Type == "notLoaded" {
		return true, nil
	}
	select { // else Codex kept the thread loaded, and ignored config
	case <-q.dropped:
		return true, nil
	case <-time.After(s.a.grace):
		return true, errors.New("the thread wasn't loaded anew")
	case <-ctx.Done():
		return true, ctx.Err()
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
