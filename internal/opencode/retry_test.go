package opencode

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestResumePromptReconciliation(t *testing.T) {
	for _, mode := range []string{"completed", "pending", "absent", "mismatch", "other", "poll-disconnect", "unauthorized", "provider-retry"} {
		t.Run(mode, func(t *testing.T) {
			posts, inboxReads, messageReads := 0, 0, 0
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.URL.Path == "/api/session":
					fmt.Fprint(w, `{"data":[],"cursor":{}}`)
				case strings.HasSuffix(r.URL.Path, "/prompt"):
					posts++
					fmt.Fprint(w, `{"data":{"id":"msg_own"}}`)
				case strings.HasSuffix(r.URL.Path, "/inbox"):
					inboxReads++
					if mode == "pending" && inboxReads == 1 {
						fmt.Fprint(w, `{"data":[{"id":"msg_own","type":"user","payload":{"text":"work","metadata":{"factory":"sower-factory"}}}]}`)
					} else if mode == "other" {
						fmt.Fprint(w, `{"data":[{"id":"msg_other","type":"user","payload":{"text":"other"}}]}`)
					} else {
						fmt.Fprint(w, `{"data":[]}`)
					}
				case strings.HasSuffix(r.URL.Path, "/message"):
					messageReads++
					if mode == "unauthorized" {
						w.WriteHeader(401)
						return
					}
					if mode == "poll-disconnect" && messageReads == 2 {
						w.WriteHeader(503)
						return
					}
					if mode == "pending" && messageReads == 1 || mode == "absent" && posts == 0 {
						fmt.Fprint(w, `{"data":[],"cursor":{}}`)
						return
					}
					if mode == "provider-retry" && messageReads <= 2 {
						fmt.Fprint(w, `{"data":[{"id":"msg_answer","type":"assistant","retry":{"attempt":2,"at":1999999999999,"error":{"type":"network","message":"secret"}}},{"id":"msg_own","type":"user","text":"work","metadata":{"factory":"sower-factory"}}],"cursor":{}}`)
						return
					}
					text := "work"
					if mode == "mismatch" {
						text = "different"
					}
					fmt.Fprintf(w, `{"data":[{"id":"msg_idle","type":"idle","outcome":"succeeded"},{"id":"msg_answer","type":"assistant","content":[{"type":"text","text":"done"}]},{"id":"msg_own","type":"user","text":%q,"metadata":{"factory":"sower-factory"}}],"cursor":{}}`, text)
				case strings.HasSuffix(r.URL.Path, "/permission"), strings.HasSuffix(r.URL.Path, "/form"):
					fmt.Fprint(w, `{"data":[]}`)
				case strings.HasSuffix(r.URL.Path, "/wait"):
					w.WriteHeader(204)
				case r.URL.Path == "/api/session/ses_1":
					fmt.Fprint(w, `{"data":{"id":"ses_1","outcome":"succeeded","time":{"busy":1,"idle":2}}}`)
				default:
					t.Errorf("unexpected %s", r.URL.Path)
					w.WriteHeader(404)
				}
			}))
			defer s.Close()
			c := New(Config{URL: s.URL, PollInterval: time.Millisecond})
			c.retryDelay = func(int) time.Duration { return time.Millisecond }
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			var events []ConnectionEvent
			ctx = WithConnectionObserver(ctx, func(e ConnectionEvent) error { events = append(events, e); return nil })
			reply, err := c.Send(ctx, Request{SessionID: "ses_1", MessageID: "msg_own", Text: "work", Resume: true}, nil)
			if mode == "mismatch" || mode == "other" || mode == "unauthorized" {
				if err == nil || posts != 0 {
					t.Fatalf("err=%v posts=%d", err, posts)
				}
				return
			}
			if err != nil || reply.Text != "done" || posts != boolInt(mode == "absent") {
				t.Fatalf("reply=%+v err=%v posts=%d", reply, err, posts)
			}
			if mode == "poll-disconnect" && (len(events) != 2 || !events[0].Waiting || events[1].Waiting) {
				t.Fatalf("events=%+v", events)
			}
			if mode == "provider-retry" && (len(events) != 2 || events[0].Source != "provider" || !events[0].Waiting || events[0].Attempt != 2 || strings.Contains(events[0].Error, "secret") || events[1].Source != "provider" || events[1].Waiting) {
				t.Fatalf("events=%+v", events)
			}
		})
	}
}

func boolInt(v bool) int {
	if v {
		return 1
	}
	return 0
}

