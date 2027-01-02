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
	return epochStore{inner: inner, prefix: "e" + strconv.FormatInt(epoch, 36) + "/"}
}

func (s epochStore) Put(ctx context.Context, ref secrets.Ref, v secrets.Value) error {
	return s.inner.Put(ctx, secrets.Ref(s.name(string(ref))), v)
}

func (s epochStore) Get(ctx context.Context, ref secrets.Ref) (secrets.Value, error) {
	return s.inner.Get(ctx, secrets.Ref(s.name(string(ref))))
}

func (s epochStore) Delete(ctx context.Context, ref secrets.Ref) error {
	return s.inner.Delete(ctx, secrets.Ref(s.name(string(ref))))
}

// The longest key uses three UUIDs. Even a 13-digit base36 epoch
// must fit within the Keychain adapter's 128-byte reference limit.
func (s epochStore) name(ref string) string {
	if rest, ok := strings.CutPrefix(ref, inferenceRefPrefix); ok {
		return s.prefix + "k/" + rest
	}
	return s.prefix + "v/" + ref
}

func (s epochStore) List(ctx context.Context, prefix string) ([]secrets.Ref, error) {
	keys, err := s.inner.List(ctx, s.prefix)
	if err != nil {
		return nil, err
	}
	out := make([]secrets.Ref, 0, len(keys))
	for _, key := range keys {
		name, ok := strings.CutPrefix(string(key), s.prefix)
		if !ok {
			continue
		}
		var ref string
		switch {
		case strings.HasPrefix(name, "k/"):
			ref = inferenceRefPrefix + name[2:]
		case strings.HasPrefix(name, "v/"):
			ref = name[2:]
		default:
			continue
		}
		if strings.HasPrefix(ref, prefix) {
			out = append(out, secrets.Ref(ref))
		}
	}
	return out, nil
}
