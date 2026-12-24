package codexacp

import (
	"context"
	"strings"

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
// turn/started. Codex interrupts a turn it runs by itself, toward a goal,
// to compact, and goes on with the goal after.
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
	err := s.a.call(ctx, "thread/compact/start", appserver.ThreadID{ThreadID: s.id}, nil)
	if ctx.Err() != nil {
		s.withdraw(ctx, t) // Codex may have it all the same
		return ctx.Err()
	}
	return err
}

// refused says whether an error of turn id is Codex refusing to start the
// compaction t waits for: it has a turn id, but no such turn started.
func (s *session) refused(t *turn, id string) bool {
	return t.compacts && t.idIs("") && s.a.runningTurn(s.id) != id
}

// refusedBeside is refused for a compaction Codex refuses while it runs a
// turn by itself: it says so in a warning, which names no turn.
func refusedBeside(t *turn, warning string) bool {
	return t != nil && t.compacts && t.idIs("") && strings.HasPrefix(warning, "Cannot start /compact")
}

// end ends the turn, unless it has ended.
func (t *turn) end(how appserver.Turn) {
	select {
	case t.ended <- how:
	default:
	}
}