func TestRetryAndClassification(t *testing.T) {
	for attempt, bounds := range map[int][2]time.Duration{1: {500 * time.Millisecond, time.Second}, 2: {time.Second, 2 * time.Second}, 20: {15 * time.Second, 30 * time.Second}} {
		for i := 0; i < 10; i++ {
			d := backoff(attempt)
			if d < bounds[0] || d > bounds[1] {
				t.Fatalf("attempt %d: %v", attempt, d)
			}
		}
	}
	for _, tc := range []struct {
		code int
		want bool
	}{{401, false}, {408, true}, {429, true}, {500, true}, {501, false}, {503, true}} {
		if Transient(&statusError{code: tc.code}) != tc.want {
			t.Fatal(tc)
		}
	}
	c := New(Config{})
	c.retryDelay = func(int) time.Duration { return time.Hour }
	ctx, cancel := context.WithCancel(context.Background())
	ctx = WithConnectionObserver(ctx, func(e ConnectionEvent) error { cancel(); return nil })
	if err := c.retry(ctx, func() error { return &statusError{code: 503} }); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	save := errors.New("save failed")
	ctx = WithConnectionObserver(context.Background(), func(ConnectionEvent) error { return save })
	if err := c.retry(ctx, func() error { return &statusError{code: 503} }); !errors.Is(err, save) || Transient(err) {
		t.Fatal(err)
	}
	dir := t.TempDir()
	file := filepath.Join(dir, "bridge")
	if err := os.WriteFile(file, []byte("#!/bin/sh\necho 'connection refused' >&2\nexit 1\n"), 0700); err != nil {
		t.Fatal(err)
	}
	_, err := New(Config{Binary: file}).apiOnce(context.Background(), "GET", "/", nil)
	if !Transient(err) {
		t.Fatal(err)
	}
	_, err = New(Config{Binary: filepath.Join(dir, "missing")}).apiOnce(context.Background(), "GET", "/", nil)
	if err == nil || Transient(err) {
		t.Fatal(err)
	}
}

func TestCreateReconcilesAcceptedSession(t *testing.T) {
	var created map[string]any
	posts := 0
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/info":
			fmt.Fprint(w, `{"version":"2.4.1"}`)
		case "/api/plugin":
			fmt.Fprint(w, `{"data":[{"id":"oh-my-opencode-slim","state":{"status":"active"}}]}`)
		case "/api/agent":
			fmt.Fprint(w, `{"data":[{"id":"orchestrator","mode":"primary","model":{"providerID":"p","id":"m"}},{"id":"explorer","mode":"subagent"}]}`)
		case "/api/session":
			posts++
			_ = json.NewDecoder(r.Body).Decode(&created)
			conn, _, _ := w.(http.Hijacker).Hijack()
			_ = conn.Close()
		case "/api/session/ses_1":
			_ = json.NewEncoder(w).Encode(map[string]any{"data": created})
		default:
			w.WriteHeader(404)
		}
	}))
	defer s.Close()
	c := New(Config{URL: s.URL})
	c.retryDelay = func(int) time.Duration { return time.Millisecond }
	opts := SessionOptions{ID: "ses_1", RunID: "run", Role: "builder", Directory: t.TempDir()}
	id, err := c.Create(context.Background(), opts)
	if err != nil || id != "ses_1" || posts != 1 {
		t.Fatalf("id=%q err=%v posts=%d", id, err, posts)
	}
	opts.Resume = true
	if id, err = c.Create(context.Background(), opts); err != nil || id != "ses_1" || posts != 1 {
		t.Fatalf("resume id=%q err=%v posts=%d", id, err, posts)
	}
	opts.ID = "ses_missing"
	if _, err = c.Create(context.Background(), opts); err == nil || posts != 1 {
		t.Fatalf("missing resume err=%v posts=%d", err, posts)
	}
}

