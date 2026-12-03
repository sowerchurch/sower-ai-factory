// Package web serves the local-only factory interface.
package web

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/sowerchurch/sower-ai-factory/internal/factory"
	"github.com/sowerchurch/sower-ai-factory/internal/model"
	"github.com/sowerchurch/sower-ai-factory/internal/opencode"
	"github.com/sowerchurch/sower-ai-factory/internal/store"
)

type Engine interface {
	Start(model.StartRequest) (model.Run, error)
	Cancel(string) error
	AnswerQuestion(context.Context, string, string, map[string]any) error
}
type Health interface {
	Health(context.Context) (opencode.Info, error)
}
type server struct {
	cfg     model.Config
	version string
	engine  Engine
	store   *store.Store
	health  Health
	port    string
}

// New creates a handler tied to the actual bound listener address.
func New(cfg model.Config, version string, engine Engine, st *store.Store, health Health, addr net.Addr) http.Handler {
	_, port, _ := net.SplitHostPort(addr.String())
	return &server{cfg, version, engine, st, health, port}
}
func (s *server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Security-Policy", "default-src 'self'; script-src 'self'; style-src 'self'; object-src 'none'; base-uri 'none'; frame-ancestors 'none'")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Referrer-Policy", "no-referrer")
	host, port, err := net.SplitHostPort(r.Host)
	ip := net.ParseIP(host)
	if err != nil || port != s.port || !(strings.EqualFold(host, "localhost") || (ip != nil && ip.IsLoopback())) {
		fail(w, http.StatusForbidden, "invalid host")
		return
	}
	if origin := r.Header.Get("Origin"); origin != "" {
		u, e := url.Parse(origin)
		if e != nil || u.Scheme != "http" || !strings.EqualFold(u.Host, r.Host) || u.User != nil || u.Path != "" || u.RawQuery != "" || u.Fragment != "" {
			fail(w, http.StatusForbidden, "invalid origin")
			return
		}
	}
	if strings.EqualFold(r.Header.Get("Sec-Fetch-Site"), "cross-site") {
		fail(w, http.StatusForbidden, "cross-site request rejected")
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead && r.Header.Get("X-Sower-Factory") != "1" {
		fail(w, http.StatusForbidden, "missing request header")
		return
	}
	if strings.HasPrefix(r.URL.Path, "/api/") {
		s.api(w, r)
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		fail(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	name := strings.TrimPrefix(r.URL.Path, "/")
	if name == "" {
		name = "index.html"
	}
	if name != "index.html" && name != "app.js" && name != "board.mjs" && name != "questions.mjs" && name != "styles.css" {
		http.NotFound(w, r)
		return
	}
	b, e := assets.ReadFile("assets/" + name)
	if e != nil {
		http.NotFound(w, r)
		return
	}
	switch name {
	case "index.html":
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
	case "app.js", "board.mjs", "questions.mjs":
		w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
	case "styles.css":
		w.Header().Set("Content-Type", "text/css; charset=utf-8")
	}
	if r.Method == http.MethodGet {
		_, _ = w.Write(b)
	}
}
func jsonResponse(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func (s *server) jsonResponse(w http.ResponseWriter, status int, v any) {
	if s.cfg.OpenCodeToken != "" {
		b, err := json.Marshal(v)
		if err != nil {
			fail(w, 500, "internal error")
			return
		}
		decoder := json.NewDecoder(bytes.NewReader(b))
		decoder.UseNumber()
		if err = decoder.Decode(&v); err != nil {
			fail(w, 500, "internal error")
			return
		}
		v = redact(v, s.cfg.OpenCodeToken)
	}
	jsonResponse(w, status, v)
}

func redact(v any, secret string) any {
	switch x := v.(type) {
	case string:
		return strings.ReplaceAll(x, secret, "[redacted]")
	case []any:
		for i := range x {
			x[i] = redact(x[i], secret)
		}
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, value := range x {
			out[strings.ReplaceAll(k, secret, "[redacted]")] = redact(value, secret)
		}
		return out
	}
	return v
}
func fail(w http.ResponseWriter, code int, message string) {
	jsonResponse(w, code, map[string]string{"error": message})
}
func (s *server) api(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet {
		switch r.URL.Path {
		case "/api/info":
			health := map[string]any{"ready": false}
			if s.health != nil {
				ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
				defer cancel()
				info, err := s.health.Health(ctx)
				if err == nil {
					health["ready"] = true
					if info.Version != "" {
						health["version"] = info.Version
					}
					health["agent"] = info.Agent
					health["plugin"] = info.Plugin
					health["subagents"] = info.Subagents
				} else {
					msg := err.Error()
					if s.cfg.OpenCodeToken != "" {
						msg = strings.ReplaceAll(msg, s.cfg.OpenCodeToken, "[redacted]")
					}
					health["error"] = msg
				}
			} else {
				health["error"] = "OpenCode unavailable"
			}
			s.jsonResponse(w, 200, map[string]any{"name": "sower-factory", "version": s.version, "project_dir": s.cfg.ProjectDir, "state_dir": s.cfg.StateDir, "model": s.cfg.Model, "test_command": s.cfg.TestCommand, "quality_command": s.cfg.QualityCommand, "opencode": health, "delegation": health["ready"] == true, "delegation_stages": []string{"builder"}})
			return
		case "/api/workflows":
			s.jsonResponse(w, 200, factory.Workflows())
			return
		case "/api/agents":
			s.jsonResponse(w, 200, factory.Agents())
			return
		case "/api/runs":
			runs, err := s.store.List()
			if err != nil {
				fail(w, 500, "store error")
				return
			}
			s.jsonResponse(w, 200, runs)
			return
		}
	}
	if r.URL.Path == "/api/runs" && r.Method == http.MethodPost {
		r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
		d := json.NewDecoder(r.Body)
		d.DisallowUnknownFields()
		var req model.StartRequest
		if err := d.Decode(&req); err != nil {
			fail(w, 400, "invalid request body")
			return
		}
		var extra any
		if d.Decode(&extra) != io.EOF {
			fail(w, 400, "request must contain one JSON object")
			return
		}
		if len(req.Prompt) > 32000 || (strings.TrimSpace(req.Prompt) == "" && req.Workflow != "quality") {
			fail(w, 400, "prompt is required and must be at most 32000 bytes")
			return
		}
		run, err := s.engine.Start(req)
		if err != nil {
			s.engineError(w, err)
			return
		}
		s.jsonResponse(w, 202, run)
		return
	}
	if strings.HasPrefix(r.URL.Path, "/api/runs/") {
		parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/api/runs/"), "/")
		id := parts[0]
		if _, err := s.store.Get(id); err != nil {
			if errors.Is(err, store.ErrNotFound) {
				fail(w, 404, "run not found")
			} else {
				fail(w, 500, "store error")
			}
			return
		}
		if len(parts) == 1 && r.Method == http.MethodGet {
			run, err := s.store.Get(id)
			if err != nil {
				fail(w, 500, "store error")
				return
			}
			s.jsonResponse(w, 200, run)
			return
		}
		if len(parts) == 2 && parts[1] == "events" && r.Method == http.MethodGet {
			after := int64(0)
			if value := r.URL.Query().Get("after"); value != "" {
				var e error
				after, e = strconv.ParseInt(value, 10, 64)
				if e != nil || after < 0 {
					fail(w, 400, "invalid cursor")
					return
				}
			}
			page, err := s.store.Events(id, after)
			if err != nil {
				fail(w, 500, "store error")
				return
			}
			s.jsonResponse(w, 200, page)
			return
		}
		if len(parts) == 2 && parts[1] == "cancel" && r.Method == http.MethodPost {
			if err := s.engine.Cancel(id); err != nil {
				s.engineError(w, err)
				return
			}
			s.jsonResponse(w, 202, map[string]string{"status": "cancelling"})
			return
		}
		if len(parts) == 4 && parts[1] == "questions" && parts[3] == "answer" && r.Method == http.MethodPost {
			r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
			d := json.NewDecoder(r.Body)
			d.DisallowUnknownFields()
			var request struct {
				Answer map[string]any `json:"answer"`
			}
			var extra any
			if err := d.Decode(&request); err != nil || request.Answer == nil || d.Decode(&extra) != io.EOF {
				fail(w, 400, "expected one JSON object with an answer object")
				return
			}
			if err := s.engine.AnswerQuestion(r.Context(), id, parts[2], request.Answer); err != nil {
				s.engineError(w, err)
				return
			}
			s.jsonResponse(w, 200, map[string]string{"status": "answered"})
			return
		}
	}
	fail(w, 404, "not found")
}
func (s *server) engineError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, factory.ErrBusy):
		s.jsonResponse(w, 409, map[string]string{"error": err.Error()})
	case errors.Is(err, factory.ErrQuestionStale):
		s.jsonResponse(w, 409, map[string]string{"error": err.Error()})
	case errors.Is(err, factory.ErrInvalid):
		s.jsonResponse(w, 400, map[string]string{"error": err.Error()})
	case errors.Is(err, store.ErrNotFound):
		fail(w, 404, "run not found")
	default:
		fail(w, 500, "internal error")
	}
}
