package webpush

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json/v2"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	push "github.com/SherClockHolmes/webpush-go"
	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/platform/clock"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
	"github.com/stokaro/taskline/internal/transport/remote"
)

const (
	deviceID = "00000000-0000-4000-8000-000000000033"
	secondID = "00000000-0000-4000-8000-000000000034"
	endpoint = "https://fcm.googleapis.com/fcm/send/test-only"
)

type testClock struct {
	clock.Clock
	now time.Time
}

func (c *testClock) Now() time.Time { return c.now }

type sink struct {
	first  func()
	lost   bool
	mu     sync.Mutex
	status int
	calls  int
	header http.Header
	body   []byte
}

func (s *sink) Do(r *http.Request) (*http.Response, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	data, err := io.ReadAll(r.Body)
	err = errors.Join(err, r.Body.Close())
	if err != nil {
		return nil, err
	}
	s.body = data
	s.header = r.Header.Clone()
	s.calls++
	if s.calls == 1 && s.first != nil {
		s.first()
	}
	if s.lost {
		return nil, errors.New("gateway reply lost")
	}
	return &http.Response{StatusCode: s.status, Body: http.NoBody}, nil
}

type fixture struct {
	service *Service
	access  remote.Access
	sub     push.Subscription
	vendor  *sink
	now     *testClock
	due     []ipc.Alert
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	c := qt.New(t)
	_, pub, err := push.GenerateVAPIDKeys()
	c.Assert(err, qt.IsNil)
	f := &fixture{
		access: remote.Access{Epoch: 1, ServerID: "server", Owner: [32]byte{1}, Reader: [32]byte{2}},
		vendor: &sink{status: http.StatusCreated},
		now:    &testClock{Clock: clock.Real{}, now: clock.Real{}.Now().UTC()},
		sub:    push.Subscription{Endpoint: endpoint, Keys: push.Keys{P256dh: pub, Auth: base64.RawURLEncoding.EncodeToString(make([]byte, 16))}},
	}
	dir := filepath.Join(t.TempDir(), "state")
	c.Assert(os.Mkdir(dir, 0o700), qt.IsNil)
	f.service = &Service{
		Directory: dir, Origin: "https://tasks.example.test", Clock: f.now, client: f.vendor,
		Access: func() (remote.Access, error) { return f.access, nil },
		Alerts: func(context.Context) ([]ipc.Alert, error) { return slices.Clone(f.due), nil },
	}
	f.due = []ipc.Alert{{TaskID: deviceID, OccurrenceID: secondID, Title: "private task", Generation: 1, AlertAt: f.now.Now()}}
	return f
}

func (f *fixture) act(t *testing.T, req request) (result, error) {
	t.Helper()
	return f.service.manage(t.Context(), req, f.access, audience{owner: true})
}

func (f *fixture) register(t *testing.T) {
	t.Helper()
	c := qt.New(t)
	res, err := f.act(t, request{Action: "subscribe", Device: deviceID, Subscription: f.sub})
	c.Assert(err, qt.IsNil)
	c.Assert(res.Active, qt.IsTrue)
	c.Assert(res.Key, qt.HasLen, 87)
}

func TestBrowserDeliverySharesOccurrenceAndChecksOpen(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := newFixture(t)
	ctx := t.Context()
	s := f.service
	s.tick(ctx)
	c.Assert(f.vendor.calls, qt.Equals, 0)
	f.register(t)
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() { s.tick(ctx) })
	}
	wg.Wait()
	c.Assert(f.vendor.calls, qt.Equals, 1)
	c.Assert(f.vendor.header.Get("Content-Encoding"), qt.Equals, "aes128gcm")
	c.Assert(strings.HasPrefix(f.vendor.header.Get("Authorization"), "vapid "), qt.IsTrue)
	c.Assert(f.vendor.header.Get("TTL"), qt.Equals, "300")
	token := receipt(f.due[0])
	c.Assert(f.vendor.header.Get("Topic"), qt.Equals, token)
	c.Assert(bytes.Contains(f.vendor.body, []byte("private task")), qt.IsFalse)
	c.Assert(bytes.Contains(f.vendor.body, []byte(token)), qt.IsFalse)
	open := request{Action: "open", Device: deviceID, Receipt: token}
	got, err := f.act(t, open)
	c.Assert(err, qt.IsNil)
	c.Assert(got.Task, qt.Equals, deviceID)
	_, err = s.manage(ctx, open, f.access, audience{})
	c.Assert(err, qt.ErrorIs, errExpired)
	_, err = f.act(t, request{Action: "open", Device: secondID, Receipt: token})
	c.Assert(err, qt.ErrorIs, errExpired)
	// Re-registration and a process restart must not replay the same alert.
	f.register(t)
	f.service = &Service{Directory: s.Directory, Origin: s.Origin, Clock: f.now, client: f.vendor, Alerts: s.Alerts, Access: s.Access}
	f.service.tick(ctx)
	c.Assert(f.vendor.calls, qt.Equals, 1)
	f.due[0].Generation++
	_, err = f.act(t, open)
	c.Assert(err, qt.ErrorIs, errExpired)
	f.service.tick(ctx)
	c.Assert(f.vendor.calls, qt.Equals, 2)
	snoozed := f.due[0]
	f.due = nil
	snoozeOpen := request{Action: "open", Device: deviceID, Receipt: receipt(snoozed)}
	_, err = f.act(t, snoozeOpen)
	c.Assert(err, qt.ErrorIs, errExpired)
	f.now.now = f.now.now.Add(time.Hour)
	snoozed.AlertAt = f.now.now
	f.due = []ipc.Alert{snoozed}
	f.service.tick(ctx)
	c.Assert(f.vendor.calls, qt.Equals, 3)
	_, err = f.act(t, snoozeOpen)
	c.Assert(err, qt.ErrorIs, errExpired)
	f.access.Owner[0]++
	f.service.tick(ctx)
	c.Assert(f.vendor.calls, qt.Equals, 3)
	st, err := f.service.load()
	c.Assert(err, qt.IsNil)
	c.Assert(st.Devices, qt.HasLen, 0)
}

