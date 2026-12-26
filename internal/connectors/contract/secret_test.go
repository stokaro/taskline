package contract_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"

	qt "github.com/frankban/quicktest"
	"github.com/go-extras/errx"

	"github.com/stokaro/taskline/internal/connectors/contract"
	"github.com/stokaro/taskline/internal/domain"
)

const token = "ghp_0123456789abcdefghijklmnopqrstuvwxyzAB"

// A secret shows a placeholder wherever it is printed, logged or
// encoded; only Reveal returns it.
func TestSecretDoesNotPrint(t *testing.T) {
	t.Parallel()
	s := contract.NewSecret([]byte(token))
	qt.Assert(t, string(s.Reveal()), qt.Equals, token)
	qt.Assert(t, s.IsZero(), qt.IsFalse)
	qt.Assert(t, contract.Secret{}.IsZero(), qt.IsTrue)
	qt.Assert(t, contract.NewSecret(nil).IsZero(), qt.IsTrue)

	type holder struct {
		Name   string          `json:"name"`
		Secret contract.Secret `json:"secret"`
	}
	h := holder{Name: "github", Secret: s}
	var logged bytes.Buffer
	log := slog.New(slog.NewJSONHandler(&logged, nil))
	log.Info("loaded", slog.Any("secret", s), slog.Any("holder", h), slog.Any("pointer", &s))
	encoded, err := json.Marshal(h)
	qt.Assert(t, err, qt.IsNil)
	// Every verb goes through the formatter, the ones a linter would
	// replace with String included.
	sprintf := fmt.Sprintf
	outputs := map[string]string{
		"String":      s.String(),
		"%v":          sprintf("%v", s),
		"%+v":         sprintf("%+v", s),
		"%#v":         sprintf("%#v", s),
		"%s":          sprintf("%s", s),
		"%q":          sprintf("%q", s),
		"%x":          sprintf("%x", s),
		"%d":          sprintf("%d", s),
		"pointer %v":  sprintf("%v", &s),
		"struct %+v":  sprintf("%+v", h),
		"struct %#v":  sprintf("%#v", h),
		"pointer %#v": sprintf("%#v", &h),
		"error":       fmt.Errorf("call with %v failed", s).Error(),
		"Sprint":      fmt.Sprint("the secret is ", s),
		"slog":        logged.String(),
		"json":        string(encoded),
		"in a slice":  sprintf("%x", []any{s}),
	}
	for name, out := range outputs {
		qt.Assert(t, strings.Contains(out, token), qt.IsFalse, qt.Commentf("%s shows the secret: %s", name, out))
		qt.Assert(t, strings.Contains(out, fmt.Sprintf("%x", token)), qt.IsFalse, qt.Commentf("%s shows the secret in hex: %s", name, out))
		qt.Assert(t, strings.Contains(out, "103 104 112"), qt.IsFalse, qt.Commentf("%s shows the secret's bytes: %s", name, out))
	}
	qt.Assert(t, s.String(), qt.Equals, "[secret]")
	qt.Assert(t, outputs["%v"], qt.Equals, "[secret]")
	qt.Assert(t, outputs["%#v"], qt.Equals, "[secret]")
	qt.Assert(t, string(encoded), qt.Equals, `{"name":"github","secret":"[secret]"}`)
	qt.Assert(t, strings.Contains(logged.String(), `"secret":"[secret]"`), qt.IsTrue)
}

func TestSecretRef(t *testing.T) {
	t.Parallel()
	id, err := domain.ParseSourceConnectionID(connectionID)
	qt.Assert(t, err, qt.IsNil)
	ref, err := contract.SecretRef(id, "")
	qt.Assert(t, err, qt.IsNil)
	qt.Assert(t, ref, qt.Equals, "connector/"+connectionID)
	for _, part := range []string{"a0", "z9", "_"} {
		_, err = contract.SecretRef(id, part)
		qt.Assert(t, err, qt.IsNil, qt.Commentf("%q", part))
	}
	ref, err = contract.SecretRef(id, "refresh_token")
	qt.Assert(t, err, qt.IsNil)
	qt.Assert(t, ref, qt.Equals, "connector/"+connectionID+"/refresh_token")
	ref, err = contract.SecretRef(id, strings.Repeat("p", 32))
	qt.Assert(t, err, qt.IsNil)
	// The longest reference fits the store's limit of 128 bytes.
	qt.Assert(t, len(ref) <= 128, qt.IsTrue)
	for _, part := range []string{"Refresh", "a/b", "a:b", "a`b", "a{b", "a b", "..", strings.Repeat("p", 33), "é"} {
		_, err = contract.SecretRef(id, part)
		qt.Assert(t, err, qt.ErrorMatches, "the part of a connector secret is .*", qt.Commentf("%q", part))
	}
	_, err = contract.SecretRef(domain.SourceConnectionID{}, "")
	qt.Assert(t, err, qt.ErrorMatches, "a connector secret needs its source connection")
}

