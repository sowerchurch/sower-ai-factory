package opencode

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

const questionJSON = `{"id":"frm_q","sessionID":%q,"title":"Question","metadata":{"kind":"question","tool":{"messageID":"msg_a","id":"tool_1"}},"fields":[{"key":"q0","type":"string","title":"Choose","required":true,"custom":false,"options":[{"value":"simple","label":"Simple"},{"value":"complex","label":"Complex"}]}]}`

func TestQuestionValidation(t *testing.T) {
	var f Form
	if err := json.Unmarshal([]byte(fmt.Sprintf(questionJSON, "ses_root")), &f); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		answer map[string]any
		valid  bool
	}{
		{map[string]any{"q0": "simple"}, true}, {map[string]any{"q0": "other"}, false}, {map[string]any{"q0": ""}, false}, {map[string]any{}, false}, {map[string]any{"q0": 12}, false}, {map[string]any{"q0": "simple", "extra": "x"}, false},
	} {
		if (ValidateFormAnswer(f, tc.answer) == nil) != tc.valid {
			t.Fatalf("answer=%v valid=%v", tc.answer, tc.valid)
		}
	}
	f.Fields[0].Custom = true
	if err := ValidateFormAnswer(f, map[string]any{"q0": "custom"}); err != nil {
		t.Fatal(err)
	}
	min, max := 1, 2
	f.Fields[0] = FormField{Key: "q0", Type: "multiselect", Required: true, Options: []FormOption{{Value: "a"}, {Value: "b"}}, MinItems: &min, MaxItems: &max}
	for _, tc := range []struct {
		value any
		valid bool
	}{{[]any{"a", "b"}, true}, {[]string{"a"}, true}, {[]any{}, false}, {[]any{"x"}, false}, {[]any{"a", 2}, false}, {[]any{"a", "b", "a"}, false}, {[]string(nil), false}} {
		if (ValidateFormAnswer(f, map[string]any{"q0": tc.value}) == nil) != tc.valid {
			t.Fatalf("value=%v valid=%v", tc.value, tc.valid)
		}
	}
	f.Fields[0] = FormField{Key: "q0", Type: "string", MinLength: &min, MaxLength: &max}
	if err := ValidateFormAnswer(f, map[string]any{"q0": "😀"}); err != nil {
		t.Fatal(err)
	}
	if err := ValidateFormAnswer(f, map[string]any{"q0": "😀x"}); err == nil {
		t.Fatal("UTF-16 max length not enforced")
	}
	for _, field := range []string{`{"key":"q0","type":"external","url":"https://x"}`, `{"key":"q0","type":"string","hidden":true}`, `{"key":"q0","type":"string","when":[]}`, `{"key":"q0","type":"string","pattern":"x"}`, `{"key":"q0","type":"string","newConstraint":true}`} {
		var bad Form
		data := fmt.Sprintf(`{"id":"frm_q","sessionID":"ses_root","title":"x","metadata":{"kind":"question"},"fields":[%s]}`, field)
		err := json.Unmarshal([]byte(data), &bad)
		if err == nil {
			err = ValidateFormAnswer(bad, map[string]any{"q0": "x"})
		}
		if err == nil {
			t.Fatalf("accepted %s", field)
		}
	}
}

