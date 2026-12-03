package opencode

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestPreflightAndConfiguredModel(t *testing.T) {
	plugin, mode, hidden, explorer := "active", "primary", false, true
	var created map[string]any
	dir := t.TempDir()
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/info":
			fmt.Fprint(w, `{"version":"2.4.1"}`)
		case "/api/plugin":
			if r.URL.Query().Get("location[directory]") != dir {
				t.Error("wrong plugin location")
			}
			fmt.Fprintf(w, `{"data":[{"id":"oh-my-opencode-slim","state":{"status":%q}}]}`, plugin)
		case "/api/agent":
			if r.URL.Query().Get("location[directory]") != dir {
				t.Error("wrong agent location")
			}
			fmt.Fprintf(w, `{"data":[{"id":"orchestrator","mode":%q,"hidden":%v,"model":{"providerID":"p","id":"m","variant":"high"}}`, mode, hidden)
			if explorer {
				fmt.Fprint(w, `,{"id":"explorer","mode":"subagent"}`)
			}
			fmt.Fprint(w, `]}`)
		case "/api/session":
			json.NewDecoder(r.Body).Decode(&created)
			json.NewEncoder(w).Encode(map[string]any{"data": created})
		default:
			http.NotFound(w, r)
		}
	}))
	defer s.Close()
	c := New(Config{URL: s.URL, Directory: dir})
	info, err := c.Health(context.Background())
	if err != nil || info.Agent != "orchestrator" || info.Plugin != "oh-my-opencode-slim" || len(info.Subagents) != 1 {
		t.Fatalf("info=%+v err=%v", info, err)
	}
	_, err = c.Create(context.Background(), SessionOptions{ID: "ses_test", Role: "builder", Directory: dir})
	if err != nil {
		t.Fatal(err)
	}
	m := created["model"].(map[string]any)
	if m["providerID"] != "p" || m["id"] != "m" || m["variant"] != "high" {
		t.Fatal(m)
	}
	if _, err = c.Create(context.Background(), SessionOptions{ID: "ses_resolver", Role: "resolver", Directory: dir, HandoffDir: t.TempDir()}); err != nil {
		t.Fatal(err)
	}
	if created["agent"] != "orchestrator" || created["metadata"].(map[string]any)["role"] != "resolver" {
		t.Fatal(created)
	}
	for _, change := range []func(){func() { plugin = "disabled" }, func() { plugin = "active"; hidden = true }, func() { hidden = false; mode = "subagent" }, func() { mode = "primary"; explorer = false }} {
		change()
		if _, err = c.Create(context.Background(), SessionOptions{ID: "ses_test", Role: "builder", Directory: dir, Model: "p/override"}); err == nil {
			t.Fatal("invalid preflight accepted")
		}
	}
}

func TestFamilyPagesAndIdentity(t *testing.T) {
	mode := "ok"
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		parent, cursor := r.URL.Query().Get("parentID"), r.URL.Query().Get("cursor")
		if parent != "ses_root" {
			fmt.Fprint(w, `{"data":[],"cursor":{}}`)
			return
		}
		if mode == "mismatch" {
			fmt.Fprint(w, `{"data":[{"id":"ses_child","parentID":"ses_other"}],"cursor":{}}`)
			return
		}
		if cursor == "" {
			fmt.Fprint(w, `{"data":[{"id":"ses_a","parentID":"ses_root"}],"cursor":{"next":"page2"}}`)
			return
		}
		if mode == "cycle" {
			fmt.Fprint(w, `{"data":[],"cursor":{"next":"page2"}}`)
			return
		}
		fmt.Fprint(w, `{"data":[{"id":"ses_b","parentID":"ses_root"}],"cursor":{}}`)
	}))
	defer s.Close()
	c := New(Config{URL: s.URL})
	family, err := c.family(context.Background(), "ses_root")
	if err != nil || len(family) != 3 {
		t.Fatalf("family=%+v err=%v", family, err)
	}
	for _, mode = range []string{"mismatch", "cycle"} {
		if _, err = c.family(context.Background(), "ses_root"); err == nil {
			t.Fatalf("accepted %s", mode)
		}
	}
}

