package opencode

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const maxBody = 8 << 20

var sessionID = regexp.MustCompile(`^ses[a-zA-Z0-9_-]*$`)
var messageID = regexp.MustCompile(`^msg_[a-zA-Z0-9_-]+$`)
var bridgeStatus = regexp.MustCompile(`^HTTP ([0-9]{3}) [^\r\n]+(?:\r?\n|$)`)

type Client struct {
	cfg         Config
	http        *http.Client
	base        *url.URL
	err         error
	retryDelay  func(int) time.Duration
	pollTimeout time.Duration
}
type statusError struct {
	code       int
	body       string
	retryAfter time.Duration
}

func (e *statusError) Error() string {
	return fmt.Sprintf("OpenCode API status %d: %s", e.code, e.body)
}

func New(cfg Config) *Client {
	c := &Client{cfg: cfg, http: &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
	if cfg.URL != "" {
		u, err := url.Parse(cfg.URL)
		if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Scheme != "http" && u.Scheme != "https") {
			c.err = errors.New("OpenCode URL must be an HTTP loopback or HTTPS URL")
			return c
		}
		if u.Scheme == "http" {
			host := u.Hostname()
			ip := net.ParseIP(host)
			if host != "localhost" && (ip == nil || !ip.IsLoopback()) {
				c.err = errors.New("OpenCode HTTP URL must be loopback; use HTTPS for remote servers")
				return c
			}
		}
		c.base = u
	}
	return c
}

type limitedBuffer struct {
	bytes.Buffer
	overflow bool
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	n := len(p)
	remaining := maxBody - b.Len()
	if remaining < n {
		b.overflow = true
		if remaining > 0 {
			_, _ = b.Buffer.Write(p[:remaining])
		}
		return n, nil
	}
	return b.Buffer.Write(p)
}

func (b *limitedBuffer) ReadFrom(r io.Reader) (int64, error) {
	return io.Copy(struct{ io.Writer }{b}, r)
}

func (c *Client) api(ctx context.Context, method, path string, body any) ([]byte, error) {
	if method != "GET" {
		return c.apiOnce(ctx, method, path, body)
	}
	if ctx.Value(noNestedRetryKey{}) != nil {
		call, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		return c.apiOnce(call, method, path, body)
	}
	var result []byte
	err := c.retry(ctx, func() error {
		call, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		var err error
		result, err = c.apiOnce(call, method, path, body)
		return err
	})
	return result, err
}

