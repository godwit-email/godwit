package graph

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/godwit-email/godwit/backend"
	"github.com/godwit-email/godwit/backend/conn"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func importResponse(status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body))}
}

func importReceiver(t *testing.T, ids string, mime func(context.Context, string) (*http.Response, error)) *Receiver {
	t.Helper()
	var messages []graphMessage
	for _, id := range strings.Fields(ids) {
		var m graphMessage
		require.NoError(t, json.Unmarshal([]byte(`{"isRead":true,"isDraft":false,"flag":{},"categories":[],"receivedDateTime":"2025-01-01T00:00:00Z"}`), &m))
		m.ID = id
		messages = append(messages, m)
	}
	body, err := json.Marshal(msgListResp{Value: messages, DeltaLink: "/done"})
	require.NoError(t, err)
	c := linkClient(nil)
	c.http.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if strings.HasSuffix(r.URL.Path, "/$value") {
			assert.Equal(t, `IdType="ImmutableId"`, r.Header.Get("Prefer"))
			return mime(r.Context(), strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/v1.0/me/messages/"), "/$value"))
		}
		return importResponse(200, string(body)), nil
	})
	return &Receiver{c}
}

func TestMIMEParallelOrderedImports(t *testing.T) {
	for _, mode := range []string{"delta", "window", "older"} {
		t.Run(mode, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var active, calls atomic.Int32
				r := importReceiver(t, "a b c d e e gone", func(ctx context.Context, id string) (*http.Response, error) {
					calls.Add(1)
					active.Add(1)
					defer active.Add(-1)
					time.Sleep(time.Second)
					if id == "gone" {
						return importResponse(404, ""), nil
					}
					if id == "a" {
						time.Sleep(time.Second / 2)
					}
					return importResponse(200, "Subject: "+id+"\r\n\r\nbody"), nil
				})
				var changes []backend.Change
				commit := func(p backend.Page) error { changes = append(changes, p.Changes...); return nil }
				done := make(chan error, 1)
				go func() {
					req := backend.SyncRequest{HeaderFields: []string{"Subject"}}
					var err error
					switch mode {
					case "delta":
						err = r.syncFolder(t.Context(), req, "f", commit)
					case "window":
						err = r.backfillWindow(t.Context(), req, "f", "/done", time.Time{}, commit)
					case "older":
						req.Only = []backend.FolderRef{"f"}
						req.Older = 7
						req.Folders = map[backend.FolderRef]backend.FolderState{"f": {Synced: true}}
						_, err = r.older(t.Context(), req, commit)
					}
					done <- err
				}()
				synctest.Wait()
				assert.EqualValues(t, 4, active.Load())
				require.NoError(t, <-done)
				require.Len(t, changes, 6)
				assert.EqualValues(t, 6, calls.Load())
				for i, id := range []string{"a", "b", "c", "d", "e", "e"} {
					m := changes[i].(backend.MessageAppeared)
					assert.Equal(t, id, m.Location.ServerID)
					assert.True(t, m.Flags.Seen && m.Backfill)
					if i == 5 {
						assert.Nil(t, m.Content)
						continue
					}
					require.NotNil(t, m.Content)
					assert.Contains(t, string(m.Content.Header), "Subject: "+id)
					assert.Equal(t, 2025, m.Content.Date.Year())
				}
			})
		})
	}
}

func TestMIMEFlushBeforeSlowDownload(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := importReceiver(t, "first slow last", func(_ context.Context, id string) (*http.Response, error) {
			if id == "slow" {
				time.Sleep(3 * time.Second)
			}
			return importResponse(200, "Subject: test\r\n\r\nbody"), nil
		})
		start := time.Now()
		var pages []backend.Page
		err := r.syncFolder(t.Context(), backend.SyncRequest{}, "f", func(p backend.Page) error {
			if len(pages) == 0 {
				assert.Equal(t, 2*time.Second, time.Since(start))
			}
			pages = append(pages, p)
			return nil
		})
		require.NoError(t, err)
		require.Len(t, pages, 2)
		assert.Empty(t, pages[0].Folders)
		require.Len(t, pages[0].Changes, 1)
		assert.Equal(t, "first", pages[0].Changes[0].(backend.MessageAppeared).Location.ServerID)
		assert.Len(t, pages[1].Changes, 2)
		assert.True(t, pages[1].Folders["f"].Synced)
	})
}

func TestMIMEThrottle(t *testing.T) {
	var a, b, c atomic.Int32
	r := importReceiver(t, "a b c", func(_ context.Context, id string) (*http.Response, error) {
		switch id {
		case "a":
			if a.Add(1) == 1 {
				resp := importResponse(429, "")
				resp.Header.Set("Retry-After", "7")
				return resp, nil
			}
		case "b":
			if b.Add(1) == 1 {
				resp := importResponse(503, "")
				resp.Header.Set("Retry-After", "3")
				return resp, nil
			}
		case "c":
			c.Add(1)
		}
		return importResponse(200, "Subject: test\r\n\r\nbody"), nil
	})
	var waits []time.Duration
	r.c.cfg.Wait = func(_ context.Context, d time.Duration) error { waits = append(waits, d); return nil }
	require.NoError(t, r.syncFolder(t.Context(), backend.SyncRequest{}, "f", func(backend.Page) error { return nil }))
	assert.Equal(t, []time.Duration{7 * time.Second}, waits)
	assert.EqualValues(t, 2, a.Load())
	assert.EqualValues(t, 2, b.Load())
	assert.EqualValues(t, 1, c.Load())
}

func TestMIMEThrottleExhausted(t *testing.T) {
	var calls atomic.Int32
	r := importReceiver(t, "a", func(context.Context, string) (*http.Response, error) {
		calls.Add(1)
		return importResponse(429, ""), nil
	})
	r.c.cfg.Wait = func(context.Context, time.Duration) error { return nil }
	err := r.syncFolder(t.Context(), backend.SyncRequest{}, "f", func(backend.Page) error { t.Error("unexpected commit"); return nil })
	var busy *conn.BusyError
	require.ErrorAs(t, err, &busy)
	assert.EqualValues(t, conn.MaxRetries+1, calls.Load())
}

func TestMIMECancelsSiblings(t *testing.T) {
	for _, mode := range []string{"caller", "http", "commit"} {
		t.Run(mode, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				var stopped atomic.Bool
				failure := errors.New("failed")
				r := importReceiver(t, "first blocked", func(ctx context.Context, id string) (*http.Response, error) {
					if id == "blocked" {
						<-ctx.Done()
						stopped.Store(true)
						return nil, ctx.Err()
					}
					time.Sleep(time.Second)
					switch mode {
					case "http":
						return nil, failure
					case "caller":
						cancel()
						return nil, ctx.Err()
					}
					return importResponse(200, "Subject: test\r\n\r\nbody"), nil
				})
				err := r.syncFolder(ctx, backend.SyncRequest{}, "f", func(p backend.Page) error {
					assert.Equal(t, "commit", mode)
					assert.Empty(t, p.Folders)
					return failure
				})
				if mode == "caller" {
					require.ErrorIs(t, err, context.Canceled)
				} else {
					require.ErrorIs(t, err, failure)
				}
				assert.True(t, stopped.Load())
			})
		})
	}
}
