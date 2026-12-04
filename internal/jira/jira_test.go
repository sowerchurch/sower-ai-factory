package jira

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"testing"

	"github.com/sowerchurch/sower-ai-factory/internal/store"
)

func TestHTTPSMappingAndTokenPersistence(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	s := newService(st, "", http.DefaultClient)
	if _, err = s.Save(Config{SiteURL: "http://bad"}); err == nil {
		t.Fatal("accepted HTTP")
	}
	if _, err = s.SetToken("stored"); err != nil {
		t.Fatal(err)
	}
	v, ok, err := st.LoadCredential("jira_api_token")
	if err != nil || !ok || v != "stored" {
		t.Fatalf("credential %q %v %v", v, ok, err)
	}
}
func TestSyncRejectsPartialAndRetainsStaleWithoutBoardMembership(t *testing.T) {
	good := true
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if good {
			json.NewEncoder(w).Encode(map[string]any{"isLast": true, "issues": []any{map[string]any{"id": "1", "key": "ABC-1", "fields": map[string]any{"summary": "x", "issuetype": map[string]string{"name": "Task"}, "status": map[string]string{"id": "1"}}}}})
			return
		}
		json.NewEncoder(w).Encode(map[string]any{"isLast": true, "issues": []any{map[string]any{"id": "", "key": "ABC-2"}}})
	}))
	defer ts.Close()
	st, err := store.Open(filepath.Join(t.TempDir(), "state"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	s := newService(st, "token", ts.Client())
	_, err = s.Save(Config{Enabled: true, SiteURL: ts.URL, Email: "u", BoardIDs: []int64{1}, PollSeconds: 30})
	if err != nil {
		t.Fatal(err)
	}
	s.Sync(context.Background())
	if len(s.Snapshot().Issues) != 1 {
		t.Fatal("initial sync")
	}
	good = false
	s.Sync(context.Background())
	if s.Snapshot().Error == "" {
		t.Fatal("accepted malformed page")
	}
	good = true
	ts.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{"isLast": true, "issues": []any{}})
	})
	s.Sync(context.Background())
	issue := s.Snapshot().Issues[0]
	if len(issue.BoardIDs) != 0 {
		t.Fatalf("stale issue remains eligible: %+v", issue)
	}
}

func TestHTTPSAndUniqueMappings(t *testing.T) {
	s := newService(nil, "token", http.DefaultClient)
	if _, err := s.Save(Config{SiteURL: "http://example.com"}); err == nil {
		t.Fatal("accepted HTTP")
	}
	_, err := s.Save(Config{Mappings: []Mapping{{LocalStatus: "A", JiraStatusID: "1"}, {LocalStatus: "B", JiraStatusID: "1"}}})
	if err == nil {
		t.Fatal("accepted duplicate Jira mapping")
	}
}

