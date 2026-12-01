package opencode

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"
)

type message struct {
	ID      string          `json:"id"`
	Type    string          `json:"type"`
	Outcome string          `json:"outcome"`
	Error   json.RawMessage `json:"error"`
	Cost    float64         `json:"cost"`
	Tokens  struct {
		Input     int64 `json:"input"`
		Output    int64 `json:"output"`
		Reasoning int64 `json:"reasoning"`
		Cache     struct {
			Read  int64 `json:"read"`
			Write int64 `json:"write"`
		} `json:"cache"`
	} `json:"tokens"`
	Content []struct {
		Type  string `json:"type"`
		Text  string `json:"text"`
		ID    string `json:"id"`
		Name  string `json:"name"`
		State struct {
			Status  string          `json:"status"`
			Input   json.RawMessage `json:"input"`
			Content json.RawMessage `json:"content"`
			Error   json.RawMessage `json:"error"`
		} `json:"state"`
		Time struct {
			Created   float64 `json:"created"`
			Ran       float64 `json:"ran"`
			Completed float64 `json:"completed"`
		} `json:"time"`
	} `json:"content"`
}
type page struct {
	Data   []json.RawMessage `json:"data"`
	Cursor struct {
		Next string `json:"next"`
	} `json:"cursor"`
}
type inboxItem struct {
	ID      string `json:"id"`
	Payload struct {
		Metadata map[string]any `json:"metadata"`
	} `json:"payload"`
}

func (c *Client) poll(ctx context.Context, method, path string, body any) ([]byte, error) {
	call, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	return c.api(call, method, path, body)
}
func (c *Client) interval() time.Duration {
	d := c.cfg.PollInterval
	if d <= 0 {
		d = 500 * time.Millisecond
	}
	if c.base == nil && d < time.Second {
		d = time.Second
	}
	return d
}
func pause(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}
func (c *Client) inbox(ctx context.Context, base string) ([]inboxItem, error) {
	b, err := c.poll(ctx, "GET", base+"/inbox", nil)
	if err != nil {
		return nil, err
	}
	var items []inboxItem
	if err = decode(b, &items); err != nil {
		return nil, err
	}
	return items, nil
}
func (c *Client) messages(ctx context.Context, base, id string) ([]json.RawMessage, []message, bool, error) {
	path := base + "/message?order=desc&limit=100"
	var raw []json.RawMessage
	var msgs []message
	otherUser := false
	seen := map[string]bool{}
	size := 0
	for {
		b, err := c.poll(ctx, "GET", path, nil)
		if err != nil {
			return nil, nil, false, err
		}
		size += len(b)
		if size > 32<<20 {
			return nil, nil, false, errors.New("OpenCode message history exceeds size limit")
		}
		var p page
		if err = json.Unmarshal(b, &p); err != nil {
			return nil, nil, false, fmt.Errorf("invalid message page: %w", err)
		}
		if p.Data == nil {
			return nil, nil, false, errors.New("invalid OpenCode message page")
		}
		for _, item := range p.Data {
			var m message
			if err = json.Unmarshal(item, &m); err != nil {
				return nil, nil, false, err
			}
			if m.ID == id && m.Type == "user" {
				if otherUser {
					return nil, nil, false, errors.New("another user message appeared after the factory prompt")
				}
				raw = append(raw, item)
				return raw, msgs, true, nil
			}
			if m.Type == "user" {
				otherUser = true
			}
			raw = append(raw, item)
			msgs = append(msgs, m)
		}
		if p.Cursor.Next == "" {
			return raw, msgs, false, nil
		}
		if seen[p.Cursor.Next] {
			return nil, nil, false, errors.New("OpenCode repeated message cursor")
		}
		seen[p.Cursor.Next] = true
		path = base + "/message?cursor=" + url.QueryEscape(p.Cursor.Next)
	}
}
func emitTools(msgs []message, seen map[string]bool, cb func(Event) error) error {
	if cb == nil {
		return nil
	}
	for i := len(msgs) - 1; i >= 0; i-- {
		for _, part := range msgs[i].Content {
			if part.Type != "tool" {
				continue
			}
			key := part.ID + "\x00" + part.State.Status
			if seen[key] {
				continue
			}
			seen[key] = true
			args := part.State.Input
			if len(args) > 4096 {
				args = json.RawMessage(`"[truncated]"`)
			}
			if len(args) == 0 {
				args = json.RawMessage(`null`)
			}
			snippet := string(part.State.Content)
			if part.State.Status == "error" {
				snippet = string(part.State.Error)
			}
			if len(snippet) > 1024 {
				snippet = snippet[:1024]
			}
			duration := part.Time.Completed - part.Time.Ran
			if duration < 0 || part.Time.Completed == 0 || part.Time.Ran == 0 {
				duration = 0
			}
			payload, _ := json.Marshal(map[string]any{"tool": part.Name, "tool_call_id": part.ID, "args": args, "ok": part.State.Status == "completed", "result_snippet": snippet, "duration_ms": duration})
			if err := cb(Event{Type: "tool_call", Name: part.Name, Payload: payload}); err != nil {
				return err
			}
		}
	}
	return nil
}
func (c *Client) Send(ctx context.Context, req Request, cb func(Event) error) (Reply, error) {
	if !sessionID.MatchString(req.SessionID) {
		return Reply{}, errors.New("invalid session ID")
	}
	id := req.MessageID
	var err error
	if id == "" {
		id, err = randomID("msg_sower_")
		if err != nil {
			return Reply{}, err
		}
	}
	if !messageID.MatchString(id) {
		return Reply{}, errors.New("invalid message ID")
	}
	base := "/api/session/" + req.SessionID
	body := map[string]any{"id": id, "text": req.Text, "metadata": map[string]string{"factory": "sower-factory"}}
	_, err = c.poll(ctx, "POST", base+"/prompt", body)
	if err != nil {
		var status *statusError
		if errors.As(err, &status) || ctx.Err() != nil {
			return Reply{}, err
		}
		_, err = c.poll(ctx, "POST", base+"/prompt", body)
		if err != nil {
			return Reply{}, err
		}
	}
	seen := map[string]bool{}
	for {
		var pending []json.RawMessage
		b, e := c.poll(ctx, "GET", base+"/permission", nil)
		if e != nil {
			return Reply{}, e
		}
		if e = decode(b, &pending); e != nil {
			return Reply{}, e
		}
		if len(pending) > 0 {
			return Reply{}, errors.New("OpenCode requires permission approval; factory cannot proceed")
		}
		raw, msgs, found, e := c.messages(ctx, base, id)
		if e != nil {
			return Reply{}, e
		}
		if found {
			if e = emitTools(msgs, seen, cb); e != nil {
				cancelCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				interruptErr := c.Interrupt(cancelCtx, req.SessionID)
				cancel()
				if interruptErr != nil {
					return Reply{}, errors.Join(e, fmt.Errorf("could not confirm OpenCode interruption: %w", interruptErr))
				}
				return Reply{}, e
			}
			var idle *message
			for i := range msgs {
				if msgs[i].Type == "idle" {
					idle = &msgs[i]
					break
				}
			}
			if idle != nil {
				if idle.Outcome != "succeeded" {
					return Reply{}, fmt.Errorf("OpenCode session %s: %s", idle.Outcome, string(idle.Error))
				}
				items, e := c.inbox(ctx, base)
				if e != nil {
					return Reply{}, e
				}
				if len(items) == 0 {
					waitCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
					_, e = c.api(waitCtx, "POST", "/api/experimental/session/"+req.SessionID+"/wait", nil)
					cancel()
					if e == nil {
						var state struct {
							Outcome string `json:"outcome"`
						}
						b, e = c.poll(ctx, "GET", base, nil)
						if e != nil {
							return Reply{}, e
						}
						if e = decode(b, &state); e != nil {
							return Reply{}, e
						}
						if state.Outcome != "succeeded" {
							return Reply{}, fmt.Errorf("OpenCode session outcome %q", state.Outcome)
						}
						var reply Reply
						for _, m := range msgs {
							if m.Type != "assistant" {
								continue
							}
							reply.Cost += m.Cost
							reply.Tokens += m.Tokens.Input + m.Tokens.Output + m.Tokens.Reasoning + m.Tokens.Cache.Read + m.Tokens.Cache.Write
							if reply.Text == "" {
								var texts []string
								for _, p := range m.Content {
									if p.Type == "text" {
										texts = append(texts, p.Text)
									}
								}
								reply.Text = strings.Join(texts, "")
							}
							if len(m.Error) > 0 && string(m.Error) != "null" {
								return Reply{}, fmt.Errorf("OpenCode assistant error: %s", m.Error)
							}
						}
						reply.Raw, _ = json.Marshal(raw)
						return reply, nil
					}
					if ctx.Err() != nil {
						return Reply{}, ctx.Err()
					}
					if !errors.Is(e, context.DeadlineExceeded) {
						return Reply{}, e
					}
				}
			}
		}
		if e = pause(ctx, c.interval()); e != nil {
			return Reply{}, e
		}
	}
}

