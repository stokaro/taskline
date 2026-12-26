package contract_test

import (
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/connectors/contract"
	"github.com/stokaro/taskline/internal/domain"
)

func check(tb testing.TB, page contract.Page) (contract.Checked, error) {
	tb.Helper()
	return contract.Check([]string{prefix}, request(tb), page)
}

// A page that breaks the contract as a whole is refused as malformed and
// nothing of it is returned.
func TestCheckRefusesAMalformedPage(t *testing.T) {
	t.Parallel()
	items := func(n int) []contract.Item {
		out := make([]contract.Item, n)
		for i := range out {
			out[i] = item("i" + string(rune('a'+i)))
		}
		return out
	}
	for name, tc := range map[string]struct {
		page contract.Page
		want string
	}{
		"more items than the limit": {contract.Page{Items: items(11)}, "the page holds 11 items; the request allowed 10"},
		"too many skipped": {
			contract.Page{Skipped: make([]contract.Skipped, contract.MaxSkipped+1)}, "the page skips 501 records",
		},
		"cursor too long": {
			contract.Page{Next: contract.Cursor(strings.Repeat("c", contract.MaxCursorLength+1))}, "the cursor has 8193 bytes",
		},
		"cursor not text":           {contract.Page{Next: "\xfe"}, "not valid UTF-8 text"},
		"more without a cursor":     {contract.Page{More: true}, "no cursor to read it from"},
		"not modified with items":   {contract.Page{NotModified: true, Items: items(1)}, "a not-modified page"},
		"not modified with skipped": {contract.Page{NotModified: true, Skipped: make([]contract.Skipped, 1)}, "a not-modified page"},
		"not modified with more":    {contract.Page{NotModified: true, More: true, Next: "n"}, "a not-modified page"},
		"negative requests":         {contract.Page{Usage: contract.Usage{Requests: -1}}, "a negative count"},
		"negative model calls":      {contract.Page{Usage: contract.Usage{ModelCalls: -1}}, "a negative count"},
		"negative input tokens":     {contract.Page{Usage: contract.Usage{InputTokens: contract.Count{N: -1}}}, "a negative count"},
		"negative output tokens":    {contract.Page{Usage: contract.Usage{OutputTokens: contract.Count{N: -1}}}, "a negative count"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got, err := check(t, tc.page)
			qt.Assert(t, err, qt.ErrorMatches, ".*"+tc.want+".*")
			qt.Assert(t, contract.ClassOf(err), qt.Equals, contract.ClassMalformed)
			qt.Assert(t, got, qt.DeepEquals, contract.Checked{})
		})
	}
}

// A continuation that does not move would read the same page for ever.
func TestCheckRefusesAContinuationThatDoesNotMove(t *testing.T) {
	t.Parallel()
	req := request(t)
	req.Cursor = "here"
	_, err := contract.Check([]string{prefix}, req, contract.Page{More: true, Next: "here"})
	qt.Assert(t, err, qt.ErrorMatches, "the page continues at the cursor it was read from")
	qt.Assert(t, contract.ClassOf(err), qt.Equals, contract.ClassMalformed)
	// A last page may end at the cursor it started from: a scan that found
	// nothing new keeps its position.
	got, err := contract.Check([]string{prefix}, req, contract.Page{Next: "here"})
	qt.Assert(t, err, qt.IsNil)
	qt.Assert(t, got.Next, qt.Equals, contract.Cursor("here"))
}

