package codexacp

import (
	"sync"

	acp "github.com/afrase/acp-go/unstable"
)

// reply is the agent's message a session tells the client, piece by
// piece, and what is held back of it. mu is held as an update is sent, so
// what is held goes out in its place: a prompt's goroutine and the one
// that reads Codex both send.
type reply struct {
	mu    sync.Mutex
	id    string // the message's id
	links pageLinks
}

// update sends the client one of the session's updates. One that has a
// place of its own in the conversation comes after all the text before it,
// a reference's start too.
func (s *session) update(u acp.SessionUpdate) {
	s.reply.mu.Lock()
	defer s.reply.mu.Unlock()
	if u.AgentMessageChunk != nil || u.AgentThoughtChunk != nil || u.UserMessageChunk != nil || u.ToolCall != nil {
		s.releaseLocked()
	}
	s.a.update(s.id, u)
}

// aside sends an update that isn't the model's, such as a warning. It may
// come at any time, so it leaves a reference it comes in the middle of
// whole: the reference follows it.
func (s *session) aside(u acp.SessionUpdate) {
	s.reply.mu.Lock()
	defer s.reply.mu.Unlock()
	s.a.update(s.id, u)
}

// say tells a piece of the agent's message id, its pages as links.
func (s *session) say(id, piece string) {
	s.reply.mu.Lock()
	defer s.reply.mu.Unlock()
	if id != s.reply.id {
		s.releaseLocked()
		s.reply.id, s.reply.links = id, pageLinks{}
	}
	if text := s.reply.links.write(piece); text != "" || piece == "" {
		s.a.update(s.id, chunk("agent_message_chunk", id, text))
	}
}

// release tells what is held back of the agent's message: no more of it
// comes, or none that will be heard.
func (s *session) release() {
	s.reply.mu.Lock()
	defer s.reply.mu.Unlock()
	s.releaseLocked()
}

func (s *session) releaseLocked() {
	if text := s.reply.links.end(); text != "" {
		s.a.update(s.id, chunk("agent_message_chunk", s.reply.id, text))
	}
}