// vault is a secret store that holds one value and can fail.
type vault struct {
	values map[string][]byte
	err    error
}

func (v *vault) Put(_ context.Context, ref string, value []byte) error {
	if v.err != nil {
		return v.err
	}
	v.values[ref] = bytes.Clone(value)
	return nil
}

func (v *vault) Get(_ context.Context, ref string) ([]byte, error) {
	if v.err != nil {
		return nil, v.err
	}
	value, ok := v.values[ref]
	if !ok {
		return nil, errx.Classify(errors.New("no value under "+ref), contract.ErrSecretNotFound)
	}
	return value, nil
}

func (v *vault) Delete(_ context.Context, ref string) error {
	delete(v.values, ref)
	return v.err
}

// Every adapter gets the same classes for a credential it cannot read: a
// missing one needs the person, anything else is retried.
func TestLoadSecret(t *testing.T) {
	t.Parallel()
	var store contract.SecretStore = &vault{values: map[string][]byte{"connector/x": []byte(token), "connector/empty": {}}}
	s, err := contract.LoadSecret(t.Context(), store, "connector/x")
	qt.Assert(t, err, qt.IsNil)
	qt.Assert(t, string(s.Reveal()), qt.Equals, token)

	_, err = contract.LoadSecret(t.Context(), store, "connector/missing")
	qt.Assert(t, contract.ClassOf(err), qt.Equals, contract.ClassNeedsUserAction)
	qt.Assert(t, err, qt.ErrorMatches, "the source credential is missing: no value under connector/missing")
	// An empty value is no credential.
	_, err = contract.LoadSecret(t.Context(), store, "connector/empty")
	qt.Assert(t, contract.ClassOf(err), qt.Equals, contract.ClassNeedsUserAction)

	locked := &vault{err: errx.Classify(errors.New("the keychain is locked"), contract.ErrSecretUnavailable)}
	_, err = contract.LoadSecret(t.Context(), locked, "connector/x")
	qt.Assert(t, contract.ClassOf(err), qt.Equals, contract.ClassUnavailable)
	qt.Assert(t, contract.ClassUnavailable.Retryable(), qt.IsTrue)
	qt.Assert(t, err, qt.ErrorMatches, "read the source credential: the keychain is locked")

	broken := &vault{err: errors.New("i/o error")}
	_, err = contract.LoadSecret(t.Context(), broken, "connector/x")
	qt.Assert(t, contract.ClassOf(err), qt.Equals, contract.ClassUnavailable)

	stopped := &vault{err: fmt.Errorf("read: %w", context.Canceled)}
	_, err = contract.LoadSecret(t.Context(), stopped, "connector/x")
	qt.Assert(t, contract.ClassOf(err), qt.Equals, contract.ClassCanceled)
	qt.Assert(t, errors.Is(err, contract.ErrUnavailable), qt.IsFalse)
}

// TestSecretInAnUnexportedFieldDoesNotPrint checks a secret held in an
// unexported field of another struct, where fmt and slog print by
// reflection and never call the secret's own methods.
func TestSecretInAnUnexportedFieldDoesNotPrint(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	holder := struct {
		name   string
		secret contract.Secret
	}{"token", contract.NewSecret([]byte(token))}
	for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%q", "%x"} {
		c.Check(strings.Contains(fmt.Sprintf(verb, holder), token), qt.IsFalse, qt.Commentf("verb %s", verb))
		c.Check(strings.Contains(fmt.Sprintf(verb, &holder), token), qt.IsFalse, qt.Commentf("verb %s through a pointer", verb))
	}
	var buf bytes.Buffer
	for _, h := range []slog.Handler{slog.NewTextHandler(&buf, nil), slog.NewJSONHandler(&buf, nil)} {
		slog.New(h).Info("holder", slog.Any("h", holder), slog.Any("p", &holder))
	}
	c.Assert(strings.Contains(buf.String(), token), qt.IsFalse, qt.Commentf("%s", buf.String()))
	c.Assert(string(holder.secret.Reveal()), qt.Equals, token)
}
