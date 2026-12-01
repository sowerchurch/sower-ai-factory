package store

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/sowerchurch/sower-ai-factory/internal/model"
)

func TestPersistencePaginationAndAtomicity(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	r := model.Run{ID: "run-1", Status: "running"}
	for i := 0; i < 502; i++ {
		if err = s.Save(r, model.Event{Type: "step", Payload: json.RawMessage(`{}`)}); err != nil {
			t.Fatal(err)
		}
	}
	r.Status = "complete"
	if err = s.Save(r, model.Event{Payload: json.RawMessage(`invalid`)}); err == nil {
		t.Fatal("invalid event should fail")
	}
	got, err := s.Get(r.ID)
	if err != nil || got.Status != "running" {
		t.Fatalf("snapshot changed on failure: %+v %v", got, err)
	}
	if _, err = s.db.Exec(`CREATE TRIGGER reject_event BEFORE INSERT ON events BEGIN SELECT RAISE(ABORT, 'rejected'); END`); err != nil {
		t.Fatal(err)
	}
	if err = s.Save(r, model.Event{Type: "fail"}); err == nil {
		t.Fatal("insert failure accepted")
	}
	got, err = s.Get(r.ID)
	if err != nil || got.Status != "running" {
		t.Fatalf("transaction not rolled back: %+v %v", got, err)
	}
	if _, err = s.db.Exec(`DROP TRIGGER reject_event`); err != nil {
		t.Fatal(err)
	}
	p, err := s.Events(r.ID, 0)
	if err != nil || len(p.Events) != 500 || !p.HasMore {
		t.Fatalf("first page: %+v %v", p, err)
	}
	cursor := p.Cursor
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	p, err = s.Events(r.ID, cursor)
	if err != nil || len(p.Events) != 2 || p.HasMore || p.Events[0].Seq <= cursor {
		t.Fatalf("second page: %+v %v", p, err)
	}
	if _, err = s.Get("../escape"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("invalid id: %v", err)
	}
}
func TestRejectSymlinks(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(dir, "target")
	if err := os.Mkdir(target, 0700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(link); err == nil {
		t.Fatal("accepted symlink")
	}
}
