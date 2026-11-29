package contract

import (
	"errors"
	"net/url"
	"strconv"
	"strings"

	"github.com/stokaro/taskline/internal/domain"
)

// Checked is a page that passed [Check]: the items that keep the
// contract, normalized, and a hole for every record that does not.
type Checked struct {
	// Observations are the valid items in the page's order.
	Observations []Observation
	// Holes are the records the page read and the scan does not collect.
	Holes []Hole
	// Next, More, NotModified, Truncated and Usage are the page's.
	Next        Cursor
	More        bool
	NotModified bool
	Truncated   bool
	Usage       Usage
}

// Check checks a page against the request that asked for it and returns
// what the collector may store. The prefixes are the adapter's URL
// prefixes for the request's source ([Adapter.URLPrefixes]).
//
// A page that breaks the contract as a whole is refused with an error of
// [ClassMalformed], and the collector stores nothing of it: more items
// than the limit, a cursor that is too long or not text, a continuation
// that does not move (More with an empty Next or with the request's own
// cursor, which would read the same page for ever), a not-modified page
// that carries items or a continuation, too many skipped records, or a
// negative usage.
//
// An item that breaks the contract becomes a [Hole] and the rest of the
// page stands, so one poison record does not stop a source: an ID,
// version or thread that is not an exact line, an unknown kind or status,
// text that is not valid UTF-8, a title without visible text, a URL that
// is not a web URL of the source (it must start with one of the prefixes
// on the same scheme and host, without user information, credentials or
// dot segments), a due time or a timestamp out of range, or too many
// participants or attributes. The content of an item is data: nothing in
// it can widen the scope it is checked against.
func Check(prefixes []string, req Request, page Page) (Checked, error) {
	scope, err := newScope(prefixes)
	if err != nil {
		return Checked{}, Fail(ClassMalformed, err)
	}
	if err := checkPage(req, page); err != nil {
		return Checked{}, Fail(ClassMalformed, err)
	}
	out := Checked{
		Next: page.Next, More: page.More, NotModified: page.NotModified, Truncated: page.Truncated, Usage: page.Usage,
	}
	for i := range page.Items {
		it, reason := normalize(page.Items[i], scope)
		if reason != "" {
			out.Holes = append(out.Holes, Hole{ExternalID: holeID(page.Items[i].ExternalID), Reason: reason})
			continue
		}
		out.Observations = append(out.Observations, observe(it))
	}
	for _, s := range page.Skipped {
		out.Holes = append(out.Holes, Hole{ExternalID: holeID(s.ExternalID), Reason: HoleSkipped})
	}
	return out, nil
}

// holeID returns id when it is a valid external ID, and "" otherwise, so
// a hole never stores text that failed the checks.
func holeID(id string) string {
	if !exactLine(id, domain.MaxExternalLength) {
		return ""
	}
	return id
}

// checkPage reports a page that breaks the contract as a whole.
func checkPage(req Request, page Page) error {
	if len(page.Items) > req.Limit {
		return errors.New("the page holds " + strconv.Itoa(len(page.Items)) + " items; the request allowed " + strconv.Itoa(req.Limit))
	}
	if len(page.Skipped) > MaxSkipped {
		return errors.New("the page skips " + strconv.Itoa(len(page.Skipped)) + " records; the limit is " + strconv.Itoa(MaxSkipped))
	}
	if err := checkCursor(page.Next); err != nil {
		return err
	}
	if page.More && page.Next == "" {
		return errors.New("the page has more to read and no cursor to read it from")
	}
	if page.More && page.Next == req.Cursor {
		return errors.New("the page continues at the cursor it was read from")
	}
	if page.NotModified && (len(page.Items) > 0 || len(page.Skipped) > 0 || page.More) {
		return errors.New("a not-modified page carries items or a continuation")
	}
	return page.Usage.check()
}

// urlScope is the set of URLs that the objects of one source may have.
type urlScope struct{ prefixes []scopePrefix }

// scopePrefix is one URL prefix: an exact scheme and host, and the start
// of the escaped path.
type scopePrefix struct{ scheme, host, path string }

// newScope reads an adapter's URL prefixes. Each is an http or https URL
// with a host and a path that ends with a slash, without user
// information, query or fragment. The slash makes the match stop at a
// segment: the prefix /acme/site/ does not admit /acme/site-other/x, as
// /acme/site would.
func newScope(prefixes []string) (urlScope, error) {
	var out urlScope
	for _, p := range prefixes {
		u, err := url.Parse(p)
		if err != nil || domain.CheckWebURL(p, "url") != nil || u.RawQuery != "" || u.Fragment != "" ||
			!strings.HasSuffix(u.EscapedPath(), "/") || hasDotSegment(u) {
			return urlScope{}, errors.New("the adapter's URL prefix " + strconv.Quote(p) +
				" is not a web URL with a host and a path that ends with a slash, without a query or a fragment")
		}
		out.prefixes = append(out.prefixes, scopePrefix{
			scheme: strings.ToLower(u.Scheme), host: strings.ToLower(u.Host), path: u.EscapedPath(),
		})
	}
	return out, nil
}

// allows reports whether an item may carry the URL. A source without
// prefixes has no canonical URLs, so its items carry none; otherwise the
// URL is required and must be a web URL ([domain.CheckWebURL]) on the
// scheme and host of a prefix whose path it starts with, without a dot
// segment or a backslash, encoded or not, that could lead out of the
// prefix.
func (s urlScope) allows(raw string) bool {
	if len(s.prefixes) == 0 {
		return raw == ""
	}
	if raw == "" || len(raw) > domain.MaxSourceURLLength || domain.CheckWebURL(raw, "url") != nil {
		return false
	}
	u, err := url.Parse(raw)
	if err != nil || hasDotSegment(u) {
		return false
	}
	scheme, host, path := strings.ToLower(u.Scheme), strings.ToLower(u.Host), u.EscapedPath()
	for _, p := range s.prefixes {
		if scheme == p.scheme && host == p.host && strings.HasPrefix(path, p.path) {
			return true
		}
	}
	return false
}

// hasDotSegment reports a path with a "." or ".." segment or a backslash,
// percent-encoded or not: a server may resolve any of them to a path
// outside the prefix the path starts with. The path is read decoded, and
// decoded twice more, since some servers decode again; an encoded slash
// is a separator once decoded, so "..%2F" counts as a dot segment too.
func hasDotSegment(u *url.URL) bool {
	path := u.Path
	for range 3 {
		if strings.Contains(path, `\`) {
			return true
		}
		for seg := range strings.SplitSeq(path, "/") {
			if seg == "." || seg == ".." {
				return true
			}
		}
		decoded, err := url.PathUnescape(path)
		if err != nil || decoded == path {
			return false
		}
		path = decoded
	}
	return false
}
