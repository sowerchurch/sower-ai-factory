// Package jira implements the optional, locally configured Jira Cloud bridge.
package jira

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sowerchurch/sower-ai-factory/internal/store"
)

type Mapping struct {
	LocalStatus  string `json:"local_status"`
	JiraStatusID string `json:"jira_status_id"`
}
type Config struct {
	Enabled     bool      `json:"enabled"`
	SiteURL     string    `json:"site_url"`
	Email       string    `json:"email"`
	BoardIDs    []int64   `json:"board_ids"`
	Mappings    []Mapping `json:"mappings"`
	PollSeconds int       `json:"poll_seconds"`
}
type Issue struct {
	ID                     string   `json:"id"`
	Key                    string   `json:"key"`
	Summary                string   `json:"summary"`
	URL                    string   `json:"url"`
	IssueType              string   `json:"issue_type,omitempty"`
	Subtask                bool     `json:"subtask,omitempty"`
	BoardIDs               []int64  `json:"board_ids"`
	JiraStatusID           string   `json:"jira_status_id"`
	JiraStatus             string   `json:"jira_status"`
	LocalStatus            string   `json:"local_status"`
	SyncState              string   `json:"sync_state"`
	SyncError              string   `json:"sync_error"`
	PendingStatus          string   `json:"pending_status,omitempty"`
	PendingFromStatus      string   `json:"pending_from_status,omitempty"`
	PendingLocalStatus     string   `json:"pending_local_status,omitempty"`
	PendingSubmissionKnown bool     `json:"pending_submission_known,omitempty"`
	PendingSubmitted       bool     `json:"pending_submitted,omitempty"`
	Labels                 []string `json:"labels,omitempty"`
	AssigneeAccountID      string   `json:"assignee_account_id,omitempty"`
}
type State struct {
	Config   Config  `json:"config"`
	Issues   []Issue `json:"issues"`
	LastSync string  `json:"last_sync"`
	Error    string  `json:"error"`
}
type Service struct {
	mu      sync.Mutex
	st      *store.Store
	state   State
	token   string
	client  *http.Client
	initErr error
	retryAt time.Time
}
type httpError struct{ status int }

func (e httpError) Error() string { return fmt.Sprintf("Jira returned HTTP %d", e.status) }

func New(st *store.Store) *Service {
	s := newService(st, os.Getenv("SOWER_JIRA_TOKEN"), &http.Client{Timeout: 15 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }})
	if st != nil {
		if token, exists, err := st.LoadCredential("jira_api_token"); err != nil {
			s.initErr = err
		} else if exists {
			s.token = token
		}
	}
	return s
}
func newService(st *store.Store, token string, client *http.Client) *Service {
	s := &Service{st: st, token: token, client: client}
	s.state = State{Config: Config{PollSeconds: 60}, Issues: []Issue{}}
	if st != nil {
		_, s.initErr = st.LoadJira(&s.state)
	}
	if s.state.Config.PollSeconds < 30 {
		s.state.Config.PollSeconds = 60
	}

	return s
}
func cloneState(st State) State {
	b, _ := json.Marshal(st)
	var c State
	if err := json.Unmarshal(b, &c); err != nil {
		return State{Config: Config{PollSeconds: 60}, Issues: []Issue{}, Error: "state snapshot failed"}
	}
	return c
}
func (s *Service) Snapshot() State       { s.mu.Lock(); defer s.mu.Unlock(); return cloneState(s.state) }
func (s *Service) TokenConfigured() bool { s.mu.Lock(); defer s.mu.Unlock(); return s.token != "" }
func (s *Service) InitError() error      { return s.initErr }

// TestConnection checks authentication without dispatching or changing remote state.
func (s *Service) TestConnection(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.initErr != nil || !s.state.Config.Enabled {
		return errors.New("Jira connection is not configured")
	}
	return s.request(ctx, http.MethodGet, "/rest/api/3/myself", nil, nil)
}

// SetHTTPClient replaces the Jira HTTP client, primarily for embedding and tests.
func (s *Service) SetHTTPClient(client *http.Client) {
	if client == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.client = client
}