func TestCheckCarriesThePage(t *testing.T) {
	t.Parallel()
	usage := contract.Usage{Requests: 2, ModelCalls: 1, InputTokens: contract.Exactly(10)}
	page := contract.Page{
		Items: []contract.Item{item("a"), item("b")}, Next: "n", More: true, Truncated: true, Usage: usage,
		Skipped: []contract.Skipped{{ExternalID: "c"}, {ExternalID: "bad\x00id"}, {}},
	}
	got, err := check(t, page)
	qt.Assert(t, err, qt.IsNil)
	qt.Assert(t, got.Observations, qt.HasLen, 2)
	qt.Assert(t, got.Observations[0].ExternalID, qt.Equals, "a")
	qt.Assert(t, got.Observations[1].ExternalID, qt.Equals, "b")
	qt.Assert(t, got.Holes, qt.DeepEquals, []contract.Hole{
		{ExternalID: "c", Reason: contract.HoleSkipped}, {Reason: contract.HoleSkipped}, {Reason: contract.HoleSkipped},
	})
	qt.Assert(t, got.Next, qt.Equals, contract.Cursor("n"))
	qt.Assert(t, got.More, qt.IsTrue)
	qt.Assert(t, got.Truncated, qt.IsTrue)
	qt.Assert(t, got.Usage, qt.Equals, usage)

	unchanged, err := check(t, contract.Page{NotModified: true, Next: "etag"})
	qt.Assert(t, err, qt.IsNil)
	qt.Assert(t, unchanged, qt.DeepEquals, contract.Checked{NotModified: true, Next: "etag"})

	// A page at the limit, and one with the most skipped records, stand.
	full := contract.Page{Skipped: make([]contract.Skipped, contract.MaxSkipped)}
	for i := range 10 {
		full.Items = append(full.Items, item("i"+string(rune('a'+i))))
	}
	got, err = check(t, full)
	qt.Assert(t, err, qt.IsNil)
	qt.Assert(t, got.Observations, qt.HasLen, 10)
	qt.Assert(t, got.Holes, qt.HasLen, contract.MaxSkipped)
}

