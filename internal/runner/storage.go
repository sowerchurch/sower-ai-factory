package runner

import (
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
)

var errNoRows = sql.ErrNoRows

func sqlOpen(path string) (*sql.DB, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return nil, err
	}
	if err := safe(path); err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, err
	}
	if _, err = db.Exec(`PRAGMA busy_timeout=5000; PRAGMA foreign_keys=ON; PRAGMA synchronous=FULL`); err != nil {
		db.Close()
		return nil, err
	}
	if err = os.Chmod(path, 0600); err != nil {
		db.Close()
		return nil, err
	}
	return db, nil
}

func parseEvents(path, rid string) (map[string]any, error) {
	b, e := os.ReadFile(path)
	if e != nil {
		return nil, e
	}
	if len(b) > 8<<20 {
		return nil, errors.New("OpenCode exceeded log bound")
	}
	var candidates []map[string]any
	var lastText string
	for _, line := range bytesLines(b) {
		if len(line) > 1<<20 {
			return nil, errors.New("oversized OpenCode event")
		}
		var event map[string]any
		if jsonUnmarshal(line, &event) != nil {
			return nil, errors.New("malformed OpenCode event stream")
		}
		if event == nil {
			return nil, errors.New("invalid OpenCode event")
		}
		if event["type"] == "error" || event["type"] == "session.error" {
			return nil, errors.New("OpenCode emitted an error event")
		}
		part, _ := event["part"].(map[string]any)
		tool, _ := part["tool"].(string)
		if tool == "" {
			tool, _ = part["name"].(string)
		}
		if tool == "task" || tool == "subagent" {
			state, _ := part["state"].(map[string]any)
			input, _ := state["input"].(map[string]any)
			if input["background"] != false || state["status"] != "completed" {
				return nil, errors.New("subagent delegation was backgrounded or did not complete")
			}
			meta, _ := state["metadata"].(map[string]any)
			if status, ok := meta["status"].(string); ok && status != "completed" && status != "complete" {
				return nil, errors.New("subagent child status is incomplete or unknown")
			}
			nested, _ := meta["metadata"].(map[string]any)
			if nested != nil && nested["status"] != "completed" && nested["status"] != "complete" {
				return nil, errors.New("subagent child status is incomplete or unknown")
			}
		}
		if event["type"] == "text" || event["type"] == "text_delta" {
			if part["type"] == "text" {
				if s, ok := part["text"].(string); ok {
					lastText = s
					var d map[string]any
					if jsonUnmarshal([]byte(s), &d) == nil {
						if _, ok := d["version"]; ok {
							if _, ok = d["run_id"]; ok {
								candidates = append(candidates, d)
							}
						}
					}
				}
			}
		}
	}
	if len(candidates) > 1 {
		for _, v := range candidates[1:] {
			if !equalJSON(candidates[0], v) {
				return nil, errors.New("ambiguous conflicting final assistant results")
			}
		}
	}
	if lastText == "" {
		return nil, errors.New("missing valid final assistant result")
	}
	var d map[string]any
	if jsonUnmarshal([]byte(lastText), &d) != nil || d == nil {
		return nil, errors.New("missing valid final assistant result")
	}
	if d["version"] != float64(1) || d["run_id"] != rid {
		return nil, errors.New("missing or invalid structured result")
	}
	out, _ := d["outcome"].(string)
	if out != "idle" && out != "waiting" && out != "completed" && out != "blocked" {
		return nil, errors.New("missing or invalid structured result")
	}
	if d["task"] != nil {
		if _, ok := d["task"].(string); !ok {
			return nil, errors.New("missing or invalid structured result")
		}
	}
	if _, ok := d["checkpoint"].(string); !ok {
		if _, ok = d["checkpoint"].(map[string]any); !ok {
			return nil, errors.New("missing or invalid structured result")
		}
	}
	return d, nil
}

func childSessions(path string) []string {
	b, e := os.ReadFile(path)
	if e != nil {
		return nil
	}
	seen := map[string]bool{}
	var ids []string
	for _, line := range bytesLines(b) {
		var ev map[string]any
		if json.Unmarshal(line, &ev) != nil {
			continue
		}
		part, _ := ev["part"].(map[string]any)
		tool, _ := part["tool"].(string)
		if tool == "" {
			tool, _ = part["name"].(string)
		}
		if tool != "task" && tool != "subagent" {
			continue
		}
		state, _ := part["state"].(map[string]any)
		meta, _ := state["metadata"].(map[string]any)
		nested, _ := meta["metadata"].(map[string]any)
		if nested != nil {
			meta = nested
		}
		for _, k := range []string{"sessionID", "sessionId", "session_id"} {
			if id, ok := meta[k].(string); ok && id != "" && !seen[id] {
				seen[id] = true
				ids = append(ids, id)
				break
			}
		}
	}
	return ids
}