// IssueDescription fetches an issue's description directly from Jira rather than
// treating the locally cached summary as the full task.
func (s *Service) IssueDescription(ctx context.Context, id string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out struct {
		Fields struct {
			Description any `json:"description"`
		} `json:"fields"`
	}
	if err := s.request(ctx, "GET", "/rest/api/3/issue/"+url.PathEscape(id)+"?fields=description", nil, &out); err != nil {
		return "", err
	}
	b, err := json.Marshal(out.Fields.Description)
	if err != nil {
		return "", errors.New("invalid Jira description")
	}
	if string(b) == "null" {
		return "", nil
	}
	return string(b), nil
}

func (s *Service) SetToken(token string) (State, error) {
	token = strings.TrimSpace(token)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.initErr != nil {
		return cloneState(s.state), errors.New("Jira state unavailable")
	}
	if len(token) > 16<<10 {
		return cloneState(s.state), errors.New("Jira API token is too long")
	}
	if token == "" && s.state.Config.Enabled {
		return cloneState(s.state), errors.New("disable Jira before clearing its API token")
	}
	if s.st != nil {
		if err := s.st.SaveCredential("jira_api_token", token); err != nil {
			return cloneState(s.state), errors.New("could not save Jira API token")
		}
	}
	s.token = token
	return cloneState(s.state), nil
}
func (s *Service) Save(c Config) (State, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.initErr != nil {
		return cloneState(s.state), errors.New("Jira state unavailable")
	}
	if c.PollSeconds == 0 {
		c.PollSeconds = 60
	}
	if c.PollSeconds < 30 || c.PollSeconds > 86400 {
		return cloneState(s.state), errors.New("poll_seconds must be between 30 and 86400")
	}
	if len(c.SiteURL) > 2048 {
		return cloneState(s.state), errors.New("invalid Jira site URL")
	}
	if c.SiteURL != "" {
		u, e := url.Parse(c.SiteURL)
		if e != nil || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.Host == "" || u.Scheme != "https" {
			return cloneState(s.state), errors.New("Jira site URL must use HTTPS")
		}
		c.SiteURL = strings.TrimRight(c.SiteURL, "/")
	}
	if c.Enabled && (c.SiteURL == "" || strings.TrimSpace(c.Email) == "" || s.token == "") {
		return cloneState(s.state), errors.New("enabled Jira requires an HTTPS site URL, email, and an API token")
	}
	loc, jira := map[string]bool{}, map[string]bool{}
	for _, m := range c.Mappings {
		if strings.TrimSpace(m.LocalStatus) == "" || strings.TrimSpace(m.JiraStatusID) == "" || loc[m.LocalStatus] || jira[m.JiraStatusID] {
			return cloneState(s.state), errors.New("status mappings must be unique and non-empty")
		}
		loc[m.LocalStatus] = true
		jira[m.JiraStatusID] = true
	}
	seen := map[int64]bool{}
	for _, id := range c.BoardIDs {
		if id <= 0 || seen[id] {
			return cloneState(s.state), errors.New("board IDs must be unique positive numbers")
		}
		seen[id] = true
	}
	next := s.state
	connectionChanged := c.SiteURL != s.state.Config.SiteURL || c.Email != s.state.Config.Email
	if connectionChanged {
		for _, issue := range s.state.Issues {
			if issue.PendingStatus != "" {
				return cloneState(s.state), errors.New("cannot change Jira site or email while a status move is pending")
			}
		}
		next.Issues = []Issue{}
		next.LastSync = ""
		next.Error = ""
	} else {
		for _, issue := range s.state.Issues {
			if issue.PendingStatus != "" {
				oldTarget := issue.PendingStatus
				newTarget := ""
				for _, m := range c.Mappings {
					if m.LocalStatus == issue.PendingLocalStatus {
						newTarget = m.JiraStatusID
					}
				}
				if newTarget != oldTarget {
					return cloneState(s.state), errors.New("cannot change status mappings while a move is pending")
				}
			}
		}
	}
	next.Config = c
	if s.st != nil {
		if err := s.st.SaveJira(next); err != nil {
			return cloneState(s.state), err
		}
	}
	s.state = next
	return cloneState(s.state), nil
}
func (s *Service) request(ctx context.Context, method, path string, body any, out any) error {
	if time.Now().Before(s.retryAt) {
		return errors.New("Jira rate limit; retry deferred")
	}
	if s.token == "" {
		return errors.New("SOWER_JIRA_TOKEN is not configured")
	}
	u, e := url.Parse(s.state.Config.SiteURL)
	if e != nil || u.Scheme != "https" {
		return errors.New("invalid Jira site URL")
	}
	var rd *strings.Reader
	if body == nil {
		rd = strings.NewReader("")
	} else {
		b, _ := json.Marshal(body)
		rd = strings.NewReader(string(b))
	}
	req, e := http.NewRequestWithContext(ctx, method, strings.TrimRight(s.state.Config.SiteURL, "/")+path, rd)
	if e != nil {
		return e
	}
	req.SetBasicAuth(s.state.Config.Email, s.token)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, e := s.client.Do(req)
	if e != nil {
		return errors.New("Jira request failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		if resp.StatusCode == http.StatusTooManyRequests {
			delay := time.Minute
			if v := resp.Header.Get("Retry-After"); v != "" {
				if seconds, e := strconv.Atoi(v); e == nil && seconds > 0 {
					delay = time.Duration(seconds) * time.Second
				} else if at, e := http.ParseTime(v); e == nil && at.After(time.Now()) {
					delay = time.Until(at)
				}
			}
			if delay > 5*time.Minute {
				delay = 5 * time.Minute
			}
			s.retryAt = time.Now().Add(delay)
		}
		return httpError{resp.StatusCode}
	}
	if out != nil {
		if e = json.NewDecoder(http.MaxBytesReader(nil, resp.Body, 4<<20)).Decode(out); e != nil {
			return errors.New("invalid Jira response")
		}
	}
	return nil
}

