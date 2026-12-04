package multica

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/sowerchurch/sower-ai-factory/internal/jira"
	"github.com/sowerchurch/sower-ai-factory/internal/store"
)

func testBridge(t *testing.T, jiraHandler, multicaHandler http.HandlerFunc) (*Service, func()) {
	t.Helper()
	jts := httptest.NewTLSServer(jiraHandler)
	mts := httptest.NewTLSServer(multicaHandler)
	st, err := store.Open(filepath.Join(t.TempDir(), "state"))
	if err != nil {
		t.Fatal(err)
	}
	_ = st.SaveCredential("jira_api_token", "jira-token")
	_ = st.SaveJira(jira.State{Config: jira.Config{Enabled: true, SiteURL: jts.URL, Email: "x", BoardIDs: []int64{1}}, Issues: []jira.Issue{{ID: "12", Key: "ABC-12", Summary: "Fix it", URL: jts.URL + "/browse/ABC-12", IssueType: "Task", BoardIDs: []int64{1}, LocalStatus: "Todo", JiraStatus: "To Do", JiraStatusID: "1", Labels: []string{"go"}, AssigneeAccountID: "acc"}}})
	js := jira.New(st)
	js.SetHTTPClient(jts.Client())
	_ = st.SaveCredential("multica_token", "mc-token")
	s := New(st, js)
	s.client = mts.Client()
	s.token = "mc-token"
	s.state.Config = Config{Enabled: true, APIURL: mts.URL, Workspace: "ws", Project: "proj", Agent: "agent", PollSeconds: 60, TriggerStatus: "doing", TargetStatus: "In Progress"}
	_ = s.save()
	return s, func() { jts.Close(); mts.Close(); _ = st.Close() }
}

func TestImportUsesDocumentedMulticaAPIAndVerifiesSource(t *testing.T) {
	var posted map[string]any
	mc := func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Workspace-ID") != "ws" || r.Header.Get("Authorization") != "Bearer mc-token" {
			t.Errorf("missing auth/workspace headers")
		}
		switch r.URL.Path {
		case "/api/issues":
			if r.Method != "POST" {
				t.Errorf("method %s", r.Method)
			}
			_ = json.NewDecoder(r.Body).Decode(&posted)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"id":"m-1","status":"backlog"}`))
		case "/api/issues/m-1":
			if posted["title"] != "Fix it" || posted["description"] == "" || posted["status"] != "todo" || posted["assignee_type"] != "agent" || posted["assignee_id"] != "agent" || posted["project_id"] != "proj" {
				t.Errorf("unexpected create fields: %#v", posted)
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"id":"m-1","title":"Fix it","status":"in_progress","project_id":"proj","assignee_id":"agent"}`))
		default:
			http.NotFound(w, r)
		}
	}
	jh := func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/rest/api/3/issue/12" || r.URL.Query().Get("fields") != "description" {
			t.Errorf("unexpected Jira path %s", r.URL.String())
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"fields":{"description":{"type":"doc","content":[]}}}`))
	}
	s, done := testBridge(t, jh, mc)
	defer done()
	state, err := s.Import(context.Background(), "12")
	if err != nil {
		t.Fatal(err)
	}
	if len(state.Imports) != 1 || state.Imports[0].State != "created" || state.Imports[0].MulticaID != "m-1" {
		t.Fatalf("unexpected mapping: %#v", state.Imports)
	}
}

func TestImportMappingSurvivesRestartAndIsNotReplayed(t *testing.T) {
	creates := 0
	mc := func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			creates++
			_, _ = w.Write([]byte(`{"id":"persisted-id"}`))
			return
		}
		_, _ = w.Write([]byte(`{"id":"persisted-id","title":"Fix it","status":"todo","project_id":"proj","assignee_id":"agent"}`))
	}
	jh := func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"fields":{"description":"details"}}`))
	}
	s, done := testBridge(t, jh, mc)
	defer done()
	if _, err := s.Import(context.Background(), "12"); err != nil {
		t.Fatal(err)
	}
	restarted := New(s.st, s.jira)
	restarted.SetHTTPClient(s.client)
	if _, err := restarted.Import(context.Background(), "12"); err == nil {
		t.Fatal("restart replayed an already-imported issue")
	}
	if creates != 1 {
		t.Fatalf("create replayed %d times", creates)
	}
}

