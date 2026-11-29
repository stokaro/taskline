package domain

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"io"
	"strconv"
	"strings"

	"github.com/go-extras/errx"
)

// A registered MCP client is one instance of an agent, such as one Claude
// Code account on this Mac. Each instance has its own name, token, scopes and
// audit identity (docs/api-and-mcp.md); none of them is derived from the
// agent's executable, the machine or the OS user.

// MaxClientNameLength is the longest client name (docs/api-and-mcp.md).
const MaxClientNameLength = 64

// ClientName is the name a person gives a registered MCP client, such as
// claude-personal or codex-acme. It is the client's identity: it names the
// token file and the client in listings and audit records.
type ClientName struct{ s string }

// ParseClientName checks the naming rule: 1 to [MaxClientNameLength]
// characters, each a lowercase ASCII letter, a digit or a hyphen, with a
// letter or a digit first and last. Lowercase ASCII keeps two names from
// naming the same file on a case-insensitive or normalizing file system, and
// the rule about the ends keeps a name from reading as a command-line flag.
// A name is then safe in a file name, a shell command line and a TOML key
// without quoting.
func ParseClientName(s string) (ClientName, error) {
	const field = "name"
	switch {
	case s == "":
		return ClientName{}, Invalid(field, ReasonRequired, "the client name is empty")
	case len(s) > MaxClientNameLength:
		return ClientName{}, Invalid(field, ReasonTooLong,
			"a client name has at most "+strconv.Itoa(MaxClientNameLength)+" characters")
	case !validClientName(s):
		return ClientName{}, Invalid(field, ReasonInvalidValue,
			"a client name uses lowercase letters a-z, digits and hyphens, and begins and ends with a letter or digit")
	}
	return ClientName{s: s}, nil
}

func validClientName(s string) bool {
	for i := range len(s) {
		b := s[i]
		alnum := b >= 'a' && b <= 'z' || b >= '0' && b <= '9'
		if !alnum && (b != '-' || i == 0 || i == len(s)-1) {
			return false
		}
	}
	return true
}

// String returns the name, or "" for the zero name.
func (n ClientName) String() string { return n.s }

// IsZero reports whether n is the zero name.
func (n ClientName) IsZero() bool { return n.s == "" }

// Scopes is a set of permissions of an MCP client. An ordinary client can
// read, or read and write. An admin client holds the admin scope alone: it
// reaches administrative controls, such as the key controls of P1-14, and
// no task (docs/api-and-mcp.md).
type Scopes uint8

// Individual scopes.
const (
	// ScopeRead lets a client read tasks.
	ScopeRead Scopes = 1 << iota
	// ScopeWrite lets a client create and change tasks.
	ScopeWrite
	// ScopeAdmin lets a client use administrative controls.
	ScopeAdmin
)

// DefaultScopes are the scopes of a client registered without a choice.
const DefaultScopes = ScopeRead | ScopeWrite

// AllScopes holds every scope; it lists the names a wire form accepts. No
// client holds this set.
const AllScopes = DefaultScopes | ScopeAdmin

type scopeName struct {
	scope Scopes
	name  string
}

// scopeNames lists each scope with its wire name, in display order.
func scopeNames() [3]scopeName {
	return [...]scopeName{{ScopeRead, "read"}, {ScopeWrite, "write"}, {ScopeAdmin, "admin"}}
}

// Has reports whether s includes every scope of want.
func (s Scopes) Has(want Scopes) bool { return s&want == want }

// Valid reports whether s is a set a client may hold: read, read and
// write, or admin alone.
func (s Scopes) Valid() bool { return s == ScopeAdmin || s.Has(ScopeRead) && s&^DefaultScopes == 0 }

// Names returns the wire names of the scopes in s, in display order.
func (s Scopes) Names() []string {
	var out []string
	for _, sn := range scopeNames() {
		if s.Has(sn.scope) {
			out = append(out, sn.name)
		}
	}
	return out
}

// String returns the names separated by spaces, as an OAuth scope string
// does: "read", "read write" or "admin".
func (s Scopes) String() string { return strings.Join(s.Names(), " ") }

// ParseScopes parses scope names. The set must be one a client may hold
// ([Scopes.Valid]), with no unknown or repeated names.
func ParseScopes(names []string) (Scopes, error) {
	const field = "scopes"
	var s Scopes
	for _, name := range names {
		one, ok := scopeNamed(name)
		switch {
		case !ok:
			return 0, Invalid(field, ReasonInvalidValue, "the scopes are read, write and admin")
		case s.Has(one):
			return 0, Invalid(field, ReasonInvalidValue, "a scope is listed twice")
		}
		s |= one
	}
	switch {
	case s.Has(ScopeAdmin) && s != ScopeAdmin:
		return 0, Invalid(field, ReasonInvalidValue, "an admin client holds the admin scope alone")
	case s != ScopeAdmin && !s.Has(ScopeRead):
		return 0, Invalid(field, ReasonInvalidValue, "a client needs the read scope")
	}
	return s, nil
}

func scopeNamed(name string) (Scopes, bool) {
	for _, sn := range scopeNames() {
		if sn.name == name {
			return sn.scope, true
		}
	}
	return 0, false
}

// ParseScopeString parses the form [Scopes.String] returns.
func ParseScopeString(s string) (Scopes, error) {
	scopes, err := ParseScopes(strings.Split(s, " "))
	if err != nil || scopes.String() != s {
		return 0, errx.Classify(errors.New("the scope string is not canonical"), ErrInvalidScopes)
	}
	return scopes, nil
}

