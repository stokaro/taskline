package webpush

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"slices"
	"strconv"
	"time"

	"github.com/stokaro/taskline/internal/platform/clock"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
	"github.com/stokaro/taskline/internal/transport/remote"
)

// No title, task ID, account, endpoint or action credential is included
// in a notification. A receipt can only be resolved against live alerts.
func receipt(a ipc.Alert) string {
	tag := a.OccurrenceID + "/" + strconv.FormatInt(a.Generation, 10) + "/" + a.AlertAt.UTC().Format(time.RFC3339Nano)
	sum := sha256.Sum256([]byte(tag))
	return base64.RawURLEncoding.EncodeToString(sum[:24])
}

// Run retries bounded queue work on the next pass. State, not the timer,
// determines whether the device needs this particular reminder.
func (s *Service) Run(ctx context.Context) {
	for ctx.Err() == nil {
		s.tick(ctx)
		if clock.Sleep(ctx, s.Clock, 20*time.Second) != nil {
			return
		}
	}
}

func (s *Service) snapshot() (state, remote.Access, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	st, err := s.load()
	if err != nil || len(st.Devices) == 0 {
		return st, remote.Access{}, err
	}
	a, err := s.Access()
	if err != nil {
		return state{}, a, err
	}
	if st.prune(a, s.Clock.Now()) {
		err = s.persist(st)
	}
	return st, a, err
}

func (s *Service) tick(ctx context.Context) {
	st, a, err := s.snapshot()
	if err != nil || len(st.Devices) == 0 {
		return
	}
	alerts, err := s.Alerts(ctx)
	if err != nil {
		return
	}
	for i := range st.Devices {
		if ctx.Err() != nil {
			return
		}
		d := st.Devices[i]
		if s.Clock.Now().Before(d.Retry) {
			continue
		}
		// Deliver at most one due occurrence per device on this pass.
		for j := range alerts {
			item := alerts[j]
			id := receipt(item)
			if item.AlertAt.Before(d.Since) || slices.Contains(d.Sent, id) {
				continue
			}
			if sendErr := s.deliver(ctx, a, d, notice{Kind: "reminder", Receipt: id}); sendErr != nil && ctx.Err() != nil {
				return
			}
			break
		}
	}
}

func (s *Service) deliver(ctx context.Context, a remote.Access, d device, n notice) error {
	st, err := s.claim(a, d, n)
	if err != nil {
		return err
	}
	err = s.send(ctx, st, d, n)
	if err == nil {
		return nil
	}
	if saveErr := s.failed(d, n, err); saveErr != nil {
		return errUnavailable
	}
	return err
}

// Record before network I/O. An ambiguous shutdown must not create
// another banner on restart. The core retains the unanswered alert.
func (s *Service) claim(a remote.Access, d device, n notice) (state, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	current, err := s.Access()
	if err != nil || current != a || (audience{owner: d.Owner}).binding(current) != d.Binding {
		return state{}, errUnavailable
	}
	st, err := s.load()
	if err != nil {
		return state{}, err
	}
	i := st.find(d.ID, d.Binding)
	now := s.Clock.Now()
	if i < 0 || st.Devices[i].Subscription != d.Subscription || !now.Before(st.Devices[i].Until) {
		return state{}, errExpired
	}
	if !st.Devices[i].mark(n, now) {
		return state{}, errUnavailable
	}
	return st, s.persist(st)
}

func (s *Service) failed(d device, n notice, cause error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	st, err := s.load()
	if err != nil {
		return err
	}
	i := st.find(d.ID, d.Binding)
	if i < 0 || st.Devices[i].Subscription != d.Subscription {
		return nil
	}
	if errors.Is(cause, errExpired) {
		st.Devices = slices.Delete(st.Devices, i, i+1)
	} else if n.Kind == "reminder" {
		target := &st.Devices[i]
		target.Sent = slices.DeleteFunc(target.Sent, func(id string) bool { return n.Receipt == id })
		target.Retry = s.Clock.Now().Add(5 * time.Minute)
	}
	return s.persist(st)
}

func (d *device) mark(n notice, now time.Time) bool {
	if n.Kind == testKind {
		if now.Before(d.NextTest) {
			return false
		}
		d.NextTest = now.Add(time.Minute)
		return true
	}
	if now.Before(d.Retry) || slices.Contains(d.Sent, n.Receipt) {
		return false
	}
	d.Sent = append(d.Sent, n.Receipt)
	if len(d.Sent) > 512 {
		d.Sent = d.Sent[1:]
	}
	return true
}
