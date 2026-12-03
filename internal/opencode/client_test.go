package opencode

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestHealthAndPolicy(t *testing.T) {
	var created []map[string]any
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer token" {
			t.Error("missing token")
		}
		switch r.URL.Path {
		case "/api/info":
			fmt.Fprint(w, `{"version":"2.4.1","pid":1,"urls":[],"paths":{"tmp":"/tmp"}}`)
		case "/api/plugin":
			fmt.Fprint(w, `{"data":[{"id":"oh-my-opencode-slim","state":{"status":"active"}}]}`)
		case "/api/agent":
			fmt.Fprint(w, `{"data":[{"id":"orchestrator","mode":"primary","model":{"providerID":"p","id":"m","variant":"v"}},{"id":"explorer","mode":"subagent"}]}`)
		case "/api/session":
			var v map[string]any
			if err := json.NewDecoder(r.Body).Decode(&v); err != nil {
				t.Fatal(err)
			}
			created = append(created, v)
			json.NewEncoder(w).Encode(map[string]any{"data": v})
		default:
			http.NotFound(w, r)
		}
	}))
	defer s.Close()
	c := New(Config{URL: s.URL, Token: "token"})
	if _, err := c.Health(context.Background()); err != nil {
		t.Fatal(err)
	}
	for _, role := range []string{"scout", "planner", "builder", "reviewer", "documenter"} {
		if _, err := c.Create(context.Background(), SessionOptions{ID: "ses_test_" + role, Role: role, Directory: t.TempDir(), HandoffDir: t.TempDir(), Model: "provider/model#fast"}); err != nil {
			t.Fatal(err)
		}
	}
	for _, v := range created {
		role := v["metadata"].(map[string]any)["role"].(string)
		if v["agent"] != "orchestrator" {
			t.Fatal(v)
		}
		model := v["model"].(map[string]any)
		if model["providerID"] != "provider" || model["id"] != "model" || model["variant"] != "fast" {
			t.Fatal(model)
		}
		rules := v["permissions"].([]any)
		first := rules[0].(map[string]any)
		if first["action"] != "*" || first["effect"] != "deny" {
			t.Fatal(first)
		}
		shell := false
		subagent := false
		question := false
		for _, r := range rules {
			rule := r.(map[string]any)
			if rule["action"] == "shell" && rule["resource"] == "*" && rule["effect"] == "allow" {
				shell = true
			}
			if rule["action"] == "subagent" && rule["effect"] == "deny" {
				subagent = true
			}
			if rule["action"] == "question" && rule["effect"] == "allow" {
				question = true
			}
		}
		if shell != (role == "builder") || !subagent || !question {
			t.Fatalf("role %s shell=%v subagent=%v question=%v", role, shell, subagent, question)
		}
	}
	if _, err := New(Config{URL: "http://example.com"}).Health(context.Background()); err == nil {
		t.Fatal("accepted remote HTTP")
	}
}