// ErrInvalidScopes classifies a stored scope string that does not parse.
var ErrInvalidScopes = errx.NewSentinel("invalid scopes")

// Client tokens. A token is 256 random bits, encoded in unpadded base64url
// after a fixed prefix. The prefix makes a leaked token recognizable, to a
// secret scanner as well as to [RedactClientTokens].
const (
	ClientTokenPrefix = "tlmcp_"
	clientTokenBytes  = 32
	// ClientTokenLength is the length of an encoded token.
	ClientTokenLength = len(ClientTokenPrefix) + (clientTokenBytes*8+5)/6
)

// ErrInvalidClientToken classifies a string that is not a client token. Its
// messages never contain the string.
var ErrInvalidClientToken = errx.NewSentinel("invalid client token")

// ClientToken is the secret an MCP client presents to the core. Only its
// [ClientTokenHash] is stored. Its String method does not reveal it, so a
// token formatted by mistake does not end up in a log.
type ClientToken struct{ s string }

// NewClientToken reads 256 bits from random, which must be a cryptographic
// source such as crypto/rand.Reader.
func NewClientToken(random io.Reader) (ClientToken, error) {
	b := make([]byte, clientTokenBytes)
	if _, err := io.ReadFull(random, b); err != nil {
		return ClientToken{}, errx.Wrap("generate a client token", err)
	}
	return ClientToken{s: ClientTokenPrefix + base64.RawURLEncoding.EncodeToString(b)}, nil
}

// ParseClientToken parses the encoded form. Only the exact spelling
// [NewClientToken] produces is accepted.
func ParseClientToken(s string) (ClientToken, error) {
	body, ok := strings.CutPrefix(s, ClientTokenPrefix)
	if !ok || len(s) != ClientTokenLength {
		return ClientToken{}, invalidToken()
	}
	// The decoder skips CR and LF, so a body with them decodes to fewer
	// bytes; a token is spelled in the base64url alphabet only.
	if strings.IndexFunc(body, func(r rune) bool { return !isTokenChar(r) }) >= 0 {
		return ClientToken{}, invalidToken()
	}
	if _, err := base64.RawURLEncoding.Strict().DecodeString(body); err != nil {
		return ClientToken{}, invalidToken()
	}
	return ClientToken{s: s}, nil
}

func invalidToken() error {
	return errx.Classify(errors.New("the client token is malformed"), ErrInvalidClientToken)
}

// Reveal returns the encoded token, for the token file and the hello
// request. Nothing else should need it.
func (t ClientToken) Reveal() string { return t.s }

// String hides the token.
func (ClientToken) String() string { return ClientTokenPrefix + "[redacted]" }

// GoString hides the token from %#v.
func (t ClientToken) GoString() string { return t.String() }

// IsZero reports whether t is the zero token.
func (t ClientToken) IsZero() bool { return t.s == "" }

// Hash returns the SHA-256 of the encoded token. A token has 256 random
// bits, so an unsalted hash gives no guessing advantage.
func (t ClientToken) Hash() ClientTokenHash { return ClientTokenHash{h: sha256.Sum256([]byte(t.s))} }

// ClientTokenHash is the stored form of a client token.
type ClientTokenHash struct{ h [sha256.Size]byte }

// ParseClientTokenHash parses the lowercase hex form [ClientTokenHash.String]
// returns.
func ParseClientTokenHash(s string) (ClientTokenHash, error) {
	var h ClientTokenHash
	b, err := hex.DecodeString(s)
	if err != nil || len(b) != len(h.h) || hex.EncodeToString(b) != s {
		return ClientTokenHash{}, errx.Classify(errors.New("the token hash is not 64 lowercase hex digits"), ErrInvalidClientToken)
	}
	copy(h.h[:], b)
	return h, nil
}

// String returns the lowercase hex form.
func (h ClientTokenHash) String() string { return hex.EncodeToString(h.h[:]) }

// IsZero reports whether h is the zero hash.
func (h ClientTokenHash) IsZero() bool { return h == ClientTokenHash{} }

// Matches reports whether t hashes to h, comparing in constant time. The
// zero hash matches no token.
func (h ClientTokenHash) Matches(t ClientToken) bool { return h.Equal(t.Hash()) }

// Equal reports whether h and o are the same hash, comparing in constant
// time. The zero hash equals nothing, not even itself, so a missing hash
// never authenticates.
func (h ClientTokenHash) Equal(o ClientTokenHash) bool {
	return subtle.ConstantTimeCompare(h.h[:], o.h[:]) == 1 && !h.IsZero()
}

// RedactClientTokens replaces whatever follows each token prefix in s, up to
// the first character that cannot be part of a token, with "[redacted]". It
// catches a token wherever it appears, including a partial or damaged one.
func RedactClientTokens(s string) string {
	if !strings.Contains(s, ClientTokenPrefix) {
		return s
	}
	var b strings.Builder
	for {
		i := strings.Index(s, ClientTokenPrefix)
		if i < 0 {
			b.WriteString(s)
			return b.String()
		}
		b.WriteString(s[:i+len(ClientTokenPrefix)])
		s = s[i+len(ClientTokenPrefix):]
		n := strings.IndexFunc(s, func(r rune) bool { return !isTokenChar(r) })
		if n < 0 {
			n = len(s)
		}
		if n > 0 {
			b.WriteString("[redacted]")
		}
		s = s[n:]
	}
}

// isTokenChar reports a character of the base64url alphabet.
func isTokenChar(r rune) bool {
	return r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_'
}
