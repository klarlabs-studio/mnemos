// Package modelcall records the calls made to a model: who asked, how large the
// call was, how long it took and how it ended. It never records what was asked
// or answered, an address or a key.
//
// A call writes a line when it starts and one when it ends, so that a call whose
// process was ended before it still shows. Nothing is written until a program
// [Install]s a path: a program that uses the library writes nothing.
package modelcall

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"go.klarlabs.de/mnemos/internal/filelock"
	"go.klarlabs.de/mnemos/internal/userdir"
)

// Chat and Embedding are the kinds of call.
const (
	Chat      = "chat"
	Embedding = "embedding"
)

// How a call ended.
const (
	outcomeOK          = "ok"
	outcomeDeadline    = "deadline"
	outcomeCancelled   = "cancelled"
	outcomeRefused     = "refused"
	outcomeFailed      = "failed"
	outcomeUnreachable = "unreachable"
)

const (
	// maxBytes is when the log moves to its one older file.
	maxBytes = 5 << 20
	// stillRunning is how long a start without an end may be a call under way,
	// where the call had no time limit of its own.
	stillRunning = 10 * time.Minute
)

type line struct {
	Time     time.Time `json:"time"`
	ID       string    `json:"id"`
	Caller   string    `json:"caller"`
	Kind     string    `json:"kind,omitempty"`
	Provider string    `json:"provider,omitempty"`
	Model    string    `json:"model,omitempty"`
	Sent     int64     `json:"sent,omitempty"`
	Received int64     `json:"received,omitempty"`
	Millis   int64     `json:"ms,omitempty"`
	// Limit is how long the caller waits at most, on the line a call starts
	// with.
	Limit  int64 `json:"timeout_ms,omitempty"`
	Status int   `json:"status,omitempty"`
	// Outcome is empty on the line a call starts with.
	Outcome string `json:"outcome,omitempty"`
}

var installed atomic.Value

// Install sets the file calls are recorded in; empty records nothing.
func Install(path string) { installed.Store(path) }

// DefaultPath is the log in the person's state folder, empty where they have
// none. A relative folder counts as none.
func DefaultPath() string {
	path, err := userdir.Path("XDG_STATE_HOME", []string{".local", "state"}, "mnemos", "model-calls.jsonl")
	if err != nil {
		return ""
	}
	return path
}

type callerKey struct{}

// WithCaller names who makes the calls made with this context.
func WithCaller(ctx context.Context, caller string) context.Context {
	return context.WithValue(ctx, callerKey{}, caller)
}

func callerOf(ctx context.Context) string {
	if name, _ := ctx.Value(callerKey{}).(string); name != "" {
		return name
	}
	return "other"
}

// Transport records the calls made through next, or through the default
// transport.
func Transport(kind, provider, model string, next http.RoundTripper) http.RoundTripper {
	if next == nil {
		next = http.DefaultTransport
	}
	return transport{kind: kind, provider: provider, model: model, next: next}
}

type transport struct {
	kind, provider, model string
	next                  http.RoundTripper
}

// RoundTrip implements [http.RoundTripper].
func (t transport) RoundTrip(req *http.Request) (*http.Response, error) {
	path, _ := installed.Load().(string)
	if path == "" {
		return t.next.RoundTrip(req)
	}
	var id [8]byte
	_, _ = rand.Read(id[:])
	start := time.Now()
	entry := line{Time: start.UTC(), ID: hex.EncodeToString(id[:]), Caller: callerOf(req.Context()),
		Kind: t.kind, Provider: t.provider, Model: t.model, Sent: max(req.ContentLength, 0)}
	begin := entry
	if deadline, ok := req.Context().Deadline(); ok {
		begin.Limit = max(deadline.Sub(start).Milliseconds(), 1)
	}
	write(path, begin)
	finish := func(how string, status int, received int64) {
		done := entry
		done.Time, done.Status, done.Received = time.Now().UTC(), status, received
		done.Millis = time.Since(start).Milliseconds()
		done.Outcome = how
		write(path, done)
	}
	end := func(status int, received int64, err error) {
		finish(outcome(req.Context(), status, err), status, received)
	}
	var connected atomic.Bool
	traced := httptrace.WithClientTrace(req.Context(), &httptrace.ClientTrace{
		GotConn: func(httptrace.GotConnInfo) { connected.Store(true) },
	})
	resp, err := t.next.RoundTrip(req.WithContext(traced))
	if err != nil {
		// A connection that never came about is no slow answer, also when a
		// time limit ended the wait.
		how := outcome(req.Context(), 0, err)
		switch {
		case !connected.Load() && how != outcomeCancelled:
			how = outcomeUnreachable
		case connected.Load() && how == outcomeUnreachable:
			// It stood and then broke.
			how = outcomeFailed
		}
		finish(how, 0, 0)
		return resp, err
	}
	resp.Body = &body{ReadCloser: resp.Body, end: func(received int64, readErr error) { end(resp.StatusCode, received, readErr) }}
	return resp, nil
}

