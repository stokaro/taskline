// Package fake is an in-memory source and the adapter that reads it. It
// is the reference implementation of the connector contract
// (internal/connectors/contract): the contract test suite runs against
// it, the collector's tests script it, and a core started for a demo
// store collects from it without a network.
//
// A [Source] holds objects per account and resource and can be told to
// fail the ways a real source fails: a revoked token, a revoked resource,
// a rate limit, a page that breaks off and cursors that expire. It reads
// in one of two modes that stand for the two families of real sources: a
// change log with tombstones, like a mail history, and a listing by
// update time, like an issue search.
package fake

import (
	"cmp"
	"context"
	"errors"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/stokaro/taskline/internal/connectors/contract"
	"github.com/stokaro/taskline/internal/domain"
)

// Mode is how a [Source] is read.
type Mode int

// Modes.
const (
	// ModeDelta reads a change log: the first scan lists the objects
	// there are, and every later one reads the changes after its cursor,
	// deletions included as tombstones. A cursor from before the log was
	// cut expires.
	ModeDelta Mode = iota + 1
	// ModeWindow lists the objects that changed at or after the start of
	// the window, in the order of their update time. It keeps no cursor
	// between scans and tells of no deletion; a deleted object is only
	// missing from a full scan.
	ModeWindow
)

// Provider is the provider name of a [Source] whose config names none.
const Provider = "fake"

// DefaultPage is the largest page of a [Source] whose config names none.
const DefaultPage = 50

// RateLimitHint is how long a rate-limited [Source] asks to wait.
const RateLimitHint = 90 * time.Second

// Config configures a [Source].
type Config struct {
	// Mode is how the source is read; zero means [ModeDelta].
	Mode Mode
	// Provider is the provider the adapter serves; "" means [Provider].
	Provider string
	// Engine is the acquisition engine the adapter is; "" means the API
	// engine.
	Engine domain.AcquisitionEngine
	// MaxPage is the largest page; zero means [DefaultPage].
	MaxPage int
	// Selective makes the source one that cannot enumerate: its scans
	// are selective searches that never claim complete coverage.
	Selective bool
	// ModelBacked makes every acquisition count one model call with
	// unknown token usage, as an installed CLI that does not report its
	// tokens. An agent CLI engine is always model backed.
	ModelBacked bool
	// NoVersions makes the source give no version of its objects, so the
	// contract derives one from the content.
	NoVersions bool
}

// Object is one object of a [Source] in one state.
type Object struct {
	// ID is the object's external ID.
	ID    string
	Title string
	Body  string
	// Done marks an object the source closed.
	Done bool
	// At is the source's update time of the state.
	At time.Time
}

// Fault is a way a [Source] fails.
type Fault int

// Faults.
const (
	// RevokedToken refuses every request as unauthenticated until it is
	// cleared.
	RevokedToken Fault = iota + 1
	// RateLimit refuses the next request with a rate limit and the hint
	// [RateLimitHint].
	RateLimit
	// PageFailure breaks off the next request as a server failure.
	PageFailure
	// Unavailable refuses every request as a source that cannot be
	// reached, until it is cleared.
	Unavailable
)

// Source is an in-memory source. The zero value is not usable; [New]
// returns one. It is safe for concurrent use.
type Source struct {
	cfg Config

	mu        sync.Mutex
	resources map[resourceKey]*resource
	faults    map[Fault]bool
	// epoch names the cursors that are valid: expiring them moves it on.
	epoch    int64
	requests int
	raw      map[resourceKey][]contract.Item
}

type resourceKey struct{ account, resource string }

type resource struct {
	objects map[string]*object
	// gone holds the last revision of each deleted object, so an object
	// made again under its ID never repeats a version it had: a version
	// names one state of an object, before and after a deletion.
	gone map[string]int
	// log holds every change in order; seq is the number of the last.
	log    []event
	seq    int64
	denied bool
}

type object struct {
	Object
	revision int
	deleted  bool
	created  time.Time
}

type event struct {
	seq int64
	object
}

