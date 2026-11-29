package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestQualityGateWaiverValidation(t *testing.T) {
	base := map[string]any{"issue": "SOW-1", "authorized_account_id": "human", "rfc": "RFC", "version": "1", "scope": "scope", "baseline": strings.Repeat("a", 40), "refinement": "refine", "allowed_paths": []any{"apps/api-v2"}, "permissions": []any{"create_pr"}, "provenance": "operator", "workflow_guidance": map[string]any{"pr": 1.0, "path": "projects/x", "revision": strings.Repeat("b", 40), "consult": "read"}}
	waiver := map[string]any{"human_account_id": "human", "check": "dependency-vulnerabilities", "action": "create-pr", "rationale": "accepted risk", "source": "operator-grant", "policy_revision": strings.Repeat("c", 40), "candidate_sha": strings.Repeat("d", 40)}
	clone := func(m map[string]any) map[string]any {
		n := map[string]any{}
		for k, v := range m {
			n[k] = v
		}
		return n
	}
	for _, tc := range []struct {
		name    string
		waivers []any
		valid   bool
	}{
		{"no waiver unchanged", nil, true},
		{"multiple checks", []any{clone(waiver), func() map[string]any { w := clone(waiver); w["check"] = "duplication"; return w }()}, true},
		{"duplicate gate", []any{clone(waiver), clone(waiver)}, false},
		{"valid expiry", []any{func() map[string]any { w := clone(waiver); w["expires_at"] = "2030-01-01T00:00:00Z"; return w }()}, true},
		{"revoked retained for audit", []any{func() map[string]any { w := clone(waiver); w["revoked"] = true; return w }()}, true},
		{"invalid expiry", []any{func() map[string]any { w := clone(waiver); w["expires_at"] = "later"; return w }()}, false},
		{"expiry wrong type", []any{func() map[string]any { w := clone(waiver); w["expires_at"] = 42; return w }()}, false},
		{"untrusted human", []any{func() map[string]any { w := clone(waiver); w["human_account_id"] = "other"; return w }()}, false},
		{"bad candidate", []any{func() map[string]any { w := clone(waiver); w["candidate_sha"] = "HEAD"; return w }()}, false},
		{"bad action exact", []any{func() map[string]any { w := clone(waiver); w["action"] = "CREATE-PR"; return w }()}, false},
		{"bad gate exact", []any{func() map[string]any { w := clone(waiver); w["check"] = "Duplication"; return w }()}, false},
		{"bad policy sha", []any{func() map[string]any { w := clone(waiver); w["policy_revision"] = "proposed"; return w }()}, false},
		{"missing source", []any{func() map[string]any { w := clone(waiver); delete(w, "source"); return w }()}, false},
		{"unknown field", []any{func() map[string]any { w := clone(waiver); w["expires"] = "later"; return w }()}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := map[string]any{}
			for k, v := range base {
				g[k] = v
			}
			if tc.waivers != nil {
				g["quality_gate_waivers"] = tc.waivers
			}
			c := Config{Version: 1, JiraProject: "SOW", TaskTypeID: "10003", JiraBaseURL: "https://example.org", MaxRuntimeSeconds: 10, OpenCodeBin: "opencode", AuthorizedAccountIDs: []string{"human"}, AllowedPaths: []string{"apps/api-v2"}, OperatorAuthorizations: []map[string]any{g}}
			if err := c.Validate(false); (err == nil) != tc.valid {
				t.Fatalf("valid=%v err=%v", tc.valid, err)
			}
		})
	}
}

func TestLoadEffectiveAndPreservesUnknown(t *testing.T) {
	p := filepath.Join(t.TempDir(), "profile", "factory", "runtime.json")
	if e := os.MkdirAll(filepath.Dir(p), 0700); e != nil {
		t.Fatal(e)
	}
	if e := os.WriteFile(p, []byte(`{"custom":{"keep":true}}`), 0600); e != nil {
		t.Fatal(e)
	}
	c, e := Load(p)
	if e != nil {
		t.Fatal(e)
	}
	if c.Raw["enabled"] != false || c.Raw["custom"] == nil {
		t.Fatalf("effective raw config: %#v", c.Raw)
	}
}
func TestLoadMissingMalformedAndSymlink(t *testing.T) {
	d := t.TempDir()
	if _, e := Load(filepath.Join(d, "missing")); e == nil {
		t.Fatal("missing config accepted")
	}
	p := filepath.Join(d, "bad")
	os.WriteFile(p, []byte(`null`), 0600)
	if _, e := Load(p); e == nil {
		t.Fatal("null accepted")
	}
	target := filepath.Join(d, "target")
	os.WriteFile(target, []byte(`{}`), 0600)
	link := filepath.Join(d, "link")
	if e := os.Symlink(target, link); e != nil {
		t.Skip(e)
	}
	if _, e := Load(link); e == nil {
		t.Fatal("symlink accepted")
	}
}

func TestLoadRejectsNonObjectsAndNonRegularFiles(t *testing.T) {
	d := t.TempDir()
	for _, data := range []string{"null", "[]"} {
		p := filepath.Join(d, "bad")
		os.WriteFile(p, []byte(data), 0600)
		if _, e := Load(p); e == nil {
			t.Fatalf("accepted %s", data)
		}
	}
	fifo := filepath.Join(d, "fifo")
	if e := os.MkdirAll(filepath.Dir(fifo), 0700); e != nil {
		t.Fatal(e)
	}
	if e := os.Mkdir(fifo, 0700); e != nil {
		t.Fatal(e)
	}
	if _, e := Load(fifo); e == nil {
		t.Fatal("accepted directory config")
	}
	large := filepath.Join(d, "large")
	os.WriteFile(large, make([]byte, (1<<20)+1), 0600)
	if _, e := Load(large); e == nil {
		t.Fatal("accepted oversized config")
	}
}