func TestAnswerFormPendingAndStale(t *testing.T) {
	pending, status, posts := true, 200, 0
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/session/ses_root/form":
			if pending {
				fmt.Fprintf(w, `{"data":[%s]}`, fmt.Sprintf(questionJSON, "ses_root"))
			} else {
				fmt.Fprint(w, `{"data":[]}`)
			}
		case r.URL.Path == "/api/session/ses_root/form/frm_q/reply":
			posts++
			var body struct {
				Answer map[string]any `json:"answer"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Answer["q0"] != "simple" {
				t.Errorf("body=%+v err=%v", body, err)
			}
			w.WriteHeader(status)
		default:
			http.NotFound(w, r)
		}
	}))
	defer s.Close()
	c := New(Config{URL: s.URL})
	ctx := context.Background()
	if err := c.AnswerForm(ctx, "ses_root", "frm_q", map[string]any{"q0": "bad"}); err == nil || posts != 0 {
		t.Fatalf("err=%v posts=%d", err, posts)
	}
	if err := c.AnswerForm(ctx, "ses_root", "frm_q", map[string]any{"q0": "simple"}); err != nil || posts != 1 {
		t.Fatalf("err=%v posts=%d", err, posts)
	}
	status = 409
	if err := c.AnswerForm(ctx, "ses_root", "frm_q", map[string]any{"q0": "simple"}); !errors.Is(err, ErrFormStale) {
		t.Fatal(err)
	}
	status = 404
	if err := c.AnswerForm(ctx, "ses_root", "frm_q", map[string]any{"q0": "simple"}); !errors.Is(err, ErrFormStale) {
		t.Fatal(err)
	}
	pending = false
	if err := c.AnswerForm(ctx, "ses_root", "frm_q", map[string]any{"q0": "simple"}); !errors.Is(err, ErrFormStale) {
		t.Fatal(err)
	}
}

func TestFormsRejectForeignOrUnsupported(t *testing.T) {
	response := ""
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, response) }))
	defer s.Close()
	c := New(Config{URL: s.URL})
	for _, form := range []string{
		fmt.Sprintf(questionJSON, "ses_other"),
		strings.Replace(fmt.Sprintf(questionJSON, "ses_root"), `"kind":"question"`, `"kind":"external"`, 1),
		strings.Replace(fmt.Sprintf(questionJSON, "ses_root"), `"required":true`, `"required":true,"unknownConstraint":true`, 1),
	} {
		response = fmt.Sprintf(`{"data":[%s]}`, form)
		if _, err := c.Forms(context.Background(), "ses_root"); err == nil {
			t.Fatalf("accepted %s", form)
		}
	}
}

func TestSendQuestionWhileBusy(t *testing.T) {
	for _, owner := range []string{"ses_root", "ses_child"} {
		t.Run(owner, func(t *testing.T) {
			posted, pending, prompts := false, true, 0
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				p := r.URL.Path
				switch {
				case p == "/api/session":
					if posted && owner == "ses_child" && r.URL.Query().Get("parentID") == "ses_root" {
						fmt.Fprint(w, `{"data":[{"id":"ses_child","parentID":"ses_root","agent":"explorer"}],"cursor":{}}`)
					} else {
						fmt.Fprint(w, `{"data":[],"cursor":{}}`)
					}
				case strings.HasSuffix(p, "/prompt"):
					posted = true
					prompts++
					fmt.Fprint(w, `{}`)
				case p == "/api/session/"+owner+"/form":
					if pending {
						fmt.Fprintf(w, `{"data":[%s]}`, fmt.Sprintf(questionJSON, owner))
					} else {
						fmt.Fprint(w, `{"data":[]}`)
					}
				case p == "/api/session/"+owner+"/form/frm_q/reply":
					var body struct {
						Answer map[string]any `json:"answer"`
					}
					json.NewDecoder(r.Body).Decode(&body)
					if body.Answer["q0"] != "simple" {
						t.Errorf("wrong answer %+v", body)
					}
					pending = false
					fmt.Fprint(w, `{}`)
				case strings.HasSuffix(p, "/form"), strings.HasSuffix(p, "/permission"), strings.HasSuffix(p, "/inbox"):
					fmt.Fprint(w, `{"data":[]}`)
				case strings.HasSuffix(p, "/message"):
					if pending {
						t.Error("waited for completion before handling question")
					}
					fmt.Fprint(w, `{"data":[{"id":"msg_idle","type":"idle","outcome":"succeeded"},{"id":"msg_a","type":"assistant","content":[{"type":"text","text":"done"}]},{"id":"msg_own","type":"user"}],"cursor":{}}`)
				case strings.HasSuffix(p, "/wait"):
					w.WriteHeader(204)
				case p == "/api/session/ses_child":
					if pending {
						fmt.Fprint(w, `{"data":{"id":"ses_child","parentID":"ses_root","time":{"busy":2,"idle":1}}}`)
					} else {
						fmt.Fprint(w, `{"data":{"id":"ses_child","parentID":"ses_root","time":{"busy":1,"idle":2}}}`)
					}
				case p == "/api/session/ses_root":
					fmt.Fprint(w, `{"data":{"id":"ses_root","outcome":"succeeded","time":{"busy":1,"idle":3}}}`)
				default:
					http.NotFound(w, r)
				}
			}))
			defer s.Close()
			c := New(Config{URL: s.URL, PollInterval: time.Millisecond})
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			questions := 0
			reply, err := c.Send(ctx, Request{SessionID: "ses_root", MessageID: "msg_own"}, func(event Event) error {
				if event.Type != "question" {
					return nil
				}
				questions++
				if !pending {
					t.Error("question already completed")
				}
				var f Form
				if err := json.Unmarshal(event.Payload, &f); err != nil {
					return err
				}
				if f.SessionID != owner {
					t.Errorf("owner=%s", f.SessionID)
				}
				return c.AnswerForm(ctx, f.SessionID, f.ID, map[string]any{"q0": "simple"})
			})
			if err != nil || reply.Text != "done" || questions != 1 || prompts != 1 {
				t.Fatalf("reply=%+v questions=%d prompts=%d err=%v", reply, questions, prompts, err)
			}
		})
	}
}

func TestQuestionCallbackRequiredAndNoop(t *testing.T) {
	for _, callback := range []func(Event) error{nil, func(Event) error { return nil }} {
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.URL.Path == "/api/session":
				fmt.Fprint(w, `{"data":[],"cursor":{}}`)
			case strings.HasSuffix(r.URL.Path, "/prompt"):
				fmt.Fprint(w, `{}`)
			case strings.HasSuffix(r.URL.Path, "/permission"):
				fmt.Fprint(w, `{"data":[]}`)
			case strings.HasSuffix(r.URL.Path, "/form"):
				fmt.Fprintf(w, `{"data":[%s]}`, fmt.Sprintf(questionJSON, "ses_root"))
			default:
				http.NotFound(w, r)
			}
		}))
		_, err := New(Config{URL: s.URL}).Send(context.Background(), Request{SessionID: "ses_root", MessageID: "msg_own"}, callback)
		s.Close()
		if err == nil || !strings.Contains(err.Error(), "question") {
			t.Fatal(err)
		}
	}
}

func TestInterruptCancelsOnlyOwnedQuestions(t *testing.T) {
	for _, foreign := range []bool{false, true} {
		t.Run(fmt.Sprint(foreign), func(t *testing.T) {
			pending, deleted, stoppedChild := true, false, false
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				p := r.URL.Path
				switch {
				case p == "/api/session":
					if r.URL.Query().Get("parentID") == "ses_root" {
						fmt.Fprint(w, `{"data":[{"id":"ses_child","parentID":"ses_root"}],"cursor":{}}`)
					} else {
						fmt.Fprint(w, `{"data":[],"cursor":{}}`)
					}
				case strings.HasSuffix(p, "/interrupt"):
					if strings.Contains(p, "ses_child") {
						stoppedChild = true
					}
					fmt.Fprint(w, `{}`)
				case p == "/api/session/ses_child/form":
					if pending {
						q := fmt.Sprintf(questionJSON, "ses_child")
						if foreign {
							q = strings.Replace(q, `"kind":"question"`, `"kind":"external"`, 1)
						}
						fmt.Fprintf(w, `{"data":[%s]}`, q)
					} else {
						fmt.Fprint(w, `{"data":[]}`)
					}
				case p == "/api/session/ses_child/form/frm_q" && r.Method == "DELETE":
					deleted = true
					pending = false
					w.WriteHeader(204)
				case strings.HasSuffix(p, "/form"), strings.HasSuffix(p, "/inbox"), strings.HasSuffix(p, "/permission"):
					fmt.Fprint(w, `{"data":[]}`)
				case strings.HasSuffix(p, "/wait"):
					w.WriteHeader(204)
				case p == "/api/session/ses_root":
					fmt.Fprint(w, `{"data":{"id":"ses_root","time":{"busy":1,"idle":2}}}`)
				case p == "/api/session/ses_child":
					fmt.Fprint(w, `{"data":{"id":"ses_child","parentID":"ses_root","time":{"busy":1,"idle":2}}}`)
				default:
					http.NotFound(w, r)
				}
			}))
			defer s.Close()
			err := New(Config{URL: s.URL, PollInterval: time.Millisecond}).Interrupt(context.Background(), "ses_root")
			if !stoppedChild || (!foreign && (err != nil || !deleted)) || (foreign && (err == nil || deleted)) {
				t.Fatalf("err=%v deleted=%v stopped=%v", err, deleted, stoppedChild)
			}
		})
	}
}