// New returns an empty source.
func New(cfg Config) *Source {
	if cfg.Mode == 0 {
		cfg.Mode = ModeDelta
	}
	if cfg.Provider == "" {
		cfg.Provider = Provider
	}
	if cfg.Engine == "" {
		cfg.Engine = domain.EngineAPI
	}
	if cfg.MaxPage == 0 {
		cfg.MaxPage = DefaultPage
	}
	if cfg.Engine == domain.EngineAgentCLI {
		cfg.ModelBacked = true
	}
	return &Source{
		cfg: cfg, resources: map[resourceKey]*resource{}, faults: make(map[Fault]bool, int(Unavailable)), raw: map[resourceKey][]contract.Item{},
	}
}

// Manifest declares the source's mode: a change log reads deltas and
// tells of deletions, a listing reads by search, and both can scan a
// resource in full. A selective source enumerates through none of them.
func (s *Source) Manifest() contract.Manifest {
	m := contract.Manifest{
		Engine: s.cfg.Engine, Providers: []string{s.cfg.Provider}, ModelBacked: s.cfg.ModelBacked, MaxPage: s.cfg.MaxPage,
	}
	switch {
	case s.cfg.Engine == domain.EngineAgentCLI:
		m.Capabilities = []domain.AcquisitionCapability{domain.CapabilityModelAssisted}
	case s.cfg.Mode == ModeWindow:
		m.Capabilities = []domain.AcquisitionCapability{domain.CapabilitySearch, domain.CapabilityFullScan}
	default:
		m.Capabilities = []domain.AcquisitionCapability{domain.CapabilityDelta, domain.CapabilityFullScan}
		m.Tombstones = true
	}
	if !s.cfg.Selective {
		m.Exhaustive = slices.Clone(m.Capabilities)
	}
	return m
}

// URLPrefixes returns the one prefix of the resource's objects.
func (*Source) URLPrefixes(src contract.Source) []string {
	return []string{"https://fake.example/" + url.PathEscape(src.Account) + "/" + url.PathEscape(src.Resource) + "/"}
}

// Put creates the object in the resource of the account, or replaces its
// state, at the object's time.
func (s *Source) Put(account, res string, o Object) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r := s.resource(account, res)
	cur, ok := r.objects[o.ID]
	next := &object{Object: o, revision: r.gone[o.ID] + 1, created: o.At}
	if ok {
		next.revision, next.created = cur.revision+1, cur.created
	}
	delete(r.gone, o.ID)
	r.objects[o.ID] = next
	r.record(*next)
}

// Delete removes the object from the resource at the given time. An
// object that is not there is left alone.
func (s *Source) Delete(account, res, id string, at time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r := s.resource(account, res)
	cur, ok := r.objects[id]
	if !ok {
		return
	}
	delete(r.objects, id)
	gone := *cur
	gone.revision, gone.deleted, gone.At = cur.revision+1, true, at
	r.gone[id] = gone.revision
	r.record(gone)
}

// PutRaw makes the next page of the resource also carry the item exactly
// as given, unchecked: a way to hand the collector a record that breaks
// the contract.
func (s *Source) PutRaw(account, res string, it contract.Item) {
	s.mu.Lock()
	defer s.mu.Unlock()
	key := resourceKey{account, res}
	s.raw[key] = append(s.raw[key], it)
}

// Deny makes the resource refuse every request as one the identity may no
// longer read, and Allow ends that.
func (s *Source) Deny(account, res string) { s.setDenied(account, res, true) }

// Allow lets the resource be read again after [Source.Deny].
func (s *Source) Allow(account, res string) { s.setDenied(account, res, false) }

func (s *Source) setDenied(account, res string, denied bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.resource(account, res).denied = denied
}

// Fail arms the fault: the lasting ones until [Source.Clear], the others
// for the next request.
func (s *Source) Fail(f Fault) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.faults[f] = true
}

// Clear disarms the fault.
func (s *Source) Clear(f Fault) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.faults, f)
}

// ExpireCursors makes the source refuse every cursor it issued so far.
func (s *Source) ExpireCursors() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.epoch++
}

// Requests counts the acquisitions the source was asked for, the refused
// ones included.
func (s *Source) Requests() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.requests
}

