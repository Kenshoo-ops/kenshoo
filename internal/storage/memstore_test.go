package storage

import (
	"bytes"
	"context"
	"testing"
	"time"
)

func TestMemStoreDownload(t *testing.T) {
	s := NewMemStore()
	s.Put("a", []byte("hello"), time.Now())
	var buf bytes.Buffer
	if err := s.Download(context.Background(), "a", &buf); err != nil {
		t.Fatal(err)
	}
	if buf.String() != "hello" {
		t.Errorf("data = %q, want hello", buf.String())
	}
	if err := s.Download(context.Background(), "missing", &buf); err == nil {
		t.Error("expected an error for a missing object")
	}
}
