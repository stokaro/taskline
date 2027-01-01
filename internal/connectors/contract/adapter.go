// Package contract is the connector contract (docs/connectors-and-agents.md
// §2): what a source adapter implements, what the collector checks of every
// page before it stores anything, and the rules of deduplication and
// checkpointing that the collector and the contract test suite
// (contracttest) share.
//
// An adapter reads one kind of source. It never writes to it, keeps no
// position of its own and starts no polling loop: the collector hands it a
// cursor and a window, takes one bounded page back, commits the page and
// only then moves the cursor ([Progress]). What an adapter returns is
// untrusted evidence. [Check] normalizes every item and refuses the ones
// that do not belong to the selected source, so text from a source can
// change no permission, no organization and no routing decision.
//
// The package is pure: it reads no clock, opens no connection and holds no
// state, so its rules are property-tested without a store.
package contract

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/stokaro/taskline/internal/domain"
)

// Limits of a page.
const (
	// MaxPageItems is the most items a page may hold.
	MaxPageItems = 500
	// DefaultPageItems is the page size the collector asks for when the
	// source's policy names none.
	DefaultPageItems = 100
	// MaxCursorLength is the most bytes a cursor may have.
	MaxCursorLength = 8192
	// MaxSkipped is the most records a page may report as skipped.
	MaxSkipped = MaxPageItems
)

// Adapter reads one kind of source for the collector. An implementation
// is safe for concurrent use: the collector may read several connections
// through one adapter at a time.
type Adapter interface {
	// Manifest says what the adapter can do. It is the same for every
	// call.
	Manifest() Manifest
	// URLPrefixes returns the prefixes that the canonical URL of every
	// object of the source starts with, such as
	// https://github.com/acme/site/ for a repository. Each ends with a
	// slash, so it names whole path segments and a sibling whose name
	// only starts the same way is outside it. The adapter derives them
	// from the source alone, never from a response. No prefix means
	// that the source's objects have no canonical URL, and then an item
	// must carry none.
	URLPrefixes(src Source) []string
	// Acquire reads one bounded page of the source from the request's
	// cursor. It only reads: it changes no object, no read state and no
	// subscription at the source. It returns at most req.Limit items, and
	// an error classified by one of the sentinels of this package
	// ([ClassOf]) when it returns none. A page it cannot read whole is an
	// error, never a shorter page that claims to be whole.
	Acquire(ctx context.Context, req Request) (Page, error)
}

// Source names what one acquisition reads: a selected resource of one
// exact provider account, through one source connection.
type Source struct {
	Owner        domain.PrincipalID
	Workspace    domain.WorkspaceID
	Organization domain.OrganizationID
	Connection   domain.SourceConnectionID
	// Provider names the kind of source, such as github or gmail.
	Provider string
	// Account is the exact provider account the connection reads.
	Account string
	// Resource is the selected resource, such as a repository, a channel
	// or a folder.
	Resource string
}

// Access is the access profile that key routing selected for the
// acquisition (keyrouting.AcquisitionGrant). The collector fills it from
// the grant, so an adapter never chooses a profile itself.
type Access struct {
	Profile domain.SourceAccessProfileID
	Engine  domain.AcquisitionEngine
	// Host is the execution host the profile runs on.
	Host string
	// Identity is the source account the profile is authorized as.
	Identity string
	// Capability is the way of reading the grant allows for this job.
	Capability domain.AcquisitionCapability
}

// Cursor is an adapter's opaque position in a source: the continuation
// of a scan in flight, or the place from which the next scan reads on,
// such as a history ID, a delta token or an ETag. Only the adapter that
// issued it reads it. The empty cursor is the start.
type Cursor string

// Request asks for one page.
type Request struct {
	// GatherTask only binds a local CLI reservation. Never serialize this ID to the source.
	GatherTask domain.TaskID `json:"-"`
	Source     Source
	Access     Access
	// Cursor is where the page starts: the Next of the page before, or
	// empty for the first page of a scan that has no position yet.
	Cursor Cursor
	// Since is the lower bound of the scan's window: the adapter returns
	// the objects that changed at or after it. The zero time means no
	// lower bound, as in a first import or a resynchronization.
	Since time.Time
	// Until is when the scan began. An adapter may return objects that
	// changed after it; the collector records the window as covered
	// through Until once the scan is whole.
	Until time.Time
	// Limit is the most items the page may hold, from 1 to
	// [MaxPageItems].
	Limit int
}