func TestSendPagesAndCorrelation(t *testing.T) {
	var mu sync.Mutex
	prompts := 0
	var ids []string
	polls := 0
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case strings.HasSuffix(r.URL.Path, "/prompt"):
			var body map[string]any
			json.NewDecoder(r.Body).Decode(&body)
			ids = append(ids, body["id"].(string))
			prompts++
			if prompts == 1 {
				h := w.(http.Hijacker)
				conn, _, _ := h.Hijack()
				conn.Close()
				return
			}
			fmt.Fprint(w, `{"data":{"id":"msg_own","type":"user"}}`)
		case strings.HasSuffix(r.URL.Path, "/permission"):
			fmt.Fprint(w, `{"data":[]}`)
		case strings.HasSuffix(r.URL.Path, "/form"):
			fmt.Fprint(w, `{"data":[]}`)
		case strings.HasSuffix(r.URL.Path, "/inbox"):
			fmt.Fprint(w, `{"data":[]}`)
		case strings.HasSuffix(r.URL.Path, "/message"):
			if r.URL.Query().Get("cursor") != "" {
				fmt.Fprint(w, `{"data":[{"id":"msg_step","type":"assistant","content":[{"type":"text","text":"intermediate"}],"cost":0.2,"tokens":{"input":3,"output":2,"reasoning":0,"cache":{"read":0,"write":0}}},{"id":"msg_own","type":"user","text":"work","metadata":{"factory":"sower-factory"}},{"id":"msg_old","type":"assistant","content":[{"type":"text","text":"old"}]}],"cursor":{}}`)
				return
			}
			polls++
			fmt.Fprint(w, `{"data":[{"id":"msg_idle","type":"idle","outcome":"succeeded"},{"id":"msg_final","type":"assistant","content":[{"type":"text","text":"final"},{"type":"tool","id":"tool_1","name":"read","state":{"status":"completed","input":{"file":"x"},"content":[{"type":"text","text":"ok"}]},"time":{"created":1,"ran":2,"completed":7}}],"cost":0.1,"tokens":{"input":10,"output":4,"reasoning":1,"cache":{"read":2,"write":3}}}],"cursor":{"next":"next page"}}`)
		case strings.HasSuffix(r.URL.Path, "/wait"):
			w.WriteHeader(204)
		case r.URL.Path == "/api/session":
			fmt.Fprint(w, `{"data":[],"cursor":{}}`)
		case r.URL.Path == "/api/session/ses_1":
			fmt.Fprint(w, `{"data":{"id":"ses_1","outcome":"succeeded","time":{"busy":1,"idle":2}}}`)
		default:
			http.Error(w, r.URL.String(), 404)
		}
	}))
	defer s.Close()
	c := New(Config{URL: s.URL, PollInterval: time.Millisecond})
	c.retryDelay = func(int) time.Duration { return time.Millisecond }
	var events []Event
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	reply, err := c.Send(ctx, Request{SessionID: "ses_1", MessageID: "msg_own", Text: "work"}, func(e Event) error {
		if e.Type != "checkpoint" {
			events = append(events, e)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if reply.Text != "final" || reply.Tokens != 25 || reply.Cost < 0.299 || len(events) != 1 || events[0].Name != "read" {
		t.Fatalf("reply=%+v events=%+v", reply, events)
	}
	if strings.Contains(string(reply.Raw), "msg_old") {
		t.Fatal(string(reply.Raw))
	}
	if len(ids) != 1 || ids[0] != "msg_own" {
		t.Fatal(ids)
	}
}

func TestInterruptOwnedInbox(t *testing.T) {
	pending := true
	var deleted bool
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/interrupt"):
			if r.URL.Query().Get("resume") != "false" {
				t.Error("resume")
			}
			fmt.Fprint(w, `{"interrupted":true}`)
		case strings.HasSuffix(r.URL.Path, "/form"):
			fmt.Fprint(w, `{"data":[]}`)
		case strings.HasSuffix(r.URL.Path, "/inbox") && r.Method == "GET":
			if pending {
				fmt.Fprint(w, `{"data":[{"id":"msg_owned","type":"user","payload":{"metadata":{"factory":"sower-factory"}}}]}`)
			} else {
				fmt.Fprint(w, `{"data":[]}`)
			}
		case strings.HasSuffix(r.URL.Path, "/inbox/msg_owned") && r.Method == "DELETE":
			deleted = true
			pending = false
			w.WriteHeader(204)
		case r.URL.Path == "/api/session/ses_1":
			fmt.Fprint(w, `{"data":{"id":"ses_1","time":{"busy":1,"idle":2}}}`)
		case strings.HasSuffix(r.URL.Path, "/wait"):
			w.WriteHeader(204)
		case r.URL.Path == "/api/session":
			fmt.Fprint(w, `{"data":[],"cursor":{}}`)
		case strings.HasSuffix(r.URL.Path, "/permission"):
			fmt.Fprint(w, `{"data":[]}`)
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL)
			http.NotFound(w, r)
		}
	}))
	defer s.Close()
	if err := New(Config{URL: s.URL}).Interrupt(context.Background(), "ses_1"); err != nil || !deleted {
		t.Fatalf("%v deleted=%v", err, deleted)
	}
}

