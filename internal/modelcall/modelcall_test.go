package modelcall

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func call(ctx context.Context, t *testing.T, url string) {
	t.Helper()
	client := &http.Client{Transport: Transport(Chat, "ollama", "m1", nil)}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, strings.NewReader("SECRET-PROMPT"))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer SECRET-KEY")
	resp, err := client.Do(req)
	if err != nil {
		return
	}
	_, _ = io.ReadAll(resp.Body)
	_ = resp.Body.Close()
}

func TestEveryOutcomeIsRecordedWithoutTheTextOfTheCall(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state", "model-calls.jsonl")
	Install(path)
	t.Cleanup(func() { Install("") })
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		switch r.URL.Path {
		case "/missing":
			w.WriteHeader(http.StatusNotFound)
		case "/broken":
			w.WriteHeader(http.StatusInternalServerError)
		case "/slow":
			<-r.Context().Done()
		case "/slowbody":
			w.(http.Flusher).Flush()
			<-r.Context().Done()
		}
		_, _ = w.Write([]byte("SECRET-ANSWER"))
	}))
	defer srv.Close()
	ctx := WithCaller(context.Background(), "extraction")
	for _, p := range []string{"/ok", "/missing", "/broken"} {
		call(ctx, t, srv.URL+p)
	}
	for _, p := range []string{"/slow", "/slowbody"} {
		short, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
		call(short, t, srv.URL+p)
		cancel()
	}
	gone, cancel := context.WithCancel(ctx)
	time.AfterFunc(100*time.Millisecond, cancel)
	call(gone, t, srv.URL+"/slow")
	call(context.Background(), t, "http://127.0.0.1:1/nothing")

	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{"SECRET", "127.0.0.1"} {
		if strings.Contains(string(raw), secret) {
			t.Errorf("the log holds %s:\n%s", secret, raw)
		}
	}
	if info, err := os.Stat(path); err != nil || (runtime.GOOS != "windows" && info.Mode().Perm() != 0o600) {
		t.Errorf("mode %v %v", info.Mode(), err)
	}
	got := Summary(path, time.Now().Add(-time.Hour), time.Now())
	want := Counts{Calls: 6, Deadline: 2, Cancelled: 1, Refused: 1, Failed: 1}
	if got["extraction"] != want {
		t.Errorf("extraction: %+v, want %+v\n%s", got["extraction"], want, raw)
	}
	if got["other"] != (Counts{Calls: 1, Unreachable: 1}) {
		t.Errorf("other: %+v", got["other"])
	}
}

// A call whose process ends before it does leaves only its start.
func TestACallThatNeverEndedIsCounted(t *testing.T) {
	path := filepath.Join(t.TempDir(), "model-calls.jsonl")
	old := time.Now().Add(-time.Hour).UTC().Format(time.RFC3339Nano)
	fresh := time.Now().UTC().Format(time.RFC3339Nano)
	lines := `{"time":"` + old + `","id":"a","caller":"narration"}` + "\n" +
		`{"time":"` + fresh + `","id":"b","caller":"narration"}` + "\n" + "not json\n"
	if err := os.WriteFile(path, []byte(lines), 0o600); err != nil {
		t.Fatal(err)
	}
	got := Summary(path, time.Now().Add(-24*time.Hour), time.Now())
	if got["narration"] != (Counts{Calls: 1, Unfinished: 1}) {
		t.Errorf("%+v", got["narration"])
	}
	if got["narration"].GaveUp() != 1 {
		t.Error("an unfinished call gave up")
	}
}

func TestTheLogStaysSmall(t *testing.T) {
	path := filepath.Join(t.TempDir(), "model-calls.jsonl")
	if err := os.WriteFile(path, make([]byte, maxBytes), 0o600); err != nil {
		t.Fatal(err)
	}
	Install(path)
	t.Cleanup(func() { Install("") })
	call(context.Background(), t, "http://127.0.0.1:1/nothing")
	info, err := os.Stat(path)
	if err != nil || info.Size() >= maxBytes {
		t.Fatalf("%v %v", info.Size(), err)
	}
	if _, err := os.Stat(path + ".1"); err != nil {
		t.Error("the older file is not kept")
	}
}