// One item that breaks the contract becomes a hole with the member that
// broke it; the other items of the page stand.
func TestCheckTurnsABrokenItemIntoAHole(t *testing.T) {
	t.Parallel()
	long := func(n int) string { return strings.Repeat("x", n) }
	parties := func(n int) []contract.Party {
		out := make([]contract.Party, n)
		for i := range out {
			out[i] = contract.Party{Handle: "user" + string(rune('a'+i))}
		}
		return out
	}
	attributes := func(n int) []contract.Attribute {
		out := make([]contract.Attribute, n)
		for i := range out {
			out[i] = contract.Attribute{Name: "a" + string(rune('a'+i)), Value: "v"}
		}
		return out
	}
	for name, tc := range map[string]struct {
		change func(*contract.Item)
		want   contract.HoleReason
		noID   bool
	}{
		"no ID":                  {func(it *contract.Item) { it.ExternalID = "" }, contract.HoleExternalID, true},
		"ID with a space around": {func(it *contract.Item) { it.ExternalID = " a" }, contract.HoleExternalID, true},
		"ID with a control":      {func(it *contract.Item) { it.ExternalID = "a\x00b" }, contract.HoleExternalID, true},
		"ID not UTF-8":           {func(it *contract.Item) { it.ExternalID = "a\xff" }, contract.HoleExternalID, true},
		"ID too long": {
			func(it *contract.Item) { it.ExternalID = long(domain.MaxExternalLength + 1) }, contract.HoleExternalID, true,
		},
		"version with a line break": {func(it *contract.Item) { it.Version = "r\n1" }, contract.HoleVersion, false},
		"version too long": {
			func(it *contract.Item) { it.Version = long(domain.MaxExternalLength + 1) }, contract.HoleVersion, false,
		},
		"no kind":             {func(it *contract.Item) { it.Kind = "" }, contract.HoleKind, false},
		"kind in capitals":    {func(it *contract.Item) { it.Kind = "Issue" }, contract.HoleKind, false},
		"kind too long":       {func(it *contract.Item) { it.Kind = long(domain.MaxProviderLength + 1) }, contract.HoleKind, false},
		"thread with a tab":   {func(it *contract.Item) { it.Thread = "t\t1" }, contract.HoleThread, false},
		"unknown status":      {func(it *contract.Item) { it.Status = "wontfix" }, contract.HoleStatus, false},
		"no title":            {func(it *contract.Item) { it.Title = "" }, contract.HoleTitle, false},
		"blank title":         {func(it *contract.Item) { it.Title = " \n\t\x00 " }, contract.HoleTitle, false},
		"invisible title":     {func(it *contract.Item) { it.Title = "\u200b\u200b" }, contract.HoleTitle, false},
		"title not UTF-8":     {func(it *contract.Item) { it.Title = "a\xff" }, contract.HoleTitle, false},
		"body not UTF-8":      {func(it *contract.Item) { it.Body = "a\xff" }, contract.HoleBody, false},
		"no URL":              {func(it *contract.Item) { it.URL = "" }, contract.HoleURL, false},
		"URL of another host": {func(it *contract.Item) { it.URL = "https://attacker.example/acme/site/1" }, contract.HoleURL, false},
		"due day and instant": {
			func(it *contract.Item) { it.DueDate, it.DueAt = "2026-12-24", minutes(5) }, contract.HoleDue, false,
		},
		"due day not a date":     {func(it *contract.Item) { it.DueDate = "2026-02-30" }, contract.HoleDue, false},
		"due day not padded":     {func(it *contract.Item) { it.DueDate = "2026-2-3" }, contract.HoleDue, false},
		"due day before 1900":    {func(it *contract.Item) { it.DueDate = "1899-12-31" }, contract.HoleDue, false},
		"due instant after 9999": {func(it *contract.Item) { it.DueAt = time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC) }, contract.HoleDue, false},
		"author not UTF-8":       {func(it *contract.Item) { it.Author.Name = "\xff" }, contract.HoleParticipants, false},
		"author handle with a break": {
			func(it *contract.Item) { it.Author.Handle = "a\nb" }, contract.HoleParticipants, false,
		},
		"author handle too long": {
			func(it *contract.Item) { it.Author.Handle = long(contract.MaxHandleLength + 1) }, contract.HoleParticipants, false,
		},
		"too many participants": {
			func(it *contract.Item) { it.Participants = parties(contract.MaxParticipants + 1) }, contract.HoleParticipants, false,
		},
		"participant who is nobody": {
			func(it *contract.Item) { it.Participants = []contract.Party{{}} }, contract.HoleParticipants, false,
		},
		"too many attributes": {
			func(it *contract.Item) { it.Attributes = attributes(contract.MaxAttributes + 1) }, contract.HoleAttributes, false,
		},
		"attribute name twice": {
			func(it *contract.Item) {
				it.Attributes = []contract.Attribute{{Name: "a", Value: "1"}, {Name: "a", Value: "2"}}
			},
			contract.HoleAttributes, false,
		},
		"attribute name in capitals": {
			func(it *contract.Item) { it.Attributes = []contract.Attribute{{Name: "Label", Value: "1"}} }, contract.HoleAttributes, false,
		},
		"attribute without a value": {
			func(it *contract.Item) { it.Attributes = []contract.Attribute{{Name: "label", Value: " "}} }, contract.HoleAttributes, false,
		},
		"attribute value not UTF-8": {
			func(it *contract.Item) { it.Attributes = []contract.Attribute{{Name: "label", Value: "\xff"}} }, contract.HoleAttributes, false,
		},
		"no update time": {func(it *contract.Item) { it.UpdatedAt = time.Time{} }, contract.HoleTimestamps, false},
		"update time too early": {
			func(it *contract.Item) { it.UpdatedAt = time.Date(1899, 12, 31, 23, 59, 59, 0, time.UTC) }, contract.HoleTimestamps, false,
		},
		"update time too late": {
			func(it *contract.Item) { it.UpdatedAt = time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC) }, contract.HoleTimestamps, false,
		},
		"creation time too early": {
			func(it *contract.Item) { it.CreatedAt = time.Date(1500, 1, 1, 0, 0, 0, 0, time.UTC) }, contract.HoleTimestamps, false,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			bad := item("bad")
			tc.change(&bad)
			got, err := check(t, contract.Page{Items: []contract.Item{item("before"), bad, item("after")}})
			qt.Assert(t, err, qt.IsNil)
			id := "bad"
			if tc.noID {
				id = ""
			}
			qt.Assert(t, got.Holes, qt.DeepEquals, []contract.Hole{{ExternalID: id, Reason: tc.want}})
			qt.Assert(t, got.Observations, qt.HasLen, 2)
			qt.Assert(t, got.Observations[0].ExternalID, qt.Equals, "before")
			qt.Assert(t, got.Observations[1].ExternalID, qt.Equals, "after")
		})
	}
	qt.Assert(t, contract.HoleReasons(), qt.HasLen, 13)
}

