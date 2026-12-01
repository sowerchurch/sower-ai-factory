package web

import (
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sowerchurch/sower-ai-factory/internal/factory"
	"github.com/sowerchurch/sower-ai-factory/internal/model"
	"github.com/sowerchurch/sower-ai-factory/internal/store"
)

type fakeEngine struct {
	err       error
	cancelled string
}

func (f *fakeEngine) Start(model.StartRequest) (model.Run, error) {
	return model.Run{ID: "run1"}, f.err
}
func (f *fakeEngine) Cancel(id string) error { f.cancelled = id; return f.err }
func TestAPIAndSecurity(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err = s.Save(model.Run{ID: "run1", Prompt: "<script>alert(1)</script> sk-secret-abc"}, model.Event{Type: "created"}); err != nil {
		t.Fatal(err)
	}
	f := &fakeEngine{}
	h := New(model.Config{OpenCodeToken: "sk-secret-abc"}, "dev", f, s, nil, &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 8787})
	request := func(method, path, body string, headers map[string]string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, "http://127.0.0.1:8787"+path, strings.NewReader(body))
		for k, v := range headers {
			r.Header.Set(k, v)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	w := request("GET", "/api/runs/run1", "", nil)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `\u003cscript\u003e`) || !strings.Contains(w.Header().Get("Content-Type"), "application/json") || w.Header().Get("X-Content-Type-Options") != "nosniff" || !strings.Contains(w.Header().Get("Content-Security-Policy"), "script-src 'self'") {
		t.Fatalf("response %d %v %s", w.Code, w.Header(), w.Body.String())
	}
	if strings.Contains(w.Body.String(), "sk-secret-abc") {
		t.Fatal("token leaked")
	}
	info := request("GET", "/api/info", "", nil)
	if info.Code != 200 || !strings.Contains(info.Body.String(), `"ready":false`) {
		t.Fatalf("missing OpenCode: %d %s", info.Code, info.Body.String())
	}
	if got := request("GET", "/api/runs/run1/events", "", nil); !strings.Contains(got.Body.String(), `"seq":1`) {
		t.Fatalf("events: %s", got.Body.String())
	}
	if got := request("POST", "/api/runs", `{"workflow":"x","prompt":"ok"}`, nil); got.Code != 403 {
		t.Fatalf("csrf: %d", got.Code)
	}
	headers := map[string]string{"X-Sower-Factory": "1"}
	if got := request("POST", "/api/runs", `{"workflow":"x","prompt":"ok","unknown":1}`, headers); got.Code != 400 {
		t.Fatalf("unknown: %d", got.Code)
	}
	if got := request("POST", "/api/runs", `{"workflow":"x","prompt":"`+strings.Repeat("a", 65536)+`"}`, headers); got.Code != 400 {
		t.Fatalf("large: %d", got.Code)
	}
	f.err = factory.ErrBusy
	if got := request("POST", "/api/runs", `{"workflow":"x","prompt":"ok"}`, headers); got.Code != 409 {
		t.Fatalf("busy: %d", got.Code)
	}
	f.err = nil
	if got := request("POST", "/api/runs", `{"workflow":"x","prompt":"ok"}`, headers); got.Code != 202 {
		t.Fatalf("start: %d", got.Code)
	}
	if got := request("POST", "/api/runs", `{"workflow":"x","prompt":"ok"} {}`, headers); got.Code != 400 {
		t.Fatalf("multiple documents: %d", got.Code)
	}
	if got := request("POST", "/api/runs/run1/cancel", "", headers); got.Code != 202 || f.cancelled != "run1" {
		t.Fatalf("cancel: %d", got.Code)
	}
	if got := request("GET", "/api/runs/../events", "", nil); got.Code != 404 {
		t.Fatalf("invalid: %d", got.Code)
	}
	if got := request("GET", "/api/info", "", map[string]string{"Origin": "http://evil.example"}); got.Code != 403 {
		t.Fatalf("origin: %d", got.Code)
	}
	if got := request("GET", "/api/info", "", map[string]string{"Sec-Fetch-Site": "cross-site"}); got.Code != 403 {
		t.Fatalf("cross-site: %d", got.Code)
	}
	r := httptest.NewRequest(http.MethodGet, "http://evil.example:8787/api/info", nil)
	w = httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != 403 {
		t.Fatalf("host: %d", w.Code)
	}
	f.err = errors.New("private")
	if got := request("POST", "/api/runs/run1/cancel", "", headers); got.Code != 500 || strings.Contains(got.Body.String(), "private") {
		t.Fatalf("error: %d %s", got.Code, got.Body.String())
	}
	p, err := s.Events("run1", 0)
	if err != nil || len(p.Events) != 1 {
		t.Fatalf("GET changed events: %+v %v", p, err)
	}
}