func TestSendWaitsForChildAndCountsUsage(t *testing.T) {
	posted, childReads, messages, rootReads := false, 0, 0, 0
	var events []Event
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/session":
			if posted && r.URL.Query().Get("parentID") == "ses_root" {
				fmt.Fprint(w, `{"data":[{"id":"ses_child","parentID":"ses_root","agent":"explorer","cost":0.4,"tokens":{"input":5,"output":2},"time":{"busy":1,"idle":2}}],"cursor":{}}`)
			} else {
				fmt.Fprint(w, `{"data":[],"cursor":{}}`)
			}
		case strings.HasSuffix(r.URL.Path, "/prompt"):
			posted = true
			fmt.Fprint(w, `{}`)
		case strings.HasSuffix(r.URL.Path, "/permission"), strings.HasSuffix(r.URL.Path, "/inbox"):
			fmt.Fprint(w, `{"data":[]}`)
		case strings.HasSuffix(r.URL.Path, "/form"):
			fmt.Fprint(w, `{"data":[]}`)
		case strings.HasSuffix(r.URL.Path, "/message"):
			messages++
			fmt.Fprintf(w, `{"data":[{"id":"msg_idle","type":"idle","outcome":"succeeded"},{"id":"msg_a","type":"assistant","content":[{"type":"text","text":%q}],"cost":0.1,"tokens":{"input":1}},{"id":"msg_notice","type":"synthetic"},{"id":"msg_own","type":"user"}],"cursor":{}}`, fmt.Sprintf("reply%d", messages))
		case strings.HasSuffix(r.URL.Path, "/wait"):
			w.WriteHeader(204)
		case r.URL.Path == "/api/session/ses_root":
			rootReads++
			idle := 1
			if rootReads >= 2 {
				idle = 3
			}
			fmt.Fprintf(w, `{"data":{"id":"ses_root","outcome":"succeeded","time":{"busy":1,"idle":%d}}}`, idle)
		case r.URL.Path == "/api/session/ses_child":
			childReads++
			idle := 0
			if childReads >= 3 {
				idle = 2
			}
			fmt.Fprintf(w, `{"data":{"id":"ses_child","parentID":"ses_root","agent":"explorer","cost":0.4,"tokens":{"input":5,"output":2},"time":{"busy":1,"idle":%d}}}`, idle)
		default:
			http.NotFound(w, r)
		}
	}))
	defer s.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	reply, err := New(Config{URL: s.URL, PollInterval: time.Millisecond}).Send(ctx, Request{SessionID: "ses_root", MessageID: "msg_own"}, func(e Event) error {
		if e.Type != "checkpoint" {
			events = append(events, e)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if childReads < 4 || rootReads < 3 || reply.Text != fmt.Sprintf("reply%d", messages) || reply.Tokens != 8 || reply.Cost < 0.499 || len(events) != 2 || !strings.Contains(string(events[0].Payload), `"parent_id":"ses_root"`) {
		t.Fatalf("reply=%+v reads=%d messages=%d events=%+v", reply, childReads, messages, events)
	}
}

func TestChildApprovalFails(t *testing.T) {
	posted := false
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/session":
			if posted && r.URL.Query().Get("parentID") == "ses_root" {
				fmt.Fprint(w, `{"data":[{"id":"ses_child","parentID":"ses_root"}],"cursor":{}}`)
			} else {
				fmt.Fprint(w, `{"data":[],"cursor":{}}`)
			}
		case strings.HasSuffix(r.URL.Path, "/prompt"):
			posted = true
			fmt.Fprint(w, `{}`)
		case r.URL.Path == "/api/session/ses_child":
			fmt.Fprint(w, `{"data":{"id":"ses_child","parentID":"ses_root","time":{}}}`)
		case r.URL.Path == "/api/session/ses_child/permission":
			fmt.Fprint(w, `{"data":[{"id":"approval"}]}`)
		case strings.HasSuffix(r.URL.Path, "/permission"):
			fmt.Fprint(w, `{"data":[]}`)
		case strings.HasSuffix(r.URL.Path, "/form"):
			fmt.Fprint(w, `{"data":[]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer s.Close()
	_, err := New(Config{URL: s.URL}).Send(context.Background(), Request{SessionID: "ses_root", MessageID: "msg_own"}, nil)
	if err == nil || !strings.Contains(err.Error(), "ses_child requires permission") {
		t.Fatal(err)
	}
}

func TestReusedChildUsageDelta(t *testing.T) {
	posted := false
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/session":
			if r.URL.Query().Get("parentID") == "ses_root" {
				fmt.Fprint(w, `{"data":[{"id":"ses_child","parentID":"ses_root"}],"cursor":{}}`)
			} else {
				fmt.Fprint(w, `{"data":[],"cursor":{}}`)
			}
		case strings.HasSuffix(r.URL.Path, "/prompt"):
			posted = true
			fmt.Fprint(w, `{}`)
		case strings.HasSuffix(r.URL.Path, "/permission"), strings.HasSuffix(r.URL.Path, "/inbox"):
			fmt.Fprint(w, `{"data":[]}`)
		case strings.HasSuffix(r.URL.Path, "/form"):
			fmt.Fprint(w, `{"data":[]}`)
		case strings.HasSuffix(r.URL.Path, "/wait"):
			w.WriteHeader(204)
		case strings.HasSuffix(r.URL.Path, "/message"):
			fmt.Fprint(w, `{"data":[{"id":"msg_idle","type":"idle","outcome":"succeeded"},{"id":"msg_a","type":"assistant","content":[{"type":"text","text":"done"}],"tokens":{"input":1}},{"id":"msg_own","type":"user"}],"cursor":{}}`)
		case r.URL.Path == "/api/session/ses_root":
			fmt.Fprint(w, `{"data":{"id":"ses_root","outcome":"succeeded","time":{"busy":1,"idle":3}}}`)
		case r.URL.Path == "/api/session/ses_child":
			cost, tokens, idle := 1, 10, 1
			if posted {
				cost, tokens, idle = 3, 15, 2
			}
			fmt.Fprintf(w, `{"data":{"id":"ses_child","parentID":"ses_root","cost":%d,"tokens":{"input":%d},"time":{"busy":1,"idle":%d}}}`, cost, tokens, idle)
		default:
			http.NotFound(w, r)
		}
	}))
	defer s.Close()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	reply, err := New(Config{URL: s.URL, PollInterval: time.Millisecond}).Send(ctx, Request{SessionID: "ses_root", MessageID: "msg_own"}, nil)
	if err != nil || reply.Cost != 2 || reply.Tokens != 6 {
		t.Fatalf("reply=%+v err=%v", reply, err)
	}
}

func TestSendForeignQueuedUserFails(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/session":
			fmt.Fprint(w, `{"data":[],"cursor":{}}`)
		case strings.HasSuffix(r.URL.Path, "/prompt"):
			fmt.Fprint(w, `{}`)
		case strings.HasSuffix(r.URL.Path, "/permission"):
			fmt.Fprint(w, `{"data":[]}`)
		case strings.HasSuffix(r.URL.Path, "/inbox"):
			fmt.Fprint(w, `{"data":[{"id":"msg_other","type":"user","payload":{"metadata":{}}}]}`)
		case strings.HasSuffix(r.URL.Path, "/form"):
			fmt.Fprint(w, `{"data":[]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer s.Close()
	_, err := New(Config{URL: s.URL}).Send(context.Background(), Request{SessionID: "ses_root", MessageID: "msg_own"}, nil)
	if err == nil || !strings.Contains(err.Error(), "another user") {
		t.Fatal(err)
	}
}

func TestInterruptRecursiveAndLateChild(t *testing.T) {
	var interrupted []string
	rootCount := 0
	pending, deleted := true, false
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		switch {
		case strings.HasSuffix(p, "/interrupt"):
			id := strings.Split(p, "/")[3]
			interrupted = append(interrupted, id)
			if id == "ses_root" {
				rootCount++
			}
			fmt.Fprint(w, `{}`)
		case p == "/api/session":
			switch r.URL.Query().Get("parentID") {
			case "ses_root":
				if rootCount >= 2 {
					fmt.Fprint(w, `{"data":[{"id":"ses_a","parentID":"ses_root"},{"id":"ses_late","parentID":"ses_root"}],"cursor":{}}`)
				} else {
					fmt.Fprint(w, `{"data":[{"id":"ses_a","parentID":"ses_root"}],"cursor":{}}`)
				}
			case "ses_a":
				fmt.Fprint(w, `{"data":[{"id":"ses_b","parentID":"ses_a"}],"cursor":{}}`)
			default:
				fmt.Fprint(w, `{"data":[],"cursor":{}}`)
			}
		case p == "/api/session/ses_root/inbox" && pending:
			fmt.Fprint(w, `{"data":[{"id":"msg_notice","sessionID":"ses_root","type":"synthetic","payload":{"metadata":{"source":"subagent","childID":"ses_a","agent":"explorer","state":"completed"}}}]}`)
		case p == "/api/session/ses_root/inbox/msg_notice" && r.Method == "DELETE":
			pending = false
			deleted = true
			w.WriteHeader(204)
		case strings.HasSuffix(p, "/inbox"), strings.HasSuffix(p, "/permission"), strings.HasSuffix(p, "/form"):
			fmt.Fprint(w, `{"data":[]}`)
		case strings.HasSuffix(p, "/wait"):
			w.WriteHeader(204)
		case strings.HasPrefix(p, "/api/session/"):
			id := strings.TrimPrefix(p, "/api/session/")
			parent := ""
			if id == "ses_a" || id == "ses_late" {
				parent = "ses_root"
			}
			if id == "ses_b" {
				parent = "ses_a"
			}
			fmt.Fprintf(w, `{"data":{"id":%q,"parentID":%q,"time":{"busy":1,"idle":2}}}`, id, parent)
		default:
			http.NotFound(w, r)
		}
	}))
	defer s.Close()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := New(Config{URL: s.URL, PollInterval: time.Millisecond}).Interrupt(ctx, "ses_root"); err != nil {
		t.Fatal(err)
	}
	got := strings.Join(interrupted, ",")
	if !strings.HasPrefix(got, "ses_root,ses_b,ses_a,ses_root,") || !strings.Contains(got, "ses_late") || rootCount < 4 || !deleted {
		t.Fatal(got)
	}
}

func TestNativeInboxOwnership(t *testing.T) {
	family := familyIndex([]familySession{{ID: "ses_root"}, {ID: "ses_child", ParentID: "ses_root"}, {ID: "ses_grandchild", ParentID: "ses_child"}})
	item := inboxItem{ID: "msg_notice", Type: "synthetic", SessionID: "ses_root"}
	item.Payload.Metadata = map[string]any{"source": "subagent", "childID": "ses_child"}
	if !ownedInbox(item, "ses_root", family) {
		t.Fatal("native completion rejected")
	}
	for _, value := range []any{"ses_grandchild", "ses_foreign", 12} {
		item.Payload.Metadata["childID"] = value
		if ownedInbox(item, "ses_root", family) {
			t.Fatalf("accepted child %v", value)
		}
	}
	item.Payload.Metadata["childID"] = "ses_child"
	item.Payload.Metadata["source"] = "other"
	if ownedInbox(item, "ses_root", family) {
		t.Fatal("accepted foreign source")
	}
}
