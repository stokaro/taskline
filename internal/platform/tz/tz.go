// Package tz is the one place in Taskline that loads time zones. The
// domain receives a [Database] as its Zones port, so the rules about
// deadlines never depend on the machine's own zone, and tests run the same
// code under any TZ.
//
// A name is accepted only when it is a zone of the tz database that Go
// embeds: the names in zones.txt, made from the lib/time/zoneinfo.zip of
// the toolchain, which time/tzdata (imported by cmd/taskline) embeds. That
// keeps the accepted set the same on every machine. A system directory
// also holds localtime, posixrules and the posix/, right/ and SystemV/
// trees, which are not zones, and the case-insensitive file system of
// macOS would find a name in another case. Where the system has a
// database, Go still reads the zone's rules from it first, so a tzdata
// update of the system applies without a new build.
package tz

import (
	_ "embed"
	"errors"
	"iter"
	"strings"
	"sync"
	"time"
)

// ErrUnknown reports a name that is not an accepted zone.
var ErrUnknown = errors.New("unknown time zone")

// zonesTxt lists the accepted names, one per line; lines that start with
// # are comments. TestNamesMatchTheToolchain keeps it in step with the
// toolchain.
//
//go:embed zones.txt
var zonesTxt string

// names yields the lines of zonesTxt that name a zone, in their order.
func names() iter.Seq[string] {
	return func(yield func(string) bool) {
		for line := range strings.Lines(zonesTxt) {
			if line = strings.TrimSpace(line); line != "" && !strings.HasPrefix(line, "#") && !yield(line) {
				return
			}
		}
	}
}

// Known reports whether name is an accepted zone. It reads no file; it
// walks the list, which takes a few microseconds.
func Known(name string) bool {
	for zone := range names() {
		if zone == name {
			return true
		}
	}
	return false
}

// Names returns the accepted zone names, sorted.
func Names() []string {
	var all []string
	for zone := range names() {
		all = append(all, zone)
	}
	return all
}

// Database loads zones by IANA name. The zero value is ready to use and
// reads the zone on every call. One made by [NewDatabase] keeps each zone
// it loaded for the rest of the process, so a request that resolves a
// deadline reads no file, and a tzdata update of the system reaches it
// only when the process starts again.
type Database struct {
	cache *cache
}

type cache struct {
	mu   sync.Mutex
	locs map[string]*time.Location
}

// NewDatabase returns a Database that keeps the zones it loads.
func NewDatabase() Database {
	return Database{cache: &cache{locs: map[string]*time.Location{}}}
}

// Load returns the zone called name, or [ErrUnknown] for a name that is
// not an accepted zone ([Known]).
func (d Database) Load(name string) (*time.Location, error) {
	if d.cache == nil {
		return load(name)
	}
	d.cache.mu.Lock()
	defer d.cache.mu.Unlock()
	if loc, ok := d.cache.locs[name]; ok {
		return loc, nil
	}
	loc, err := load(name)
	if err != nil {
		return nil, err
	}
	d.cache.locs[name] = loc
	return loc, nil
}

func load(name string) (*time.Location, error) {
	if !Known(name) {
		return nil, ErrUnknown
	}
	loc, err := time.LoadLocation(name)
	if err != nil {
		return nil, errors.Join(ErrUnknown, err)
	}
	return loc, nil
}