func TestCreateTimeoutReconcilesAcceptedSession(t *testing.T) {
	var created map[string]any
	admitted := make(chan struct{})
	posts := 0
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/info":
			fmt.Fprint(w, `{"version":"2.4.1"}`)
		case "/api/plugin":
			fmt.Fprint(w, `{"data":[{"id":"oh-my-opencode-slim","state":{"status":"active"}}]}`)
		case "/api/agent":
			fmt.Fprint(w, `{"data":[{"id":"orchestrator","mode":"primary","model":{"providerID":"p","id":"m"}},{"id":"explorer","mode":"subagent"}]}`)
		case "/api/session":
			posts++
			_ = json.NewDecoder(r.Body).Decode(&created)
			close(admitted)
			<-r.Context().Done()
		case "/api/session/ses_1":
			<-admitted
			_ = json.NewEncoder(w).Encode(map[string]any{"data": created})
		default:
			w.WriteHeader(404)
		}
	}))
	defer s.Close()
	c := New(Config{URL: s.URL})
	c.pollTimeout = 30 * time.Millisecond
	c.retryDelay = func(int) time.Duration { return time.Millisecond }
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	var events []ConnectionEvent
	ctx = WithConnectionObserver(ctx, func(e ConnectionEvent) error { events = append(events, e); return nil })
	id, err := c.Create(ctx, SessionOptions{ID: "ses_1", RunID: "run", Role: "builder", Directory: t.TempDir()})
	if err != nil || id != "ses_1" || posts != 1 || len(events) != 2 || !events[0].Waiting || events[1].Waiting {
		t.Fatalf("id=%q err=%v posts=%d events=%+v", id, err, posts, events)
	}
}

func TestFamilyBaselineBeforeAdmission(t *testing.T) {
	posts := 0
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/session":
			if r.URL.Query().Get("parentID") == "ses_1" {
				fmt.Fprint(w, `{"data":[{"id":"ses_child","parentID":"ses_1"}],"cursor":{}}`)
			} else {
				fmt.Fprint(w, `{"data":[],"cursor":{}}`)
			}
		case "/api/session/ses_child":
			fmt.Fprint(w, `{"data":{"id":"ses_child","parentID":"ses_1","cost":2,"time":{"busy":1,"idle":2}}}`)
		case "/api/session/ses_1/prompt":
			posts++
			w.WriteHeader(401)
		default:
			w.WriteHeader(404)
		}
	}))
	defer s.Close()
	c := New(Config{URL: s.URL})
	var checkpoint json.RawMessage
	_, err := c.Send(context.Background(), Request{SessionID: "ses_1", MessageID: "msg_1", Text: "work"}, func(e Event) error {
		if e.Type != "checkpoint" || e.Name != "family_baseline" || posts != 0 {
			t.Fatalf("event=%+v posts=%d", e, posts)
		}
		checkpoint = e.Payload
		return nil
	})
	if err == nil || posts != 1 || !strings.Contains(string(checkpoint), `"ses_child"`) {
		t.Fatalf("err=%v posts=%d checkpoint=%s", err, posts, checkpoint)
	}
	_, err = c.Send(context.Background(), Request{SessionID: "ses_1", MessageID: "msg_1", Text: "work", Resume: true}, nil)
	if err == nil || !strings.Contains(err.Error(), "baseline") || posts != 1 {
		t.Fatalf("err=%v posts=%d", err, posts)
	}
	save := errors.New("checkpoint save failed")
	_, err = c.Send(context.Background(), Request{SessionID: "ses_1", MessageID: "msg_1", Text: "work"}, func(Event) error { return save })
	if !errors.Is(err, save) || posts != 1 {
		t.Fatalf("err=%v posts=%d", err, posts)
	}
}

func TestSuspendDoesNotInterruptQuestion(t *testing.T) {
	interrupted := false
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/session":
			fmt.Fprint(w, `{"data":[],"cursor":{}}`)
		case strings.HasSuffix(r.URL.Path, "/prompt"):
			fmt.Fprint(w, `{}`)
		case strings.HasSuffix(r.URL.Path, "/permission"):
			fmt.Fprint(w, `{"data":[]}`)
		case strings.HasSuffix(r.URL.Path, "/form"):
			fmt.Fprintf(w, `{"data":[%s]}`, fmt.Sprintf(questionJSON, "ses_1"))
		case strings.HasSuffix(r.URL.Path, "/interrupt"):
			interrupted = true
			w.WriteHeader(204)
		default:
			w.WriteHeader(404)
		}
	}))
	defer s.Close()
	stop := errors.New("suspended")
	ctx := WithSuspend(context.Background(), func() bool { return true })
	_, err := New(Config{URL: s.URL}).Send(ctx, Request{SessionID: "ses_1", MessageID: "msg_1"}, func(e Event) error {
		if e.Type == "question" {
			return stop
		}
		return nil
	})
	if !errors.Is(err, stop) || interrupted {
		t.Fatalf("err=%v interrupted=%v", err, interrupted)
	}
}