func (c *Client) apiOnce(ctx context.Context, method, path string, body any) ([]byte, error) {
	if c.err != nil {
		return nil, c.err
	}
	var data []byte
	var err error
	if body != nil {
		data, err = json.Marshal(body)
		if err != nil {
			return nil, err
		}
	}
	if c.base == nil {
		binary := c.cfg.Binary
		if binary == "" {
			binary = "opencode"
		}
		args := []string{"api", method, path}
		if body != nil {
			args = append(args, "--data", string(data))
		}
		cmd := exec.CommandContext(ctx, binary, args...)
		cmd.Dir = c.cfg.Directory
		cmd.WaitDelay = time.Second
		var out, stderr limitedBuffer
		cmd.Stdout = &out
		cmd.Stderr = &stderr
		err = cmd.Run()
		if out.overflow {
			return nil, errors.New("OpenCode response exceeds size limit")
		}
		if stderr.overflow {
			return nil, fmt.Errorf("OpenCode response exceeds size limit: %s", strings.TrimSpace(out.String()))
		}
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			detail := strings.TrimSpace(out.String() + "\n" + stderr.String())
			var exitErr *exec.ExitError
			if errors.As(err, &exitErr) {
				if match := bridgeStatus.FindStringSubmatch(stderr.String()); match != nil {
					code, _ := strconv.Atoi(match[1])
					return nil, &statusError{code: code, body: detail}
				}
				lower := strings.ToLower(detail)
				for _, hint := range []string{"connection refused", "connection reset", "failed to connect", "network is unreachable", "no route to host", "unexpected eof"} {
					if strings.Contains(lower, hint) {
						return nil, &bridgeNetworkError{fmt.Errorf("OpenCode API command: %w: %s", err, detail)}
					}
				}
			}
			return nil, fmt.Errorf("OpenCode API command: %w: %s", err, detail)
		}
		return out.Bytes(), nil
	}
	u := *c.base
	parts := strings.SplitN(path, "?", 2)
	u.Path = strings.TrimRight(u.Path, "/") + parts[0]
	if len(parts) == 2 {
		u.RawQuery = parts[1]
	}
	req, err := http.NewRequestWithContext(ctx, method, u.String(), bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.cfg.Token != "" {
		req.Header.Set("Authorization", "Bearer "+c.cfg.Token)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxBody+1))
	if err != nil {
		return nil, err
	}
	if len(b) > maxBody {
		return nil, errors.New("OpenCode response exceeds size limit")
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		var after time.Duration
		if n, err := strconv.Atoi(resp.Header.Get("Retry-After")); err == nil && n > 0 {
			if n > 30 {
				n = 30
			}
			after = time.Duration(n) * time.Second
		} else if t, err := http.ParseTime(resp.Header.Get("Retry-After")); err == nil {
			after = time.Until(t)
		}
		return nil, &statusError{code: resp.StatusCode, body: string(b), retryAfter: after}
	}
	return b, nil
}
func decode(b []byte, out any) error {
	var envelope struct {
		Data json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(b, &envelope); err != nil {
		return fmt.Errorf("invalid OpenCode response: %w", err)
	}
	if len(envelope.Data) > 0 {
		b = envelope.Data
	}
	if err := json.Unmarshal(b, out); err != nil {
		return fmt.Errorf("invalid OpenCode response: %w", err)
	}
	return nil
}
func (c *Client) Health(ctx context.Context) (Info, error) {
	dir, err := filepath.Abs(c.cfg.Directory)
	if err != nil {
		return Info{}, err
	}
	info, _, err := c.preflight(ctx, dir)
	return info, err
}

func (c *Client) preflight(ctx context.Context, dir string) (Info, []agent, error) {
	b, err := c.api(ctx, "GET", "/api/info", nil)
	if err != nil {
		return Info{}, nil, fmt.Errorf("OpenCode V2 required (install OpenCode 2.x): %w", err)
	}
	var serverInfo struct {
		Version string `json:"version"`
	}
	if err = decode(b, &serverInfo); err != nil {
		return Info{}, nil, err
	}
	info := Info{Version: serverInfo.Version}
	if !strings.HasPrefix(strings.TrimPrefix(info.Version, "v"), "2.") {
		return Info{}, nil, fmt.Errorf("OpenCode V2 required; found version %q (install OpenCode 2.x)", info.Version)
	}
	b, err = c.api(ctx, "GET", locationPath("/api/plugin", dir), nil)
	if err != nil {
		return Info{}, nil, fmt.Errorf("check OMO Slim plugin: %w", err)
	}
	var plugins []struct {
		ID    string `json:"id"`
		State struct {
			Status string `json:"status"`
		} `json:"state"`
	}
	if err = decode(b, &plugins); err != nil {
		return Info{}, nil, err
	}
	for _, p := range plugins {
		if p.ID == "oh-my-opencode-slim" && p.State.Status == "active" {
			info.Plugin = p.ID
		}
	}
	if info.Plugin == "" {
		return Info{}, nil, errors.New("OMO Slim plugin is missing or disabled; install and enable oh-my-opencode-slim")
	}
	agents, err := c.agents(ctx, dir)
	if err != nil {
		return Info{}, nil, err
	}
	for _, a := range agents {
		if a.ID == "orchestrator" && !a.Hidden && (a.Mode == "primary" || a.Mode == "all") {
			info.Agent = a.ID
		}
		for _, name := range specialists {
			if a.ID == name && a.Mode == "subagent" {
				info.Subagents = append(info.Subagents, name)
			}
		}
	}
	if info.Agent == "" {
		return Info{}, nil, errors.New("OMO Slim orchestrator primary agent missing or hidden; enable it in OpenCode configuration")
	}
	if !contains(info.Subagents, "explorer") {
		return Info{}, nil, errors.New("OMO Slim explorer subagent missing; enable it in OpenCode configuration")
	}
	return info, agents, nil
}

var specialists = []string{"explorer", "oracle", "designer", "fixer", "observer"}

func contains(items []string, value string) bool {
	for _, item := range items {
		if item == value {
			return true
		}
	}
	return false
}

type agent struct {
	ID     string `json:"id"`
	Mode   string `json:"mode"`
	Hidden bool   `json:"hidden"`
	Model  *struct {
		ProviderID string `json:"providerID"`
		ID         string `json:"id"`
		Variant    string `json:"variant,omitempty"`
	} `json:"model"`
}

func locationPath(path, dir string) string {
	return path + "?" + url.Values{"location[directory]": {dir}}.Encode()
}

func (c *Client) agents(ctx context.Context, dir string) ([]agent, error) {
	b, err := c.api(ctx, "GET", locationPath("/api/agent", dir), nil)
	if err != nil {
		return nil, fmt.Errorf("check OMO Slim agents: %w", err)
	}
	var agents []agent
	if err := decode(b, &agents); err != nil {
		return nil, err
	}
	return agents, nil
}
func randomID(prefix string) (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return prefix + hex.EncodeToString(b[:]), nil
}

type rule struct {
	Action   string `json:"action"`
	Resource string `json:"resource"`
	Effect   string `json:"effect"`
}

func permissions(role, dir, handoff string) []rule {
	r := []rule{{"*", "*", "deny"}}
	add := func(a, p, e string) { r = append(r, rule{a, p, e}) }
	for _, a := range []string{"read", "glob", "grep"} {
		add(a, "*", "allow")
	}
	if role == "resolver" {
		add("skill", "ponytail", "allow")
	} else {
		add("webfetch", "*", "allow")
		add("websearch", "*", "allow")
	}
	if role == "builder" {
		add("shell", "*", "allow")
	}
	for _, p := range []string{"*.env", "*.env.*", "**/.env", "**/.env.*"} {
		add("read", p, "deny")
	}
	for _, p := range []string{"git add *", "git commit *", "git push *", "git reset *", "git checkout *", "git switch *", "git merge *", "git rebase *", "git cherry-pick *", "git clean *", "git restore *", "git rm *", "git mv *", "git branch *", "git tag *", "git stash *"} {
		add("shell", p, "deny")
	}
	switch role {
	case "planner":
		add("edit", "specs/*", "allow")
	case "builder":
		add("edit", "*", "allow")
	case "documenter":
		add("edit", "*.md", "allow")
	}
	for _, p := range []string{".git/*", ".opencode/*", ".sower/*", ".sower-factory/*", ".grader/*", "grader/*", "sower-factory/*", "adws/adw_modules/*", "adws/adw_sssf_config/*", "internal/factory/*", "internal/opencode/*", "internal/store/*", "internal/config/*", "cmd/sower-factory/*", "guardrails/*", "adws/adw_*.py", "adws/adw_*.go", "adws/go.mod", "adws/go.sum", "sower-factory.json", ".sower-factory.json", "AGENTS.md", "opencode.json", "opencode.jsonc"} {
		add("edit", p, "deny")
	}
	if handoff != "" && role != "resolver" {
		add("external_directory", filepath.Join(handoff, "*"), "allow")
		add("edit", filepath.Join(handoff, "*"), "allow")
		if rel, err := filepath.Rel(dir, handoff); err == nil && rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			add("edit", filepath.ToSlash(filepath.Join(rel, "*")), "allow")
		}
	}
	add("subagent", "*", "deny")
	if role == "builder" {
		// Slim replaces child rules: children use the trusted host shell, not a sandbox; validate the tree afterward.
		for _, name := range specialists {
			add("subagent", name, "allow")
		}
		for _, name := range []string{"task_cancel", "task_reply", "task_status"} {
			add(name, "*", "allow")
		}
	}
	if role == "resolver" {
		add("question", "*", "deny")
	} else {
		add("question", "*", "allow")
	}
	return r
}
func (c *Client) Create(ctx context.Context, o SessionOptions) (string, error) {
	if o.Role != "planner" && o.Role != "builder" && o.Role != "scout" && o.Role != "reviewer" && o.Role != "documenter" && o.Role != "resolver" {
		return "", fmt.Errorf("invalid factory role %q", o.Role)
	}
	dir := o.Directory
	if dir == "" {
		dir = c.cfg.Directory
	}
	var err error
	dir, err = filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	handoff := o.HandoffDir
	if handoff != "" {
		handoff, err = filepath.Abs(handoff)
		if err != nil {
			return "", err
		}
	}
	id := o.ID
	if o.Resume && id == "" {
		return "", errors.New("resume requires the original session ID")
	}
	if id == "" {
		id, err = randomID("ses_sower_")
		if err != nil {
			return "", err
		}
	}
	if !sessionID.MatchString(id) {
		return "", errors.New("invalid session ID")
	}
	_, agents, err := c.preflight(ctx, dir)
	if err != nil {
		return "", err
	}
	body := map[string]any{"id": id, "agent": "orchestrator", "location": map[string]string{"directory": dir}, "title": "sower-factory: " + o.Role, "metadata": map[string]string{"factory": "sower-factory", "runID": o.RunID, "role": o.Role}, "permissions": permissions(o.Role, dir, handoff)}
	if o.Model != "" {
		provider, model, ok := strings.Cut(o.Model, "/")
		if !ok || provider == "" || model == "" {
			return "", errors.New("model must be provider/model[#variant]")
		}
		model, variant, has := strings.Cut(model, "#")
		if model == "" || (has && variant == "") {
			return "", errors.New("invalid model variant")
		}
		m := map[string]string{"providerID": provider, "id": model}
		if has {
			m["variant"] = variant
		}
		body["model"] = m
	} else {
		for _, a := range agents {
			if a.ID == "orchestrator" && !a.Hidden && (a.Mode == "primary" || a.Mode == "all") && a.Model != nil && a.Model.ProviderID != "" && a.Model.ID != "" {
				body["model"] = a.Model
				break
			}
		}
		if body["model"] == nil {
			return "", errors.New("OMO Slim orchestrator has no configured model; configure one or select an explicit model")
		}
	}
	var b []byte
	if o.Resume {
		b, err = c.api(ctx, "GET", "/api/session/"+id, nil)
		if err != nil {
			return "", fmt.Errorf("cannot resume session: %w", err)
		}
	} else {
		b, err = c.poll(ctx, "POST", "/api/session", body)
	}
	if err != nil {
		var status *statusError
		if !Transient(err) && !(errors.As(err, &status) && status.code == 409) {
			return "", err
		}
		original := err
		if Transient(original) {
			first := original
			err = c.retry(ctx, func() error {
				if first != nil {
					err := first
					first = nil
					return err
				}
				var err error
				b, err = c.api(context.WithValue(ctx, noNestedRetryKey{}, true), "GET", "/api/session/"+id, nil)
				return err
			})
		} else {
			b, err = c.api(ctx, "GET", "/api/session/"+id, nil)
		}
		if err != nil {
			return "", fmt.Errorf("cannot reconcile session creation (%v): %w", original, err)
		}
	}
	var result struct {
		ID       string `json:"id"`
		ParentID string `json:"parentID"`
		Agent    string `json:"agent"`
		Model    struct {
			ProviderID string `json:"providerID"`
			ID         string `json:"id"`
			Variant    string `json:"variant"`
		} `json:"model"`
		Location struct {
			Directory string `json:"directory"`
		} `json:"location"`
		Metadata    map[string]any `json:"metadata"`
		Permissions []rule         `json:"permissions"`
	}
	if err = decode(b, &result); err != nil {
		return "", err
	}
	var model struct {
		ProviderID string `json:"providerID"`
		ID         string `json:"id"`
		Variant    string `json:"variant"`
	}
	modelJSON, err := json.Marshal(body["model"])
	if err != nil {
		return "", err
	}
	if err = json.Unmarshal(modelJSON, &model); err != nil {
		return "", err
	}
	if result.ID != id || result.ParentID != "" || result.Agent != "orchestrator" || result.Model != model || result.Location.Directory != dir || result.Metadata["factory"] != "sower-factory" || result.Metadata["runID"] != o.RunID || result.Metadata["role"] != o.Role || !reflect.DeepEqual(result.Permissions, permissions(o.Role, dir, handoff)) {
		return "", errors.New("OpenCode returned session with mismatched ownership, directory, agent, model, or permissions")
	}
	return result.ID, nil
}
