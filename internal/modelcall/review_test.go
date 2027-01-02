package modelcall

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"go.klarlabs.de/mnemos/internal/filelock"
)

// A call has given up only once its own time limit has passed.
func TestAStartCountsOnlyAfterItsOwnTimeLimit(t *testing.T) {
	path := filepath.Join(t.TempDir(), "model-calls.jsonl")
	at := func(ago time.Duration) string { return time.Now().Add(-ago).UTC().Format(time.RFC3339Nano) }
	lines := `{"time":"` + at(30*time.Minute) + `","id":"a","caller":"long","timeout_ms":3600000}` + "\n" +
		`{"time":"` + at(time.Minute) + `","id":"b","caller":"short","timeout_ms":1000}` + "\n"
	if err := os.WriteFile(path, []byte(lines), 0o600); err != nil {
		t.Fatal(err)
	}
	got := Summary(path, time.Now().Add(-24*time.Hour), time.Now())
	if got["long"].Calls != 0 || got["short"].Unfinished != 1 {
		t.Errorf("%+v", got)
	}
}

// The log moves only while nobody else is moving it; a call never waits long.
func TestTheLogMovesUnderTheLock(t *testing.T) {
	path := filepath.Join(t.TempDir(), "model-calls.jsonl")
	if err := os.WriteFile(path, make([]byte, maxBytes), 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(path+".lock", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	if err := filelock.TryLock(f); err != nil {
		t.Fatal(err)
	}
	Install(path)
	t.Cleanup(func() { Install("") })
	call(context.Background(), t, "http://127.0.0.1:1/nothing")
	if _, err := os.Stat(path + ".1"); err == nil {
		t.Fatal("moved while another run held the lock")
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	call(context.Background(), t, "http://127.0.0.1:1/nothing")
	if _, err := os.Stat(path + ".1"); err != nil {
		t.Error("not moved once the lock is free")
	}
}

// The limit of the HTTP client is written on the line a call starts with.
func TestAStartCarriesTheClientsTimeLimit(t *testing.T) {
	path := filepath.Join(t.TempDir(), "model-calls.jsonl")
	Install(path)
	t.Cleanup(func() { Install("") })
	client := &http.Client{Timeout: 7 * time.Second, Transport: Transport(Chat, "p", "m", nil)}
	if resp, err := client.Get("http://127.0.0.1:1/x"); err == nil {
		_ = resp.Body.Close()
	}
	raw, err := os.ReadFile(path)
	if err != nil || !strings.Contains(string(raw), `"timeout_ms":6`) && !strings.Contains(string(raw), `"timeout_ms":7000`) {
		t.Errorf("%v %s", err, raw)
	}
}

// A connection that never came about is not a model that answered too slowly,
// also when a time limit ended the wait.
func TestNoConnectionIsUnreachable(t *testing.T) {
	path := filepath.Join(t.TempDir(), "model-calls.jsonl")
	Install(path)
	t.Cleanup(func() { Install("") })
	never := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	}}
	client := &http.Client{Timeout: 100 * time.Millisecond, Transport: Transport(Chat, "p", "m", never)}
	if resp, err := client.Get("http://model.invalid/x"); err == nil {
		_ = resp.Body.Close()
		t.Fatal("answered")
	}
	got := Summary(path, time.Now().Add(-time.Hour), time.Now())
	if got["other"] != (Counts{Calls: 1, Unreachable: 1}) {
		t.Errorf("%+v", got["other"])
	}
}

// A connection that stood and then broke has failed: the model was reached.
func TestABrokenConnectionHasFailed(t *testing.T) {
	path := filepath.Join(t.TempDir(), "model-calls.jsonl")
	Install(path)
	t.Cleanup(func() { Install("") })
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		c, _, err := w.(http.Hijacker).Hijack()
		if err == nil {
			_ = c.Close()
		}
	}))
	defer srv.Close()
	client := &http.Client{Transport: Transport(Chat, "p", "m", &http.Transport{})}
	if resp, err := client.Post(srv.URL, "text/plain", strings.NewReader("x")); err == nil {
		_ = resp.Body.Close()
		t.Fatal("answered")
	}
	got := Summary(path, time.Now().Add(-time.Hour), time.Now())
	if got["other"] != (Counts{Calls: 1, Failed: 1}) {
		t.Errorf("%+v", got["other"])
	}
}