func (c *Client) Interrupt(ctx context.Context, id string) error {
	if !sessionID.MatchString(id) {
		return errors.New("invalid session ID")
	}
	base := "/api/session/" + id
	for {
		_, err := c.poll(ctx, "POST", base+"/interrupt?resume=false", nil)
		var status *statusError
		if errors.As(err, &status) && status.code == 404 {
			return nil
		}
		if err != nil {
			return err
		}
		items, err := c.inbox(ctx, base)
		if errors.As(err, &status) && status.code == 404 {
			return nil
		}
		if err != nil {
			return err
		}
		for _, item := range items {
			if item.Payload.Metadata["factory"] != "sower-factory" || !messageID.MatchString(item.ID) {
				return errors.New("OpenCode inbox contains unowned pending input; cannot confirm cancellation")
			}
			if _, err = c.poll(ctx, "DELETE", base+"/inbox/"+item.ID, nil); err != nil {
				return err
			}
		}
		waitCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		_, err = c.api(waitCtx, "POST", "/api/experimental/session/"+id+"/wait", nil)
		cancel()
		if err == nil {
			var state struct {
				ID   string `json:"id"`
				Time struct {
					Busy float64 `json:"busy"`
					Idle float64 `json:"idle"`
				} `json:"time"`
			}
			b, stateErr := c.poll(ctx, "GET", base, nil)
			if errors.As(stateErr, &status) && status.code == 404 {
				return nil
			}
			if stateErr != nil {
				return stateErr
			}
			if stateErr = decode(b, &state); stateErr != nil {
				return stateErr
			}
			if state.ID != id {
				return errors.New("OpenCode returned unexpected session ID")
			}
			items, err = c.inbox(ctx, base)
			if err != nil {
				return err
			}
			if len(items) == 0 && state.Time.Busy <= state.Time.Idle {
				return nil
			}
		} else if !errors.Is(err, context.DeadlineExceeded) {
			return err
		}
		if err = pause(ctx, c.interval()); err != nil {
			return err
		}
	}
}