func TestBrowserPushRetiresExpiredAndUnavailableEndpoints(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := newFixture(t)
	f.register(t)
	s := f.service
	test := request{Action: testKind, Device: deviceID}
	_, err := f.act(t, test)
	c.Assert(err, qt.IsNil)
	_, err = f.act(t, test)
	c.Assert(err, qt.ErrorIs, errUnavailable)
	c.Assert(f.vendor.calls, qt.Equals, 1)
	f.vendor.status = http.StatusServiceUnavailable
	s.tick(t.Context())
	s.tick(t.Context())
	c.Assert(f.vendor.calls, qt.Equals, 2)
	f.now.now = f.now.now.Add(5 * time.Minute)
	f.vendor.status = http.StatusGone
	s.tick(t.Context())
	s.tick(t.Context())
	c.Assert(f.vendor.calls, qt.Equals, 3)
	res, err := f.act(t, request{Action: "status", Device: deviceID})
	c.Assert(err, qt.IsNil)
	c.Assert(res.Active, qt.IsFalse)
	f.register(t)
	f.vendor.status = http.StatusNotFound
	_, err = f.act(t, test)
	c.Assert(err, qt.ErrorIs, errExpired)
	_, err = f.act(t, test)
	c.Assert(err, qt.ErrorIs, errExpired)
	c.Assert(f.vendor.calls, qt.Equals, 4)
}

func TestBrowserPushLifetimeAndScope(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := newFixture(t)
	req := request{Action: "subscribe", Device: deviceID, Subscription: f.sub, Expires: f.now.now.UnixMilli()}
	_, err := f.act(t, req)
	c.Assert(err, qt.ErrorIs, errExpired)
	req.Expires += 1000
	_, err = f.act(t, req)
	c.Assert(err, qt.IsNil)
	f.now.now = time.UnixMilli(req.Expires)
	f.service.tick(t.Context())
	c.Assert(f.vendor.calls, qt.Equals, 0)
	f.register(t)
	f.due[0].AlertAt = f.now.now
	f.access.Epoch++
	f.service.tick(t.Context())
	c.Assert(f.vendor.calls, qt.Equals, 0)
	f.register(t)
	req.Device = secondID
	req.Expires = 0
	req.Subscription.Endpoint += "-second"
	_, err = f.service.manage(t.Context(), req, f.access, audience{})
	c.Assert(err, qt.IsNil)
	f.service.tick(t.Context())
	c.Assert(f.vendor.calls, qt.Equals, 2)
	_, err = f.act(t, request{Action: "remove", Device: deviceID})
	c.Assert(err, qt.IsNil)
	f.due[0].Generation++
	f.service.tick(t.Context())
	c.Assert(f.vendor.calls, qt.Equals, 3)
	f.access.Reader = [32]byte{}
	f.due[0].Generation++
	f.service.tick(t.Context())
	c.Assert(f.vendor.calls, qt.Equals, 3)
}

