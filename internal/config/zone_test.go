package config_test

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/config"
)

// longZone is a name of the greatest length the syntax admits, which no
// zone has.
var longZone = "Etc/" + strings.Repeat("A", 60)

// link makes a symbolic link to target in a new directory and returns the
// link's path.
func link(c *qt.C, target string) string {
	c.Helper()
	p := filepath.Join(c.TempDir(), "localtime")
	c.Assert(os.Symlink(target, p), qt.IsNil)
	return p
}

func TestSystemZone(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		env  config.Map
		link string
		want string
	}{
		{"TZ names the zone", config.Map{"TZ": "Europe/Prague"}, "", "Europe/Prague"},
		{"TZ with a colon", config.Map{"TZ": ":Asia/Kolkata"}, "", "Asia/Kolkata"},
		{"TZ is a zone file", config.Map{"TZ": "/usr/share/zoneinfo/America/New_York"}, "", "America/New_York"},
		{"an empty TZ is UTC", config.Map{"TZ": ""}, "", "UTC"},
		{"TZ wins over the link", config.Map{"TZ": "Pacific/Chatham"}, "/usr/share/zoneinfo/Europe/Prague", "Pacific/Chatham"},
		{"the macOS link", config.Map{}, "/var/db/timezone/zoneinfo/Europe/Prague", "Europe/Prague"},
		{"a relative link", config.Map{}, "../usr/share/zoneinfo/America/Argentina/Buenos_Aires", "America/Argentina/Buenos_Aires"},
		{"a posix variant", config.Map{}, "/usr/share/zoneinfo/posix/Etc/GMT+5", "Etc/GMT+5"},
		{"a right variant", config.Map{}, "/usr/share/zoneinfo/right/Europe/Prague", "Europe/Prague"},
		{"digits and signs", config.Map{"TZ": "Etc/GMT+10"}, "", "Etc/GMT+10"},
		{"a nine", config.Map{"TZ": "Etc/GMT-9"}, "", "Etc/GMT-9"},
		{"hyphens", config.Map{"TZ": "America/Port-au-Prince"}, "", "America/Port-au-Prince"},
		{"a capital Z", config.Map{"TZ": "Europe/Zurich"}, "", "Europe/Zurich"},
		{"a small z", config.Map{"TZ": "America/Mazatlan"}, "", "America/Mazatlan"},
		{"a link name", config.Map{"TZ": "US/Eastern"}, "", "US/Eastern"},
		{"UTC", config.Map{"TZ": "UTC"}, "", "UTC"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)
			localtime := filepath.Join(c.TempDir(), "missing")
			if tc.link != "" {
				localtime = link(c, tc.link)
			}
			got, err := config.SystemZone(tc.env, localtime)
			c.Assert(err, qt.IsNil)
			c.Assert(got, qt.Equals, tc.want)
		})
	}
}

// TestSystemZoneFollowsALinkInTZ: a TZ that is a path outside a zoneinfo
// directory, such as :/etc/localtime, is read as the default link is.
func TestSystemZoneFollowsALinkInTZ(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	prague := link(c, "/usr/share/zoneinfo/Europe/Prague")
	for _, v := range []string{prague, ":" + prague} {
		got, err := config.SystemZone(config.Map{"TZ": v}, link(c, "/usr/share/zoneinfo/Asia/Kolkata"))
		c.Assert(err, qt.IsNil, qt.Commentf("%s", v))
		c.Assert(got, qt.Equals, "Europe/Prague", qt.Commentf("%s", v))
	}
	_, err := config.SystemZone(config.Map{"TZ": ":" + link(c, "/etc/zones/Prague")}, "")
	c.Assert(err, qt.ErrorIs, config.ErrNoZoneName)
	c.Assert(err, qt.ErrorMatches, `.* points to /etc/zones/Prague, which is not the file of a zone under a zoneinfo directory`)
}

// TestSystemZoneWithoutAName fails rather than guess a zone.
func TestSystemZoneWithoutAName(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	copied := filepath.Join(c.TempDir(), "localtime")
	c.Assert(os.WriteFile(copied, []byte("TZif"), 0o600), qt.IsNil)
	for name, tc := range map[string]struct {
		env       config.Map
		localtime string
		message   string
	}{
		"a POSIX rule":            {config.Map{"TZ": "CET-1CEST,M3.5.0"}, "", `TZ is "CET-1CEST,M3.5.0", which is not an IANA`},
		"a short POSIX rule":      {config.Map{"TZ": "JST-9"}, "", `TZ is "JST-9", which is not an IANA time zone name`},
		"UTC0":                    {config.Map{"TZ": "UTC0"}, "", `TZ is "UTC0", which is not an IANA time zone name`},
		"EST5":                    {config.Map{"TZ": ":EST5"}, "", `TZ is "EST5", which is not an IANA time zone name`},
		"localtime":               {config.Map{"TZ": "localtime"}, "", `TZ is "localtime", which is not an IANA`},
		"a variant name":          {config.Map{"TZ": "right/Europe/Prague"}, "", `TZ is "right/Europe/Prague", which is not`},
		"a lower case name":       {config.Map{"TZ": "europe/prague"}, "", `TZ is "europe/prague", which is not an IANA`},
		"64 bytes":                {config.Map{"TZ": longZone}, "", `which is not an IANA time zone name`},
		"a path outside zoneinfo": {config.Map{"TZ": "/etc/zones/Prague"}, "", `TZ is "/etc/zones/Prague", which is neither`},
		"a file of no zone":       {config.Map{"TZ": "/usr/share/zoneinfo/Factory"}, "", `TZ is "/usr/share/zoneinfo/Factory"`},
		"a relative name":         {config.Map{"TZ": "../Prague"}, "", `TZ is "../Prague"`},
		"a copied file":           {config.Map{}, copied, "is not a link to a zone file, and TZ is not set"},
		"no file":                 {config.Map{}, filepath.Join(c.TempDir(), "missing"), "is not a link to a zone file"},
		"a link elsewhere":        {config.Map{}, link(c, "/etc/zones/Prague"), "points to /etc/zones/Prague, which is not the file"},
		"a link to zoneinfo":      {config.Map{}, link(c, "/usr/share/zoneinfo/"), "which is not the file of a zone under a zoneinfo"},
		"a link to posixrules":    {config.Map{}, link(c, "/usr/share/zoneinfo/posixrules"), "posixrules, which is not the file"},
	} {
		got, err := config.SystemZone(tc.env, tc.localtime)
		c.Assert(err, qt.ErrorIs, config.ErrNoZoneName, qt.Commentf("%s", name))
		c.Assert(err, qt.ErrorMatches, ".*"+regexp.QuoteMeta(tc.message)+".*", qt.Commentf("%s", name))
		c.Assert(got, qt.Equals, "")
	}
}