func (s *Service) statusLocal(id string) string {
	for _, m := range s.state.Config.Mappings {
		if m.JiraStatusID == id {
			return m.LocalStatus
		}
	}
	return "Unmapped"
}
func (s *Service) persist() error {
	if s.st != nil {
		return s.st.SaveJira(s.state)
	}
	return nil
}
func (s *Service) syncLocked(ctx context.Context) {
	if s.initErr != nil {
		s.state.Error = "Jira state unavailable"
		return
	}
	if !s.state.Config.Enabled {
		s.state.Error = "Jira integration is disabled"
		return
	}
	found := map[string]Issue{}
	oldByID := map[string]Issue{}
	for _, v := range s.state.Issues {
		oldByID[v.ID] = v
	}
	for _, bid := range s.state.Config.BoardIDs {
		token := ""
		seenTokens := map[string]bool{}
		for pages := 0; pages < 100; pages++ {
			var out struct {
				NextPageToken string `json:"nextPageToken"`
				IsLast        bool   `json:"isLast"`
				Issues        []struct {
					ID     string `json:"id"`
					Key    string `json:"key"`
					Fields struct {
						Summary   string `json:"summary"`
						IssueType struct {
							Name    string `json:"name"`
							Subtask bool   `json:"subtask"`
						} `json:"issuetype"`
						Status struct {
							ID   string `json:"id"`
							Name string `json:"name"`
						} `json:"status"`
						Labels   []string `json:"labels"`
						Assignee struct {
							AccountID string `json:"accountId"`
						} `json:"assignee"`
					} `json:"fields"`
				} `json:"issues"`
			}
			path := fmt.Sprintf("/rest/software/1.0/board/%d/issue?maxResults=100&fields=summary,status,labels,assignee,issuetype", bid)
			if token != "" {
				path += "&nextPageToken=" + url.QueryEscape(token)
			}
			if err := s.request(ctx, "GET", path, nil, &out); err != nil {
				s.state.Error = err.Error()
				for i := range s.state.Issues {
					s.state.Issues[i].SyncState = "error"
					s.state.Issues[i].SyncError = err.Error()
				}
				if pe := s.persist(); pe != nil {
					s.state.Error = "Jira sync failed and local state could not be persisted"
				}
				return
			}
			if out.Issues == nil {
				s.state.Error = "Jira returned an incomplete issue page"
				return
			}
			for _, w := range out.Issues {
				numericID, idErr := strconv.ParseInt(w.ID, 10, 64)
				if idErr != nil || numericID <= 0 || strconv.FormatInt(numericID, 10) != w.ID || strings.TrimSpace(w.Key) == "" || strings.TrimSpace(w.Fields.Summary) == "" || strings.TrimSpace(w.Fields.IssueType.Name) == "" || strings.TrimSpace(w.Fields.Status.ID) == "" {
					s.state.Error = "Jira returned an incomplete issue"
					return
				}
				i, ok := found[w.ID]
				if !ok {
					i = Issue{ID: w.ID, BoardIDs: []int64{}}
				}
				i.Key = w.Key
				i.Summary = w.Fields.Summary
				i.IssueType = w.Fields.IssueType.Name
				i.Subtask = w.Fields.IssueType.Subtask
				i.JiraStatusID = w.Fields.Status.ID
				i.JiraStatus = w.Fields.Status.Name
				i.Labels = w.Fields.Labels
				i.AssigneeAccountID = w.Fields.Assignee.AccountID
				if i.JiraStatus == "" {
					i.JiraStatus = i.JiraStatusID
				}
				i.URL = strings.TrimRight(s.state.Config.SiteURL, "/") + "/browse/" + url.PathEscape(w.Key)
				hasBoard := false
				for _, existingBoard := range i.BoardIDs {
					if existingBoard == bid {
						hasBoard = true
						break
					}
				}
				if !hasBoard {
					i.BoardIDs = append(i.BoardIDs, bid)
				}
				i.LocalStatus = s.statusLocal(i.JiraStatusID)
				i.SyncState = "synced"
				i.SyncError = ""
				if old, ok := oldByID[w.ID]; ok && old.PendingStatus != "" {
					i.PendingStatus = old.PendingStatus
					i.PendingFromStatus = old.PendingFromStatus
					i.PendingLocalStatus = old.PendingLocalStatus
					i.PendingSubmissionKnown = old.PendingSubmissionKnown
					i.PendingSubmitted = old.PendingSubmitted
					i.JiraStatusID = old.JiraStatusID
					i.JiraStatus = old.JiraStatus
					i.LocalStatus = old.PendingLocalStatus
					i.SyncState = "pending"
					i.SyncError = old.SyncError
				}

				found[w.ID] = i
			}
			if out.IsLast {
				break
			}
			if out.NextPageToken == "" {
				s.state.Error = "Jira pagination returned no next-page token"
				if err := s.persist(); err != nil {
					s.state.Error += "; local state persistence failed"
				}
				return
			}
			if seenTokens[out.NextPageToken] {
				s.state.Error = "Jira pagination repeated a page token"
				if err := s.persist(); err != nil {
					s.state.Error += "; local state persistence failed"
				}
				return
			}
			seenTokens[out.NextPageToken] = true
			token = out.NextPageToken
			if pages == 99 {
				s.state.Error = "Jira pagination exceeded page limit"
				if err := s.persist(); err != nil {
					s.state.Error += "; local state persistence failed"
				}
				return
			}
		}
	}
	// Never infer deletion from an absent issue. Retain stale local cards, but refresh overlaps.
	for _, old := range s.state.Issues {
		if _, ok := found[old.ID]; !ok {
			old.BoardIDs = []int64{}

			found[old.ID] = old
		}
	}
	next := make([]Issue, 0, len(found))
	for _, v := range found {
		next = append(next, v)
	}
	// Stable order makes persisted snapshots predictable.
	sort.Slice(next, func(i, j int) bool { return next[i].ID < next[j].ID })
	s.state.Issues = next
	s.state.LastSync = time.Now().UTC().Format(time.RFC3339)
	s.state.Error = ""
	if err := s.persist(); err != nil {
		s.state.Error = "Jira sync completed but local state could not be persisted"
		return
	}
}

