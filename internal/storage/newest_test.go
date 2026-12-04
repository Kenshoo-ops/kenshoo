package storage

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestIsNewer(t *testing.T) {
	t0 := time.Date(2026, 12, 1, 3, 0, 0, 0, time.UTC)
	tests := []struct {
		name       string
		cand, best Object
		want       bool
	}{
		{"later time wins", Object{Key: "a", LastModified: t0.Add(time.Second)}, Object{Key: "z", LastModified: t0}, true},
		{"earlier time loses", Object{Key: "z", LastModified: t0}, Object{Key: "a", LastModified: t0.Add(time.Second)}, false},
		{"equal time, greater key wins", Object{Key: "b", LastModified: t0}, Object{Key: "a", LastModified: t0}, true},
		{"equal time, smaller key loses", Object{Key: "a", LastModified: t0}, Object{Key: "b", LastModified: t0}, false},
		{"an object is not newer than itself", Object{Key: "a", LastModified: t0}, Object{Key: "a", LastModified: t0}, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := isNewer(tc.cand, tc.best); got != tc.want {
				t.Errorf("isNewer(%v, %v) = %v, want %v", tc.cand, tc.best, got, tc.want)
			}
		})
	}
}

// Go randomizes map iteration order, so without a tie-break the winner among objects with the
// same time would change from run to run.
func TestMemStoreRecentEqualTimeIsDeterministic(t *testing.T) {
	base := time.Date(2026, 12, 1, 3, 0, 0, 0, time.UTC)
	for run := 0; run < 20; run++ {
		s := NewMemStore()
		for i := 0; i < 20; i++ {
			s.Put(fmt.Sprintf("app/backup-%02d.dump", i), []byte("x"), base)
		}
		got, err := s.Recent(context.Background(), "app/", "", 1)
		if err != nil {
			t.Fatal(err)
		}
		if len(got.Newest) != 1 || got.Newest[0].Key != "app/backup-19.dump" {
			t.Fatalf("run %d: newest = %v, want app/backup-19.dump", run, keysOf(got.Newest))
		}
	}
}

// s3ListTied lists the given keys, all with the same LastModified, in the order given.
func s3ListTied(keys ...string) string {
	var b strings.Builder
	fmt.Fprintf(&b, `<?xml version="1.0" encoding="UTF-8"?>
<ListBucketResult xmlns="http://s3.amazonaws.com/doc/2006-03-01/">
  <Name>db-backups</Name>
  <Prefix>my-app/</Prefix>
  <KeyCount>%d</KeyCount>
  <MaxKeys>1000</MaxKeys>
  <IsTruncated>false</IsTruncated>
`, len(keys))
	for _, k := range keys {
		fmt.Fprintf(&b, "  <Contents><Key>%s</Key><LastModified>2026-10-27T03:00:00.000Z</LastModified><Size>20</Size></Contents>\n", k)
	}
	b.WriteString("</ListBucketResult>")
	return b.String()
}

func TestS3StoreRecentEqualTimeTieBreaksByKey(t *testing.T) {
	orders := map[string][]string{
		"ascending listing":  {"my-app/a.dump", "my-app/b.dump"},
		"descending listing": {"my-app/b.dump", "my-app/a.dump"},
	}
	for name, keys := range orders {
		t.Run(name, func(t *testing.T) {
			srv := fakeS3(t, map[string]string{"": s3ListTied(keys...)}, nil)
			st := newTestS3Store(t, srv)
			got, err := st.Recent(context.Background(), "my-app/", "", 1)
			if err != nil {
				t.Fatalf("Recent: %v", err)
			}
			if len(got.Newest) != 1 || got.Newest[0].Key != "my-app/b.dump" {
				t.Errorf("newest = %v, want my-app/b.dump", keysOf(got.Newest))
			}
		})
	}
}
