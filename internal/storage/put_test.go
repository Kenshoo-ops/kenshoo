package storage

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestMemStorePutObjectStoresReadableData(t *testing.T) {
	m := NewMemStore()
	at := time.Date(2026, 12, 4, 3, 0, 0, 0, time.UTC)
	m.Clock = func() time.Time { return at }
	if err := m.PutObject(context.Background(), "results/a.json", []byte(`{"a":1}`)); err != nil {
		t.Fatal(err)
	}
	l, err := m.Recent(context.Background(), "results/", ".json", 5)
	if err != nil || l.Count != 1 || l.Newest[0].Key != "results/a.json" || l.Newest[0].Size != 7 || !l.Newest[0].LastModified.Equal(at) {
		t.Fatalf("listing = %+v, %v", l, err)
	}
	var b strings.Builder
	if err := m.Download(context.Background(), "results/a.json", &b); err != nil || b.String() != `{"a":1}` {
		t.Errorf("Download = %q, %v", b.String(), err)
	}
}

func TestMemStorePutObjectKeepsItsOwnCopyOfTheData(t *testing.T) {
	m := NewMemStore()
	data := []byte("original")
	_ = m.PutObject(context.Background(), "k", data)
	data[0] = 'X'
	got, _ := m.Data("k")
	if string(got) != "original" {
		t.Errorf("stored data = %q: the store must not alias the caller's slice", got)
	}
}

func TestMemStorePutObjectErrorStoresNothing(t *testing.T) {
	m := NewMemStore()
	m.PutErr = errors.New("denied")
	if err := m.PutObject(context.Background(), "k", []byte("x")); err == nil {
		t.Fatal("expected the injected error")
	}
	if len(m.Keys()) != 0 {
		t.Errorf("keys = %v, want none", m.Keys())
	}
}

// putSeen is what a fake bucket saw of one PUT.
type putSeen struct {
	path, contentType, auth, body string
}

func fakePutS3(t *testing.T, status int) (*httptest.Server, *[]putSeen) {
	t.Helper()
	var mu sync.Mutex
	var seen []putSeen
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		if r.Method == http.MethodPut {
			mu.Lock()
			seen = append(seen, putSeen{r.URL.Path, r.Header.Get("Content-Type"), r.Header.Get("Authorization"), string(b)})
			mu.Unlock()
		}
		if status != http.StatusOK {
			w.Header().Set("Content-Type", "application/xml")
			w.WriteHeader(status)
			_, _ = io.WriteString(w, `<?xml version="1.0"?><Error><Code>AccessDenied</Code><Message>denied</Message></Error>`)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(srv.Close)
	return srv, &seen
}

func TestS3StorePutObjectSendsTheKeyAndTheJSONBody(t *testing.T) {
	srv, seen := fakePutS3(t, http.StatusOK)
	st := newTestS3Store(t, srv)
	if err := st.PutObject(context.Background(), "results/r.json", []byte(`{"state":"verified"}`)); err != nil {
		t.Fatalf("PutObject: %v", err)
	}
	if len(*seen) != 1 {
		t.Fatalf("saw %d PUTs, want 1", len(*seen))
	}
	got := (*seen)[0]
	if got.path != "/"+s3TestBucket+"/results/r.json" || got.body != `{"state":"verified"}` || got.contentType != "application/json" {
		t.Errorf("PUT = %+v", got)
	}
}

func TestS3StorePutObjectErrorIsReturnedAndNamesTheKeyNotTheData(t *testing.T) {
	srv, _ := fakePutS3(t, http.StatusForbidden)
	st := newTestS3Store(t, srv)
	err := st.PutObject(context.Background(), "results/r.json", []byte("secret-body"))
	if err == nil {
		t.Fatal("expected an error for a 403")
	}
	if !strings.Contains(err.Error(), "results/r.json") {
		t.Errorf("error = %v, want it to name the key", err)
	}
	if strings.Contains(err.Error(), "secret-body") {
		t.Errorf("error = %v: it must not quote the report", err)
	}
}

// The results store signs with the credentials it was given, not with the AWS environment that
// the backup store uses: the two must never be mixed up.
func TestS3StoreWithItsOwnCredentialsIgnoresTheAWSEnvironment(t *testing.T) {
	srv, seen := fakePutS3(t, http.StatusOK)
	useFakeAWSEnv(t) // the environment says AWS_ACCESS_KEY_ID=test
	st, err := NewS3Store(context.Background(), S3Options{
		Endpoint: srv.URL, Region: "us-east-1", Bucket: s3TestBucket,
		AccessKeyID: "RESULTSKEY", SecretAccessKey: "results-secret",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.PutObject(context.Background(), "k.json", []byte("{}")); err != nil {
		t.Fatal(err)
	}
	auth := (*seen)[0].auth
	if !strings.Contains(auth, "Credential=RESULTSKEY/") {
		t.Errorf("Authorization = %q, want it signed with RESULTSKEY", auth)
	}
	if strings.Contains(auth, "Credential=test/") || strings.Contains(auth, "results-secret") {
		t.Errorf("Authorization = %q: wrong key used, or the secret leaked", auth)
	}
}

func TestS3StoreWithoutItsOwnCredentialsUsesTheAWSEnvironment(t *testing.T) {
	srv, seen := fakePutS3(t, http.StatusOK)
	st := newTestS3Store(t, srv) // no explicit credentials
	if err := st.PutObject(context.Background(), "k.json", []byte("{}")); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains((*seen)[0].auth, "Credential=test/") {
		t.Errorf("Authorization = %q, want the environment's key", (*seen)[0].auth)
	}
}

func TestNewS3StoreRefusesHalfAPairOfCredentials(t *testing.T) {
	for name, o := range map[string]S3Options{
		"key only":    {Region: "r", Bucket: "b", AccessKeyID: "k"},
		"secret only": {Region: "r", Bucket: "b", SecretAccessKey: "s"},
	} {
		if _, err := NewS3Store(context.Background(), o); err == nil || !strings.Contains(err.Error(), "both") {
			t.Errorf("%s: error = %v, want it to ask for both", name, err)
		}
	}
}