func TestRestartMarksVerifyingCreationAsAttention(t *testing.T) {
	jh := func(w http.ResponseWriter, r *http.Request) {}
	mc := func(w http.ResponseWriter, r *http.Request) {}
	s, done := testBridge(t, jh, mc)
	defer done()
	s.state.Mappings = []Mapping{{JiraIssueID: "12", MulticaID: "id-known", State: "verifying"}}
	if err := s.save(); err != nil {
		t.Fatal(err)
	}
	restarted := New(s.st, s.jira)
	if got := restarted.Snapshot().Mappings[0].State; got != "needs_attention" {
		t.Fatalf("verifying mapping restarted as %q", got)
	}
}

func TestImportUncertainResultFailsClosedAndDuplicate(t *testing.T) {
	mc := func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/issues" {
			w.WriteHeader(http.StatusGatewayTimeout)
			return
		}
		http.NotFound(w, r)
	}
	jh := func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"fields":{"description":"details"}}`))
	}
	s, done := testBridge(t, jh, mc)
	defer done()
	if _, err := s.Import(context.Background(), "12"); err == nil {
		t.Fatal("expected uncertain failure")
	}
	if got := s.Snapshot().Imports[0].State; got != "needs_attention" {
		t.Fatalf("state %q", got)
	}
	if _, err := s.Import(context.Background(), "12"); err == nil {
		t.Fatal("uncertain import must not retry")
	}
}

func TestImportVerificationRequiresBacklogAndAssignmentProject(t *testing.T) {
	mc := func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/issues":
			_, _ = w.Write([]byte(`{"id":"m-1","status":"backlog"}`))
		case "/api/issues/m-1":
			// Backlog is a parking state and must not pass dispatch verification.
			_, _ = w.Write([]byte(`{"id":"m-1","title":"Fix it","status":"backlog","project_id":"proj","assignee_id":"agent"}`))
		}
	}
	jh := func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"fields":{"description":"details"}}`))
	}
	s, done := testBridge(t, jh, mc)
	defer done()
	state, err := s.Import(context.Background(), "12")
	if err == nil || state.Imports[0].State != "needs_attention" || state.Imports[0].MulticaID != "m-1" {
		t.Fatalf("missing verification data wasn't failed closed with ID retained: %#v, %v", state.Imports[0], err)
	}
}

