package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"
)

type Config struct {
	Version                int              `json:"version"`
	Enabled                bool             `json:"enabled"`
	JiraBaseURL            string           `json:"jira_base_url"`
	JiraProject            string           `json:"jira_project"`
	TaskTypeID             string           `json:"task_type_id"`
	AuthorizedAccountIDs   []string         `json:"authorized_account_ids"`
	ProjectDir             string           `json:"project_dir"`
	ProfileDir             string           `json:"profile_dir"`
	StateDir               string           `json:"state_dir"`
	MaxRuntimeSeconds      int              `json:"max_runtime_seconds"`
	OpenCodeBin            string           `json:"opencode_bin"`
	AutoApprove            bool             `json:"auto_approve"`
	AllowPush              bool             `json:"allow_push"`
	AllowedPaths           []string         `json:"allowed_paths"`
	OperatorAuthorizations []map[string]any `json:"operator_authorizations"`
	GitHubRepo             string           `json:"github_repo"`
	Statuses               map[string]any   `json:"statuses"`
	Raw                    map[string]any   `json:"-"`
	SourcePath             string           `json:"-"`
}

var defaults = map[string]any{"version": 1, "enabled": false, "jira_base_url": "https://sowerchurch.atlassian.net", "jira_project": "SOW", "task_type_id": "10003", "authorized_account_ids": []any{}, "project_dir": "~/projetos/sower-monorepo", "profile_dir": "", "state_dir": "", "max_runtime_seconds": 3600, "opencode_bin": "opencode", "auto_approve": false, "allow_push": false, "allowed_paths": []any{"apps/api-v2", "apps/web"}, "operator_authorizations": []any{}, "github_repo": "sowerchurch/sower-monorepo", "statuses": map[string]any{}}

func DefaultProfile() (string, error) {
	d, e := os.UserConfigDir()
	if e != nil {
		return "", e
	}
	return filepath.Join(d, "sower-ai-factory"), nil
}
func expand(p string) string {
	if p == "~" {
		h, _ := os.UserHomeDir()
		return h
	}
	if strings.HasPrefix(p, "~/") {
		h, _ := os.UserHomeDir()
		return filepath.Join(h, p[2:])
	}
	return p
}
func Load(path string) (Config, error) {
	p := expand(path)
	abs, e := filepath.Abs(p)
	if e != nil {
		return Config{}, e
	}
	if e = RejectSymlinks(abs); e != nil {
		return Config{}, e
	}
	st, e := os.Lstat(abs)
	if e != nil {
		return Config{}, e
	}
	if !st.Mode().IsRegular() {
		return Config{}, errors.New("configuration must be a regular file")
	}
	if st.Size() > 1<<20 {
		return Config{}, errors.New("configuration exceeds 1 MiB")
	}
	b, e := os.ReadFile(abs)
	if e != nil {
		return Config{}, e
	}
	return Parse(b, abs)
}