func TestFailureAndBounds(t *testing.T) {
	for _, outcome := range []string{"failed", "interrupted"} {
		t.Run(outcome, func(t *testing.T) {
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case strings.HasSuffix(r.URL.Path, "/prompt"):
					fmt.Fprint(w, `{"data":{"id":"msg_1"}}`)
				case strings.HasSuffix(r.URL.Path, "/permission"):
					fmt.Fprint(w, `{"data":[]}`)
				case strings.HasSuffix(r.URL.Path, "/form"):
					fmt.Fprint(w, `{"data":[]}`)
				case strings.HasSuffix(r.URL.Path, "/inbox"):
					fmt.Fprint(w, `{"data":[]}`)
				case strings.HasSuffix(r.URL.Path, "/message"):
					fmt.Fprintf(w, `{"data":[{"id":"msg_idle","type":"idle","outcome":%q},{"id":"msg_1","type":"user"}],"cursor":{}}`, outcome)
				case r.URL.Path == "/api/session":
					fmt.Fprint(w, `{"data":[],"cursor":{}}`)
				default:
					http.NotFound(w, r)
				}
			}))
			defer s.Close()
			_, err := New(Config{URL: s.URL}).Send(context.Background(), Request{SessionID: "ses_1", MessageID: "msg_1"}, nil)
			if err == nil || !strings.Contains(err.Error(), outcome) {
				t.Fatal(err)
			}
		})
	}
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, strings.Repeat("x", maxBody+1)) }))
	defer s.Close()
	if _, err := New(Config{URL: s.URL}).Health(context.Background()); err == nil || !strings.Contains(err.Error(), "size limit") {
		t.Fatal(err)
	}
}
func TestBridge(t *testing.T) {
	dir := t.TempDir()
	binary := filepath.Join(dir, "fake-opencode")
	script := "#!/bin/sh\ncase \"$3\" in\n/api/info) printf '{\"version\":\"2.4.1\"}';;\n/api/plugin*) printf '{\"data\":[{\"id\":\"oh-my-opencode-slim\",\"state\":{\"status\":\"active\"}}]}';;\n/api/agent*) printf '{\"data\":[{\"id\":\"orchestrator\",\"mode\":\"primary\"},{\"id\":\"explorer\",\"mode\":\"subagent\"}]}';;\n*) exit 1;;\nesac\n"
	if err := os.WriteFile(binary, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	c := New(Config{Binary: binary, Directory: dir})
	if _, err := c.Health(context.Background()); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := c.Health(ctx); err == nil {
		t.Fatal("cancelled bridge succeeded")
	}
}

func TestRoleRules(t *testing.T) {
	// OpenCode matches whole values with '*' including directory separators.
	effect := func(rules []rule, action, resource string) string {
		result := "ask"
		for _, r := range rules {
			match := func(pattern, value string) bool {
				parts := strings.Split(pattern, "*")
				if len(parts) == 1 {
					return pattern == value
				}
				if !strings.HasPrefix(value, parts[0]) {
					return false
				}
				value = strings.TrimPrefix(value, parts[0])
				for i := 1; i < len(parts)-1; i++ {
					n := strings.Index(value, parts[i])
					if n < 0 {
						return false
					}
					value = value[n+len(parts[i]):]
				}
				return strings.HasSuffix(value, parts[len(parts)-1])
			}
			if match(r.Action, action) && match(r.Resource, resource) {
				result = r.Effect
			}
		}
		return result
	}
	for _, tc := range []struct{ role, action, path, want string }{
		{"planner", "edit", "specs/task.md", "allow"}, {"planner", "edit", "src/main.go", "deny"}, {"scout", "edit", "src/main.go", "deny"}, {"reviewer", "shell", "echo hello", "deny"}, {"documenter", "shell", "echo hello", "deny"}, {"planner", "shell", "echo hello", "deny"}, {"scout", "shell", "echo hello", "deny"},
		{"builder", "edit", "src/main.go", "allow"}, {"builder", "edit", "config/app.json", "allow"}, {"builder", "edit", ".git/config", "deny"}, {"builder", "edit", ".opencode/config.json", "deny"}, {"builder", "edit", "grader/check.go", "deny"}, {"builder", "edit", ".grader/config.json", "deny"}, {"builder", "edit", "internal/factory/engine.go", "deny"}, {"builder", "edit", ".sower-factory.json", "deny"}, {"builder", "edit", "AGENTS.md", "deny"}, {"builder", "shell", "git commit -m x", "deny"}, {"builder", "shell", "go test ./...", "allow"},
		{"documenter", "edit", "docs/guide.md", "allow"}, {"documenter", "edit", "main.go", "deny"}, {"documenter", "edit", ".opencode/instructions.md", "deny"}, {"documenter", "edit", "grader/README.md", "deny"}, {"documenter", "edit", ".grader/README.md", "deny"}, {"builder", "read", "nested/.env.production", "deny"}, {"builder", "subagent", "explore", "deny"}, {"builder", "question", "*", "allow"}, {"builder", "some_plugin", "*", "deny"}, {"scout", "edit", "/handoff/result.md", "allow"}, {"scout", "external_directory", "/handoff/*", "allow"}, {"scout", "external_directory", "/other/*", "deny"},
		{"builder", "subagent", "explorer", "allow"}, {"builder", "subagent", "fixer", "allow"}, {"builder", "subagent", "oracle", "allow"}, {"builder", "subagent", "designer", "allow"}, {"builder", "subagent", "observer", "allow"}, {"planner", "subagent", "explorer", "deny"}, {"builder", "task_status", "*", "allow"}, {"builder", "task_reply", "*", "allow"}, {"builder", "task_cancel", "*", "allow"}, {"reviewer", "task_status", "*", "deny"},
		{"planner", "question", "*", "allow"}, {"scout", "question", "*", "allow"}, {"reviewer", "question", "*", "allow"}, {"documenter", "question", "*", "allow"}, {"resolver", "question", "*", "deny"}, {"resolver", "skill", "ponytail", "allow"}, {"resolver", "skill", "other", "deny"}, {"resolver", "read", "src/main.go", "allow"}, {"resolver", "glob", "*", "allow"}, {"resolver", "grep", "*", "allow"}, {"resolver", "webfetch", "*", "deny"}, {"resolver", "websearch", "*", "deny"}, {"resolver", "edit", "/handoff/result.md", "deny"}, {"resolver", "external_directory", "/handoff/*", "deny"}, {"resolver", "shell", "*", "deny"}, {"resolver", "subagent", "explorer", "deny"},
	} {
		if got := effect(permissions(tc.role, "/repo", "/handoff"), tc.action, tc.path); got != tc.want {
			t.Errorf("%s %s %s: %s want %s", tc.role, tc.action, tc.path, got, tc.want)
		}
	}
}

func TestCallbackFailureInterrupts(t *testing.T) {
	interrupted := false
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/prompt"):
			fmt.Fprint(w, `{"data":{"id":"msg_1"}}`)
		case strings.HasSuffix(r.URL.Path, "/permission"):
			fmt.Fprint(w, `{"data":[]}`)
		case strings.HasSuffix(r.URL.Path, "/form"):
			fmt.Fprint(w, `{"data":[]}`)
		case strings.HasSuffix(r.URL.Path, "/message"):
			fmt.Fprint(w, `{"data":[{"id":"msg_a","type":"assistant","content":[{"type":"tool","id":"tool_1","name":"read","state":{"status":"running","input":{}},"time":{"created":1}}]},{"id":"msg_1","type":"user"}],"cursor":{}}`)
		case strings.HasSuffix(r.URL.Path, "/interrupt"):
			interrupted = true
			fmt.Fprint(w, `{"interrupted":true}`)
		case r.URL.Path == "/api/session/ses_1":
			fmt.Fprint(w, `{"data":{"id":"ses_1","time":{"busy":1,"idle":2}}}`)
		case strings.HasSuffix(r.URL.Path, "/inbox"):
			fmt.Fprint(w, `{"data":[]}`)
		case strings.HasSuffix(r.URL.Path, "/wait"):
			w.WriteHeader(204)
		case r.URL.Path == "/api/session":
			fmt.Fprint(w, `{"data":[],"cursor":{}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer s.Close()
	_, err := New(Config{URL: s.URL}).Send(context.Background(), Request{SessionID: "ses_1", MessageID: "msg_1"}, func(e Event) error {
		if e.Type == "checkpoint" {
			return nil
		}
		return fmt.Errorf("callback failed")
	})
	if err == nil || err.Error() != "callback failed" || !interrupted {
		t.Fatalf("err=%v interrupted=%v", err, interrupted)
	}
}

func TestBridgeArgumentsAndCancellation(t *testing.T) {
	dir := t.TempDir()
	binary := filepath.Join(dir, "fake-opencode")
	script := "#!/bin/sh\ncase \"$3\" in\n/api/info) printf '{\"version\":\"2.4.1\"}';;\n/api/plugin*) printf '{\"data\":[{\"id\":\"oh-my-opencode-slim\",\"state\":{\"status\":\"active\"}}]}';;\n/api/agent*) printf '{\"data\":[{\"id\":\"orchestrator\",\"mode\":\"primary\",\"model\":{\"providerID\":\"p\",\"id\":\"m\"}},{\"id\":\"explorer\",\"mode\":\"subagent\"}]}';;\n/api/session) [ \"$1 $2\" = 'api POST' ] && [ \"$4\" = '--data' ] && printf '{\"data\":%s}' \"$5\";;\n*) exec /bin/sleep 30;;\nesac\n"
	if err := os.WriteFile(binary, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	c := New(Config{Binary: binary, Directory: dir})
	if _, err := c.Create(context.Background(), SessionOptions{ID: "ses_bridge", Role: "scout", Directory: dir}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(binary, []byte("#!/bin/sh\nexec /bin/sleep 30\n"), 0700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if _, err := c.Health(ctx); err == nil || !strings.Contains(err.Error(), "deadline") {
		t.Fatal(err)
	}
}

func TestBridgeHTTPErrorAndMissingSession(t *testing.T) {
	dir := t.TempDir()
	binary := filepath.Join(dir, "fake-opencode")
	script := `#!/bin/sh
case "$3" in
  *ses_missing*) printf '%s\n' '{"_tag":"SessionNotFoundError","sessionID":"ses_missing","message":"Session not found: ses_missing"}'; printf 'HTTP 404 Not Found\n' >&2 ;;
  *ses_forbidden*) printf '%s\n' '{"message":"not authorized"}'; printf 'HTTP 403 Forbidden\n' >&2 ;;
  *ses_spoof*) printf '%s\n' '{"message":"bridge failed"}'; printf 'failed: HTTP 404 Not Found\n' >&2 ;;
  *ses_malformed*) printf 'HTTP 4040 Not Found\n' >&2 ;;
  *ses_big*) printf '%s\n' '{"message":"structured error"}'; /usr/bin/head -c 8388609 /dev/zero >&2 ;;
  *) printf '%s\n' '{"message":"bridge failed"}'; printf 'failed to connect\n' >&2 ;;