func TestPendingMoveConflictSurvivesSyncAndRestart(t *testing.T) {
	var mu sync.Mutex
	status := "1"
	failRead := false
	posts := 0
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/rest/software/1.0/board/11/issue":
			json.NewEncoder(w).Encode(map[string]any{"isLast": true, "issues": []any{map[string]any{"id": "900", "key": "ABC-1", "fields": map[string]any{"summary": "x", "issuetype": map[string]string{"name": "Task"}, "status": map[string]string{"id": "1", "name": "Todo"}}}}})
		case "/rest/api/3/issue/900":
			mu.Lock()
			defer mu.Unlock()
			if failRead {
				http.Error(w, "offline", 503)
				return
			}
			json.NewEncoder(w).Encode(map[string]any{"fields": map[string]any{"status": map[string]string{"id": status, "name": status}}})
		case "/rest/api/3/issue/900/transitions":
			if r.Method == "POST" {
				mu.Lock()
				posts++
				mu.Unlock()
				w.WriteHeader(204)
				return
			}
			json.NewEncoder(w).Encode(map[string]any{"transitions": []any{map[string]any{"id": "move", "to": map[string]string{"id": "2"}, "fields": map[string]any{}}}})
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	s := newService(st, "token", server.Client())
	_, err = s.Save(Config{Enabled: true, SiteURL: server.URL, Email: "u", BoardIDs: []int64{11}, Mappings: []Mapping{{LocalStatus: "Todo", JiraStatusID: "1"}, {LocalStatus: "Doing", JiraStatusID: "2"}}, PollSeconds: 30})
	if err != nil {
		t.Fatal(err)
	}
	s.Sync(context.Background())
	mu.Lock()
	failRead = true
	mu.Unlock()
	if _, err = s.Move(context.Background(), "900", "Doing"); err == nil {
		t.Fatal("expected offline failure")
	}
	if got := s.Snapshot().Issues[0]; got.PendingStatus != "2" || got.PendingFromStatus != "1" {
		t.Fatalf("intent not persisted: %+v", got)
	}
	if _, err = s.Move(context.Background(), "900", "Todo"); err == nil {
		t.Fatal("a different move replaced pending intent")
	}
	mu.Lock()
	failRead = false
	status = "3"
	mu.Unlock()
	s.Sync(context.Background())
	restarted := newService(st, "token", server.Client())
	got := restarted.Snapshot().Issues[0]
	if got.PendingStatus != "2" || got.PendingFromStatus != "1" || got.LocalStatus != "Doing" {
		t.Fatalf("pending baseline lost on sync/restart: %+v", got)
	}
	if _, err = restarted.Move(context.Background(), "900", "Doing"); err == nil {
		t.Fatal("expected conflict")
	}
	mu.Lock()
	defer mu.Unlock()
	if posts != 0 {
		t.Fatalf("conflict caused Jira write: %d", posts)
	}
}

func TestRepeatedIssuePageTokenIsError(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/rest/software/1.0/board/11/issue" {
			http.NotFound(w, r)
			return
		}
		json.NewEncoder(w).Encode(map[string]any{"nextPageToken": "same", "isLast": false, "issues": []any{}})
	}))
	defer server.Close()
	s := newService(nil, "token", server.Client())
	_, err := s.Save(Config{Enabled: true, SiteURL: server.URL, Email: "u", BoardIDs: []int64{11}, PollSeconds: 30})
	if err != nil {
		t.Fatal(err)
	}
	got := s.Sync(context.Background())
	if got.Error != "Jira pagination repeated a page token" {
		t.Fatalf("pagination error was hidden: %+v", got)
	}
}

func TestSyncPaginationDeduplicatesBoardIssues(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		item := map[string]any{"id": "5", "key": "ABC-5", "fields": map[string]any{"summary": "five", "issuetype": map[string]string{"name": "Task"}, "status": map[string]string{"id": "1"}}}
		if r.URL.Query().Get("nextPageToken") == "" {
			json.NewEncoder(w).Encode(map[string]any{"isLast": false, "nextPageToken": "p2", "issues": []any{item}})
		} else {
			json.NewEncoder(w).Encode(map[string]any{"isLast": true, "issues": []any{item}})
		}
	}))
	defer server.Close()
	s := newService(nil, "token", server.Client())
	if _, err := s.Save(Config{Enabled: true, SiteURL: server.URL, Email: "u", BoardIDs: []int64{4}, PollSeconds: 30}); err != nil {
		t.Fatal(err)
	}
	state := s.Sync(context.Background())
	if state.Error != "" || len(state.Issues) != 1 || len(state.Issues[0].BoardIDs) != 1 {
		t.Fatalf("pagination/dedup: %+v", state)
	}
}

