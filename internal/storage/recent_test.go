package storage

import (
	"context"
	"reflect"
	"testing"
	"time"
)

func keysOf(objs []Object) []string {
	out := make([]string, 0, len(objs))
	for _, o := range objs {
		out = append(out, o.Key)
	}
	return out
}

// The same objects in any listing order must give the same answer: S3 does not promise an order
// that has anything to do with age.
func TestListingKeepsTheNewestNoMatterTheOrder(t *testing.T) {
	t0 := time.Date(2026, 12, 1, 3, 0, 0, 0, time.UTC)
	a := Object{Key: "a", LastModified: t0.Add(-3 * time.Hour)}
	b := Object{Key: "b", LastModified: t0.Add(-2 * time.Hour)}
	c := Object{Key: "c", LastModified: t0.Add(-1 * time.Hour)}
	d := Object{Key: "d", LastModified: t0}
	orders := [][]Object{{a, b, c, d}, {d, c, b, a}, {b, d, a, c}, {c, a, d, b}}

	tests := []struct {
		name      string
		n         int
		wantCount int
		wantKeys  []string
	}{
		{"two newest", 2, 4, []string{"d", "c"}},
		{"one newest", 1, 4, []string{"d"}},
		{"n larger than the listing", 9, 4, []string{"d", "c", "b", "a"}},
		{"n zero still counts", 0, 4, []string{}},
		{"a negative n still counts and does not panic", -1, 4, []string{}},
	}
	for _, tc := range tests {
		for i, order := range orders {
			var l Listing
			for _, o := range order {
				l.add(o, tc.n)
			}
			if l.Count != tc.wantCount {
				t.Errorf("%s, order %d: Count = %d, want %d", tc.name, i, l.Count, tc.wantCount)
			}
			if got := keysOf(l.Newest); !reflect.DeepEqual(got, tc.wantKeys) {
				t.Errorf("%s, order %d: Newest = %v, want %v", tc.name, i, got, tc.wantKeys)
			}
		}
	}
}

func TestListingTiesGoToTheGreaterKey(t *testing.T) {
	t0 := time.Date(2026, 12, 1, 3, 0, 0, 0, time.UTC)
	var l Listing
	for _, k := range []string{"b", "c", "a"} {
		l.add(Object{Key: k, LastModified: t0}, 2)
	}
	if got, want := keysOf(l.Newest), []string{"c", "b"}; !reflect.DeepEqual(got, want) {
		t.Errorf("Newest = %v, want %v", got, want)
	}
}

func TestMemStoreRecent(t *testing.T) {
	t0 := time.Date(2026, 12, 1, 3, 0, 0, 0, time.UTC)
	m := NewMemStore()
	m.Put("app/1.dump", []byte("x"), t0.Add(-2*time.Hour))
	m.Put("app/2.dump", []byte("xx"), t0.Add(-1*time.Hour))
	m.Put("app/3.dump.sha256", []byte("sum"), t0) // newest of all, but not a backup
	m.Put("other/9.dump", []byte("y"), t0)        // another prefix

	got, err := m.Recent(context.Background(), "app/", ".dump", 2)
	if err != nil {
		t.Fatal(err)
	}
	if got.Count != 2 {
		t.Errorf("Count = %d, want 2 (the suffix and the prefix both filter)", got.Count)
	}
	if want := []string{"app/2.dump", "app/1.dump"}; !reflect.DeepEqual(keysOf(got.Newest), want) {
		t.Errorf("Newest = %v, want %v", keysOf(got.Newest), want)
	}
	if got.Newest[0].Size != 2 {
		t.Errorf("Newest[0].Size = %d, want 2", got.Newest[0].Size)
	}

	empty, err := m.Recent(context.Background(), "nothing/", "", 2)
	if err != nil || empty.Count != 0 || len(empty.Newest) != 0 {
		t.Errorf("an empty listing must be Count 0 and no error, got %+v, %v", empty, err)
	}
}

func TestS3StoreRecentWalksAllPagesAndSkipsFolderMarkers(t *testing.T) {
	srv := fakeS3(t, map[string]string{"": s3ListPage1, "page2": s3ListPage2}, nil)
	st := newTestS3Store(t, srv)

	got, err := st.Recent(context.Background(), "my-app/", "", 5)
	if err != nil {
		t.Fatalf("Recent: %v", err)
	}
	if got.Count != 2 {
		t.Errorf("Count = %d, want 2 (the folder placeholder is not a backup)", got.Count)
	}
	if want := []string{"my-app/new.dump", "my-app/old.dump"}; !reflect.DeepEqual(keysOf(got.Newest), want) {
		t.Errorf("Newest = %v, want %v", keysOf(got.Newest), want)
	}

	none, err := st.Recent(context.Background(), "my-app/", ".sha256", 5)
	if err != nil || none.Count != 0 {
		t.Errorf("a suffix nothing matches must be Count 0 and no error, got %+v, %v", none, err)
	}
}

func TestS3StoreRecentEmptyBucketIsNotAnError(t *testing.T) {
	srv := fakeS3(t, map[string]string{"": s3ListEmpty}, nil)
	got, err := newTestS3Store(t, srv).Recent(context.Background(), "my-app/", "", 1)
	if err != nil || got.Count != 0 {
		t.Errorf("got %+v, %v; want Count 0 and no error", got, err)
	}
}

func TestS3StoreRecentReportsAListingError(t *testing.T) {
	// Page 2 is missing, so the fake answers 400: a half-read listing must not look like a result.
	srv := fakeS3(t, map[string]string{"": s3ListPage1}, nil)
	if _, err := newTestS3Store(t, srv).Recent(context.Background(), "my-app/", "", 1); err != nil {
		return
	}
	t.Fatal("expected an error when a page cannot be listed")
}