esac
exit 1
`
	if err := os.WriteFile(binary, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	c := New(Config{Binary: binary, Directory: dir})
	if err := c.Interrupt(context.Background(), "ses_missing"); err != nil {
		t.Fatal(err)
	}
	_, err := c.api(context.Background(), "POST", "/api/session/ses_missing/interrupt?resume=false", nil)
	var status *statusError
	if !errors.As(err, &status) || status.code != 404 || !strings.Contains(status.body, "SessionNotFoundError") || !strings.Contains(status.body, "HTTP 404 Not Found") {
		t.Fatalf("missing session error: %v", err)
	}
	_, err = c.api(context.Background(), "POST", "/api/session/ses_forbidden/interrupt?resume=false", nil)
	if !errors.As(err, &status) || status.code != 403 || !strings.Contains(status.body, "not authorized") {
		t.Fatalf("forbidden error: %v", err)
	}
	for _, id := range []string{"ses_spoof", "ses_malformed", "ses_nonhttp"} {
		err = c.Interrupt(context.Background(), id)
		if err == nil || errors.As(err, &status) {
			t.Fatalf("%s: expected generic error, got %v", id, err)
		}
		if id == "ses_nonhttp" && (!strings.Contains(err.Error(), "bridge failed") || !strings.Contains(err.Error(), "failed to connect")) {
			t.Fatalf("lost bridge diagnostics: %v", err)
		}
	}
	_, err = c.api(context.Background(), "POST", "/api/session/ses_big/interrupt?resume=false", nil)
	if err == nil || !strings.Contains(err.Error(), "size limit") || !strings.Contains(err.Error(), "structured error") {
		t.Fatalf("lost structured error with oversized stderr: %v", err)
	}
}

func TestBridgeCancellationWithInheritedPipes(t *testing.T) {
	dir := t.TempDir()
	binary := filepath.Join(dir, "fake-opencode")
	script := "#!/bin/sh\n/bin/sleep 8 &\necho $! > child.pid\nexec /bin/sleep 30\n"
	if err := os.WriteFile(binary, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := New(Config{Binary: binary, Directory: dir}).Health(ctx)
	elapsed := time.Since(start)
	pidFile, readErr := os.ReadFile(filepath.Join(dir, "child.pid"))
	if readErr != nil {
		t.Fatal(readErr)
	}
	pid, parseErr := strconv.Atoi(strings.TrimSpace(string(pidFile)))
	if parseErr != nil || pid <= 0 {
		t.Fatalf("invalid child pid %q", pidFile)
	}
	if elapsed < 6*time.Second {
		child, findErr := os.FindProcess(pid)
		if findErr == nil {
			_ = child.Kill()
		}
	}
	if !errors.Is(err, context.DeadlineExceeded) || elapsed > 4*time.Second {
		t.Fatalf("cancellation took %v: %v", elapsed, err)
	}
}

func TestUnownedInboxAndApprovalFailClosed(t *testing.T) {
	deleted := false
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/interrupt"):
			fmt.Fprint(w, `{"interrupted":true}`)
		case strings.Contains(r.URL.Path, "/inbox/"):
			deleted = true
			w.WriteHeader(204)
		case strings.HasSuffix(r.URL.Path, "/inbox"):
			fmt.Fprint(w, `{"data":[{"id":"msg_other","type":"user","payload":{"metadata":{}}}]}`)
		case strings.HasSuffix(r.URL.Path, "/prompt"):
			fmt.Fprint(w, `{"data":{"id":"msg_1"}}`)
		case strings.HasSuffix(r.URL.Path, "/permission"):
			fmt.Fprint(w, `{"data":[{"id":"per_1","action":"shell"}]}`)
		case strings.HasSuffix(r.URL.Path, "/form"):
			fmt.Fprint(w, `{"data":[]}`)
		case r.URL.Path == "/api/session":
			fmt.Fprint(w, `{"data":[],"cursor":{}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer s.Close()
	c := New(Config{URL: s.URL})
	if err := c.Interrupt(context.Background(), "ses_1"); err == nil || deleted {
		t.Fatalf("err=%v deleted=%v", err, deleted)
	}
	if _, err := c.Send(context.Background(), Request{SessionID: "ses_1", MessageID: "msg_1"}, nil); err == nil || !strings.Contains(err.Error(), "permission") {
		t.Fatal(err)
	}
}