func TestResumeWakesOnlyIdlePending(t *testing.T) {
	for _, mode := range []string{"idle", "busy", "race"} {
		t.Run(mode, func(t *testing.T) {
			busy := mode == "busy"
			posts, patches, reads := 0, 0, 0
			pending := true
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.URL.Path == "/api/session":
					fmt.Fprint(w, `{"data":[],"cursor":{}}`)
				case strings.HasSuffix(r.URL.Path, "/inbox/msg_own") && r.Method == "PATCH":
					patches++
					var body map[string]string
					_ = json.NewDecoder(r.Body).Decode(&body)
					if body["delivery"] != "steer" {
						t.Error(body)
					}
					pending = false
					if mode == "race" {
						w.WriteHeader(404)
					} else {
						w.WriteHeader(204)
					}
				case strings.HasSuffix(r.URL.Path, "/inbox"):
					reads++
					if busy && reads >= 3 {
						pending = false
					}
					if pending {
						fmt.Fprint(w, `{"data":[{"id":"msg_own","type":"user","payload":{"text":"work","metadata":{"factory":"sower-factory"}}}]}`)
					} else {
						fmt.Fprint(w, `{"data":[]}`)
					}
				case strings.HasSuffix(r.URL.Path, "/message"):
					if pending {
						fmt.Fprint(w, `{"data":[],"cursor":{}}`)
					} else {
						fmt.Fprint(w, `{"data":[{"id":"msg_idle","type":"idle","outcome":"succeeded"},{"id":"msg_a","type":"assistant","content":[{"type":"text","text":"done"}]},{"id":"msg_own","type":"user","text":"work","metadata":{"factory":"sower-factory"}}],"cursor":{}}`)
					}
				case strings.HasSuffix(r.URL.Path, "/prompt"):
					posts++
				case strings.HasSuffix(r.URL.Path, "/permission"), strings.HasSuffix(r.URL.Path, "/form"):
					fmt.Fprint(w, `{"data":[]}`)
				case strings.HasSuffix(r.URL.Path, "/wait"):
					w.WriteHeader(204)
				case r.URL.Path == "/api/session/ses_1":
					if busy && pending {
						fmt.Fprint(w, `{"data":{"id":"ses_1","time":{"busy":2,"idle":1}}}`)
					} else {
						fmt.Fprint(w, `{"data":{"id":"ses_1","outcome":"succeeded","time":{"busy":1,"idle":2}}}`)
					}
				default:
					w.WriteHeader(404)
				}
			}))
			defer s.Close()
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			reply, err := New(Config{URL: s.URL, PollInterval: time.Millisecond}).Send(ctx, Request{SessionID: "ses_1", MessageID: "msg_own", Text: "work", Resume: true}, nil)
			if err != nil || reply.Text != "done" || posts != 0 || patches != boolInt(!busy) {
				t.Fatalf("reply=%+v err=%v posts=%d patches=%d", reply, err, posts, patches)
			}
		})
	}
}

func TestAcceptedPendingPromptWakesAfterDisconnect(t *testing.T) {
	for _, dropped := range []bool{false, true} {
		t.Run(fmt.Sprint(dropped), func(t *testing.T) {
			posts, patches := 0, 0
			pending := false
			delivered := false
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.URL.Path == "/api/session":
					fmt.Fprint(w, `{"data":[],"cursor":{}}`)
				case strings.HasSuffix(r.URL.Path, "/prompt"):
					posts++
					pending = true
					if dropped {
						conn, _, _ := w.(http.Hijacker).Hijack()
						_ = conn.Close()
						return
					}
					fmt.Fprint(w, `{}`)
				case strings.HasSuffix(r.URL.Path, "/inbox/msg_own") && r.Method == "PATCH":
					patches++
					pending, delivered = false, true
					w.WriteHeader(204)
				case strings.HasSuffix(r.URL.Path, "/inbox"):
					if pending {
						fmt.Fprint(w, `{"data":[{"id":"msg_own","type":"user","payload":{"text":"work","metadata":{"factory":"sower-factory"}}}]}`)
					} else {
						fmt.Fprint(w, `{"data":[]}`)
					}
				case strings.HasSuffix(r.URL.Path, "/message"):
					if delivered {
						fmt.Fprint(w, `{"data":[{"id":"msg_idle","type":"idle","outcome":"succeeded"},{"id":"msg_a","type":"assistant","content":[{"type":"text","text":"done"}]},{"id":"msg_own","type":"user","text":"work","metadata":{"factory":"sower-factory"}}],"cursor":{}}`)
					} else {
						fmt.Fprint(w, `{"data":[],"cursor":{}}`)
					}
				case strings.HasSuffix(r.URL.Path, "/permission"), strings.HasSuffix(r.URL.Path, "/form"):
					fmt.Fprint(w, `{"data":[]}`)
				case strings.HasSuffix(r.URL.Path, "/wait"):
					w.WriteHeader(204)
				case r.URL.Path == "/api/session/ses_1":
					fmt.Fprint(w, `{"data":{"id":"ses_1","outcome":"succeeded","time":{"busy":1,"idle":2}}}`)
				default:
					w.WriteHeader(404)
				}
			}))
			defer s.Close()
			c := New(Config{URL: s.URL, PollInterval: time.Millisecond})
			c.retryDelay = func(int) time.Duration { return time.Millisecond }
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			reply, err := c.Send(ctx, Request{SessionID: "ses_1", MessageID: "msg_own", Text: "work"}, nil)
			if err != nil || reply.Text != "done" || posts != 1 || patches != 1 {
				t.Fatalf("reply=%+v err=%v posts=%d patches=%d", reply, err, posts, patches)
			}
		})
	}
}

