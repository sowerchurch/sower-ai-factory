package config

import (
	"os"
	"path/filepath"
	"testing"
)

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