func TestBrowserPushValidationAndPrivacy(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := newFixture(t)
	s := f.service
	ctx := t.Context()
	for _, url := range []string{
		"", "http://fcm.googleapis.com/x", "https://example.test/a", "https://fcm.googleapis.com.evil.example/a",
		"https://fcm.googleapis.com:443/a", "https://u@fcm.googleapis.com/a", "https://127.0.0.1/x", endpoint + "#private",
	} {
		sub := f.sub
		sub.Endpoint = url
		_, err := f.act(t, request{Action: "subscribe", Device: deviceID, Subscription: sub})
		c.Assert(err, qt.ErrorIs, errInvalid)
	}
	bad := f.sub
	bad.Keys.P256dh = strings.Repeat("x", 87)
	c.Assert(validSubscription(bad), qt.IsFalse)
	bad = f.sub
	bad.Keys.Auth = "malformed"
	c.Assert(validSubscription(bad), qt.IsFalse)
	for _, raw := range []string{"{}", `{"action":"status","unknown":true}`, strings.Repeat("a", 8300)} {
		r := httptest.NewRequestWithContext(ctx, http.MethodPost, "/api/v1/push", strings.NewReader(raw))
		r.Header.Set("Content-Type", "application/json")
		out := httptest.NewRecorder()
		s.Handle(out, r, f.access, true)
		c.Assert(out.Code, qt.Equals, http.StatusBadRequest)
	}
	f.register(t)
	path := filepath.Join(s.Directory, fileName)
	fi, err := os.Stat(path)
	c.Assert(err, qt.IsNil)
	c.Assert(fi.Mode().Perm(), qt.Equals, os.FileMode(0o600))
	st, err := s.load()
	c.Assert(err, qt.IsNil)
	raw, err := json.Marshal(request{Action: "status", Device: deviceID})
	c.Assert(err, qt.IsNil)
	r := httptest.NewRequestWithContext(ctx, http.MethodPost, "/api/v1/push", bytes.NewReader(raw))
	r.Header.Set("Content-Type", "application/json")
	out := httptest.NewRecorder()
	s.Handle(out, r, f.access, true)
	c.Assert(out.Code, qt.Equals, http.StatusOK)
	for _, secret := range []string{st.Private, f.sub.Endpoint, f.sub.Keys.Auth, f.sub.Keys.P256dh} {
		c.Assert(strings.Contains(out.Body.String(), secret), qt.IsFalse)
	}
	c.Assert(os.WriteFile(path, []byte("{}"), 0o600), qt.IsNil)
	_, err = f.act(t, request{Action: "status", Device: deviceID})
	c.Assert(errors.Is(err, errUnavailable), qt.IsTrue)
	c.Assert(f.vendor.calls, qt.Equals, 0)
}

func TestBrowserRechecksEachDeviceBeforeDelivery(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := newFixture(t)
	f.register(t)
	sub := f.sub
	sub.Endpoint += "-second"
	_, err := f.act(t, request{Action: "subscribe", Device: secondID, Subscription: sub})
	c.Assert(err, qt.IsNil)
	f.vendor.first = func() { f.due[0].Generation++ }
	f.service.tick(t.Context())
	c.Assert(f.vendor.calls, qt.Equals, 1)
	f.service.tick(t.Context())
	c.Assert(f.vendor.calls, qt.Equals, 3)
}

func TestBrowserAmbiguousAndPermanentFailures(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		code int
		want int
	}{{0, 3}, {http.StatusServiceUnavailable, 3}, {http.StatusForbidden, 1}, {http.StatusBadRequest, 1}, {http.StatusTooManyRequests, 3}} {
		c := qt.New(t)
		f := newFixture(t)
		f.register(t)
		f.vendor.lost = tc.code == 0
		f.vendor.status = tc.code
		s := f.service
		s.tick(t.Context())
		f.service = &Service{Directory: s.Directory, Origin: s.Origin, Clock: f.now, client: f.vendor, Alerts: s.Alerts, Access: s.Access}
		open := request{Action: "open", Device: deviceID, Receipt: receipt(f.due[0])}
		_, err := f.act(t, open)
		c.Assert(err == nil, qt.Equals, f.vendor.lost)
		for range 6 {
			f.now.now = f.now.now.Add(time.Hour)
			f.service.tick(t.Context())
		}
		c.Assert(f.vendor.calls, qt.Equals, tc.want)
		_, err = f.act(t, open)
		c.Assert(err == nil, qt.Equals, f.vendor.lost)
	}
}

func TestBrowserStaleSendCannotRemoveNewRegistration(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := newFixture(t)
	f.register(t)
	st, err := f.service.load()
	c.Assert(err, qt.IsNil)
	old := st.Devices[0]
	f.vendor.first = func() {
		_, removeErr := f.act(t, request{Action: "remove", Device: deviceID})
		c.Assert(removeErr, qt.IsNil)
		f.register(t)
	}
	f.vendor.status = http.StatusGone
	f.service.tick(t.Context())
	st, err = f.service.load()
	c.Assert(err, qt.IsNil)
	c.Assert(st.Devices, qt.HasLen, 1)
	c.Assert(st.Devices[0].Enrollment == old.Enrollment, qt.IsFalse)
	_, err = f.service.claim(f.access, old, notice{Kind: testKind}, nil)
	c.Assert(err, qt.ErrorIs, errExpired)
}

func TestBrowserReceiptWindowKeepsOpenGenerations(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	var d device
	d.Receipts = make([]delivery, noticeLimit)
	d.Receipts[0] = delivery{ID: "visible", State: accepted}
	c.Assert(d.mark(notice{Kind: "reminder", Receipt: "new"}, clock.Real{}.Now(), map[string]bool{"visible": true}), qt.IsTrue)
	c.Assert(d.Receipts, qt.HasLen, noticeLimit)
	c.Assert(d.openable("visible"), qt.IsTrue)
}
