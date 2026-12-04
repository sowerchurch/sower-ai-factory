package cli

import (
	"bytes"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func TestCLIConnectorRoundTrip(t *testing.T) {
	var status atomic.Value
	status.Store("1")
	var creates, transitions atomic.Int32
	var multicaReads atomic.Int32
	jira := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") == "" {
			t.Error("Jira request missing authorization")
		}
		switch {
		case r.URL.Path == "/rest/software/1.0/board/1/issue":
			_, _ = fmt.Fprint(w, `{"isLast":true,"issues":[{"id":"12","key":"ABC-12","fields":{"summary":"Fix it","issuetype":{"name":"Task","subtask":false},"status":{"id":"`+status.Load().(string)+`","name":"To Do"},"labels":["sower-ready"],"assignee":{"accountId":"acct"}}}]}`)
		case r.URL.Path == "/rest/api/3/issue/12" && r.URL.Query().Get("fields") == "description":
			_, _ = fmt.Fprint(w, `{"fields":{"description":"details"}}`)
		case r.URL.Path == "/rest/api/3/issue/12" && r.URL.Query().Get("fields") == "status":
			id := status.Load().(string)
			_, _ = fmt.Fprintf(w, `{"fields":{"status":{"id":"%s","name":"To Do"}}}`, id)
		case r.URL.Path == "/rest/api/3/issue/12/transitions" && r.Method == http.MethodGet:
			_, _ = fmt.Fprint(w, `{"transitions":[{"id":"done-transition","to":{"id":"2"},"fields":{}}]}`)
		case r.URL.Path == "/rest/api/3/issue/12/transitions" && r.Method == http.MethodPost:
			transitions.Add(1)
			status.Store("2")
			w.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(w, r)
		}
	}))
	defer jira.Close()
	multica := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer multica-test-secret" || r.Header.Get("X-Workspace-ID") != "ws" {
			t.Error("Multica auth/workspace headers missing")
		}
		switch {
		case r.URL.Path == "/api/issues" && r.Method == http.MethodPost:
			creates.Add(1)
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body["status"] != "todo" || body["project_id"] != "project" || body["assignee_id"] != "agent" {
				t.Errorf("unexpected Multica payload: %#v", body)
			}
			_, _ = fmt.Fprint(w, `{"id":"mc-1","status":"todo"}`)
		case r.URL.Path == "/api/issues/mc-1":
			s := "todo"
			if multicaReads.Add(1) >= 3 {
				s = "done"
			}
			_, _ = fmt.Fprintf(w, `{"id":"mc-1","title":"Fix it","project_id":"project","assignee_id":"agent","status":"%s"}`, s)
		default:
			http.NotFound(w, r)
		}
	}))
	defer multica.Close()

	pool := x509.NewCertPool()
	pool.AddCert(jira.Certificate())
	pool.AddCert(multica.Certificate())
	httpClientForCLI = func() *http.Client {
		return &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool}}}
	}
	defer func() { httpClientForCLI = nil }()
	t.Setenv("SOWER_JIRA_TOKEN", "jira-test-secret")
	t.Setenv("SOWER_MULTICA_TOKEN", "multica-test-secret")
	dir := t.TempDir()
	configPath := filepath.Join(dir, "connector.json")
	config := fmt.Sprintf(`{"jira":{"enabled":true,"site_url":%q,"email":"user@example.test","board_ids":[1],"mappings":[{"local_status":"Done","jira_status_id":"2"}],"poll_seconds":60},"multica":{"enabled":true,"api_url":%q,"workspace":"ws","project":"project","agent":"agent","trigger_status":"done","target_status":"Done","auto_import_enabled":true,"auto_import_mode":"label","auto_import_label":"sower-ready","poll_seconds":60}}`, jira.URL, multica.URL)
	if err := os.WriteFile(configPath, []byte(config), 0600); err != nil {
		t.Fatal(err)
	}
	stateDir := filepath.Join(dir, "state")
	args := []string{"sync", "--config", configPath, "--state-dir", stateDir}
	var out, errOut bytes.Buffer
	if err := Execute(args, &out, &errOut); err != nil {
		t.Fatalf("first sync: %v (%s)", err, errOut.String())
	}
	if creates.Load() != 1 {
		t.Fatalf("Multica create count after first sync = %d", creates.Load())
	}
	// The next sync sees Multica completion and performs the configured Jira transition.
	out.Reset()
	if err := Execute([]string{"sync", "--config", configPath, "--state-dir", stateDir}, &out, &errOut); err != nil {
		t.Fatalf("completion sync: %v (%s)", err, errOut.String())
	}
	// Restarting with the stored config and credentials must not replay the create or transition.
	out.Reset()
	if err := Execute([]string{"sync", "--state-dir", stateDir}, &out, &errOut); err != nil {
		t.Fatalf("restart sync: %v (%s)", err, errOut.String())
	}
	if creates.Load() != 1 || transitions.Load() != 1 {
		t.Fatalf("replayed side effects: creates=%d transitions=%d", creates.Load(), transitions.Load())
	}
	if strings.Contains(out.String()+errOut.String(), "jira-test-secret") || strings.Contains(out.String()+errOut.String(), "multica-test-secret") {
		t.Fatal("CLI output leaked a token")
	}
	var snapshot struct {
		Multica struct {
			Mappings []struct {
				JiraTransitionComplete bool `json:"jira_transition_complete"`
			} `json:"mappings"`
		} `json:"multica"`
	}
	if err := json.Unmarshal(out.Bytes(), &snapshot); err != nil {
		t.Fatal(err)
	}
	if len(snapshot.Multica.Mappings) != 1 || !snapshot.Multica.Mappings[0].JiraTransitionComplete {
		t.Fatalf("completion not persisted: %#v", snapshot.Multica.Mappings)
	}
}

