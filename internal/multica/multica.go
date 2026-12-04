// Package multica bridges locally cached Jira issues to Multica.
package multica

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sowerchurch/sower-ai-factory/internal/jira"
	"github.com/sowerchurch/sower-ai-factory/internal/store"
)

type Config struct {
	Enabled                     bool   `json:"enabled"`
	APIURL                      string `json:"api_url"`
	Workspace                   string `json:"workspace"`
	Project                     string `json:"project"`
	Agent                       string `json:"agent"`
	TriggerStatus               string `json:"trigger_status"`
	TargetStatus                string `json:"target_status"`
	AutoImportEnabled           bool   `json:"auto_import_enabled"`
	AutoImportMode              string `json:"auto_import_mode,omitempty"`
	AutoImportLabel             string `json:"auto_import_label,omitempty"`
	AutoImportAssigneeAccountID string `json:"auto_import_assignee_account_id,omitempty"`
	PollSeconds                 int    `json:"poll_seconds"`
}
type Mapping struct {
	IssueKey               string `json:"issue_key"`
	JiraIssueID            string `json:"issue_id"`
	MulticaID              string `json:"multica_id,omitempty"`
	Status                 string `json:"status,omitempty"`
	State                  string `json:"state"`
	Error                  string `json:"error,omitempty"`
	EpicID                 string `json:"epic_id,omitempty"`
	ProjectID              string `json:"project_id,omitempty"`
	ParentEpicID           string `json:"parent_epic_id,omitempty"`
	JiraSiteURL            string `json:"jira_site_url,omitempty"`
	JiraTransitionComplete bool   `json:"jira_transition_complete,omitempty"`
}
type State struct {
	Config          Config    `json:"config"`
	TokenConfigured bool      `json:"token_configured"`
	Mappings        []Mapping `json:"mappings"`
	Imports         []Mapping `json:"imports"`
	Error           string    `json:"error,omitempty"`
	LastSync        string    `json:"last_sync,omitempty"`
}
type Service struct {
	mu      sync.Mutex
	st      *store.Store
	jira    *jira.Service
	state   State
	token   string
	client  *http.Client
	initErr error
}

func New(st *store.Store, js *jira.Service) *Service {
	s := &Service{st: st, jira: js, client: &http.Client{Timeout: 15 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}, state: State{Config: Config{PollSeconds: 60}, Mappings: []Mapping{}, Imports: []Mapping{}}}
	if st == nil {
		s.initErr = errors.New("Multica state store unavailable")
		s.state.Error = s.initErr.Error()
		return s
	}
	_, err := st.LoadMultica(&s.state)
	if err != nil {
		s.initErr = errors.New("Multica state unavailable")
		s.state.Error = s.initErr.Error()
		return s
	}
	t, ok, err := st.LoadCredential("multica_token")
	if err != nil {
		s.initErr = errors.New("Multica credentials unavailable")
		s.state.Error = s.initErr.Error()
		return s
	}
	s.state.TokenConfigured = ok
	if ok {
		s.token = t
	}
	for i := range s.state.Mappings {
		if s.state.Mappings[i].State == "creating" || s.state.Mappings[i].State == "verifying" {
			s.state.Mappings[i].State = "needs_attention"
			s.state.Mappings[i].Error = "creation outcome is uncertain; verify in Multica before retrying"
		}
	}
	return s
}

// SetHTTPClient replaces the Multica HTTP client, primarily for embedding and tests.
func (s *Service) SetHTTPClient(client *http.Client) {
	if client == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.client = client
}

