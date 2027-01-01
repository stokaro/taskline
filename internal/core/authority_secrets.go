package core

import (
	"context"
	"strconv"
	"strings"

	"github.com/stokaro/taskline/internal/secrets"
)

// A move never reactivates old Keychain items, even on a round trip to
// the original Mac. Database references and their ownership stay intact.
type epochStore struct {
	inner  secrets.Store
	prefix string
}

func boundSecrets(inner secrets.Store, epoch int64) secrets.Store {
	if inner == nil || epoch <= 1 {
		return inner
	}
	return epochStore{inner: inner, prefix: "authority/" + strconv.FormatInt(epoch, 36) + "/"}
}

func (s epochStore) Put(ctx context.Context, ref secrets.Ref, v secrets.Value) error {
	return s.inner.Put(ctx, secrets.Ref(s.prefix)+ref, v)
}

func (s epochStore) Get(ctx context.Context, ref secrets.Ref) (secrets.Value, error) {
	return s.inner.Get(ctx, secrets.Ref(s.prefix)+ref)
}

func (s epochStore) Delete(ctx context.Context, ref secrets.Ref) error {
	return s.inner.Delete(ctx, secrets.Ref(s.prefix)+ref)
}

func (s epochStore) List(ctx context.Context, prefix string) ([]secrets.Ref, error) {
	keys, err := s.inner.List(ctx, s.prefix+prefix)
	if err != nil {
		return nil, err
	}
	out := make([]secrets.Ref, 0, len(keys))
	for _, key := range keys {
		if k, ok := strings.CutPrefix(string(key), s.prefix); ok && strings.HasPrefix(k, prefix) {
			out = append(out, secrets.Ref(k))
		}
	}
	return out, nil
}