func TestCLISkipsMulticaCreateAfterJiraSyncFailure(t *testing.T) {
	var creates atomic.Int32
	jira := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "unavailable", http.StatusServiceUnavailable)
	}))
	defer jira.Close()
	multica := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			creates.Add(1)
		}
		http.NotFound(w, r)
	}))
	defer multica.Close()
	pool := x509.NewCertPool()
	pool.AddCert(jira.Certificate())
	pool.AddCert(multica.Certificate())
	httpClientForCLI = func() *http.Client {
		return &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool}}}
	}
	defer func() { httpClientForCLI = nil }()
	t.Setenv("SOWER_JIRA_TOKEN", "jira")
	t.Setenv("SOWER_MULTICA_TOKEN", "multica")
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	body := fmt.Sprintf(`{"jira":{"enabled":true,"site_url":%q,"email":"user@example.test","board_ids":[1],"mappings":[{"local_status":"Done","jira_status_id":"2"}]},"multica":{"enabled":true,"api_url":%q,"workspace":"ws","project":"project","agent":"agent","trigger_status":"done","target_status":"Done"}}`, jira.URL, multica.URL)
	if err := os.WriteFile(path, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	err := Execute([]string{"sync", "--config", path, "--state-dir", filepath.Join(dir, "state")}, &bytes.Buffer{}, &bytes.Buffer{})
	if err == nil || creates.Load() != 0 {
		t.Fatalf("Jira failure did not stop Multica dispatch: err=%v creates=%d", err, creates.Load())
	}
}

func TestCheckContactsJiraReadOnlyAndReportsAuthenticationFailure(t *testing.T) {
	jira := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/rest/api/3/myself" {
			t.Errorf("check made non-read-only Jira request: %s %s", r.Method, r.URL.Path)
		}
		http.Error(w, "no", http.StatusUnauthorized)
	}))
	defer jira.Close()
	multica := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprint(w, `{"issues":[]}`)
	}))
	defer multica.Close()
	pool := x509.NewCertPool()
	pool.AddCert(jira.Certificate())
	pool.AddCert(multica.Certificate())
	httpClientForCLI = func() *http.Client {
		return &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool}}}
	}
	defer func() { httpClientForCLI = nil }()
	t.Setenv("SOWER_JIRA_TOKEN", "jira-secret")
	t.Setenv("SOWER_MULTICA_TOKEN", "multica-secret")
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	body := fmt.Sprintf(`{"jira":{"enabled":true,"site_url":%q,"email":"user@example.test","board_ids":[1],"mappings":[]},"multica":{"enabled":true,"api_url":%q,"workspace":"ws","project":"project","agent":"agent"}}`, jira.URL, multica.URL)
	if err := os.WriteFile(path, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	err := Execute([]string{"check", "--config", path, "--state-dir", filepath.Join(dir, "state")}, &bytes.Buffer{}, &bytes.Buffer{})
	if err == nil || !strings.Contains(err.Error(), "Jira connectivity check failed") || strings.Contains(err.Error(), "jira-secret") {
		t.Fatalf("unexpected check result: %v", err)
	}
}
