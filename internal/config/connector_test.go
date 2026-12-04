package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLoadConnectorStrictJSON(t *testing.T) {
	path := filepath.Join(t.TempDir(), "connector.json")
	for _, tc := range []struct {
		body string
		ok   bool
	}{
		{`{"jira":{"enabled":true},"multica":{"enabled":true}}`, true},
		{`{"jira":{},"multica":{},"web":true}`, false},
		{`{"jira":{},"multica":{}} {}`, false},
		{`null`, false},
		{`{"jira":{},"multica":null}`, false},
	} {
		if err := os.WriteFile(path, []byte(tc.body), 0600); err != nil {
			t.Fatal(err)
		}
		_, err := LoadConnector(path)
		if (err == nil) != tc.ok {
			t.Errorf("LoadConnector(%s): err=%v", tc.body, err)
		}
	}
}