// Check reports a request no adapter should get. The collector builds
// requests that pass; an adapter may call it to fail fast in a test.
func (r Request) Check() error {
	if r.Source.Connection.IsZero() || r.Source.Provider == "" || r.Source.Account == "" || r.Source.Resource == "" {
		return errors.New("the request names no source: the connection, provider, account or resource is missing")
	}
	if r.Limit < 1 || r.Limit > MaxPageItems {
		return errors.New("the page limit " + strconv.Itoa(r.Limit) + " is not from 1 to " + strconv.Itoa(MaxPageItems))
	}
	if err := checkCursor(r.Cursor); err != nil {
		return err
	}
	if r.Until.IsZero() {
		return errors.New("the request has no scan time")
	}
	if r.Since.After(r.Until) {
		return errors.New("the window starts after it ends")
	}
	return nil
}

func checkCursor(c Cursor) error {
	if len(c) > MaxCursorLength {
		return errors.New("the cursor has " + strconv.Itoa(len(c)) + " bytes; the limit is " + strconv.Itoa(MaxCursorLength))
	}
	if !utf8.ValidString(string(c)) || strings.ContainsRune(string(c), 0) {
		return errors.New("the cursor is not valid UTF-8 text")
	}
	return nil
}

// Page is one bounded read of a source.
type Page struct {
	// Items are the objects the page read, in the order the source gave
	// them.
	Items []Item
	// Next is the cursor after the page: the continuation while More is
	// set, and otherwise where the next scan reads on, which may be
	// empty for a source that is read by window alone.
	Next Cursor
	// More reports that the scan has further pages.
	More bool
	// NotModified reports a conditional read that found the scope
	// unchanged. Such a page has no items and ends the scan.
	NotModified bool
	// Truncated reports that the source or the adapter cut the result
	// short, at a result cap or a search limit, so the scan cannot claim
	// to cover its scope.
	Truncated bool
	// Skipped are the records the adapter read and could not turn into
	// items. Each is a hole in the scan's coverage.
	Skipped []Skipped
	// Usage is what reading the page spent.
	Usage Usage
}

// Skipped is a record an adapter could not normalize.
type Skipped struct {
	// ExternalID is the record's ID in the source when the adapter could
	// read it, and "" otherwise.
	ExternalID string
}

// Count is a number that may be unknown. An installed CLI that does not
// report its tokens has an unknown count, which is never the same as
// zero (docs/refresh-and-reconciliation.md §6).
type Count struct {
	N     int64
	Known bool
}

// Exactly is the known count n.
func Exactly(n int64) Count { return Count{N: n, Known: true} }

// Usage is what one acquisition spent. Model usage is accounted apart
// from the interpretation that follows collection.
type Usage struct {
	// Requests counts the requests the adapter made to the source.
	Requests int
	// ModelCalls counts the model invocations of a model-backed adapter.
	// A deterministic adapter makes none.
	ModelCalls int
	// InputTokens and OutputTokens are the model usage of those calls,
	// when the engine reports it.
	InputTokens  Count
	OutputTokens Count
}

func (u Usage) check() error {
	if u.Requests < 0 || u.ModelCalls < 0 || u.InputTokens.N < 0 || u.OutputTokens.N < 0 {
		return errors.New("the usage has a negative count")
	}
	return nil
}

// Coverage says how much of its declared scope a scan covered
// (docs/refresh-and-reconciliation.md §7). Complete always means the
// declared account, resources and window, never everything that may
// exist.
type Coverage string

// Coverage values.
const (
	CoverageComplete Coverage = "complete_for_scope"
	CoveragePartial  Coverage = "partial"
	CoverageBlocked  Coverage = "blocked"
	CoverageUnknown  Coverage = "unknown"
)

// Coverages returns every coverage value.
func Coverages() []Coverage {
	return []Coverage{CoverageComplete, CoveragePartial, CoverageBlocked, CoverageUnknown}
}