// The limits themselves are valid: an item at every limit is collected.
func TestCheckAcceptsAnItemAtItsLimits(t *testing.T) {
	t.Parallel()
	it := item(strings.Repeat("i", domain.MaxExternalLength))
	it.URL = prefix + "x"
	it.Version = strings.Repeat("v", domain.MaxExternalLength)
	it.Thread = strings.Repeat("t", domain.MaxExternalLength)
	it.Kind = strings.Repeat("k", domain.MaxProviderLength)
	it.Status = contract.StatusDone
	it.DueDate = "1900-01-01"
	it.Author = contract.Party{Name: strings.Repeat("n", contract.MaxPartyNameLength), Handle: strings.Repeat("h", contract.MaxHandleLength)}
	for i := range contract.MaxParticipants {
		it.Participants = append(it.Participants, contract.Party{Handle: "p" + string(rune('a'+i))})
	}
	for i := range contract.MaxAttributes {
		value := strings.Repeat("v", contract.MaxAttributeLength)
		it.Attributes = append(it.Attributes, contract.Attribute{Name: "a" + string(rune('a'+i)), Value: value})
	}
	it.CreatedAt = time.Date(1900, 1, 1, 0, 0, 0, 0, time.UTC)
	it.UpdatedAt = time.Date(9999, 12, 31, 23, 59, 59, 0, time.UTC)
	got := observed(t, it)
	qt.Assert(t, got.Participants, qt.HasLen, contract.MaxParticipants)
	qt.Assert(t, got.Attributes, qt.HasLen, contract.MaxAttributes)
	qt.Assert(t, got.Status, qt.Equals, contract.StatusDone)
	qt.Assert(t, got.DueDate, qt.Equals, "1900-01-01")

	at := item("due")
	at.DueAt = time.Date(2026, 12, 24, 18, 0, 0, 123456789, time.FixedZone("CET", 3600))
	qt.Assert(t, observed(t, at).DueAt, qt.Equals, time.Date(2026, 12, 24, 17, 0, 0, 123456000, time.UTC))
	unknown := item("unknown")
	unknown.Status, unknown.CreatedAt = contract.StatusUnknown, time.Time{}
	qt.Assert(t, observed(t, unknown).CreatedAt.IsZero(), qt.IsTrue)
}