// Parse validates JSON bytes relative to the supplied config path without filesystem writes.
func Parse(b []byte, path string) (Config, error) {
	abs, e := filepath.Abs(expand(path))
	if e != nil {
		return Config{}, e
	}
	var raw map[string]any
	if e = json.Unmarshal(b, &raw); e != nil {
		return Config{}, fmt.Errorf("malformed configuration: %w", e)
	}
	if raw == nil {
		return Config{}, errors.New("configuration must be an object")
	}
	eff := map[string]any{}
	for k, v := range defaults {
		eff[k] = v
	}
	for k, v := range raw {
		eff[k] = v
	}
	if eff["task_type_id"] == "" {
		eff["task_type_id"] = "10003"
	}
	base := filepath.Dir(filepath.Dir(abs))
	if eff["profile_dir"] == "" {
		eff["profile_dir"] = base
	}
	if eff["state_dir"] == "" {
		eff["state_dir"] = filepath.Join(base, "state")
	}
	for _, k := range []string{"project_dir", "profile_dir", "state_dir"} {
		if s, ok := eff[k].(string); ok {
			eff[k], _ = filepath.Abs(expand(s))
		}
	}
	c, e := decode(eff, eff)
	if e != nil {
		return c, e
	}
	if e = c.Validate(false); e != nil {
		return Config{}, e
	}
	c.SourcePath = abs
	return c, nil
}
func decode(m, raw map[string]any) (Config, error) {
	b, _ := json.Marshal(m)
	var c Config
	if e := json.Unmarshal(b, &c); e != nil {
		return c, e
	}
	c.Raw = raw
	return c, nil
}
func (c Config) Validate(active bool) error {
	if c.Raw != nil {
		for key, typ := range map[string]string{"enabled": "bool", "auto_approve": "bool", "allow_push": "bool", "version": "number", "max_runtime_seconds": "number", "authorized_account_ids": "array", "allowed_paths": "array", "operator_authorizations": "array", "jira_project": "string", "jira_base_url": "string", "task_type_id": "string", "project_dir": "string", "profile_dir": "string", "state_dir": "string", "opencode_bin": "string", "github_repo": "string"} {
			v, ok := c.Raw[key]
			if !ok {
				continue
			}
			switch typ {
			case "bool":
				if _, ok = v.(bool); !ok {
					return fmt.Errorf("%s must be a boolean", key)
				}
			case "number":
				_, f := v.(float64)
				_, i := v.(int)
				if !f && !i {
					return fmt.Errorf("%s must be an integer", key)
				}
			case "array":
				if _, ok = v.([]any); !ok {
					return fmt.Errorf("%s must be a list", key)
				}
			case "string":
				if _, ok = v.(string); !ok {
					return fmt.Errorf("%s must be a string", key)
				}
			}
		}
	}
	if c.Version != 1 {
		return errors.New("unsupported runtime configuration version")
	}
	if !regexp.MustCompile(`^[A-Z][A-Z0-9_]*$`).MatchString(c.JiraProject) {
		return errors.New("invalid Jira project key")
	}
	if !regexp.MustCompile(`^\d+$`).MatchString(c.TaskTypeID) {
		return errors.New("task_type_id must be a numeric string")
	}
	if c.JiraBaseURL != "" {
		u, e := url.Parse(c.JiraBaseURL)
		if e != nil || u.Scheme == "" || u.Host == "" {
			return errors.New("invalid Jira base URL")
		}
	}
	if c.MaxRuntimeSeconds < 1 || c.MaxRuntimeSeconds > 86400 {
		return errors.New("max_runtime_seconds must be an integer from 1 to 86400")
	}
	if strings.TrimSpace(c.OpenCodeBin) == "" {
		return errors.New("opencode_bin must be configured")
	}
	for _, id := range c.AuthorizedAccountIDs {
		if strings.TrimSpace(id) == "" {
			return errors.New("authorized_account_ids must contain non-empty strings")
		}
	}
	if active && (!c.Enabled || !c.AutoApprove || len(c.AuthorizedAccountIDs) == 0) {
		return errors.New("active runtime requires enabled, explicit auto_approve and authorized accounts")
	}
	if active {
		if st, e := os.Stat(c.ProjectDir); e != nil || !st.IsDir() {
			return errors.New("configured project_dir must exist")
		}
	}
	for _, g := range c.OperatorAuthorizations {
		required := []string{"issue", "authorized_account_id", "rfc", "version", "scope", "baseline", "refinement", "allowed_paths", "permissions", "provenance", "workflow_guidance"}
		for _, k := range required {
			if _, ok := g[k]; !ok {
				return errors.New("malformed operator authorization")
			}
		}
		issue, ok := g["issue"].(string)
		if !ok || !regexp.MustCompile(`^[A-Z][A-Z0-9_]*-\d+$`).MatchString(issue) {
			return errors.New("malformed operator authorization")
		}
		account, ok := g["authorized_account_id"].(string)
		if !ok || strings.TrimSpace(account) == "" || !contains(c.AuthorizedAccountIDs, account) {
			return errors.New("malformed operator authorization")
		}
		for _, k := range []string{"rfc", "scope", "refinement", "provenance"} {
			s, ok := g[k].(string)
			if !ok || strings.TrimSpace(s) == "" {
				return errors.New("malformed operator authorization")
			}
		}
		v, ok := g["version"].(string)
		if !ok || !regexp.MustCompile(`^\d+$`).MatchString(v) {
			return errors.New("malformed operator authorization")
		}
		base, ok := g["baseline"].(string)
		if !ok || !regexp.MustCompile(`^[0-9a-f]{40}$`).MatchString(base) {
			return errors.New("malformed operator authorization")
		}
		paths, ok := g["allowed_paths"].([]any)
		if !ok || len(paths) == 0 {
			return errors.New("operator authorization paths exceed configured paths")
		}
		for _, p := range paths {
			s, ok := p.(string)
			if !ok || !contains(c.AllowedPaths, s) {
				return errors.New("operator authorization paths exceed configured paths")
			}
		}
		perms, ok := g["permissions"].([]any)
		if !ok || len(perms) == 0 {
			return errors.New("invalid operator authorization permissions")
		}
		for _, p := range perms {
			s, ok := p.(string)
			if !ok || !contains([]string{"push", "create_pr", "lifecycle"}, s) {
				return errors.New("invalid operator authorization permissions")
			}
		}
		if waivers, exists := g["quality_gate_waivers"]; exists {
			items, ok := waivers.([]any)
			if !ok || len(items) == 0 {
				return errors.New("malformed quality gate waivers")
			}
			seen := map[string]bool{}
			for _, item := range items {
				w, ok := item.(map[string]any)
				if !ok {
					return errors.New("malformed quality gate waiver")
				}
				for k := range w {
					if !contains([]string{"human_account_id", "check", "action", "rationale", "source", "policy_revision", "candidate_sha", "expires_at", "revoked"}, k) {
						return errors.New("unknown quality gate waiver field")
					}
				}
				for _, k := range []string{"human_account_id", "check", "action", "rationale", "source", "policy_revision", "candidate_sha"} {
					s, ok := w[k].(string)
					if !ok || strings.TrimSpace(s) == "" {
						return errors.New("malformed quality gate waiver")
					}
				}
				if w["human_account_id"] != account {
					return errors.New("quality gate waiver human must match operator grant")
				}
				check := w["check"].(string)
				if !contains([]string{"build", "tests", "formatting", "static-analysis", "coverage", "dependency-vulnerabilities", "duplication"}, check) || seen[check] {
					return errors.New("ineligible or duplicate quality gate waiver check")
				}
				seen[check] = true
				if action := w["action"].(string); !contains([]string{"continue", "deliver", "create-pr"}, action) {
					return errors.New("ineligible quality gate waiver action")
				}
				for _, key := range []string{"candidate_sha", "policy_revision"} {
					if !regexp.MustCompile(`^[0-9a-f]{40}$`).MatchString(w[key].(string)) {
						return errors.New("malformed quality gate waiver revision or candidate")
					}
				}
				if exp, exists := w["expires_at"]; exists {
					s, ok := exp.(string)
					if !ok {
						return errors.New("malformed waiver expiry")
					}
					if _, err := time.Parse(time.RFC3339, s); err != nil {
						return errors.New("malformed waiver expiry")
					}
				}
				if revoked, exists := w["revoked"]; exists {
					if _, ok := revoked.(bool); !ok {
						return errors.New("malformed waiver revocation")
					}
				}
			}
		}
		guide, ok := g["workflow_guidance"].(map[string]any)
		if !ok {
			return errors.New("malformed workflow guidance pin")
		}
		pr, ok := guide["pr"].(float64)
		path, pok := guide["path"].(string)
		rev, rok := guide["revision"].(string)
		consult, cok := guide["consult"].(string)
		if !ok || pr < 1 || pr != float64(int(pr)) || !pok || !strings.HasPrefix(path, "projects/") || !rok || !regexp.MustCompile(`^[0-9a-f]{40}$`).MatchString(rev) || !cok || consult == "" {
			return errors.New("malformed workflow guidance pin")
		}
	}
	return nil
}
func contains(xs []string, s string) bool {
	for _, x := range xs {
		if x == s {
			return true
		}
	}
	return false
}

// RejectSymlinks checks existing components without resolving them; /var on macOS may be a system alias.
func RejectSymlinks(path string) error {
	a, e := filepath.Abs(path)
	if e != nil {
		return e
	}
	cur := string(filepath.Separator)
	for _, part := range strings.Split(strings.TrimPrefix(filepath.Clean(a), cur), cur) {
		if part == "" {
			continue
		}
		cur = filepath.Join(cur, part)
		st, e := os.Lstat(cur)
		if os.IsNotExist(e) {
			continue
		}
		if e != nil {
			return e
		}
		allowedAlias := false
		if runtime.GOOS == "darwin" && (cur == "/var" || cur == "/tmp") {
			target, _ := filepath.EvalSymlinks(cur)
			allowedAlias = (cur == "/var" && target == "/private/var") || (cur == "/tmp" && target == "/private/tmp")
		}
		if st.Mode()&os.ModeSymlink != 0 && !allowedAlias {
			return fmt.Errorf("symlink path is not allowed: %s", cur)
		}
	}
	return nil
}
