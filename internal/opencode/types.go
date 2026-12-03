// Package opencode integrates with the OpenCode V2 session API.
package opencode

import (
	"context"
	"encoding/json"
	"time"
)

type Config struct {
	URL          string
	Token        string
	Binary       string
	Directory    string
	PollInterval time.Duration
}

type Info struct {
	Version   string   `json:"version"`
	Agent     string   `json:"agent"`
	Plugin    string   `json:"plugin"`
	Subagents []string `json:"subagents"`
}

type SessionOptions struct {
	ID         string
	RunID      string
	Role       string
	Model      string
	Directory  string
	HandoffDir string
	Resume     bool
}

type Request struct {
	SessionID      string
	MessageID      string
	Text           string
	Resume         bool
	FamilyBaseline json.RawMessage
}

type ConnectionEvent struct {
	Source  string
	Waiting bool
	Attempt int
	RetryAt time.Time
	Error   string
}

type connectionObserverKey struct{}
type suspendKey struct{}

func WithConnectionObserver(ctx context.Context, observer func(ConnectionEvent) error) context.Context {
	return context.WithValue(ctx, connectionObserverKey{}, observer)
}

func WithSuspend(ctx context.Context, suspended func() bool) context.Context {
	return context.WithValue(ctx, suspendKey{}, suspended)
}

type Reply struct {
	Text   string
	Tokens int64
	Cost   float64
	Raw    json.RawMessage
}

type Event struct {
	Type    string
	Name    string
	Payload json.RawMessage
}
