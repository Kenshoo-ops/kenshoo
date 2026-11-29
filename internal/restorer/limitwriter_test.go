package restorer

import (
	"bytes"
	"testing"
)

func TestLimitWriterRefusesOverrun(t *testing.T) {
	var buf bytes.Buffer
	lw := &limitWriter{w: &buf, left: 5}
	if _, err := lw.Write([]byte("abc")); err != nil {
		t.Fatalf("write within the limit failed: %v", err)
	}
	if _, err := lw.Write([]byte("def")); err == nil {
		t.Fatal("write past the limit succeeded")
	}
	if buf.String() != "abc" {
		t.Fatalf("file holds %q, want %q", buf.String(), "abc")
	}
}
