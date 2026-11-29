package application_test

import (
	"testing"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/platform/tz"
)

// TestZoneRulesAgree: the domain checks a zone name's syntax and refuses
// what a tz directory holds besides zones, the tz adapter checks the name
// against its list. Every name of the list passes the domain's check, so
// a deadline that resolves also restores, and the names the domain
// refuses are not in the list.
func TestZoneRulesAgree(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	for _, name := range tz.Names() {
		c.Assert(domain.CheckZoneName(name), qt.IsNil, qt.Commentf("%s", name))
	}
	for _, name := range []string{
		"Local", "localtime", "posixrules", "Factory", "posix/Europe/Prague", "right/Europe/Prague", "SystemV/EST5",
	} {
		c.Assert(domain.CheckZoneName(name), qt.IsNotNil, qt.Commentf("%s", name))
		c.Assert(tz.Known(name), qt.IsFalse, qt.Commentf("%s", name))
	}
}
