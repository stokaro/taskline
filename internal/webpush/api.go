package webpush

import (
	"context"
	"encoding/json/v2"
	"errors"
	"net/http"
	"slices"
	"time"

	push "github.com/SherClockHolmes/webpush-go"

	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/transport/remote"
)

const testKind = "test"

type request struct {
	Action       string            `json:"action"`
	Device       string            `json:"device"`
	Subscription push.Subscription `json:"subscription,omitzero"`
	Expires      int64             `json:"expires,omitzero"`
	Receipt      string            `json:"receipt,omitzero"`
}

type result struct {
	Key     string `json:"key,omitzero"`
	Active  bool   `json:"active"`
	Matches bool   `json:"matches,omitzero"`
	Task    string `json:"task,omitzero"`
}

// Handle runs only inside the server's authenticated same-origin boundary.
// Both login roles can manage their own browser, never list other devices.
func (s *Service) Handle(w http.ResponseWriter, r *http.Request, a remote.Access, owner bool) {
	var req request
	if r.Method != http.MethodPost || r.Header.Get("Content-Type") != "application/json" ||
		json.UnmarshalRead(http.MaxBytesReader(w, r.Body, 8192), &req, json.RejectUnknownMembers(true)) != nil {
		failure(w, errInvalid)
		return
	}
	res, err := s.manage(r.Context(), req, a, audience{owner: owner})
	if err != nil {
		failure(w, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	if err = json.MarshalWrite(w, res); err != nil {
		return
	}
}

func failure(w http.ResponseWriter, err error) {
	status := http.StatusServiceUnavailable
	switch {
	case errors.Is(err, errExpired):
		status = http.StatusGone
	case errors.Is(err, errInvalid):
		status = http.StatusBadRequest
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if _, writeErr := w.Write([]byte(`{"error":"push_unavailable"}`)); writeErr != nil {
		return
	}
}

func (s *Service) manage(ctx context.Context, req request, a remote.Access, user audience) (result, error) {
	if _, err := domain.ParseIdempotencyKey(req.Device); err != nil || user.binding(a) == "" {
		return result{}, errInvalid
	}
	res, d, err := s.change(req, a, user)
	if err != nil {
		return result{}, err
	}
	switch req.Action {
	case "status", "subscribe", "remove":
		return res, nil
	case testKind:
		if !res.Active {
			return result{}, errExpired
		}
		return res, s.deliver(ctx, a, d, notice{Kind: testKind})
	case "open":
		if !res.Active || !d.openable(req.Receipt) {
			return result{}, errExpired
		}
		return s.open(ctx, req, a, d)
	default:
		return result{}, errInvalid
	}
}

func (s *Service) open(ctx context.Context, req request, a remote.Access, d device) (result, error) {
	alerts, err := s.Alerts(ctx)
	if err != nil {
		return result{}, errUnavailable
	}
	for i := range alerts {
		item := alerts[i]
		if receipt(item) != req.Receipt {
			continue
		}
		st, current, loadErr := s.snapshot()
		j := st.find(d.ID, d.Binding)
		if loadErr != nil || current != a || j < 0 || st.Devices[j].Enrollment != d.Enrollment || !st.Devices[j].openable(req.Receipt) {
			return result{}, errExpired
		}
		return result{Active: true, Task: item.TaskID}, nil
	}
	return result{}, errExpired
}

func (s *Service) change(req request, a remote.Access, user audience) (result, device, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	current, err := s.Access()
	if err != nil || current != a {
		return result{}, device{}, errUnavailable
	}
	st, err := s.ensure()
	if err != nil {
		return result{}, device{}, errUnavailable
	}
	now := s.Clock.Now().UTC()
	changed := st.prune(a, now)
	account := user.binding(a)
	switch req.Action {
	case "subscribe":
		if setupErr := st.subscribe(req, account, user.owner, now); setupErr != nil {
			return result{}, device{}, setupErr
		}
		changed = true
	case "remove":
		if i := st.find(req.Device, account); i >= 0 {
			st.Devices = slices.Delete(st.Devices, i, i+1)
			changed = true
		}
	}
	if changed {
		if err = s.persist(st); err != nil {
			return result{}, device{}, errUnavailable
		}
	}
	res := result{Key: st.Public}
	i := st.find(req.Device, account)
	if i < 0 {
		return res, device{}, nil
	}
	res.Active = true
	res.Matches = st.Devices[i].Subscription == req.Subscription
	return res, st.Devices[i], nil
}

func (st *state) subscribe(req request, account string, owner bool, now time.Time) error {
	if !validSubscription(req.Subscription) {
		return errInvalid
	}
	until := now.Add(90 * 24 * time.Hour)
	if req.Expires != 0 {
		expires := time.UnixMilli(req.Expires)
		if !expires.After(now) {
			return errExpired
		}
		if expires.Before(until) {
			until = expires.UTC()
		}
	}
	return st.install(device{ID: req.Device, Binding: account, Owner: owner, Subscription: req.Subscription, Since: now, Until: until})
}