func TestCheckNormalizesText(t *testing.T) {
	t.Parallel()
	it := item("a")
	it.Title = "  Fix\tthe\r\nbuild now\x00 "
	it.Body = "\n line one\r\nline two\rline three\x00\x07\tend \n"
	it.Author = contract.Party{Name: " Ada \n Lovelace ", Handle: "ada"}
	it.Attributes = []contract.Attribute{{Name: "zone", Value: " b \n c "}, {Name: "label", Value: "bug"}}
	it.Participants = []contract.Party{{Handle: "zed"}, {Name: "Bob", Handle: "bob"}, {Handle: "zed"}, {Name: "Al"}}
	it.UpdatedAt = time.Date(2026, 12, 1, 10, 0, 0, 999, time.FixedZone("EST", -5*3600))
	got := observed(t, it)
	qt.Assert(t, got.Title, qt.Equals, "Fix the build now")
	qt.Assert(t, got.Body, qt.Equals, "line one\nline two\nline three\tend")
	qt.Assert(t, got.BodyTruncated, qt.IsFalse)
	qt.Assert(t, got.Author, qt.Equals, contract.Party{Name: "Ada Lovelace", Handle: "ada"})
	// Attributes by name; participants by handle and then name, each once.
	qt.Assert(t, got.Attributes, qt.DeepEquals, []contract.Attribute{{Name: "label", Value: "bug"}, {Name: "zone", Value: "b c"}})
	qt.Assert(t, got.Participants, qt.DeepEquals, []contract.Party{{Name: "Al"}, {Name: "Bob", Handle: "bob"}, {Handle: "zed"}})
	// Instants are kept as the store keeps them: UTC, whole microseconds.
	qt.Assert(t, got.UpdatedAt, qt.Equals, time.Date(2026, 12, 1, 15, 0, 0, 0, time.UTC))
}

func TestCheckCutsLongText(t *testing.T) {
	t.Parallel()
	it := item("a")
	it.Title = strings.Repeat("é", domain.MaxTitleLength) + " and more"
	it.Body = strings.Repeat("ü", contract.MaxBodyLength+5)
	got := observed(t, it)
	qt.Assert(t, utf8.RuneCountInString(got.Title), qt.Equals, domain.MaxTitleLength)
	qt.Assert(t, got.Title, qt.Equals, strings.Repeat("é", domain.MaxTitleLength-1)+"…")
	qt.Assert(t, utf8.RuneCountInString(got.Body), qt.Equals, contract.MaxBodyLength)
	qt.Assert(t, got.BodyTruncated, qt.IsTrue)

	// Text at the limit is kept whole; a title cut at a space ends
	// without it.
	exact := item("b")
	exact.Title = strings.Repeat("é", domain.MaxTitleLength)
	exact.Body = strings.Repeat("ü", contract.MaxBodyLength)
	got = observed(t, exact)
	qt.Assert(t, got.Title, qt.Equals, exact.Title)
	qt.Assert(t, got.Body, qt.Equals, exact.Body)
	qt.Assert(t, got.BodyTruncated, qt.IsFalse)
	spaced := item("c")
	spaced.Title = strings.Repeat("a", domain.MaxTitleLength-2) + " bcd"
	qt.Assert(t, observed(t, spaced).Title, qt.Equals, strings.Repeat("a", domain.MaxTitleLength-2)+"…")
	// An adapter that cut the body itself says so, and the mark stays.
	marked := item("d")
	marked.BodyTruncated = true
	qt.Assert(t, observed(t, marked).BodyTruncated, qt.IsTrue)
}

// Only the identity, the version and the time of a tombstone count:
// whatever else the adapter filled is dropped, and nothing of it is
// checked.
func TestCheckReducesATombstone(t *testing.T) {
	t.Parallel()
	gone := contract.Item{
		ExternalID: "a", Version: "r9", Deleted: true, UpdatedAt: minutes(3),
		Title: "\xff", URL: "https://attacker.example/x", Kind: "Nonsense", Status: "wontfix", Body: "left over",
	}
	got := observed(t, gone)
	qt.Assert(t, got.Item, qt.DeepEquals, contract.Item{ExternalID: "a", Version: "r9", Deleted: true, UpdatedAt: minutes(3)})
	for name, change := range map[string]func(*contract.Item){
		"no ID":          func(it *contract.Item) { it.ExternalID = "" },
		"broken version": func(it *contract.Item) { it.Version = "\x00" },
		"no time":        func(it *contract.Item) { it.UpdatedAt = time.Time{} },
	} {
		bad := gone
		change(&bad)
		checked, err := check(t, contract.Page{Items: []contract.Item{bad}})
		qt.Assert(t, err, qt.IsNil, qt.Commentf(name))
		qt.Assert(t, checked.Observations, qt.HasLen, 0, qt.Commentf(name))
		qt.Assert(t, checked.Holes, qt.HasLen, 1, qt.Commentf(name))
	}
}

