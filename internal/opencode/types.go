// Package opencode integrates with the OpenCode V2 session API.
package opencode

import (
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
	Version string `json:"version"`
}

type SessionOptions struct {
	ID         string
	RunID      string
	Role       string
	Model      string
	Directory  string
	HandoffDir string
}

type Request struct {
	SessionID string
	MessageID string
	Text      string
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