func TestChildProviderRetryEvents(t *testing.T) {
	posts, childMessages, rootMessages := 0, 0, 0
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/session":
			if posts > 0 && r.URL.Query().Get("parentID") == "ses_1" {
				fmt.Fprint(w, `{"data":[{"id":"ses_child","parentID":"ses_1"}],"cursor":{}}`)
			} else {
				fmt.Fprint(w, `{"data":[],"cursor":{}}`)
			}
		case strings.HasSuffix(r.URL.Path, "/prompt"):
			posts++
			fmt.Fprint(w, `{}`)
		case r.URL.Path == "/api/session/ses_child/message":
			childMessages++
			if childMessages == 1 {
				fmt.Fprint(w, `{"data":[{"id":"msg_child","type":"assistant","retry":{"attempt":2,"at":1999999999999,"error":{"type":"network","message":"private"}}}],"cursor":{}}`)
			} else {
				fmt.Fprint(w, `{"data":[{"id":"msg_idle_child","type":"idle","outcome":"succeeded"}],"cursor":{}}`)
			}
		case r.URL.Path == "/api/session/ses_1/message":
			rootMessages++
			if rootMessages == 1 {
				fmt.Fprint(w, `{"data":[{"id":"msg_root","type":"assistant"},{"id":"msg_own","type":"user"}],"cursor":{}}`)
			} else {
				fmt.Fprint(w, `{"data":[{"id":"msg_idle","type":"idle","outcome":"succeeded"},{"id":"msg_answer","type":"assistant","content":[{"type":"text","text":"done"}]},{"id":"msg_own","type":"user"}],"cursor":{}}`)
			}
		case r.URL.Path == "/api/session/ses_child":
			if childMessages == 0 {
				fmt.Fprint(w, `{"data":{"id":"ses_child","parentID":"ses_1","time":{"busy":2,"idle":1}}}`)
			} else {
				fmt.Fprint(w, `{"data":{"id":"ses_child","parentID":"ses_1","outcome":"succeeded","time":{"busy":2,"idle":3}}}`)
			}
		case r.URL.Path == "/api/session/ses_1":
			fmt.Fprint(w, `{"data":{"id":"ses_1","outcome":"succeeded","time":{"busy":1,"idle":4}}}`)
		case strings.HasSuffix(r.URL.Path, "/permission"), strings.HasSuffix(r.URL.Path, "/form"), strings.HasSuffix(r.URL.Path, "/inbox"):
			fmt.Fprint(w, `{"data":[]}`)
		case strings.HasSuffix(r.URL.Path, "/wait"):
			w.WriteHeader(204)
		default:
			w.WriteHeader(404)
		}
	}))
	defer s.Close()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	var events []ConnectionEvent
	ctx = WithConnectionObserver(ctx, func(e ConnectionEvent) error { events = append(events, e); return nil })
	reply, err := New(Config{URL: s.URL, PollInterval: time.Millisecond}).Send(ctx, Request{SessionID: "ses_1", MessageID: "msg_own", Text: "work"}, nil)
	if err != nil || reply.Text != "done" || posts != 1 || len(events) != 2 || events[0].Source != "provider:ses_child" || !events[0].Waiting || events[0].Attempt != 2 || strings.Contains(events[0].Error, "private") || events[1].Source != "provider:ses_child" || events[1].Waiting {
		t.Fatalf("reply=%+v err=%v posts=%d events=%+v", reply, err, posts, events)
	}
}
