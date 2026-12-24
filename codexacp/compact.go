package codexacp

import (
	"cmp"
	"context"
	"strings"
	"time"

	acp "github.com/afrase/acp-go/unstable"

	"github.com/afrase/codex-acp-go/appserver"
)

// compactCommand is Codex's own compaction as a command: a prompt of
// "/compact" alone (compactPrompt) has Codex summarize the thread.
var compactCommand = acp.AvailableCommand{Name: "compact", Description: "Summarize the conversation to free up context"}

// compactPrompt says whether a prompt is the compact command: its text is
// "/compact", white space around it ignored. Codex's compaction takes the
// thread and nothing else, so a "/compact" with words after it, or with
// an image or a file, is refused: compacting would drop them unsaid, and
// as a turn's text they would compact nothing.
func compactPrompt(blocks []acp.ContentBlock) (bool, error) {
	var texts []string
	more := false
	for _, b := range blocks {
		if b.Text != nil {
			texts = append(texts, b.Text.Text)
		} else {
			more = true
		}
	}
	words := strings.Fields(strings.Join(texts, "\n"))
	if len(words) == 0 || words[0] != "/"+compactCommand.Name {
		return false, nil
	}
	if more || len(words) > 1 {
		return false, &acp.Error{Code: acp.ErrorCodeInvalidRequest,
			Message: "Codex's /compact takes no instructions, images or files. Nothing was compacted or sent: send /compact alone, and the rest as its own message."}
	}
	return true, nil
}

// startCompaction has Codex compact the thread (thread/compact/start), in
// a turn of its own. The answer has no turn: its id comes with
// turn/started (see compaction). Codex interrupts a turn it runs by
// itself, toward a goal, to compact, and goes on with the goal after.
func (s *session) startCompaction(ctx context.Context, t *turn, st settings) error {
	// The model and effort go with a prompt's turn/start: ones picked
	// since the last prompt are the thread's only from here. A model with
	// more room may be picked to compact with.
	set := map[string]any{"threadId": s.id}
	if st.model != "" {
		set["model"] = st.model
	}
	if st.effort != "" {
		set["effort"] = st.effort
	}
	if err := s.a.call(ctx, "thread/settings/update", set, nil); err != nil && ctx.Err() == nil {
		s.a.log.Warn("the thread compacts with the model of its last turn", "session", s.id, "err", err)
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	select {
	case <-t.ctx.Done(): // cancelled, or the session closed: nothing is compacted
		t.end(appserver.Turn{Status: "interrupted"})
		return nil
	default:
	}
	t.mu.Lock()
	t.waits = true
	t.mu.Unlock()
	err := s.a.call(ctx, "thread/compact/start", appserver.ThreadID{ThreadID: s.id}, nil)
	if ctx.Err() != nil {
		s.withdraw(ctx, t) // Codex may have it all the same
		return ctx.Err()
	}
	return err
}

// compactSettle is how long an end that may not be the compaction's waits
// for Codex to start another turn.
var compactSettle = 2 * time.Second

// compaction is what a turn that compacts knows of its Codex turn. Codex
// gives no id for it, and may start a turn of its own, toward a goal,
// between the request and the compaction, which it interrupts to compact:
// a turn started is the compaction's only if its item says so. The turn's
// id is that of the last one started, "" once that has ended, and its mu
// guards this.
type compaction struct {
	waits bool // Codex was asked to compact, and that hasn't ended
	kind  turnKind
	held  *appserver.Turn // the end of a turn that may have been the compaction's
	timer *time.Timer     // ends the prompt with held
	again bool            // it failed as too large, and goes on without images (compactAgain)
}

// turnKind is what the items of a turn say it is.
type turnKind int

const (
	kindUnknown turnKind = iota // no item yet
	kindCompact                 // a compaction, and nothing else
	kindOther                   // work: Codex's own turn, which may compact too
)

// compactStarted takes turn/started: the turn may be the compaction's. It
// is interrupted if t was cancelled.
func (s *session) compactStarted(t *turn, id string) {
	t.mu.Lock()
	if !t.waits || id == "" {
		t.mu.Unlock()
		return
	}
	t.unhold()
	t.id, t.kind = id, kindUnknown
	t.failure = nil // an earlier turn's
	cancelled := t.cancelled
	t.mu.Unlock()
	if cancelled {
		s.interrupt(t)
	}
}

// compactItem takes an item of the turn id. When a turn was held and the
// one after it does other work, no compaction comes.
func (t *turn) compactItem(id, item string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	switch {
	case !t.waits || id != t.id:
	case item != "contextCompaction":
		t.kind = kindOther
		t.settle()
	case t.kind == kindUnknown:
		t.kind = kindCompact
	}
}

// compactCompleted takes turn/completed. The compaction's ends the prompt.
// One that may be another turn's is held: Codex starts the compaction
// right after it, and otherwise it was the compaction, stopped by a hook
// or failed before its item. An interrupted one is held even with the
// item, as a turn of Codex's own may compact by itself, but for one the
// client cancelled.
func (s *session) compactCompleted(t *turn, end appserver.Turn) {
	t.mu.Lock()
	if !t.waits || end.ID != t.id {
		t.mu.Unlock()
		return
	}
	before, cancelled := t.held, t.cancelled
	if t.kind == kindCompact && (end.Status != "interrupted" || cancelled) {
		t.waits, t.held = false, nil
		t.end(end)
	} else {
		end.Error = cmp.Or(t.codexErr, end.Error)
		t.id, t.codexErr, t.held = "", nil, &end
		t.timer = time.AfterFunc(s.a.settle, func() {
			t.mu.Lock()
			defer t.mu.Unlock()
			if t.id == "" { // else a turn started just now
				t.settle()
			}
		})
	}
	t.mu.Unlock()
	// The one held before it was Codex's own turn, and no prompt fails with
	// its words. The login's and the limit's are told as they come.
	if before == nil || before.Error == nil || cancelled {
		return
	}
	if info := before.Error.ErrorInfo(); info != "unauthorized" && info != "usageLimitExceeded" {
		s.errorText(*before.Error)
	}
}

// settle ends the prompt with the end held, if any; t.mu is held.
func (t *turn) settle() {
	if t.waits && t.held != nil {
		t.waits = false
		t.end(*t.held)
	}
}

// unhold stops the wait after a held end; t.mu is held.
func (t *turn) unhold() {
	if t.timer != nil {
		t.timer.Stop()
	}
}

// refused says whether an error of turn id is Codex refusing to start the
// compaction t waits for: it has a turn id, but no such turn started.
func (s *session) refused(t *turn, id string) bool {
	return t.unstarted() && !t.idIs(id) && s.a.runningTurn(s.id) != id
}

// refusedBeside is refused for a compaction Codex refuses while it runs a
// turn by itself: it says so in a warning, which names no turn.
func refusedBeside(t *turn, warning string) bool {
	return t != nil && t.unstarted() && strings.HasPrefix(warning, "Cannot start /compact")
}

// unstarted says t waits for a compaction that isn't seen to run yet.
func (t *turn) unstarted() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.waits && t.kind != kindCompact
}

// end ends the turn, unless it has ended.
func (t *turn) end(how appserver.Turn) {
	select {
	case t.ended <- how:
	default:
	}
}
