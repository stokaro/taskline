package github

import (
	"crypto/sha256"
	"encoding/hex"
	"net/url"
	"strings"
	"time"

	"github.com/stokaro/taskline/internal/connectors/contract"
)

const validatorPrefix = "gh-inm:"

func cursorValidator(cursor contract.Cursor) (scope, tag string, ok bool) {
	encoded, ok := strings.CutPrefix(string(cursor), validatorPrefix)
	if !ok {
		return "", "", false
	}
	scope, tag, ok = strings.Cut(encoded, ":")
	_, err := hex.DecodeString(scope)
	return scope, tag, ok && err == nil && len(scope) == sha256.Size*2 && validTag(tag)
}

// validTag accepts a single quoted HTTP entity tag, optionally weak.
func validTag(tag string) bool {
	if len(tag) > 256 {
		return false
	}
	tag = strings.TrimPrefix(tag, "W/")
	if len(tag) < 2 || tag[0] != '"' || tag[len(tag)-1] != '"' {
		return false
	}
	return !strings.ContainsFunc(tag[1:len(tag)-1], func(r rune) bool {
		return r < '!' || r > '~' || r == '"'
	})
}

// validatorScope ties the tag to the resource, access profile, requested
// query and exact lower bound used to filter the earlier representation.
func validatorScope(req contract.Request, path string, query url.Values) string {
	scope := url.Values{
		"connection": {req.Source.Connection.String()},
		"account":    {req.Source.Account},
		"profile":    {req.Access.Profile.String()},
		"path":       {path},
		"query":      {query.Encode()},
		"since":      {req.Since.UTC().Format(time.RFC3339Nano)},
	}
	sum := sha256.Sum256([]byte(scope.Encode()))
	return hex.EncodeToString(sum[:])
}