// body ends the record when the answer has been read.
type body struct {
	io.ReadCloser
	end      func(received int64, err error)
	received int64
	err      error
	once     sync.Once
}

// Read implements [io.Reader].
func (b *body) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	b.received += int64(n)
	if err != nil && !errors.Is(err, io.EOF) {
		b.err = err
	}
	return n, err
}

// Close implements [io.Closer].
func (b *body) Close() error {
	err := b.ReadCloser.Close()
	b.once.Do(func() { b.end(b.received, b.err) })
	return err
}

func outcome(ctx context.Context, status int, err error) string {
	if err != nil {
		var timeout net.Error
		switch {
		case errors.Is(ctx.Err(), context.DeadlineExceeded), errors.As(err, &timeout) && timeout.Timeout():
			return outcomeDeadline
		case errors.Is(ctx.Err(), context.Canceled):
			return outcomeCancelled
		case status == 0:
			return outcomeUnreachable
		}
		return outcomeFailed
	}
	switch status {
	case http.StatusUnauthorized, http.StatusPaymentRequired, http.StatusForbidden, http.StatusNotFound:
		return outcomeRefused
	}
	if status >= http.StatusBadRequest {
		return outcomeFailed
	}
	return outcomeOK
}

// write appends one line. A log that cannot be written never touches the call.
func write(path string, entry line) {
	raw, err := json.Marshal(entry)
	if err != nil {
		return
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return
	}
	rotate(path)
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600) //nolint:gosec // G304: the log's own path
	if err != nil {
		return
	}
	_, _ = f.Write(append(raw, '\n'))
	_ = f.Close()
}

// rotate moves a full log to the one older file, unless another run is doing
// so: a call never waits for the log.
func rotate(path string) {
	if info, err := os.Stat(path); err != nil || info.Size() < maxBytes {
		return
	}
	lock, err := os.OpenFile(path+".lock", os.O_CREATE|os.O_RDWR, 0o600) //nolint:gosec // G304: beside the log
	if err != nil {
		return
	}
	defer func() { _ = lock.Close() }()
	if filelock.TryLock(lock) != nil {
		return
	}
	// The size again: it may have been moved while the lock was taken.
	if info, err := os.Stat(path); err == nil && info.Size() >= maxBytes {
		_ = os.Rename(path, path+".1")
	}
}

// Counts is how the calls of one caller ended. Calls is all of them, those that
// ended well included.
type Counts struct {
	Calls, Deadline, Cancelled, Refused, Failed, Unreachable, Unfinished int
}

// GaveUp counts the calls nobody waited for: past their deadline, cancelled, or
// ended with their process.
func (c Counts) GaveUp() int { return c.Deadline + c.Cancelled + c.Unfinished }

// Summary counts by caller the calls recorded since since. A start with no end
// counts once its time limit has passed at now.
func Summary(path string, since, now time.Time) map[string]Counts {
	if !filepath.IsAbs(path) {
		return map[string]Counts{}
	}
	started, ended := map[string]line{}, map[string]line{}
	for _, p := range []string{path + ".1", path} {
		f, err := os.Open(p) //nolint:gosec // G304: the log's own path
		if err != nil {
			continue
		}
		lines := bufio.NewScanner(f)
		for lines.Scan() {
			var l line
			if json.Unmarshal(lines.Bytes(), &l) != nil || l.ID == "" || l.Time.Before(since) {
				continue
			}
			if l.Outcome == "" {
				started[l.ID] = l
			} else {
				ended[l.ID] = l
			}
		}
		_ = f.Close()
	}
	out := map[string]Counts{}
	for id, l := range ended {
		delete(started, id)
		c := out[l.Caller]
		c.Calls++
		switch l.Outcome {
		case outcomeDeadline:
			c.Deadline++
		case outcomeCancelled:
			c.Cancelled++
		case outcomeRefused:
			c.Refused++
		case outcomeFailed:
			c.Failed++
		case outcomeUnreachable:
			c.Unreachable++
		}
		out[l.Caller] = c
	}
	for _, l := range started {
		limit := stillRunning
		if l.Limit > 0 {
			limit = time.Duration(l.Limit) * time.Millisecond
		}
		if now.Sub(l.Time) <= limit {
			continue
		}
		c := out[l.Caller]
		c.Calls++
		c.Unfinished++
		out[l.Caller] = c
	}
	return out
}