func (s *Service) snapshot() State {
	b, _ := json.Marshal(s.state)
	var x State
	_ = json.Unmarshal(b, &x)
	x.TokenConfigured = s.token != ""
	x.Imports = x.Mappings
	return x
}
func (s *Service) Snapshot() State { s.mu.Lock(); defer s.mu.Unlock(); return s.snapshot() }
func (s *Service) save() error     { return s.st.SaveMultica(s.state) }
func (s *Service) SaveConfig(c Config) (State, error) {
	c.APIURL = strings.TrimRight(strings.TrimSpace(c.APIURL), "/")
	u, e := url.Parse(c.APIURL)
	if c.APIURL != "" && (e != nil || (u.Scheme != "https" && !(u.Scheme == "http" && (u.Hostname() == "127.0.0.1" || u.Hostname() == "localhost" || u.Hostname() == "::1"))) || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "") {
		return s.Snapshot(), errors.New("Multica api_url must be HTTPS")
	}
	if c.PollSeconds == 0 {
		c.PollSeconds = 60
	}
	if c.PollSeconds < 30 || c.PollSeconds > 86400 {
		return s.Snapshot(), errors.New("poll_seconds must be between 30 and 86400")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.initErr != nil {
		return s.snapshot(), s.initErr
	}
	old := s.state.Config
	if len(s.state.Mappings) > 0 && (c.APIURL != old.APIURL || c.Workspace != old.Workspace || c.Project != old.Project || c.Agent != old.Agent) {
		return s.snapshot(), errors.New("cannot change Multica destination while Jira mappings exist")
	}
	if c.Enabled && (c.APIURL == "" || c.Agent == "" || s.token == "") {
		return s.snapshot(), errors.New("enabled Multica requires api_url, agent, and token")
	}
	if c.Enabled && strings.TrimSpace(c.Workspace) == "" {
		return s.snapshot(), errors.New("enabled Multica requires workspace")
	}
	if (c.TriggerStatus == "") != (c.TargetStatus == "") {
		return s.snapshot(), errors.New("Multica completion requires both trigger_status and target_status")
	}
	if c.TriggerStatus != "" {
		found := false
		if s.jira != nil {
			for _, mapping := range s.jira.Snapshot().Config.Mappings {
				if mapping.LocalStatus == c.TargetStatus {
					found = true
				}
			}
		}
		if !found {
			return s.snapshot(), errors.New("target_status must be a configured Jira local status")
		}
	}
	if c.AutoImportEnabled {
		if (c.AutoImportMode != "label" && c.AutoImportMode != "assignee" && c.AutoImportMode != "both") ||
			((c.AutoImportMode == "label" || c.AutoImportMode == "both") && strings.TrimSpace(c.AutoImportLabel) == "") ||
			((c.AutoImportMode == "assignee" || c.AutoImportMode == "both") && strings.TrimSpace(c.AutoImportAssigneeAccountID) == "") {
			return s.snapshot(), errors.New("auto import requires a valid mode and its criteria")
		}
	}
	s.state.Config = c
	if e := s.save(); e != nil {
		return s.snapshot(), e
	}
	return s.snapshot(), nil
}
func (s *Service) SetToken(t string) (State, error) {
	t = strings.TrimSpace(t)
	if len(t) > 16<<10 {
		return s.Snapshot(), errors.New("Multica token is too long")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.initErr != nil {
		return s.snapshot(), s.initErr
	}
	if t == "" && s.state.Config.Enabled {
		return s.snapshot(), errors.New("disable Multica before clearing token")
	}
	if e := s.st.SaveCredential("multica_token", t); e != nil {
		return s.snapshot(), e
	}
	s.token = t
	return s.snapshot(), nil
}

// TestConnection performs a read-only request using the configured token and workspace.
func (s *Service) TestConnection(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.initErr != nil {
		return s.initErr
	}
	if !s.state.Config.Enabled || strings.TrimSpace(s.state.Config.APIURL) == "" ||
		strings.TrimSpace(s.state.Config.Workspace) == "" || s.token == "" {
		return errors.New("Multica connection is not configured")
	}
	return s.request(ctx, http.MethodGet, "/api/issues?limit=1", nil, nil)
}

func (s *Service) request(ctx context.Context, method, path string, body any, out any) error {
	if s.token == "" {
		return errors.New("Multica token is not configured")
	}
	var rd *strings.Reader
	if body == nil {
		rd = strings.NewReader("")
	} else {
		b, _ := json.Marshal(body)
		rd = strings.NewReader(string(b))
	}
	req, e := http.NewRequestWithContext(ctx, method, s.state.Config.APIURL+path, rd)
	if e != nil {
		return e
	}
	req.Header.Set("Authorization", "Bearer "+s.token)
	req.Header.Set("X-Workspace-ID", s.state.Config.Workspace)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	res, e := s.client.Do(req)
	if e != nil {
		return errors.New("Multica request failed")
	}
	defer res.Body.Close()
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return fmt.Errorf("Multica returned HTTP %d", res.StatusCode)
	}
	if out != nil {
		if e = json.NewDecoder(http.MaxBytesReader(nil, res.Body, 1<<20)).Decode(out); e != nil {
			return errors.New("invalid Multica response")
		}
	}
	return nil
}

// Import creates one queued item for a cached Jira issue. The durable intent is recorded before
// the irreversible call; an interrupted/ambiguous attempt is never automatically replayed.
func (s *Service) Import(ctx context.Context, id string) (State, error) {
	n, e := strconv.ParseInt(id, 10, 64)
	if e != nil || n <= 0 || strconv.FormatInt(n, 10) != id {
		return s.Snapshot(), errors.New("invalid Jira issue ID")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.initErr != nil {
		return s.snapshot(), s.initErr
	}
	if !s.state.Config.Enabled {
		return s.snapshot(), errors.New("Multica integration is disabled")
	}
	if strings.TrimSpace(s.state.Config.Project) == "" {
		return s.snapshot(), errors.New("Multica project is not configured")
	}
	if s.jira == nil {
		return s.snapshot(), errors.New("Jira integration is unavailable")
	}
	var issue *jira.Issue
	js := s.jira.Snapshot()
	for i := range js.Issues {
		x := js.Issues[i]
		if x.ID == id {
			issue = &x
			break
		}
	}
	if issue == nil {
		return s.snapshot(), errors.New("Jira issue not found; sync Jira first")
	}
	jsConfig := s.jira.Snapshot().Config
	eligible := false
	for _, boardID := range issue.BoardIDs {
		for _, configured := range jsConfig.BoardIDs {
			if boardID == configured {
				eligible = true
			}
		}
	}
	if !eligible || issue.Subtask || (issue.IssueType != "" && issue.IssueType != "Task") {
		return s.snapshot(), errors.New("Jira issue is not an eligible current task on a configured board")
	}
	for _, mapped := range s.state.Mappings {
		if mapped.JiraIssueID == id && mapped.JiraSiteURL != "" && mapped.JiraSiteURL != jsConfig.SiteURL {
			return s.snapshot(), errors.New("Jira site changed since this mapping was created")
		}
	}
	for _, m := range s.state.Mappings {
		if m.JiraIssueID == id && m.State != "description_failed" {
			return s.snapshot(), errors.New("Jira issue already imported or requires attention")
		}
	}
	mapIdx := -1
	for i := range s.state.Mappings {
		if s.state.Mappings[i].JiraIssueID == id && s.state.Mappings[i].State == "description_failed" {
			mapIdx = i
			break
		}
	}
	if mapIdx < 0 {
		mapIdx = len(s.state.Mappings)
		s.state.Mappings = append(s.state.Mappings, Mapping{JiraIssueID: id, IssueKey: issue.Key, JiraSiteURL: jsConfig.SiteURL, State: "creating"})
	} else {
		s.state.Mappings[mapIdx].State = "creating"
		s.state.Mappings[mapIdx].Error = ""
	}
	if e = s.save(); e != nil {
		return s.snapshot(), errors.New("could not persist Multica creation intent")
	}
	var out struct {
		ID     string `json:"id"`
		Status string `json:"status"`
	}
	description, e := s.jira.IssueDescription(ctx, id)
	if e != nil {
		m := &s.state.Mappings[mapIdx]
		m.State = "description_failed"
		m.Error = "could not fetch Jira issue description"
		s.state.Error = m.Error
		_ = s.save()
		return s.snapshot(), e
	}
	description = fmt.Sprintf("Jira issue %s\n%s\n\n%s", issue.Key, issue.URL, description)
	e = s.request(ctx, http.MethodPost, "/api/issues", map[string]any{"title": issue.Summary, "description": description, "status": "todo", "assignee_type": "agent", "assignee_id": s.state.Config.Agent, "project_id": s.state.Config.Project}, &out)
	m := &s.state.Mappings[mapIdx]
	if e != nil {
		m.State = "needs_attention"
		m.Error = "creation outcome is uncertain; verify in Multica before retrying"
		s.state.Error = m.Error
		_ = s.save()
		return s.snapshot(), e
	}
	if strings.TrimSpace(out.ID) == "" {
		m.State = "needs_attention"
		m.Error = "Multica created an item without an ID; verify before retrying"
		_ = s.save()
		return s.snapshot(), errors.New(m.Error)
	}
	m.MulticaID = out.ID
	m.State = "verifying"
	m.Error = ""
	if e = s.save(); e != nil {
		m.State = "needs_attention"
		m.Error = "Multica item created but ID mapping could not be persisted"
		return s.snapshot(), errors.New(m.Error)
	}
	var verified struct {
		ID         string `json:"id"`
		Title      string `json:"title"`
		ProjectID  string `json:"project_id"`
		AssigneeID string `json:"assignee_id"`
		Status     string `json:"status"`
	}
	if e = s.request(ctx, http.MethodGet, "/api/issues/"+url.PathEscape(out.ID), nil, &verified); e != nil {
		m.State = "needs_attention"
		m.Error = "created item could not be verified; verify in Multica before retrying"
		s.state.Error = m.Error
		_ = s.save()
		return s.snapshot(), e
	}
	if verified.ID != out.ID || verified.Title != issue.Summary || verified.ProjectID != s.state.Config.Project || verified.AssigneeID != s.state.Config.Agent || strings.TrimSpace(verified.Status) == "" || strings.EqualFold(verified.Status, "backlog") {
		m.State = "needs_attention"
		m.Error = "created item is missing, remains parked in backlog, or differs from the requested title, project, or agent assignment"
		s.state.Error = m.Error
		_ = s.save()
		return s.snapshot(), errors.New(m.Error)
	}
	m.MulticaID = out.ID
	m.Status = verified.Status
	m.State = "created"
	m.Error = ""
	s.state.Error = ""
	if e = s.save(); e != nil {
		m.State = "needs_attention"
		m.Error = "Multica item created but mapping could not be persisted"
		return s.snapshot(), errors.New(m.Error)
	}
	return s.snapshot(), nil
}

func (s *Service) Sync(ctx context.Context) State {
	s.mu.Lock()
	if s.initErr != nil {
		s.state.Error = s.initErr.Error()
		x := s.snapshot()
		s.mu.Unlock()
		return x
	}
	if !s.state.Config.Enabled {
		s.state.Error = "Multica integration is disabled"
		x := s.snapshot()
		s.mu.Unlock()
		return x
	}
	c := s.state.Config
	s.state.Error = ""
	pollError := ""
	for i := range s.state.Mappings {
		m := &s.state.Mappings[i]
		if m.State != "created" || (m.EpicID != "" && m.ParentEpicID == "") {
			continue
		}
		var out struct {
			Status string `json:"status"`
		}
		e := s.request(ctx, http.MethodGet, "/api/issues/"+url.PathEscape(m.MulticaID), nil, &out)
		if e != nil {
			s.state.Error = e.Error()
			pollError = e.Error()
			continue
		}
		if strings.TrimSpace(out.Status) == "" {
			pollError = "invalid Multica issue response: status is empty"
			m.Error = pollError
			continue
		}
		m.Status = out.Status
		if m.JiraSiteURL != "" && s.jira != nil && s.jira.Snapshot().Config.SiteURL != m.JiraSiteURL {
			m.Error = "Jira site changed since this mapping was created"
			pollError = m.Error
			continue
		}
		if c.TriggerStatus != "" && strings.EqualFold(out.Status, c.TriggerStatus) && c.TargetStatus != "" && s.jira != nil {
			js := s.jira.Snapshot()
			found := false
			for _, issue := range js.Issues {
				if issue.ID == m.JiraIssueID && !m.JiraTransitionComplete {
					found = true
					_, moveErr := s.jira.Move(ctx, m.JiraIssueID, c.TargetStatus)
					if moveErr != nil {
						m.Error = moveErr.Error()
						pollError = moveErr.Error()
					} else {
						m.JiraTransitionComplete = true
						m.Error = ""
					}
					break
				}
			}
			if !found && !m.JiraTransitionComplete {
				m.Error = "mapped Jira issue is missing from the current cache; sync Jira before retrying completion"
				pollError = m.Error
			}
		}
	}
	auto := []string{}
	if c.AutoImportEnabled && s.jira != nil {
		js := s.jira.Snapshot()
		for _, issue := range js.Issues {
			if issue.Subtask || (issue.IssueType != "" && issue.IssueType != "Task") {
				continue
			}
			match := false
			label := false
			for _, v := range issue.Labels {
				if v == c.AutoImportLabel {
					label = true
				}
			}
			switch c.AutoImportMode {
			case "label":
				match = label
			case "assignee":
				match = issue.AssigneeAccountID == c.AutoImportAssigneeAccountID
			case "both":
				match = label && issue.AssigneeAccountID == c.AutoImportAssigneeAccountID
			}
			board := false
			for _, a := range issue.BoardIDs {
				for _, b := range js.Config.BoardIDs {
					if a == b {
						board = true
					}
				}
			}
			already := false
			for _, m := range s.state.Mappings {
				if m.JiraIssueID == issue.ID && m.State != "description_failed" {
					already = true
					break
				}
			}
			if match && board && !already {
				auto = append(auto, issue.ID)
			}
		}
	}
	s.state.LastSync = time.Now().UTC().Format(time.RFC3339)
	if e := s.save(); e != nil {
		s.state.Error = "Multica state could not be persisted"
	} else if pollError != "" {
		s.state.Error = pollError
	}
	cycleError := s.state.Error
	s.mu.Unlock()
	for _, id := range auto {
		if _, err := s.Import(ctx, id); err != nil {
			if cycleError == "" {
				cycleError = fmt.Sprintf("auto-import %s failed: %s", id, err.Error())
			}
			s.mu.Lock()
			s.state.Error = cycleError
			_ = s.save()
			s.mu.Unlock()
		}
	}
	if cycleError != "" {
		s.mu.Lock()
		s.state.Error = cycleError
		_ = s.save()
		s.mu.Unlock()
	}
	return s.Snapshot()
}
