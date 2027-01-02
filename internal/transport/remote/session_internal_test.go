package remote

import (
	"context"
	"crypto/sha256"
	"encoding/json/v2"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/platform/clock"
	"github.com/stokaro/taskline/internal/transport/local"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

type testClock struct {
	clock.Real
	now time.Time
}

func (c *testClock) Now() time.Time { return c.now }

func setup(t *testing.T) (*API, *testClock) {
	t.Helper()
	clk := &testClock{now: time.Unix(100, 0)}
	h, err := New(Options{
		Origin: "https://owner.test", Clock: clk,
		Access: func() (Access, error) {
			return Access{ServerID: "test", Owner: sha256.Sum256([]byte("owner")), Reader: sha256.Sum256([]byte("read"))}, nil
		},
		Dial: func(context.Context) (*local.Client, error) { return nil, errors.New("offline") },
	})
	qt.New(t).Assert(err, qt.IsNil)
	return h, clk
}

func TestSessionExpiryAndLimit(t *testing.T) {
	c := qt.New(t)
	h, clk := setup(t)
	login := func() *httptest.ResponseRecorder {
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, h.cfg.Origin+sessionPath, http.NoBody)
		req.Header.Set("Authorization", "Bearer owner")
		req.Header.Set("Origin", h.cfg.Origin)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}
	start := login()
	c.Assert(start.Code, qt.Equals, http.StatusOK)
	resp := start.Result()
	c.Assert(resp.Body.Close(), qt.IsNil)
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, h.cfg.Origin+sessionPath, http.NoBody)
	req.AddCookie(resp.Cookies()[0])
	var item Session
	c.Assert(json.Unmarshal(start.Body.Bytes(), &item), qt.IsNil)
	c.Assert(item.Expires.Equal(clk.now.Add(8*time.Hour)), qt.IsTrue)
	for range maxSessions - 1 {
		c.Assert(login().Code, qt.Equals, http.StatusOK)
	}
	c.Assert(login().Code, qt.Equals, http.StatusTooManyRequests)
	read := func() int {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec.Code
	}
	clk.now = item.Expires.Add(-time.Nanosecond)
	c.Assert(read(), qt.Equals, http.StatusOK)
	clk.now = item.Expires
	c.Assert(read(), qt.Equals, http.StatusUnauthorized)
	c.Assert(login().Code, qt.Equals, http.StatusOK)
	c.Assert(h.sessions.entries, qt.HasLen, 1)
}

func TestTransportPolicy(t *testing.T) {
	h, _ := setup(t)
	for _, tc := range []struct {
		name   string
		change func(r *http.Request)
		status int
	}{
		{"clear text", func(r *http.Request) { r.TLS = nil }, http.StatusForbidden},
		{"wrong host", func(r *http.Request) { r.Host = "another.test" }, http.StatusForbidden},
		{"wrong origin", func(r *http.Request) { r.Header.Set("Origin", "https://another.test") }, http.StatusForbidden},
		{"two origins", func(r *http.Request) { r.Header.Add("Origin", h.cfg.Origin) }, http.StatusForbidden},
		{"foreign site", func(r *http.Request) { r.Header.Set("Sec-Fetch-Site", "cross-site") }, http.StatusForbidden},
		{"metadata in query", func(r *http.Request) { r.URL.RawQuery = "a=b" }, http.StatusBadRequest},
		{"missing", func(r *http.Request) { r.Header.Del("Authorization") }, http.StatusUnauthorized},
		{"ambiguous tokens", func(r *http.Request) { r.Header.Add("Authorization", "Bearer owner") }, http.StatusUnauthorized},
		{"cookie and token", func(r *http.Request) {
			r.AddCookie(&http.Cookie{
				Name: sessionName, Value: "another",
				Secure: true, HttpOnly: true, SameSite: http.SameSiteStrictMode,
			})
		}, http.StatusUnauthorized},
		{"unknown", func(r *http.Request) { r.Header.Set("Authorization", "Bearer invalid") }, http.StatusUnauthorized},
		{"wrong content type", func(r *http.Request) { r.Header.Set("Content-Type", "text/plain") }, http.StatusUnsupportedMediaType},
		{"unavailable", func(*http.Request) {}, http.StatusServiceUnavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := strings.NewReader(`{"method":"tasks.list","params":{}}`)
			req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, h.cfg.Origin+"/api/v1/command", body)
			req.Header.Set("Authorization", "Bearer read")
			req.Header.Set("Origin", h.cfg.Origin)
			req.Header.Set("Content-Type", jsonType)
			tc.change(req)
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			c := qt.New(t)
			c.Assert(rec.Code, qt.Equals, tc.status)
			var got Response
			c.Assert(json.Unmarshal(rec.Body.Bytes(), &got), qt.IsNil)
			c.Assert(got.Error.Data.RequestID, qt.Not(qt.Equals), "")
			c.Assert(got.Error.Data.Retryable, qt.Equals, tc.status == http.StatusServiceUnavailable)
		})
	}
}