func TestAmbiguousSubmissionSurvivesRestartWithoutDuplicatePost(t *testing.T) {
	status, posts := "1", 0
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/rest/api/3/issue/7":
			json.NewEncoder(w).Encode(map[string]any{"fields": map[string]any{"status": map[string]string{"id": status, "name": status}}})
		case r.URL.Path == "/rest/software/1.0/board/1/issue":
			json.NewEncoder(w).Encode(map[string]any{"isLast": true, "issues": []any{map[string]any{"id": "7", "key": "A-7", "fields": map[string]any{"summary": "x", "issuetype": map[string]string{"name": "Task"}, "status": map[string]string{"id": status}}}}})
		case r.URL.Path == "/rest/api/3/issue/7/transitions" && r.Method == "GET":
			json.NewEncoder(w).Encode(map[string]any{"transitions": []any{map[string]any{"id": "go", "to": map[string]string{"id": "2"}, "fields": map[string]any{}}}})
		case r.URL.Path == "/rest/api/3/issue/7/transitions":
			posts++
			w.WriteHeader(204)
		default:
			http.NotFound(w, r)
		}
	}))
	defer ts.Close()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	s := newService(st, "token", ts.Client())
	_, err = s.Save(Config{Enabled: true, SiteURL: ts.URL, Email: "u", BoardIDs: []int64{1}, Mappings: []Mapping{{LocalStatus: "Doing", JiraStatusID: "2"}}, PollSeconds: 30})
	if err != nil {
		t.Fatal(err)
	}
	s.state.Issues = []Issue{{ID: "7", Key: "A-7", JiraStatusID: "1", BoardIDs: []int64{1}}}
	if _, err = s.Move(context.Background(), "7", "Doing"); err == nil {
		t.Fatal("expected stale read-back uncertainty")
	}
	restarted := newService(st, "token", ts.Client())
	if _, err = restarted.Move(context.Background(), "7", "Doing"); err == nil {
		t.Fatal("uncertain move retried")
	}
	if posts != 1 {
		t.Fatalf("duplicate post count %d", posts)
	}
	status = "3"
	restarted.Sync(context.Background())
	restarted = newService(st, "token", ts.Client())
	if issue := restarted.Snapshot().Issues[0]; issue.PendingStatus != "2" || !issue.PendingSubmitted {
		t.Fatalf("Sync lost uncertain intent: %+v", issue)
	}
	if _, err = restarted.Move(context.Background(), "7", "Doing"); err == nil {
		t.Fatal("third status cleared uncertain submission")
	}
	status = "2"
	if _, err = restarted.Move(context.Background(), "7", "Doing"); err != nil {
		t.Fatalf("target read-back should resolve: %v", err)
	}
	if posts != 1 {
		t.Fatalf("duplicate post count %d", posts)
	}
}

func TestBlockedTransitionDoesNotMaskValidCandidate(t *testing.T) {
	posts := 0
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/rest/api/3/issue/8":
			json.NewEncoder(w).Encode(map[string]any{"fields": map[string]any{"status": map[string]string{"id": "1", "name": "from"}}})
		case r.URL.Path == "/rest/api/3/issue/8/transitions" && r.Method == "GET":
			json.NewEncoder(w).Encode(map[string]any{"transitions": []any{
				map[string]any{"id": "blocked", "to": map[string]string{"id": "2"}, "fields": map[string]any{"resolution": map[string]any{"required": true, "hasDefaultValue": false}}},
				map[string]any{"id": "valid", "to": map[string]string{"id": "2"}, "fields": map[string]any{}},
			}})
		case r.URL.Path == "/rest/api/3/issue/8/transitions":
			var body map[string]map[string]string
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body["transition"]["id"] != "valid" {
				t.Errorf("selected %v", body)
			}
			posts++
			w.WriteHeader(204)
		default:
			http.NotFound(w, r)
		}
	}))
	defer ts.Close()
	s := newService(nil, "token", ts.Client())
	_, err := s.Save(Config{Enabled: true, SiteURL: ts.URL, Email: "u", BoardIDs: []int64{1}, Mappings: []Mapping{{LocalStatus: "Doing", JiraStatusID: "2"}}, PollSeconds: 30})
	if err != nil {
		t.Fatal(err)
	}
	s.state.Issues = []Issue{{ID: "8", JiraStatusID: "1"}}
	if _, err = s.Move(context.Background(), "8", "Doing"); err == nil {
		t.Fatal("read-back missing target should be uncertain")
	}
	if posts != 1 {
		t.Fatalf("POST count %d", posts)
	}
}
