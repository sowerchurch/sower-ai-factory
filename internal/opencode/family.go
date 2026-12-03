package opencode

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
)

type familySession struct {
	ID       string  `json:"id"`
	ParentID string  `json:"parentID"`
	Agent    string  `json:"agent"`
	Outcome  string  `json:"outcome"`
	Cost     float64 `json:"cost"`
	Tokens   struct {
		Input     int64 `json:"input"`
		Output    int64 `json:"output"`
		Reasoning int64 `json:"reasoning"`
		Cache     struct {
			Read  int64 `json:"read"`
			Write int64 `json:"write"`
		} `json:"cache"`
	} `json:"tokens"`
	Time struct {
		Busy float64 `json:"busy"`
		Idle float64 `json:"idle"`
	} `json:"time"`
}

func (s familySession) tokens() int64 {
	return s.Tokens.Input + s.Tokens.Output + s.Tokens.Reasoning + s.Tokens.Cache.Read + s.Tokens.Cache.Write
}

func familyIndex(family []familySession) map[string]familySession {
	index := make(map[string]familySession, len(family))
	for _, s := range family {
		index[s.ID] = s
	}
	return index
}

// family returns parents before children and rejects malformed, repeated or oversized trees.
func (c *Client) family(ctx context.Context, root string) ([]familySession, error) {
	result := []familySession{{ID: root}}
	seen := map[string]bool{root: true}
	depth := map[string]int{root: 0}
	for i := 0; i < len(result); i++ {
		parent := result[i].ID
		cursors := map[string]bool{}
		cursor := ""
		for {
			q := url.Values{"parentID": {parent}, "limit": {"100"}}
			if cursor != "" {
				q.Set("cursor", cursor)
			}
			b, err := c.poll(ctx, "GET", "/api/session?"+q.Encode(), nil)
			if err != nil {
				return nil, fmt.Errorf("list children of %s: %w", parent, err)
			}
			var p page
			if err = json.Unmarshal(b, &p); err != nil || p.Data == nil {
				return nil, errors.New("invalid OpenCode child session page")
			}
			for _, raw := range p.Data {
				var s familySession
				if json.Unmarshal(raw, &s) != nil || !sessionID.MatchString(s.ID) || s.ParentID != parent || seen[s.ID] {
					return nil, errors.New("invalid OpenCode child session identity or parent")
				}
				if len(result) >= 1000 || depth[parent] >= 16 {
					return nil, errors.New("OpenCode session family exceeds size or depth limit")
				}
				seen[s.ID] = true
				depth[s.ID] = depth[parent] + 1
				result = append(result, s)
			}
			if p.Cursor.Next == "" {
				break
			}
			if cursors[p.Cursor.Next] {
				return nil, errors.New("OpenCode repeated child cursor")
			}
			cursors[p.Cursor.Next] = true
			cursor = p.Cursor.Next
		}
	}
	return result, nil
}

func (c *Client) state(ctx context.Context, s familySession) (familySession, error) {
	b, err := c.poll(ctx, "GET", "/api/session/"+s.ID, nil)
	if err != nil {
		return s, err
	}
	var current familySession
	var shape struct {
		Time json.RawMessage `json:"time"`
	}
	if err = decode(b, &shape); err != nil {
		return s, err
	}
	if len(shape.Time) == 0 || string(shape.Time) == "null" {
		return s, errors.New("OpenCode session missing time")
	}
	if err = decode(b, &current); err != nil {
		return s, err
	}
	if current.ID != s.ID || (s.ParentID != "" && current.ParentID != s.ParentID) {
		return s, errors.New("OpenCode returned unexpected session identity or parent")
	}
	return current, nil
}

func (c *Client) approvals(ctx context.Context, id string) error {
	b, err := c.poll(ctx, "GET", "/api/session/"+id+"/permission", nil)
	if err != nil {
		return err
	}
	var pending []json.RawMessage
	if err = decode(b, &pending); err != nil {
		return err
	}
	if pending == nil {
		return errors.New("invalid OpenCode permission response")
	}
	if len(pending) > 0 {
		return fmt.Errorf("OpenCode session %s requires permission approval; factory cannot proceed", id)
	}
	return nil
}
