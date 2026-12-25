package guestbook

import (
	"context"
	"slices"
	"sync"
)

// Message is one entry in the guestbook.
type Message struct {
	Name, Text string
}

// Store keeps the guestbook's messages.
type Store interface {
	Add(ctx context.Context, message Message) error
	List(ctx context.Context) ([]Message, error)
}

// MemoryStore keeps messages until the program stops. Its zero value is ready
// to use.
type MemoryStore struct {
	mu       sync.Mutex
	messages []Message
}

// Add saves a message after the earlier ones.
func (s *MemoryStore) Add(_ context.Context, message Message) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.messages = append(s.messages, message)
	return nil
}

// List returns a copy of the messages, oldest first.
func (s *MemoryStore) List(context.Context) ([]Message, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.messages), nil
}