// Writes counts the requests that changed the source. The adapter only
// reads, so it is always zero; the contract suite asserts that.
func (*Source) Writes() int { return 0 }

func (s *Source) resource(account, res string) *resource {
	key := resourceKey{account, res}
	r, ok := s.resources[key]
	if !ok {
		r = &resource{objects: map[string]*object{}, gone: map[string]int{}}
		s.resources[key] = r
	}
	return r
}

func (r *resource) record(o object) {
	r.seq++
	r.log = append(r.log, event{seq: r.seq, object: o})
}

// Acquire reads one page as the mode says.
func (s *Source) Acquire(ctx context.Context, req contract.Request) (contract.Page, error) {
	if err := ctx.Err(); err != nil {
		return contract.Page{}, context.Cause(ctx)
	}
	if err := req.Check(); err != nil {
		return contract.Page{}, contract.Fail(contract.ClassMalformed, err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.requests++
	r := s.resource(req.Source.Account, req.Source.Resource)
	if err := s.refuse(r); err != nil {
		return contract.Page{}, err
	}
	limit := min(req.Limit, s.cfg.MaxPage)
	var (
		page contract.Page
		err  error
	)
	if s.cfg.Mode == ModeWindow {
		page, err = s.window(r, req, limit)
	} else {
		page, err = s.delta(r, req, limit)
	}
	if err != nil {
		return contract.Page{}, err
	}
	key := resourceKey{req.Source.Account, req.Source.Resource}
	if raw := s.raw[key]; len(raw) > 0 {
		// The raw items ride on top of the page, and the page may then
		// exceed the limit only when a test asked for exactly that.
		page.Items = append(page.Items, raw...)
		delete(s.raw, key)
	}
	page.Usage = contract.Usage{Requests: 1}
	if s.cfg.ModelBacked {
		page.Usage.ModelCalls = 1
	}
	return page, nil
}

// refuse returns the failure an armed fault or a denied resource causes,
// and disarms a fault that lasts for one request.
func (s *Source) refuse(r *resource) error {
	if s.faults[RevokedToken] {
		return contract.Fail(contract.ClassNeedsUserAction, errors.New("the fake source refuses the token"))
	}
	if s.faults[Unavailable] {
		return contract.Fail(contract.ClassUnavailable, errors.New("the fake source cannot be reached"))
	}
	if r.denied {
		return contract.Fail(contract.ClassAccessDenied, errors.New("the fake source denies the resource"))
	}
	if s.faults[RateLimit] {
		delete(s.faults, RateLimit)
		return contract.RateLimited(RateLimitHint, errors.New("the fake source is over its rate limit"))
	}
	if s.faults[PageFailure] {
		delete(s.faults, PageFailure)
		return contract.Fail(contract.ClassTransient, errors.New("the fake source broke off the page"))
	}
	return nil
}

// The kinds of cursor the source issues.
const (
	cursorSnapshot = "snap"
	cursorDelta    = "delta"
	cursorWindow   = "win"
)

// cursor is a parsed cursor: its kind, the epoch it was issued in, and
// two numbers and an ID whose meaning depends on the kind.
type cursor struct {
	kind  string
	epoch int64
	n     int64
	id    string
}

func (c cursor) String() contract.Cursor {
	return contract.Cursor(c.kind + ":" + strconv.FormatInt(c.epoch, 10) + ":" + strconv.FormatInt(c.n, 10) + ":" + c.id)
}

// parseCursor reads a cursor of one of the kinds that the source issued.
// One it did not issue, of another kind, or issued before its cursors
// expired, is refused as expired.
func (s *Source) parseCursor(raw contract.Cursor, kinds ...string) (cursor, error) {
	parts := strings.SplitN(string(raw), ":", 4)
	expired := contract.Fail(contract.ClassCursorExpired, errors.New("the fake source no longer honors the cursor"))
	if len(parts) != 4 || !slices.Contains(kinds, parts[0]) {
		return cursor{}, expired
	}
	epoch, err := strconv.ParseInt(parts[1], 10, 64)
	if err != nil || epoch != s.epoch {
		return cursor{}, expired
	}
	n, err := strconv.ParseInt(parts[2], 10, 64)
	if err != nil {
		return cursor{}, expired
	}
	return cursor{kind: parts[0], epoch: epoch, n: n, id: parts[3]}, nil
}

// delta reads a change log. Without a cursor it lists the objects there
// are, by ID, and ends with the cursor of the log as it was when the
// listing began, so a change made meanwhile is read by the next scan.
func (s *Source) delta(r *resource, req contract.Request, limit int) (contract.Page, error) {
	c := cursor{kind: cursorSnapshot, epoch: s.epoch, n: r.seq}
	if req.Cursor != "" {
		var err error
		if c, err = s.parseCursor(req.Cursor, cursorSnapshot, cursorDelta); err != nil {
			return contract.Page{}, err
		}
	}
	if c.kind == cursorDelta {
		return s.changes(r, req, c, limit), nil
	}
	live := sorted(r, func(a, b *object) int { return cmp.Compare(a.ID, b.ID) })
	var page contract.Page
	for _, o := range live {
		if o.ID <= c.id || o.At.Before(req.Since) {
			continue
		}
		if len(page.Items) == limit {
			page.More = true
			break
		}
		page.Items = append(page.Items, s.item(req.Source, *o))
		c.id = o.ID
	}
	if page.More {
		page.Next = c.String()
		return page, nil
	}
	page.Next = cursor{kind: cursorDelta, epoch: s.epoch, n: c.n}.String()
	return page, nil
}

// changes reads the log after the cursor.
func (s *Source) changes(r *resource, req contract.Request, c cursor, limit int) contract.Page {
	var page contract.Page
	last := c.n
	for i := range r.log {
		e := &r.log[i]
		if e.seq <= c.n {
			continue
		}
		if len(page.Items) == limit {
			page.More = true
			break
		}
		page.Items = append(page.Items, s.item(req.Source, e.object))
		last = e.seq
	}
	page.Next = cursor{kind: cursorDelta, epoch: s.epoch, n: last}.String()
	return page
}

// window lists the objects that changed at or after the start of the
// window, by update time and then ID, and continues after the last one
// it returned. Its last page has no cursor: the next scan starts from its
// own window.
func (s *Source) window(r *resource, req contract.Request, limit int) (contract.Page, error) {
	var after cursor
	if req.Cursor != "" {
		var err error
		if after, err = s.parseCursor(req.Cursor, cursorWindow); err != nil {
			return contract.Page{}, err
		}
	}
	live := sorted(r, func(a, b *object) int { return cmp.Or(a.At.Compare(b.At), cmp.Compare(a.ID, b.ID)) })
	var page contract.Page
	for _, o := range live {
		at := o.At.UnixMicro()
		if o.At.Before(req.Since) || (req.Cursor != "" && (at < after.n || (at == after.n && o.ID <= after.id))) {
			continue
		}
		if len(page.Items) == limit {
			page.More = true
			break
		}
		page.Items = append(page.Items, s.item(req.Source, *o))
		after = cursor{kind: cursorWindow, epoch: s.epoch, n: at, id: o.ID}
	}
	if page.More {
		page.Next = after.String()
	}
	return page, nil
}

// sorted returns the objects of the resource that are there, in the
// given order.
func sorted(r *resource, order func(a, b *object) int) []*object {
	out := make([]*object, 0, len(r.objects))
	for _, o := range r.objects {
		out = append(out, o)
	}
	slices.SortFunc(out, order)
	return out
}

// item returns the object as the adapter reports it.
func (s *Source) item(src contract.Source, o object) contract.Item {
	it := contract.Item{ExternalID: o.ID, Deleted: o.deleted, UpdatedAt: o.At, CreatedAt: o.created}
	if !s.cfg.NoVersions {
		it.Version = "r" + strconv.Itoa(o.revision)
	}
	if o.deleted {
		return it
	}
	it.Kind, it.Title, it.Body, it.Status = "note", o.Title, o.Body, contract.StatusOpen
	if o.Done {
		it.Status = contract.StatusDone
	}
	it.URL = s.URLPrefixes(src)[0] + url.PathEscape(o.ID)
	it.Attributes = []contract.Attribute{{Name: "resource", Value: src.Resource}}
	return it
}
