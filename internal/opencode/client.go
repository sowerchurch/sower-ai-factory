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
	cfg  Config
	http *http.Client
	base *url.URL
	err  error
}
type statusError struct {
	code int
	body string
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
		return nil, &statusError{resp.StatusCode, string(b)}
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
	b, err := c.api(ctx, "GET", "/api/info", nil)
	if err != nil {
		return Info{}, fmt.Errorf("OpenCode V2 required (install OpenCode 2.x): %w", err)
	}
	var info Info
	if err = decode(b, &info); err != nil {
		return Info{}, err
	}
	if !strings.HasPrefix(strings.TrimPrefix(info.Version, "v"), "2.") {
		return Info{}, fmt.Errorf("OpenCode V2 required; found version %q (install OpenCode 2.x)", info.Version)
	}
	return info, nil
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
	for _, a := range []string{"read", "glob", "grep", "webfetch", "websearch"} {
		add(a, "*", "allow")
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
	if handoff != "" {
		add("external_directory", filepath.Join(handoff, "*"), "allow")
		add("edit", filepath.Join(handoff, "*"), "allow")
		if rel, err := filepath.Rel(dir, handoff); err == nil && rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			add("edit", filepath.ToSlash(filepath.Join(rel, "*")), "allow")
		}
	}
	add("subagent", "*", "deny")
	add("question", "*", "deny")
	return r
}
func (c *Client) Create(ctx context.Context, o SessionOptions) (string, error) {
	if o.Role != "planner" && o.Role != "builder" && o.Role != "scout" && o.Role != "reviewer" && o.Role != "documenter" {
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
	if id == "" {
		id, err = randomID("ses_sower_")
		if err != nil {
			return "", err
		}
	}
	if !sessionID.MatchString(id) {
		return "", errors.New("invalid session ID")
	}
	body := map[string]any{"id": id, "agent": "build", "location": map[string]string{"directory": dir}, "title": "sower-factory: " + o.Role, "metadata": map[string]string{"factory": "sower-factory", "runID": o.RunID, "role": o.Role}, "permissions": permissions(o.Role, dir, handoff)}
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
	}
	b, err := c.api(ctx, "POST", "/api/session", body)
	if err != nil {
		return "", err
	}
	var result struct {
		ID string `json:"id"`
	}
	if err = decode(b, &result); err != nil {
		return "", err
	}
	if result.ID != id {
		return "", errors.New("OpenCode returned unexpected session ID")
	}
	return result.ID, nil
}
