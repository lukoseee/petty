package blobstore

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLocalPutGetDelete(t *testing.T) {
	ctx := context.Background()
	s, err := NewLocal(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	n, err := s.Put(ctx, "thumbs/u1/m1/thumb_400.jpg", strings.NewReader("hello"))
	if err != nil || n != 5 {
		t.Fatalf("put: n=%d err=%v", n, err)
	}
	// Overwrite replaces atomically.
	if _, err := s.Put(ctx, "thumbs/u1/m1/thumb_400.jpg", strings.NewReader("bye")); err != nil {
		t.Fatal(err)
	}
	rc, err := s.Get(ctx, "thumbs/u1/m1/thumb_400.jpg")
	if err != nil {
		t.Fatal(err)
	}
	got, _ := io.ReadAll(rc)
	_ = rc.Close()
	if string(got) != "bye" {
		t.Fatalf("got %q", got)
	}

	if err := s.Delete(ctx, "thumbs/u1/m1/thumb_400.jpg"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Get(ctx, "thumbs/u1/m1/thumb_400.jpg"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("after delete: %v", err)
	}
	if err := s.Delete(ctx, "thumbs/u1/m1/thumb_400.jpg"); err != nil {
		t.Fatalf("second delete: %v", err)
	}
	// Empty parent directories are cleaned up, the root stays.
	if _, err := os.Stat(filepath.Join(s.root, "thumbs")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("empty dirs left behind: %v", err)
	}
	if _, err := os.Stat(s.root); err != nil {
		t.Fatal("root removed")
	}
}

func TestLocalRejectsBadKeys(t *testing.T) {
	s, _ := NewLocal(t.TempDir())
	for _, k := range []string{"", "../x", "a/../../x", "/abs", "a//b", "a/./b", ".hidden", "a\\b", "sp ace"} {
		if _, err := s.Put(context.Background(), k, bytes.NewReader(nil)); !errors.Is(err, ErrInvalidKey) {
			t.Errorf("key %q accepted: %v", k, err)
		}
	}
}

func TestLocalPutFailureLeavesNoPartialBlob(t *testing.T) {
	s, _ := NewLocal(t.TempDir())
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := s.Put(ctx, "staging/x", strings.NewReader("data")); err == nil {
		t.Fatal("expected error from cancelled context")
	}
	if _, err := s.Get(context.Background(), "staging/x"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("partial blob visible: %v", err)
	}
	entries, _ := os.ReadDir(filepath.Join(s.root, "staging"))
	if len(entries) != 0 {
		t.Fatalf("temp files left: %v", entries)
	}
}
