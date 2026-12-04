package cli

import (
	"bytes"
	"github.com/sowerchurch/sower-ai-factory/internal/config"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestHelpVersionUnknownAndCommandHelp(t *testing.T) {
	var out, errOut bytes.Buffer
	if err := Execute([]string{"help"}, &out, &errOut); err != nil || !strings.Contains(out.String(), "sync, run, import") {
		t.Fatalf("help: %q %v", out.String(), err)
	}
	out.Reset()
	if err := Execute([]string{"version"}, &out, &errOut, Options{"1", "abc"}); err != nil || !strings.Contains(out.String(), "1 (abc)") {
		t.Fatalf("version %q %v", out.String(), err)
	}
	if err := Execute([]string{"web"}, &out, &errOut); err == nil {
		t.Fatal("legacy web command accepted")
	}
}
func TestConfigStrictAndNoCredentialOutput(t *testing.T) {
	d := t.TempDir()
	p := filepath.Join(d, "c.json")
	for _, body := range []string{`{"jira":{},"multica":{},"web":true}`, `{"jira":{},"multica":{}} {}`, `null`, `{"jira":{},"multica":null}`} {
		if err := os.WriteFile(p, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := config.LoadConnector(p); err == nil {
			t.Fatalf("accepted %s", body)
		}
	}
}

func TestStatusIsReadOnlyAndOmitsEnvironmentSecrets(t *testing.T) {
	t.Setenv("SOWER_JIRA_TOKEN", "secret-jira-value")
	t.Setenv("SOWER_MULTICA_TOKEN", "secret-multica-value")
	var out, errOut bytes.Buffer
	dir := filepath.Join(t.TempDir(), "state")
	if err := Execute([]string{"status", "--state-dir", dir}, &out, &errOut); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out.String(), "secret-jira-value") || strings.Contains(out.String(), "secret-multica-value") {
		t.Fatal("status leaked a credential")
	}
	if err := Execute([]string{"status", "--state-dir", dir, "--config", "unused"}, &out, &errOut); err == nil {
		t.Fatal("status accepted config mutation")
	}
}
