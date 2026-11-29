package domain_test

import (
	"archive/zip"
	"errors"
	"io"
	"slices"
	"sync"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/domain"
)

// pinnedZones loads zones from testdata/zoneinfo.zip, the tz data of Go
// 1.27.4 (tzdata 2026c), so a pinned instant does not depend on the host's
// tz database. It holds the zones of pinnedZoneNames; testdata/README.md
// says how to add one.
type pinnedZones struct{}

// pinnedZoneNames are the zones in testdata/zoneinfo.zip.
var pinnedZoneNames = []string{
	"Africa/Casablanca", "Africa/Monrovia", "America/Ciudad_Juarez", "America/Indiana/Winamac", "America/Metlakatla",
	"America/New_York", "America/Santiago", "America/Sao_Paulo", "America/St_Johns", "Antarctica/Troll", "Asia/Kathmandu",
	"Asia/Kolkata", "Asia/Tehran", "Australia/Lord_Howe", "Australia/Sydney", "Europe/Dublin", "Europe/Prague",
	"Pacific/Apia", "Pacific/Chatham", "Pacific/Kiritimati", "UTC",
}

var pinnedLocations = sync.OnceValues(func() (locs map[string]*time.Location, err error) {
	r, err := zip.OpenReader("testdata/zoneinfo.zip")
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, r.Close()) }()
	locs = make(map[string]*time.Location, len(r.File))
	for _, f := range r.File {
		data, err := readZipFile(f)
		if err != nil {
			return nil, err
		}
		if locs[f.Name], err = time.LoadLocationFromTZData(f.Name, data); err != nil {
			return nil, err
		}
	}
	return locs, nil
})

func readZipFile(f *zip.File) (data []byte, err error) {
	rc, err := f.Open()
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, rc.Close()) }()
	return io.ReadAll(rc)
}

func (pinnedZones) Load(name string) (*time.Location, error) {
	locs, err := pinnedLocations()
	if err != nil {
		return nil, err
	}
	loc, ok := locs[name]
	if !ok {
		return nil, errors.New("testdata/zoneinfo.zip has no zone " + name)
	}
	return loc, nil
}

// systemZones loads zones from the tz database the test binary finds; the
// product uses internal/platform/tz, which the domain cannot import.
type systemZones struct{}

func (systemZones) Load(name string) (*time.Location, error) { return time.LoadLocation(name) }

// zones is the tz data of the domain tests. Properties draw from
// zoneSources instead, so they also run on the host's data.
var zones domain.Zones = pinnedZones{}

// zoneSources are the pinned data and the host's. The host's is the
// fuller form on macOS and most Linux systems; the pinned one is the slim
// form the binary falls back to.
var zoneSources = []domain.Zones{pinnedZones{}, systemZones{}}

// TestPinnedZones: the pinned file holds exactly the zones the tests
// name, so a test cannot fall back to the host's data unnoticed.
func TestPinnedZones(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	locs, err := pinnedLocations()
	c.Assert(err, qt.IsNil)
	var names []string
	for name := range locs {
		names = append(names, name)
	}
	slices.Sort(names)
	c.Assert(names, qt.DeepEquals, pinnedZoneNames)
	for _, name := range append(slices.Clone(fuzzZones), junctionZones...) {
		c.Assert(slices.Contains(pinnedZoneNames, name), qt.IsTrue, qt.Commentf("%s is not pinned", name))
	}
}
