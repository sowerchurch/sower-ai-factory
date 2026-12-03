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
	ID       string          `json:"id"`
	Type     string          `json:"type"`
	Outcome  string          `json:"outcome"`
	Error    json.RawMessage `json:"error"`
	Text     *string         `json:"text"`
	Metadata map[string]any  `json:"metadata"`
	Retry    *struct {
		Attempt int   `json:"attempt"`
		At      int64 `json:"at"`
		Error   struct {
			Type   string `json:"type"`
			Status int    `json:"status"`
		} `json:"error"`
	} `json:"retry"`
	Cost   float64 `json:"cost"`
	Tokens struct {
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
	ID        string `json:"id"`
	Type      string `json:"type"`
	SessionID string `json:"sessionID"`
	Payload   struct {
		Text     *string        `json:"text"`
		Metadata map[string]any `json:"metadata"`
	} `json:"payload"`
}

// promptPresent reads the inbox first: an item delivered between reads appears in history.
func (c *Client) promptPresent(ctx context.Context, base, id, text string) (bool, bool, error) {
	items, err := c.inbox(ctx, base)
	if err != nil {
		return false, false, err
	}
	pending := false
	for _, item := range items {
		if item.Type != "user" || item.ID != id || item.SessionID != "" && item.SessionID != strings.TrimPrefix(base, "/api/session/") || item.Payload.Metadata["factory"] != "sower-factory" || item.Payload.Text == nil || *item.Payload.Text != text {
			return false, false, errors.New("OpenCode inbox contains conflicting input")
		}
		if pending {
			return false, false, errors.New("OpenCode inbox contains duplicate prompt")
		}
		pending = true
	}
	raw, msgs, found, err := c.messages(ctx, base, id)
	if err != nil {
		return false, false, err
	}
	if found {
		var original message
		if err := json.Unmarshal(raw[len(raw)-1], &original); err != nil {
			return false, false, err
		}
		if original.Metadata["factory"] != "sower-factory" || original.Text == nil || *original.Text != text {
			return false, false, errors.New("OpenCode existing prompt ownership or text mismatch")
		}
		return true, false, nil
	}
	if !pending {
		for _, m := range msgs {
			if m.Type == "user" {
				return false, false, errors.New("cannot establish absent prompt with other user messages")
			}
		}
	}
	return pending, pending, nil
}

func (c *Client) wakePending(ctx context.Context, base, sid, id, text string) error {
	wake := func(ctx context.Context) error {
		present, pending, err := c.promptPresent(ctx, base, id, text)
		if err != nil {
			return err
		}
		if !present {
			return errors.New("pending OpenCode prompt disappeared")
		}
		if !pending {
			return nil
		}
		state, err := c.state(ctx, familySession{ID: sid})
		if err != nil {
			return err
		}
		if state.Time.Busy > state.Time.Idle {
			return nil
		}
		_, err = c.poll(ctx, "PATCH", base+"/inbox/"+id, map[string]string{"delivery": "steer"})
		var status *statusError
		if errors.As(err, &status) && (status.code == 404 || status.code == 409) {
			present, pending, lookupErr := c.promptPresent(ctx, base, id, text)
			if lookupErr != nil {
				return lookupErr
			}
			if present && !pending {
				return nil
			}
			return fmt.Errorf("cannot wake pending OpenCode prompt: %w", err)
		}
		return err
	}
	err := wake(ctx)
	if !Transient(err) || ctx.Err() != nil || ctx.Value(noNestedRetryKey{}) != nil {
		return err
	}
	first := err
	return c.retry(ctx, func() error {
		if first != nil {
			err := first
			first = nil
			return err
		}
		return wake(context.WithValue(ctx, noNestedRetryKey{}, true))
	})
}

func ownedInbox(item inboxItem, parent string, family map[string]familySession) bool {
	if !messageID.MatchString(item.ID) || (item.SessionID != "" && item.SessionID != parent) {
		return false
	}
	if item.Type != "synthetic" {
		return item.Payload.Metadata["factory"] == "sower-factory"
	}
	// Other synthetic inputs have no verified child ownership; never delete them.
	if item.Payload.Metadata["source"] != "subagent" {
		return false
	}
	id, ok := item.Payload.Metadata["childID"].(string)
	child, found := family[id]
	return ok && found && child.ParentID == parent
}