// A URL belongs to the source only on the scheme and host of a prefix
// and under its path; nothing the item says can lead out of it.
func TestCheckKeepsURLsInsideTheSource(t *testing.T) {
	t.Parallel()
	prefixes := []string{prefix, "http://intranet.example:8080/browse/SITE/"}
	for raw, want := range map[string]bool{
		prefix + "issues/1": true,
		prefix:              true,
		"HTTPS://Tracker.Example/acme/site/issues/1":    true,
		prefix + "issues/1?tab=comments#note-2":         true,
		"http://intranet.example:8080/browse/SITE/12":   true,
		"http://intranet.example:8080/browse/SITE-2/12": false,
		"http://intranet.example:8080/browse/SITE":      false,
		"http://intranet.example:8080/browse/SITE/":     true,
		"":                                  false,
		"https://tracker.example/acme/site": false,
		"https://tracker.example/acme/other/issues/1":         false,
		"https://tracker.example/acme/site-evil/issues/1":     false,
		"http://tracker.example/acme/site/issues/1":           false,
		"https://tracker.example.attacker.example/acme/site/": false,
		"https://attacker.example/tracker.example/acme/site/": false,
		"https://tracker.example:444/acme/site/issues/1":      false,
		"https://ada:secret@tracker.example/acme/site/x":      false,
		"https://tracker.example/acme/site/../other/1":        false,
		"https://tracker.example/acme/site/./1":               false,
		"https://tracker.example/acme/site/%2e%2e/other":      false,
		"https://tracker.example/acme/site/%2E%2E/other":      false,
		"https://tracker.example/acme/site/..%2Fother":        false,
		"https://tracker.example/acme/site/..%2f..%2fother":   false,
		"https://tracker.example/acme/site/%252e%252e/other":  false,
		"https://tracker.example/acme/site/%25252e%25252e/x":  false,
		"https://tracker.example/acme/site/a%5Cb":             false,
		"https://tracker.example/acme/site/a%255Cb":           false,
		// An encoded slash inside a segment and an empty segment lead
		// nowhere.
		"https://tracker.example/acme/site/a%2Fb%20c":           true,
		"https://tracker.example/acme/site//1":                  true,
		"https://tracker.example/acme/site/100%25":              true,
		"https://tracker.example/acme/site/v1.2/..x/.y":         true,
		`https://tracker.example/acme/site/a\b`:                 false,
		"https://tracker.example/acme/site/x?access_token=t":    false,
		"https://tracker.example/acme/site/a b":                 false,
		"//tracker.example/acme/site/x":                         false,
		"javascript:alert(1)":                                   false,
		"http://intranet.example/browse/SITE/12":                false,
		"http://intranet.example:8080/browse/OTHER/12":          false,
		prefix + strings.Repeat("x", domain.MaxSourceURLLength): false,
	} {
		it := item("a")
		it.URL = raw
		got, err := contract.Check(prefixes, request(t), contract.Page{Items: []contract.Item{it}})
		qt.Assert(t, err, qt.IsNil, qt.Commentf("%q", raw))
		qt.Assert(t, len(got.Observations) == 1, qt.Equals, want, qt.Commentf("%q: %+v", raw, got.Holes))
		if !want {
			qt.Assert(t, got.Holes, qt.DeepEquals, []contract.Hole{{ExternalID: "a", Reason: contract.HoleURL}}, qt.Commentf("%q", raw))
		}
	}
	// A URL of exactly the longest length is kept.
	edge := item("a")
	edge.URL = prefix + strings.Repeat("x", domain.MaxSourceURLLength-len(prefix))
	qt.Assert(t, observed(t, edge).URL, qt.Equals, edge.URL)
}

