package remote

import (
	"bytes"
	"context"
	"crypto/x509"
	"encoding/json/jsontext"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/transport/local"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

func testDevice(t *testing.T, handler http.HandlerFunc) *Client {
	t.Helper()
	s := httptest.NewTLSServer(handler)
	t.Cleanup(s.Close)
	roots := x509.NewCertPool()
	roots.AddCert(s.Certificate())
	client, err := NewClient(s.URL, "test-owner", roots)
	qt.Assert(t, err, qt.IsNil)
	t.Cleanup(client.Close)
	return client
}

func TestDeviceCommandAndSnapshot(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	h := Hello{Epoch: 3, ServerID: "test", Write: true}
	client := testDevice(t, func(w http.ResponseWriter, r *http.Request) {
		c.Check(r.Header.Get("Authorization"), qt.Equals, "Bearer test-owner")
		if r.URL.Path == "/api/v1/hello" {
			c.Check(r.Header.Get(authorityHeader), qt.Equals, "")
			send(w, http.StatusOK, h)
			return
		}
		c.Check(r.Header.Get(authorityHeader), qt.Equals, "test/3")
		switch r.URL.Path {
		case snapshotPath:
			w.Header().Set("Content-Type", "application/vnd.sqlite3")
			w.Header().Set(seqHeader, "0")
			_, err := io.WriteString(w, "verified separately")
			c.Check(err, qt.IsNil)
		case "/api/v1/command":
			var cmd Command
			c.Check(decode(w, r, &cmd), qt.IsTrue)
			c.Check(cmd.Method, qt.Equals, ipc.MethodTasksList)
			send(w, http.StatusOK, Response{Result: jsontext.Value(`{"tasks":[]}`)})
		default:
			http.NotFound(w, r)
		}
	})
	hello, err := client.Hello(t.Context())
	c.Assert(err, qt.IsNil)
	c.Assert(hello.ServerID, qt.Equals, h.ServerID)
	c.Assert(hello.Epoch, qt.Equals, h.Epoch)
	got, err := client.Call(t.Context(), hello, Command{Method: ipc.MethodTasksList, Params: jsontext.Value("{}")})
	c.Assert(err, qt.IsNil)
	c.Assert(string(got), qt.Equals, `{"tasks":[]}`)
	var buf bytes.Buffer
	seq, err := client.Download(t.Context(), h, &buf)
	c.Assert(err, qt.IsNil)
	c.Assert(seq, qt.Equals, int64(0))
	c.Assert(buf.String(), qt.Equals, "verified separately")
}

func TestDeviceFailureClasses(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	_, err := NewClient("http://tasks.example.org", "test-owner", nil)
	c.Assert(err, qt.IsNotNil)
	_, err = NewClient("https://tasks.example.org", "", nil)
	c.Assert(err, qt.ErrorIs, ErrAccess)
	for _, status := range []int{http.StatusUnauthorized, http.StatusConflict, http.StatusServiceUnavailable, http.StatusTemporaryRedirect} {
		client := testDevice(t, func(w http.ResponseWriter, r *http.Request) {
			c.Check(r.URL.Path, qt.Equals, "/api/v1/hello")
			w.Header().Set("Location", "/moved")
			w.WriteHeader(status)
		})
		_, err = client.Hello(t.Context())
		c.Assert(err, qt.IsNotNil)
		c.Assert(errors.Is(err, ErrAccess), qt.Equals, status == http.StatusUnauthorized)
		c.Assert(errors.Is(err, ErrAuthority), qt.Equals, status == http.StatusConflict)
	}
}

func TestDeviceIncompleteResponses(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	h := Hello{ServerID: "test", Epoch: 3}
	for _, seq := range []string{"-1", "invalid", "1"} {
		client := testDevice(t, func(w http.ResponseWriter, _ *http.Request) {
			if seq != "1" {
				w.Header().Set("Content-Type", "application/vnd.sqlite3")
			}
			w.Header().Set(seqHeader, seq)
		})
		_, err := client.Download(t.Context(), h, io.Discard)
		c.Assert(err, qt.IsNotNil)
	}
	client := testDevice(t, func(w http.ResponseWriter, _ *http.Request) { send(w, http.StatusOK, Response{}) })
	cmd := Command{Method: ipc.MethodTasksList, Params: jsontext.Value("{}")}
	_, err := client.Call(t.Context(), h, cmd)
	c.Assert(err, qt.ErrorMatches, "missing command result")
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err = client.Call(ctx, h, cmd)
	c.Assert(err, qt.ErrorIs, context.Canceled)
	_, err = client.Download(ctx, h, io.Discard)
	c.Assert(err, qt.ErrorIs, context.Canceled)
	cmd.Params = jsontext.Value("{")
	_, err = client.Call(t.Context(), h, cmd)
	c.Assert(err, qt.IsNotNil)
	client = testDevice(t, func(w http.ResponseWriter, _ *http.Request) { problem(w, http.StatusOK, ipc.CodeRevisionConflict) })
	cmd.Params = jsontext.Value("{}")
	_, err = client.Call(t.Context(), h, cmd)
	var ce *local.CallError
	c.Assert(errors.As(err, &ce), qt.IsTrue)
	c.Assert(ce.Method, qt.Equals, cmd.Method)
}

func TestDeviceJSONLimit(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	for _, extra := range []int{0, 1} {
		body := "{}" + strings.Repeat(" ", 2*ipc.MaxFrameSize-2+extra)
		resp := &http.Response{Body: io.NopCloser(strings.NewReader(body))}
		err := readJSON(resp, &Hello{})
		c.Assert(err == nil, qt.Equals, extra == 0, qt.Commentf("extra bytes %d", extra))
	}
}

func TestSnapshotRequiresBoundOwnerAndFreeSlot(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	api, _ := setup(t)
	api.cfg.Snapshot = func(context.Context, *local.Client) (Snapshot, error) { return Snapshot{}, io.EOF }
	access, err := api.cfg.Access()
	c.Assert(err, qt.IsNil)
	pin := access.ServerID + "/" + strconv.FormatInt(access.Epoch, 10)
	read := func(token string, pins ...string) int {
		r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, api.cfg.Origin+snapshotPath, http.NoBody)
		r.Header.Set("Authorization", "Bearer "+token)
		for _, value := range pins {
			r.Header.Add(authorityHeader, value)
		}
		w := httptest.NewRecorder()
		api.ServeHTTP(w, r)
		return w.Code
	}
	c.Assert(read("read", pin), qt.Equals, http.StatusForbidden)
	c.Assert(read("owner"), qt.Equals, http.StatusForbidden)
	c.Assert(read("owner", pin, pin), qt.Equals, http.StatusConflict)
	c.Assert(read("owner", "test/1"), qt.Equals, http.StatusConflict)
	c.Assert(read("owner", pin), qt.Equals, http.StatusServiceUnavailable)
	api.snapshotSlot <- struct{}{}
	c.Assert(read("owner", pin), qt.Equals, http.StatusTooManyRequests)
	<-api.snapshotSlot
	api.cfg.Snapshot = nil
	c.Assert(read("owner", pin), qt.Equals, http.StatusForbidden)
}
