// Package model defines the factory's persisted and HTTP contracts.
package model

import "encoding/json"

type Config struct {
	ProjectDir     string                 `json:"project_dir"`
	StateDir       string                 `json:"state_dir"`
	Listen         string                 `json:"listen"`
	OpenCodeBin    string                 `json:"opencode_bin"`
	OpenCodeURL    string                 `json:"opencode_url,omitempty"`
	OpenCodeToken  string                 `json:"-"`
	Model          string                 `json:"model,omitempty"`
	TestCommand    string                 `json:"test_command,omitempty"`
	QualityCommand string                 `json:"quality_command,omitempty"`
	TimeoutSeconds int                    `json:"timeout_seconds"`
	MaxAttempts    int                    `json:"max_attempts"`
	Agents         map[string]AgentConfig `json:"agents,omitempty"`
}

type AgentConfig struct {
	Model  string `json:"model,omitempty"`
	System string `json:"system,omitempty"`
	User   string `json:"user,omitempty"`
}

type Agent struct {
	Name    string   `json:"name"`
	Purpose string   `json:"purpose"`
	Color   string   `json:"color"`
	Writes  []string `json:"writes"`
}

type Workflow struct {
	Name         string   `json:"name"`
	Title        string   `json:"title"`
	Description  string   `json:"description"`
	Agents       []string `json:"agents"`
	Commits      bool     `json:"commits"`
	NeedsTests   bool     `json:"needs_tests"`
	NeedsQuality bool     `json:"needs_quality"`
}

type StartRequest struct {
	Workflow string `json:"workflow"`
	Prompt   string `json:"prompt"`
	Agent    string `json:"agent,omitempty"`
}

type Run struct {
	ID          string            `json:"id"`
	Workflow    string            `json:"workflow"`
	Prompt      string            `json:"prompt"`
	Agent       string            `json:"agent,omitempty"`
	ProjectDir  string            `json:"project_dir"`
	ArtifactDir string            `json:"artifact_dir"`
	Status      string            `json:"status"`
	Error       string            `json:"error,omitempty"`
	CreatedAt   string            `json:"created_at"`
	UpdatedAt   string            `json:"updated_at"`
	FinishedAt  string            `json:"finished_at,omitempty"`
	Baseline    string            `json:"baseline,omitempty"`
	Runtime     string            `json:"runtime"`
	Phases      []Phase           `json:"phases"`
	Sessions    map[string]string `json:"sessions"`
	Tokens      int64             `json:"tokens"`
	Cost        float64           `json:"cost"`
}

type Phase struct {
	ID          string    `json:"id"`
	Name        string    `json:"name"`
	Kind        string    `json:"kind"`
	Owner       string    `json:"owner"`
	Description string    `json:"description"`
	Status      string    `json:"status"`
	Attempt     int       `json:"attempt"`
	StartedAt   string    `json:"started_at"`
	FinishedAt  string    `json:"finished_at,omitempty"`
	Error       string    `json:"error,omitempty"`
	Envelope    *Envelope `json:"envelope,omitempty"`
	Checks      []Check   `json:"checks,omitempty"`
}

type Envelope struct {
	Status            string    `json:"status"`
	Summary           string    `json:"summary"`
	Artifacts         []string  `json:"artifacts"`
	NotesForNextAgent string    `json:"notes_for_next_agent,omitempty"`
	CommitMessage     string    `json:"commit_message,omitempty"`
	ChangedFiles      []string  `json:"changed_files,omitempty"`
	Findings          []Finding `json:"findings,omitempty"`
	Approved          *bool     `json:"approved,omitempty"`
	Blocking          []string  `json:"blocking,omitempty"`
	DocumentPath      string    `json:"document_path,omitempty"`
	DocumentedFiles   []string  `json:"documented_files,omitempty"`
	Passed            *bool     `json:"passed,omitempty"`
	Failures          []string  `json:"failures,omitempty"`
	DiffPath          string    `json:"diff_path,omitempty"`
	Base              string    `json:"base,omitempty"`
}

type Finding struct {
	File        string `json:"file,omitempty"`
	Note        string `json:"note,omitempty"`
	Requirement string `json:"requirement,omitempty"`
	Met         *bool  `json:"met,omitempty"`
	Evidence    string `json:"evidence,omitempty"`
}

type Check struct {
	Name            string  `json:"name"`
	Passed          bool    `json:"passed"`
	Detail          string  `json:"detail"`
	Artifact        string  `json:"artifact,omitempty"`
	Command         string  `json:"command,omitempty"`
	ExitCode        int     `json:"exit_code"`
	DurationSeconds float64 `json:"duration_seconds"`
}

type Event struct {
	Seq     int64           `json:"seq"`
	RunID   string          `json:"run_id"`
	PhaseID string          `json:"phase_id,omitempty"`
	Time    string          `json:"time"`
	Type    string          `json:"type"`
	Name    string          `json:"name"`
	Payload json.RawMessage `json:"payload"`
}

type EventsPage struct {
	Events  []Event `json:"events"`
	Cursor  int64   `json:"cursor"`
	HasMore bool    `json:"has_more"`
}
