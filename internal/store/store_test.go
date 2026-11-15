package store

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"testing"
)

var livingRoom = TV{
	ID: "living-room", Name: "Living room TV", Family: FamilyLGWebOS,
	Host: "192.168.68.66", MAC: "20:3d:bd:38:e1:c8", Model: "49UJ634V-ZD",
}

func TestEmpty(t *testing.T) {
	s := New(t.TempDir())
	tvs, err := s.List()
	if err != nil || len(tvs) != 0 {
		t.Fatalf("List() = %v, %v; want empty", tvs, err)
	}
	if _, err := s.Get("x"); !errors.Is(err, ErrNotFound) {
		t.Errorf("Get() = %v, want ErrNotFound", err)
	}
}

func TestAddGetUpdateRemove(t *testing.T) {
	dir := t.TempDir()
	s := New(dir)
	if err := s.Add(livingRoom); err != nil {
		t.Fatal(err)
	}
	if err := s.Add(livingRoom); !errors.Is(err, ErrExists) {
		t.Errorf("second Add() = %v, want ErrExists", err)
	}
	if err := s.Add(TV{}); err == nil {
		t.Error("Add() without an id returned no error")
	}

	// A fresh Store on the same dir sees the file.
	got, err := New(dir).Get("living-room")
	if err != nil || !reflect.DeepEqual(got, livingRoom) {
		t.Fatalf("Get() = %+v, %v; want %+v", got, err, livingRoom)
	}

	upd, err := s.Update("living-room", func(t *TV) { t.Key = "secret"; t.ID = "hijack" })
	if err != nil {
		t.Fatal(err)
	}
	if upd.Key != "secret" || upd.ID != "living-room" {
		t.Errorf("Update() = %+v", upd)
	}
	if _, err := s.Update("nope", func(*TV) {}); !errors.Is(err, ErrNotFound) {
		t.Errorf("Update(nope) = %v, want ErrNotFound", err)
	}

	if err := s.Remove("living-room"); err != nil {
		t.Fatal(err)
	}
	if err := s.Remove("living-room"); !errors.Is(err, ErrNotFound) {
		t.Errorf("second Remove() = %v, want ErrNotFound", err)
	}
	tvs, _ := s.List()
	if len(tvs) != 0 {
		t.Errorf("List() after Remove = %v", tvs)
	}
}

func TestFileModeAndFormat(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "data")
	s := New(dir)
	if err := s.Add(livingRoom); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(filepath.Join(dir, FileName))
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Errorf("mode = %v, want 0600", fi.Mode().Perm())
	}
	di, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if di.Mode().Perm() != 0o700 {
		t.Errorf("dir mode = %v, want 0700", di.Mode().Perm())
	}
	raw, _ := os.ReadFile(filepath.Join(dir, FileName)) //nolint:gosec // a test temp dir
	want := `{
  "tvs": [
    {
      "id": "living-room",
      "name": "Living room TV",
      "family": "lg-webos",
      "host": "192.168.68.66",
      "mac": "20:3d:bd:38:e1:c8",
      "model": "49UJ634V-ZD",
      "key": ""
    }
  ]
}
`
	if string(raw) != want {
		t.Errorf("file =\n%s\nwant\n%s", raw, want)
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 1 {
		t.Errorf("dir holds %d files, want only %s", len(entries), FileName)
	}
}

func TestCorruptFile(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, FileName), []byte("{nope"), 0o600); err != nil {
		t.Fatal(err)
	}
	s := New(dir)
	if _, err := s.List(); err == nil {
		t.Error("List() of a corrupt file returned no error")
	}
	if err := s.Add(livingRoom); err == nil {
		t.Error("Add() over a corrupt file returned no error")
	}
}

func TestConcurrentAdds(t *testing.T) {
	s := New(t.TempDir())
	var wg sync.WaitGroup
	for i := range 20 {
		wg.Go(func() {
			tv := livingRoom
			tv.ID = fmt.Sprintf("tv-%d", i)
			if err := s.Add(tv); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	tvs, err := s.List()
	if err != nil || len(tvs) != 20 {
		t.Errorf("List() = %d TVs, %v; want 20", len(tvs), err)
	}
}