// Manifest declares what an adapter can do, so the collector never
// assumes a capability the source does not have.
type Manifest struct {
	// Engine is the acquisition engine the adapter is.
	Engine domain.AcquisitionEngine
	// Providers are the kinds of source the adapter reads, each as a
	// source connection names its provider.
	Providers []string
	// Capabilities are the ways of reading the adapter implements, the
	// one it prefers first. The collector uses the first one that the
	// connection's access profile allows.
	Capabilities []domain.AcquisitionCapability
	// Exhaustive are the capabilities whose finished scan lists every
	// object of its scope and window. A scan through another capability,
	// such as a selective search, never claims complete coverage.
	Exhaustive []domain.AcquisitionCapability
	// Tombstones reports that the source tells of a deleted object with
	// an item of its own ([Item.Deleted]). Without it a deletion shows
	// only as an object missing from an exhaustive scan.
	Tombstones bool
	// Conditional reports support for a validator from an earlier read
	// of the same request. It does not imply exhaustive enumeration.
	Conditional bool
	// ModelBacked reports that an acquisition runs a model, so it spends
	// usage even when the source did not change.
	ModelBacked bool
	// MaxPage is the most items the adapter returns in one page, from 1
	// to [MaxPageItems].
	MaxPage int
}

// Check reports a manifest that breaks the contract.
func (m Manifest) Check() error {
	if !slices.Contains(domain.AcquisitionEngines(), m.Engine) {
		return errors.New("unknown acquisition engine " + strconv.Quote(string(m.Engine)))
	}
	if len(m.Providers) == 0 {
		return errors.New("the manifest names no provider")
	}
	for _, p := range m.Providers {
		if !validName(p) {
			return errors.New("the provider " + strconv.Quote(p) + " is not 1 to 64 lowercase ASCII letters, digits and underscores")
		}
	}
	if len(m.Capabilities) == 0 {
		return errors.New("the manifest names no capability")
	}
	if err := checkCapabilities(m.Capabilities, domain.AcquisitionCapabilities(), "a capability the contract does not know"); err != nil {
		return err
	}
	if err := checkCapabilities(m.Exhaustive, m.Capabilities, "an exhaustive capability the adapter does not implement"); err != nil {
		return err
	}
	if (m.Engine == domain.EngineAgentCLI || slices.Contains(m.Capabilities, domain.CapabilityModelAssisted)) && !m.ModelBacked {
		return errors.New("an installed CLI and a model-assisted acquisition run a model; the manifest must say so")
	}
	if m.MaxPage < 1 || m.MaxPage > MaxPageItems {
		return errors.New("the largest page " + strconv.Itoa(m.MaxPage) + " is not from 1 to " + strconv.Itoa(MaxPageItems))
	}
	return nil
}

// checkCapabilities reports a capability twice, or one that is not among
// the allowed ones, which what describes.
func checkCapabilities(caps, allowed []domain.AcquisitionCapability, what string) error {
	for i, c := range caps {
		if !slices.Contains(allowed, c) {
			return errors.New("the manifest names " + what + ": " + strconv.Quote(string(c)))
		}
		if slices.Contains(caps[:i], c) {
			return errors.New("the manifest names the capability " + string(c) + " twice")
		}
	}
	return nil
}

// Enumerates reports whether a finished scan through the capability lists
// every object of its scope and window.
func (m Manifest) Enumerates(c domain.AcquisitionCapability) bool {
	return slices.Contains(m.Exhaustive, c)
}

// Serves reports whether the adapter reads the provider.
func (m Manifest) Serves(provider string) bool { return slices.Contains(m.Providers, provider) }

// ScanCoverage is the coverage of a scan that finished: complete only
// when its capability enumerates the scope, nothing cut the result short
// and no record was left out; partial otherwise. A scan that did not
// finish, or could not run, is not judged here.
func (m Manifest) ScanCoverage(c domain.AcquisitionCapability, s ScanSummary) Coverage {
	if !m.Enumerates(c) || s.Truncated || s.Holes > 0 {
		return CoveragePartial
	}
	return CoverageComplete
}

// ScanSummary is what the pages of one finished scan add up to.
type ScanSummary struct {
	// Truncated reports that a page of the scan was cut short.
	Truncated bool
	// Holes counts the records the scan left out: skipped by the adapter
	// or refused by [Check].
	Holes int
}

// validName reports 1 to 64 lowercase ASCII letters, digits and
// underscores: the form of a provider, an item kind and an attribute
// name.
func validName(s string) bool {
	if s == "" || len(s) > domain.MaxProviderLength {
		return false
	}
	return !strings.ContainsFunc(s, func(r rune) bool { return (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '_' })
}