// A source without prefixes has no canonical URLs: its items carry none.
func TestCheckWithoutPrefixesAllowsNoURL(t *testing.T) {
	t.Parallel()
	bare := item("a")
	bare.URL = ""
	got, err := contract.Check(nil, request(t), contract.Page{Items: []contract.Item{bare, item("b")}})
	qt.Assert(t, err, qt.IsNil)
	qt.Assert(t, got.Observations, qt.HasLen, 1)
	qt.Assert(t, got.Observations[0].ExternalID, qt.Equals, "a")
	qt.Assert(t, got.Holes, qt.DeepEquals, []contract.Hole{{ExternalID: "b", Reason: contract.HoleURL}})
}

// The prefixes come from the adapter's code, so a bad one is a bug that
// fails the page instead of widening the scope.
func TestCheckRefusesABadPrefix(t *testing.T) {
	t.Parallel()
	for _, bad := range []string{
		"https://", "tracker.example/acme/", "ftp://tracker.example/acme/", "https://tracker.example", "https://tracker.example/a?x=1",
		"https://tracker.example/a#frag", "https://ada@tracker.example/a/", "https://tracker.example/a/../", "https://tracker.example/a b/",
		"https://tracker.example/%2e%2e/", "://x",
		// Without the closing slash a prefix would admit a sibling whose
		// name starts the same way, such as /acme/site-attacker/.
		"https://tracker.example/acme/site", "https://tracker.example/browse/SITE-",
	} {
		_, err := contract.Check([]string{prefix, bad}, request(t), contract.Page{Items: []contract.Item{item("a")}})
		qt.Assert(t, err, qt.ErrorMatches,
			`the adapter's URL prefix .* is not a web URL with a host and a path that ends with a slash.*`, qt.Commentf("%q", bad))
		qt.Assert(t, contract.ClassOf(err), qt.Equals, contract.ClassMalformed, qt.Commentf("%q", bad))
	}
	_, err := contract.Check([]string{"https://tracker.example/"}, request(t), contract.Page{Items: []contract.Item{item("a")}})
	qt.Assert(t, err, qt.IsNil)
}