func TestSaveConfigRequiresValidDestinationAndCompletionMapping(t *testing.T) {
	jh := func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"fields":{"description":"details"}}`))
	}
	mc := func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(`{}`)) }
	s, done := testBridge(t, jh, mc)
	defer done()
	jc := s.jira.Snapshot().Config
	jc.Mappings = []jira.Mapping{{LocalStatus: "In Progress", JiraStatusID: "2"}}
	_, _ = s.jira.Save(jc)
	c := s.Snapshot().Config
	c.Enabled = true
	c.Workspace = ""
	if _, err := s.SaveConfig(c); err == nil {
		t.Fatal("enabled config accepted empty workspace")
	}
	c.Workspace = "ws"
	c.TriggerStatus = "doing"
	c.TargetStatus = "Unknown Jira status"
	if _, err := s.SaveConfig(c); err == nil {
		t.Fatal("enabled config accepted unmapped completion target")
	}
}

func TestAutoImportRetriesDescriptionFailure(t *testing.T) {
	fetches, creates := 0, 0
	jh := func(w http.ResponseWriter, r *http.Request) {
		fetches++
		if fetches == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		_, _ = w.Write([]byte(`{"fields":{"description":"details"}}`))
	}
	mc := func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			creates++
			_, _ = w.Write([]byte(`{"id":"m-1"}`))
			return
		}
		_, _ = w.Write([]byte(`{"id":"m-1","title":"Fix it","project_id":"proj","assignee_id":"agent","status":"in_progress"}`))
	}
	s, done := testBridge(t, jh, mc)
	defer done()
	s.state.Config.AutoImportEnabled = true
	s.state.Config.AutoImportMode = "label"
	s.state.Config.AutoImportLabel = "go"
	_ = s.save()
	s.Sync(context.Background())
	if len(s.Snapshot().Imports) != 1 || s.Snapshot().Imports[0].State != "description_failed" {
		t.Fatalf("first attempt not marked retryable: %#v", s.Snapshot().Imports)
	}
	s.Sync(context.Background())
	if creates != 1 || s.Snapshot().Imports[0].State != "created" {
		t.Fatalf("retry did not complete import: creates=%d state=%#v", creates, s.Snapshot().Imports)
	}
}

func TestAutoImportUsesIndependentConfiguredFilter(t *testing.T) {
	calls := 0
	mc := func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "POST" {
			calls++
			w.Write([]byte(`{"id":"m"}`))
			return
		}
		w.Write([]byte(`{"id":"m","title":"Fix it","project_id":"proj","assignee_id":"agent","status":"in_progress"}`))
	}
	jh := func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(`{"fields":{"description":"details"}}`)) }
	s, done := testBridge(t, jh, mc)
	defer done()
	s.Sync(context.Background())
	if calls != 0 {
		t.Fatalf("auto imported without Multica filter enabled: %d", calls)
	}
	s.state.Config.AutoImportEnabled = true
	s.state.Config.AutoImportMode = "both"
	s.state.Config.AutoImportLabel = "go"
	s.state.Config.AutoImportAssigneeAccountID = "acc"
	_ = s.save()
	s.Sync(context.Background())
	if calls != 1 {
		t.Fatalf("wanted one auto import, got %d", calls)
	}
	s.Sync(context.Background())
	if calls != 1 {
		t.Fatalf("duplicate auto import: %d", calls)
	}
}

func TestMulticaStatusTransitionsJiraToConfiguredLocalStatus(t *testing.T) {
	jiraStatus := "1"
	jh := func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/rest/api/3/issue/12" && r.Method == http.MethodGet:
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"fields":{"status":{"id":"` + jiraStatus + `","name":"In Progress"}}}`))
		case r.URL.Path == "/rest/api/3/issue/12/transitions" && r.Method == http.MethodGet:
			_, _ = w.Write([]byte(`{"transitions":[{"id":"move","to":{"id":"2"},"fields":{}}]}`))
		case r.URL.Path == "/rest/api/3/issue/12/transitions" && r.Method == http.MethodPost:
			jiraStatus = "2"
			w.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(w, r)
		}
	}
	mc := func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(`{"id":"m-1","status":"doing"}`)) }
	s, done := testBridge(t, jh, mc)
	defer done()
	jc := s.jira.Snapshot().Config
	jc.Mappings = []jira.Mapping{{LocalStatus: "In Progress", JiraStatusID: "2"}}
	_, _ = s.jira.Save(jc)
	s.state.Mappings = []Mapping{{IssueKey: "ABC-12", JiraIssueID: "12", MulticaID: "m-1", State: "created"}}
	if err := s.save(); err != nil {
		t.Fatal(err)
	}
	state := s.Sync(context.Background())
	if state.Imports[0].Status != "doing" {
		t.Fatalf("status not polled: %#v", state.Imports[0])
	}
	if jiraStatus != "2" {
		t.Fatalf("Jira status did not transition: %s", jiraStatus)
	}
	if !state.Imports[0].JiraTransitionComplete {
		t.Fatal("Jira transition completion was not persisted")
	}
}
