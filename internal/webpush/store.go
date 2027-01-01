// Package webpush delivers compact reminders for the currently authorized
// server workspace. Subscription secrets never enter the workspace or feed.
package webpush

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json/v2"
	"errors"
	"io/fs"
	"path/filepath"
	"slices"
	"strconv"
	"sync"
	"time"

	push "github.com/SherClockHolmes/webpush-go"

	"github.com/stokaro/taskline/internal/platform/clock"
	"github.com/stokaro/taskline/internal/platform/privfile"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
	"github.com/stokaro/taskline/internal/transport/remote"
)

const (
	fileName   = "browser-push.json"
	maxDevices = 32
)

var (
	errRetry       = errors.New("push service busy")
	errUnavailable = errors.New("push unavailable")
	errInvalid     = errors.New("invalid subscription")
	errExpired     = errors.New("subscription expired")
)

// Service gets the same access snapshot and due-alert projection as HTTPS.
type Service struct {
	Directory string
	Origin    string
	Clock     clock.Clock
	Access    func() (remote.Access, error)
	Alerts    func(context.Context) ([]ipc.Alert, error)
	mu        sync.Mutex
	client    push.HTTPClient
}

type state struct {
	Private string   `json:"private"`
	Public  string   `json:"public"`
	Devices []device `json:"devices"`
}

type device struct {
	ID           string            `json:"id"`
	Owner        bool              `json:"owner"`
	Binding      string            `json:"binding"`
	Subscription push.Subscription `json:"subscription"`
	Since        time.Time         `json:"since"`
	Until        time.Time         `json:"until"`
	Receipts     []delivery        `json:"receipts"`
	Enrollment   string            `json:"enrollment"`
	NextTest     time.Time         `json:"next_test,omitzero"`
}

type audience struct{ owner bool }

func (user audience) binding(a remote.Access) string {
	who := a.Reader
	if user.owner {
		who = a.Owner
	}
	if who == [32]byte{} || a.Epoch < 1 {
		return ""
	}
	sum := sha256.Sum256([]byte(a.ServerID + "/" + strconv.FormatInt(a.Epoch, 10) + "/" + string(who[:])))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

func (s *Service) load() (state, error) {
	var data state
	raw, err := privfile.Read(filepath.Join(s.Directory, fileName), 4<<20)
	if errors.Is(err, fs.ErrNotExist) {
		return data, nil
	}
	if err != nil || json.Unmarshal(raw, &data, json.RejectUnknownMembers(true)) != nil || len(data.Devices) > maxDevices ||
		!validPair(data.Private, data.Public) {
		return state{}, errUnavailable
	}
	return data, nil
}

func (s *Service) persist(data state) (err error) {
	raw, err := json.Marshal(data)
	if err != nil || len(raw) > 4<<20 {
		return errUnavailable
	}
	stage, err := privfile.Stage(s.Directory, fileName, raw)
	if err != nil {
		return errUnavailable
	}
	defer func() { err = errors.Join(err, stage.Discard()) }()
	return stage.Publish()
}

func (st *state) prune(a remote.Access, now time.Time) bool {
	n := len(st.Devices)
	st.Devices = slices.DeleteFunc(st.Devices, func(d device) bool {
		return d.Binding == "" || d.Binding != (audience{owner: d.Owner}).binding(a) || !now.Before(d.Until) || !validSubscription(d.Subscription)
	})
	return n != len(st.Devices)
}

func (st *state) find(id, account string) int {
	return slices.IndexFunc(st.Devices, func(d device) bool { return d.ID == id && d.Binding == account })
}

func (st *state) install(d device) error {
	for i := range st.Devices {
		old := &st.Devices[i]
		if old.ID == d.ID && old.Binding == d.Binding && old.Subscription == d.Subscription {
			old.Until = d.Until
			return nil
		}
	}
	// A browser endpoint belongs to only one login at a time.
	st.Devices = slices.DeleteFunc(st.Devices, func(old device) bool {
		return old.ID == d.ID && old.Binding == d.Binding || old.Subscription.Endpoint == d.Subscription.Endpoint
	})
	if len(st.Devices) >= maxDevices {
		return errUnavailable
	}
	d.Enrollment = rand.Text()
	st.Devices = append(st.Devices, d)
	return nil
}

func (s *Service) ensure() (state, error) {
	st, err := s.load()
	if err != nil || st.Private != "" {
		return st, err
	}
	st.Private, st.Public, err = push.GenerateVAPIDKeys()
	if err != nil {
		return state{}, errUnavailable
	}
	return st, s.persist(st)
}