// The fingerprint covers what can matter to a commitment and nothing of
// the transport, so a state that differs only in its URL, version or
// times is not a material change.
func TestFingerprint(t *testing.T) {
	t.Parallel()
	base := observed(t, item("a"))
	qt.Assert(t, base.Fingerprint, qt.Matches, "[0-9a-f]{64}")
	same := map[string]func(*contract.Item){
		"another ID":       func(it *contract.Item) { it.ExternalID = "b" },
		"another URL":      func(it *contract.Item) { it.URL = prefix + "moved" },
		"another version":  func(it *contract.Item) { it.Version = "r2" },
		"another update":   func(it *contract.Item) { it.UpdatedAt = minutes(9) },
		"another creation": func(it *contract.Item) { it.CreatedAt = minutes(0) },
		"white space":      func(it *contract.Item) { it.Title = "  Fix   the\nbuild " },
	}
	for name, change := range same {
		it := item("a")
		change(&it)
		qt.Assert(t, observed(t, it).Fingerprint, qt.Equals, base.Fingerprint, qt.Commentf(name))
	}
	differ := map[string]func(*contract.Item){
		"kind":          func(it *contract.Item) { it.Kind = "pull_request" },
		"thread":        func(it *contract.Item) { it.Thread = "t1" },
		"title":         func(it *contract.Item) { it.Title = "Fix the build!" },
		"body":          func(it *contract.Item) { it.Body = "It no longer fails on main." },
		"status":        func(it *contract.Item) { it.Status = contract.StatusDone },
		"due day":       func(it *contract.Item) { it.DueDate = "2026-12-24" },
		"due instant":   func(it *contract.Item) { it.DueAt = minutes(60) },
		"author":        func(it *contract.Item) { it.Author.Name = "Ada" },
		"author handle": func(it *contract.Item) { it.Author.Handle = "ada" },
		"participant":   func(it *contract.Item) { it.Participants = []contract.Party{{Handle: "bob"}} },
		"attribute":     func(it *contract.Item) { it.Attributes = []contract.Attribute{{Name: "label", Value: "bug"}} },
		"deleted":       func(it *contract.Item) { it.Deleted = true },
	}
	seen := map[string]string{base.Fingerprint: "the base"}
	for name, change := range differ {
		it := item("a")
		change(&it)
		fp := observed(t, it).Fingerprint
		qt.Assert(t, seen[fp], qt.Equals, "", qt.Commentf("%s has the fingerprint of %s", name, seen[fp]))
		seen[fp] = name
	}
	// Members are written with their lengths: text moved from one member
	// to the next is another item.
	left, right := item("a"), item("a")
	left.Title, left.Body = "ab", "c"
	right.Title, right.Body = "a", "bc"
	qt.Assert(t, observed(t, left).Fingerprint, qt.Not(qt.Equals), observed(t, right).Fingerprint)
	name, handle := item("a"), item("a")
	name.Author.Name = "ada"
	handle.Author.Handle = "ada"
	qt.Assert(t, observed(t, name).Fingerprint, qt.Not(qt.Equals), observed(t, handle).Fingerprint)
	// The order a source lists participants and attributes in is not
	// content.
	one, other := item("a"), item("a")
	one.Participants = []contract.Party{{Handle: "bob"}, {Handle: "ada"}}
	other.Participants = []contract.Party{{Handle: "ada"}, {Handle: "bob"}}
	one.Attributes = []contract.Attribute{{Name: "b", Value: "2"}, {Name: "a", Value: "1"}}
	other.Attributes = []contract.Attribute{{Name: "a", Value: "1"}, {Name: "b", Value: "2"}}
	qt.Assert(t, observed(t, one).Fingerprint, qt.Equals, observed(t, other).Fingerprint)
	// Every tombstone has the same fingerprint.
	gone, alsoGone := item("a"), item("b")
	gone.Deleted, alsoGone.Deleted = true, true
	alsoGone.Version = "r7"
	qt.Assert(t, observed(t, gone).Fingerprint, qt.Equals, observed(t, alsoGone).Fingerprint)
}

// A cut body hides an edit past the cut, so its fingerprint also covers
// the source's version.
func TestFingerprintOfACutBodyCoversTheVersion(t *testing.T) {
	t.Parallel()
	cut := func(version string) contract.Observation {
		it := item("a")
		it.Version, it.BodyTruncated = version, true
		return observed(t, it)
	}
	qt.Assert(t, cut("r1").Fingerprint, qt.Not(qt.Equals), cut("r2").Fingerprint)
	qt.Assert(t, cut("r1").Fingerprint, qt.Equals, cut("r1").Fingerprint)
	whole := item("a")
	qt.Assert(t, cut("r1").Fingerprint, qt.Not(qt.Equals), observed(t, whole).Fingerprint)
}

// An item without a version gets one from its content, the same for the
// same content, so a repeat of it is recognized.
func TestCheckDerivesAVersion(t *testing.T) {
	t.Parallel()
	bare := item("a")
	bare.Version = ""
	first := observed(t, bare)
	qt.Assert(t, first.Version, qt.Equals, "fp-"+first.Fingerprint[:32])
	bare.UpdatedAt = minutes(8)
	qt.Assert(t, observed(t, bare).Version, qt.Equals, first.Version)
	bare.Title = "Another title"
	qt.Assert(t, observed(t, bare).Version, qt.Not(qt.Equals), first.Version)
	// A version the source gave is kept as it is.
	qt.Assert(t, observed(t, item("a")).Version, qt.Equals, "r1")
}