func (c *Client) poll(ctx context.Context, method, path string, body any) ([]byte, error) {
	if method == "GET" {
		return c.api(ctx, method, path, body)
	}
	timeout := c.pollTimeout
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	call, cancel := context.WithTimeout(ctx, timeout)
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
	if items == nil {
		return nil, errors.New("invalid OpenCode inbox response")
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

type providerRetry struct {
	attempt int
	at      int64
}

func observeProvider(observer func(ConnectionEvent) error, source string, msgs []message, waiting map[string]providerRetry) error {
	for i := range msgs {
		m := &msgs[i]
		if m.Type == "idle" {
			if m.Outcome == "succeeded" {
				return clearProvider(observer, source, waiting)
			}
			return nil
		}
		if m.Type != "assistant" {
			continue
		}
		if m.Retry == nil {
			if len(m.Error) != 0 && string(m.Error) != "null" {
				return nil
			}
			return clearProvider(observer, source, waiting)
		}
		r := m.Retry
		if r.Attempt <= 0 || r.At <= 0 {
			return errors.New("invalid OpenCode provider retry")
		}
		current := providerRetry{attempt: r.Attempt, at: r.At}
		if previous, ok := waiting[source]; !ok || previous != current {
			if observer != nil {
				if err := observer(ConnectionEvent{Source: source, Waiting: true, Attempt: r.Attempt, RetryAt: time.UnixMilli(r.At), Error: "OpenCode provider retry"}); err != nil {
					return &observerError{err}
				}
			}
			waiting[source] = current
		}
		return nil
	}
	return nil
}

func clearProvider(observer func(ConnectionEvent) error, source string, waiting map[string]providerRetry) error {
	if _, ok := waiting[source]; ok {
		if observer != nil {
			if err := observer(ConnectionEvent{Source: source}); err != nil {
				return &observerError{err}
			}
		}
		delete(waiting, source)
	}
	return nil
}

func (c *Client) childProviderMessages(ctx context.Context, id string) ([]message, error) {
	b, err := c.poll(ctx, "GET", "/api/session/"+id+"/message?order=desc&limit=100", nil)
	if err != nil {
		return nil, err
	}
	var p page
	if err = json.Unmarshal(b, &p); err != nil || p.Data == nil {
		return nil, errors.New("invalid OpenCode child message page")
	}
	msgs := make([]message, 0, len(p.Data))
	for _, raw := range p.Data {
		var m message
		if err = json.Unmarshal(raw, &m); err != nil {
			return nil, fmt.Errorf("invalid OpenCode child message: %w", err)
		}
		msgs = append(msgs, m)
	}
	return msgs, nil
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
	if req.Resume && (req.MessageID == "" || req.Text == "") {
		return Reply{}, errors.New("resume requires the original message ID and text")
	}
	base := "/api/session/" + req.SessionID
	initial, err := c.family(ctx, req.SessionID)
	if err != nil {
		return Reply{}, err
	}
	baseline := map[string]familySession{}
	if req.Resume {
		if len(req.FamilyBaseline) == 0 {
			if len(initial) > 1 {
				return Reply{}, errors.New("cannot resume child usage without family baseline")
			}
		} else {
			if err := json.Unmarshal(req.FamilyBaseline, &baseline); err != nil || baseline == nil || len(baseline) > 1000 {
				return Reply{}, errors.New("invalid family baseline")
			}
			current := familyIndex(initial)
			for id, child := range baseline {
				actual, ok := current[id]
				if !ok || id == req.SessionID || id != child.ID || child.ParentID != actual.ParentID {
					return Reply{}, errors.New("family baseline identity or parent mismatch")
				}
			}
		}
	} else {
		for _, child := range initial[1:] {
			child, err = c.state(ctx, child)
			if err != nil {
				return Reply{}, err
			}
			baseline[child.ID] = child
		}
		if cb != nil {
			checkpoint, err := json.Marshal(baseline)
			if err != nil {
				return Reply{}, err
			}
			if err = cb(Event{Type: "checkpoint", Name: "family_baseline", Payload: checkpoint}); err != nil {
				return Reply{}, err
			}
		}
	}
	body := map[string]any{"id": id, "text": req.Text, "metadata": map[string]string{"factory": "sower-factory"}}
	present := false
	if req.Resume {
		var pending bool
		present, pending, err = c.promptPresent(ctx, base, id, req.Text)
		if err != nil {
			return Reply{}, err
		}
		if pending {
			if err := c.wakePending(ctx, base, req.SessionID, id, req.Text); err != nil {
				return Reply{}, err
			}
		}
	}
	if !present {
		_, err = c.poll(ctx, "POST", base+"/prompt", body)
		if err != nil && Transient(err) && ctx.Err() == nil {
			first := err
			err = c.retry(ctx, func() error {
				if first != nil {
					err := first
					first = nil
					return err
				}
				reconcileCtx := context.WithValue(ctx, noNestedRetryKey{}, true)
				present, pending, err := c.promptPresent(reconcileCtx, base, id, req.Text)
				if err != nil {
					return err
				}
				if present {
					if pending {
						return c.wakePending(reconcileCtx, base, req.SessionID, id, req.Text)
					}
					return nil
				}
				_, err = c.poll(ctx, "POST", base+"/prompt", body)
				return err
			})
		}
		if err != nil {
			return Reply{}, err
		}
	}
	seen := map[string]bool{}
	seenChildren := map[string]string{}
	providerWaiting := map[string]providerRetry{}
	observer, _ := ctx.Value(connectionObserverKey{}).(func(ConnectionEvent) error)
	questionCB := cb
	if cb != nil {
		questionCB = func(event Event) error {
			if err := cb(event); err != nil {
				if suspended, _ := ctx.Value(suspendKey{}).(func() bool); suspended != nil && suspended() {
					return err
				}
				cancelCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				interruptErr := c.Interrupt(cancelCtx, req.SessionID)
				cancel()
				if interruptErr != nil {
					return errors.Join(err, fmt.Errorf("could not confirm OpenCode interruption: %w", interruptErr))
				}
				return err
			}
			return nil
		}
	}
sendLoop:
	for {
		e := c.approvals(ctx, req.SessionID)
		if e != nil {
			return Reply{}, e
		}
		family, e := c.family(ctx, req.SessionID)
		if e != nil {
			return Reply{}, e
		}
		if observer != nil {
			current := familyIndex(family)
			for source := range providerWaiting {
				if strings.HasPrefix(source, "provider:") {
					if _, ok := current[strings.TrimPrefix(source, "provider:")]; !ok {
						if e = clearProvider(observer, source, providerWaiting); e != nil {
							return Reply{}, e
						}
					}
				}
			}
		}
		handled, e := c.questions(ctx, req.SessionID, questionCB)
		if e != nil {
			return Reply{}, e
		}
		if handled {
			continue
		}
		familyIdle := true
		var childCost float64
		var childTokens int64
		var newestChildIdle float64
		for i, child := range family[1:] {
			child, e = c.state(ctx, child)
			if e != nil {
				return Reply{}, e
			}
			family[i+1] = child
			handled, e = c.questions(ctx, child.ID, questionCB)
			if e != nil {
				return Reply{}, e
			}
			if handled {
				continue sendLoop
			}
			if e = c.approvals(ctx, child.ID); e != nil {
				return Reply{}, e
			}
			items, err := c.inbox(ctx, "/api/session/"+child.ID)
			if err != nil {
				return Reply{}, err
			}
			status := "idle"
			if child.Time.Busy > child.Time.Idle || len(items) != 0 {
				status = "busy"
				familyIdle = false
			}
			source := "provider:" + child.ID
			_, wasWaiting := providerWaiting[source]
			if observer != nil && (status == "busy" || wasWaiting) {
				childMessages, err := c.childProviderMessages(ctx, child.ID)
				if err != nil {
					return Reply{}, err
				}
				if err = observeProvider(observer, source, childMessages, providerWaiting); err != nil {
					return Reply{}, err
				}
				if status == "idle" && child.Outcome == "succeeded" {
					if err = clearProvider(observer, source, providerWaiting); err != nil {
						return Reply{}, err
					}
				}
			}
			if cb != nil && seenChildren[child.ID] != status {
				payload, _ := json.Marshal(map[string]string{"session_id": child.ID, "parent_id": child.ParentID, "agent": child.Agent, "status": status})
				if e = cb(Event{Type: "child_session", Name: child.Agent, Payload: payload}); e != nil {
					cancelCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
					interruptErr := c.Interrupt(cancelCtx, req.SessionID)
					cancel()
					if interruptErr != nil {
						return Reply{}, errors.Join(e, fmt.Errorf("could not confirm OpenCode interruption: %w", interruptErr))
					}
					return Reply{}, e
				}
				seenChildren[child.ID] = status
			}
			old, existed := baseline[child.ID]
			if !existed || child.Time != old.Time || child.Cost != old.Cost || child.tokens() != old.tokens() {
				if child.Time.Idle > newestChildIdle {
					newestChildIdle = child.Time.Idle
				}
			}
			if child.Cost < old.Cost || child.tokens() < old.tokens() {
				return Reply{}, errors.New("OpenCode child usage decreased during send")
			}
			childCost += child.Cost - old.Cost
			childTokens += child.tokens() - old.tokens()
		}
		rootInbox, e := c.inbox(ctx, base)
		if e != nil {
			return Reply{}, e
		}
		for _, item := range rootInbox {
			if item.Type == "user" && (item.ID != id || item.Payload.Metadata["factory"] != "sower-factory") {
				return Reply{}, errors.New("OpenCode inbox contains another user input")
			}
		}
		if len(rootInbox) == 1 {
			item := rootInbox[0]
			if item.Type == "user" && item.ID == id && item.Payload.Metadata["factory"] == "sower-factory" {
				if item.Payload.Text == nil || *item.Payload.Text != req.Text || item.SessionID != "" && item.SessionID != req.SessionID {
					return Reply{}, errors.New("OpenCode pending prompt ownership or text mismatch")
				}
				if e = c.wakePending(ctx, base, req.SessionID, id, req.Text); e != nil {
					return Reply{}, e
				}
			}
		}
		raw, msgs, found, e := c.messages(ctx, base, id)
		if e != nil {
			return Reply{}, e
		}
		if found {
			if e = observeProvider(observer, "provider", msgs, providerWaiting); e != nil {
				return Reply{}, e
			}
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
				if len(rootInbox) == 0 && familyIdle {
					waitCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
					_, e = c.api(waitCtx, "POST", "/api/experimental/session/"+req.SessionID+"/wait", nil)
					cancel()
					if e == nil {
						state, e := c.state(ctx, family[0])
						if e != nil {
							return Reply{}, e
						}
						if state.Time.Busy > state.Time.Idle {
							continue
						}
						if state.Time.Idle < newestChildIdle {
							continue
						}
						if state.Outcome != "succeeded" {
							return Reply{}, fmt.Errorf("OpenCode session outcome %q", state.Outcome)
						}
						// The parent may change while waiting; refresh its final reply.
						raw, msgs, found, e = c.messages(ctx, base, id)
						if e != nil {
							return Reply{}, e
						}
						if !found || len(msgs) == 0 || msgs[0].Type != "idle" {
							continue
						}
						if msgs[0].Outcome != "succeeded" {
							return Reply{}, fmt.Errorf("OpenCode session %s: %s", msgs[0].Outcome, string(msgs[0].Error))
						}
						if e = emitTools(msgs, seen, cb); e != nil {
							cancelCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
							interruptErr := c.Interrupt(cancelCtx, req.SessionID)
							cancel()
							if interruptErr != nil {
								return Reply{}, errors.Join(e, fmt.Errorf("could not confirm OpenCode interruption: %w", interruptErr))
							}
							return Reply{}, e
						}
						// Re-discover after waiting: a child may have been launched during the wait.
						latest, err := c.family(ctx, req.SessionID)
						if err != nil {
							return Reply{}, err
						}
						if len(latest) != len(family) {
							continue
						}
						changed := false
						previous := familyIndex(family)
						for i := 1; i < len(latest); i++ {
							prior, ok := previous[latest[i].ID]
							if !ok || prior.ParentID != latest[i].ParentID {
								changed = true
								break
							}
							s, err := c.state(ctx, latest[i])
							if err != nil {
								return Reply{}, err
							}
							if err = c.approvals(ctx, s.ID); err != nil {
								return Reply{}, err
							}
							items, err := c.inbox(ctx, "/api/session/"+s.ID)
							if err != nil {
								return Reply{}, err
							}
							if s.Time.Busy > s.Time.Idle || s.Time != prior.Time || len(items) != 0 || s.Cost != prior.Cost || s.tokens() != prior.tokens() {
								changed = true
								break
							}
						}
						if changed {
							continue
						}
						items, e := c.inbox(ctx, base)
						if e != nil {
							return Reply{}, e
						}
						if len(items) != 0 {
							continue
						}
						if e = c.approvals(ctx, req.SessionID); e != nil {
							return Reply{}, e
						}
						for _, session := range latest {
							forms, err := c.Forms(ctx, session.ID)
							if err != nil {
								return Reply{}, err
							}
							if len(forms) != 0 {
								continue sendLoop
							}
							if session.ID != req.SessionID {
								current, err := c.state(ctx, session)
								if err != nil {
									return Reply{}, err
								}
								prior := previous[session.ID]
								if current.Time.Busy > current.Time.Idle || current.Time != prior.Time {
									continue sendLoop
								}
							}
						}
						root, e := c.state(ctx, family[0])
						if e != nil {
							return Reply{}, e
						}
						if root.Time.Busy > root.Time.Idle || root.Time.Busy != state.Time.Busy || root.Time.Idle != state.Time.Idle {
							continue
						}
						var reply Reply
						reply.Cost = childCost
						reply.Tokens = childTokens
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
					if Transient(e) && !errors.Is(e, context.DeadlineExceeded) {
						first := e
						e = c.retry(ctx, func() error {
							if first != nil {
								err := first
								first = nil
								return err
							}
							waitCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
							defer cancel()
							_, err := c.api(waitCtx, "POST", "/api/experimental/session/"+req.SessionID+"/wait", nil)
							if errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil {
								return nil
							}
							return err
						})
						if e != nil {
							return Reply{}, e
						}
						continue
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
		family, err := c.family(ctx, id)
		if err != nil {
			return err
		}
		var stopErr error
		index := familyIndex(family)
		for i := len(family) - 1; i >= 0; i-- {
			childBase := "/api/session/" + family[i].ID
			if i != 0 {
				if _, err = c.poll(ctx, "POST", childBase+"/interrupt?resume=false", nil); err != nil {
					stopErr = errors.Join(stopErr, err)
				}
			}
			if err = c.cancelForms(ctx, family[i].ID); err != nil {
				stopErr = errors.Join(stopErr, err)
			}
			items, err := c.inbox(ctx, childBase)
			if err != nil {
				stopErr = errors.Join(stopErr, err)
				continue
			}
			for _, item := range items {
				if !ownedInbox(item, family[i].ID, index) {
					stopErr = errors.Join(stopErr, errors.New("OpenCode inbox contains unowned pending input; cannot confirm cancellation"))
					continue
				}
				if _, err = c.poll(ctx, "DELETE", childBase+"/inbox/"+item.ID, nil); err != nil {
					stopErr = errors.Join(stopErr, err)
				}
			}
		}
		if _, err = c.poll(ctx, "POST", base+"/interrupt?resume=false", nil); err != nil {
			stopErr = errors.Join(stopErr, err)
		}
		if stopErr != nil {
			return stopErr
		}
		waitCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		_, err = c.api(waitCtx, "POST", "/api/experimental/session/"+id+"/wait", nil)
		cancel()
		if err == nil {
			latest, err := c.family(ctx, id)
			if err != nil {
				return err
			}
			idle := len(latest) == len(family)
			previous := familyIndex(family)
			latestIndex := familyIndex(latest)
			for i, session := range latest {
				prior, ok := previous[session.ID]
				if !ok || prior.ParentID != session.ParentID {
					idle = false
				}
				state, err := c.state(ctx, session)
				if err != nil {
					return err
				}
				if err = c.approvals(ctx, session.ID); err != nil {
					return err
				}
				forms, err := c.Forms(ctx, session.ID)
				if err != nil {
					return err
				}
				if len(forms) != 0 {
					idle = false
				}
				items, err := c.inbox(ctx, "/api/session/"+session.ID)
				if err != nil {
					return err
				}
				for _, item := range items {
					if !ownedInbox(item, session.ID, latestIndex) {
						return errors.New("OpenCode inbox contains unowned pending input; cannot confirm cancellation")
					}
				}
				if len(items) != 0 || state.Time.Busy > state.Time.Idle {
					idle = false
				}
				latest[i] = state
			}
			if idle {
				confirmed, err := c.family(ctx, id)
				if err != nil {
					return err
				}
				if len(confirmed) != len(latest) {
					continue
				}
				previous = familyIndex(latest)
				for _, session := range confirmed {
					prior, ok := previous[session.ID]
					if !ok || prior.ParentID != session.ParentID {
						idle = false
						break
					}
					state, err := c.state(ctx, session)
					if err != nil {
						return err
					}
					if state.Time.Busy > state.Time.Idle || state.Time != prior.Time {
						idle = false
						break
					}
					if err = c.approvals(ctx, session.ID); err != nil {
						return err
					}
					forms, err := c.Forms(ctx, session.ID)
					if err != nil {
						return err
					}
					if len(forms) != 0 {
						idle = false
						break
					}
					items, err := c.inbox(ctx, "/api/session/"+session.ID)
					if err != nil {
						return err
					}
					if len(items) != 0 {
						idle = false
						break
					}
				}
				if idle {
					return nil
				}
			}
		} else if !errors.Is(err, context.DeadlineExceeded) {
			return err
		}
		if err = pause(ctx, c.interval()); err != nil {
			return err
		}
	}
}