func (s *Service) Sync(ctx context.Context) State {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.syncLocked(ctx)
	return cloneState(s.state)
}
func (s *Service) Move(ctx context.Context, id, local string) (State, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.initErr != nil {
		return cloneState(s.state), errors.New("Jira state unavailable")
	}
	if !s.state.Config.Enabled {
		return cloneState(s.state), errors.New("Jira integration is disabled")
	}
	if _, err := strconv.ParseInt(id, 10, 64); err != nil {
		return cloneState(s.state), errors.New("Jira issue ID must be numeric")
	}
	idx := -1
	for i := range s.state.Issues {
		if s.state.Issues[i].ID == id {
			idx = i
			break
		}
	}
	if idx < 0 {
		return cloneState(s.state), errors.New("Jira issue not found")
	}
	target := ""
	for _, m := range s.state.Config.Mappings {
		if m.LocalStatus == local {
			target = m.JiraStatusID
		}
	}
	if target == "" {
		return cloneState(s.state), errors.New("local status has no Jira mapping")
	}
	i := &s.state.Issues[idx]
	if i.PendingStatus != "" {
		if target != i.PendingStatus {
			return cloneState(s.state), errors.New("another Jira status move is pending")
		}
		target = i.PendingStatus
		local = i.PendingLocalStatus
	}
	// Persist intent before any remote mutation; on retry verify current status before proceeding.
	if i.PendingStatus == "" {
		i.PendingStatus = target
		i.PendingFromStatus = i.JiraStatusID
		i.PendingLocalStatus = local
		i.PendingSubmissionKnown = true
		i.PendingSubmitted = false
		i.SyncState = "pending"
		i.SyncError = ""
		if err := s.persist(); err != nil {
			i.PendingStatus = ""
			i.PendingFromStatus = ""
			i.PendingLocalStatus = ""
			return cloneState(s.state), err
		}
	}
	if i.PendingStatus != target {
		return cloneState(s.state), errors.New("another Jira status move is pending")
	}
	var remote struct {
		Fields struct {
			Status struct {
				ID   string `json:"id"`
				Name string `json:"name"`
			} `json:"status"`
		} `json:"fields"`
	}
	if err := s.request(ctx, "GET", "/rest/api/3/issue/"+url.PathEscape(id)+"?fields=status", nil, &remote); err != nil {
		i.SyncState = "error"
		i.SyncError = err.Error()
		if pe := s.persist(); pe != nil {
			i.SyncError = "Jira request failed; local state could not be persisted"
		}
		return cloneState(s.state), err
	}
	if remote.Fields.Status.ID == i.PendingStatus {
		i.JiraStatusID = remote.Fields.Status.ID
		i.JiraStatus = remote.Fields.Status.Name
		i.LocalStatus = i.PendingLocalStatus
		i.PendingStatus = ""
		i.PendingFromStatus = ""
		i.PendingLocalStatus = ""
		i.SyncState = "synced"
		i.SyncError = ""
		if err := s.persist(); err != nil {
			i.SyncState = "error"
			i.SyncError = "Jira status updated but local state could not be persisted"
			return cloneState(s.state), err
		}
		return cloneState(s.state), nil
	}
	if i.PendingSubmitted || !i.PendingSubmissionKnown {
		i.SyncState = "pending"
		i.SyncError = "Jira transition submission is uncertain; verify status in Jira before retrying"
		_ = s.persist()
		return cloneState(s.state), errors.New(i.SyncError)
	}
	if remote.Fields.Status.ID != i.PendingFromStatus {
		i.SyncState = "conflict"
		i.SyncError = "Jira issue changed remotely; refresh before moving"
		i.PendingStatus = ""
		i.PendingFromStatus = ""
		i.PendingLocalStatus = ""
		if err := s.persist(); err != nil {
			i.SyncError = "conflict; local state could not be persisted"
		}
		return cloneState(s.state), errors.New(i.SyncError)
	}
	var ts struct {
		Transitions []struct {
			ID string `json:"id"`
			To struct {
				ID string `json:"id"`
			} `json:"to"`
			Fields map[string]struct {
				Required        bool `json:"required"`
				HasDefaultValue bool `json:"hasDefaultValue"`
			} `json:"fields"`
		} `json:"transitions"`
	}
	if err := s.request(ctx, "GET", "/rest/api/3/issue/"+url.PathEscape(id)+"/transitions?expand=transitions.fields", nil, &ts); err != nil {
		i.SyncState = "error"
		i.SyncError = err.Error()
		if pe := s.persist(); pe != nil {
			i.SyncError = "transition lookup failed; local state could not be persisted"
		}
		return cloneState(s.state), err
	}
	tr := ""
	blocked := ""
	for _, t := range ts.Transitions {
		if t.To.ID == target {
			candidateBlocked := ""
			for name, field := range t.Fields {
				if field.Required && !field.HasDefaultValue {
					candidateBlocked = "Jira transition requires field " + name + "; configure it in Jira before moving"
					break
				}
			}
			if candidateBlocked != "" {
				if blocked == "" {
					blocked = candidateBlocked
				}
				continue
			}
			if tr != "" {
				tr = ""
				break
			}
			tr = t.ID
		}
	}
	if tr == "" {
		i.SyncState = "error"
		i.SyncError = blocked
		if i.SyncError == "" {
			i.SyncError = "Jira has no unambiguous transition to the mapped status"
		}
		i.PendingStatus = ""
		i.PendingFromStatus = ""
		i.PendingLocalStatus = ""
		if pe := s.persist(); pe != nil {
			i.SyncError = "transition blocked; local state could not be persisted"
		}
		return cloneState(s.state), errors.New(i.SyncError)
	}
	i.PendingSubmitted = true
	if err := s.persist(); err != nil {
		i.PendingSubmitted = false
		return cloneState(s.state), err
	}
	if err := s.request(ctx, "POST", "/rest/api/3/issue/"+url.PathEscape(id)+"/transitions", map[string]any{"transition": map[string]string{"id": tr}}, nil); err != nil {
		i.SyncState = "error"
		i.SyncError = err.Error()
		var he httpError
		if errors.As(err, &he) && (he.status == 400 || he.status == 403 || he.status == 404 || he.status == 422) {
			i.PendingStatus = ""
			i.PendingFromStatus = ""
			i.PendingLocalStatus = ""
			i.PendingSubmissionKnown = false
			i.PendingSubmitted = false
		}
		if pe := s.persist(); pe != nil {
			i.SyncError = "Jira transition failed; local state could not be persisted"
		}
		return cloneState(s.state), err
	}
	// Read back directly: the issue may no longer be in one of the selected boards.
	if err := s.request(ctx, "GET", "/rest/api/3/issue/"+url.PathEscape(id)+"?fields=status", nil, &remote); err != nil {
		i.SyncState = "pending"
		i.SyncError = "transition submitted; Jira read-back pending"
		if pe := s.persist(); pe != nil {
			return cloneState(s.state), pe
		}
		return cloneState(s.state), err
	}
	if remote.Fields.Status.ID != target {
		i.SyncState = "pending"
		i.SyncError = "transition submitted but read-back has not reached target; verify Jira before retrying"
		if pe := s.persist(); pe != nil {
			return cloneState(s.state), pe
		}
		return cloneState(s.state), errors.New(i.SyncError)
	}
	i.JiraStatusID = remote.Fields.Status.ID
	i.JiraStatus = remote.Fields.Status.Name
	i.LocalStatus = local
	i.PendingStatus = ""
	i.PendingFromStatus = ""
	i.PendingLocalStatus = ""
	i.SyncState = "synced"
	i.SyncError = ""
	if err := s.persist(); err != nil {
		i.SyncState = "error"
		i.SyncError = "Jira status updated but local state could not be persisted"
		return cloneState(s.state), err
	}
	return cloneState(s.state), nil
}