func TestSocketAdministrationNeverRemote(t *testing.T) {
	c := qt.New(t)
	for _, name := range []string{
		ipc.MethodClientsRegister, ipc.MethodClientsRevoke, ipc.MethodStoreBackup, ipc.MethodStoreExport,
		ipc.MethodSourcesMCP, ipc.MethodSourcesSetToken, ipc.MethodChannelsSetToken, ipc.MethodCredentialsAdd, ipc.MethodDrain, "future.command",
	} {
		c.Assert(allowed(name, true), qt.IsFalse)
	}
	for _, name := range []string{ipc.MethodTasksComplete, ipc.MethodTasksUpdate, ipc.MethodTasksCreate, ipc.MethodTasksDelete} {
		c.Assert(allowed(name, false), qt.IsFalse)
		c.Assert(allowed(name, true), qt.IsTrue)
	}
}

func TestMethodMatrix(t *testing.T) {
	c := qt.New(t)
	reads := []string{
		ipc.MethodTasksList, ipc.MethodTasksSearch, ipc.MethodTasksGet, ipc.MethodChangesList,
		ipc.MethodOrganizationsList, ipc.MethodGroupsList, ipc.MethodContactsList, ipc.MethodContactsGet,
		ipc.MethodContextGet, ipc.MethodContextRecent, ipc.MethodContextItemsGet, ipc.MethodContextItemsList,
		ipc.MethodContextChanges, ipc.MethodReviewsList, ipc.MethodProposalsList, ipc.MethodAlertsList, ipc.MethodCollectItems,
	}
	private := []string{
		ipc.MethodHello, ipc.MethodDrain, ipc.MethodReplicaStatus, ipc.MethodReplicaResolve, ipc.MethodAgentsManage,
		ipc.MethodStoreBackup, ipc.MethodStoreExport, ipc.MethodChangesSubscribe,
		ipc.MethodClientsList, ipc.MethodClientsRegister, ipc.MethodClientsRevoke, ipc.MethodClientsRotate, ipc.MethodClientsSetScopes,
		ipc.MethodOrganizationsUpdate, ipc.MethodChannelsAdd, ipc.MethodChannelsSetToken, ipc.MethodChannelsUpdate,
		ipc.MethodChannelsPause, ipc.MethodChannelsResume, ipc.MethodChannelsPair, ipc.MethodChannelsUnpair, ipc.MethodChannelsTest,
		ipc.MethodChannelsRemove, ipc.MethodSourcesAdd, ipc.MethodSourcesMCP, ipc.MethodSourcesSetToken, ipc.MethodTasksAssist,
		ipc.MethodAnalyzeNotes, ipc.MethodFlowsDefine, ipc.MethodFlowsShadow, ipc.MethodFlowsActivate, ipc.MethodFlowsGet,
		ipc.MethodFlowsRuns, ipc.MethodFlowsSuggest, ipc.MethodCredentialsAdd, ipc.MethodCredentialsReplaceSecret,
		ipc.MethodCredentialsDisable, ipc.MethodCredentialsEnable, ipc.MethodCredentialsDelete, ipc.MethodCredentialsRetry,
	}
	for _, m := range ipc.Methods() {
		c.Check(allowed(m, false), qt.Equals, slices.Contains(reads, m), qt.Commentf("reader: %s", m))
		c.Check(allowed(m, true), qt.Equals, !slices.Contains(private, m), qt.Commentf("owner: %s", m))
	}
}
