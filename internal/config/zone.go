package config

import (
	"errors"
	"os"
	"strconv"
	"strings"

	"github.com/go-extras/errx"

	"github.com/stokaro/taskline/internal/platform/tz"
)

// EnvTZ is the standard variable that names the time zone of a process.
const EnvTZ = "TZ"

// LocalTimeLink is the link to the machine's zone file on macOS and Linux.
const LocalTimeLink = "/etc/localtime"

// ErrNoZoneName reports a machine time zone that has no IANA name.
var ErrNoZoneName = errx.NewSentinel("the system time zone has no IANA name")

// SystemZone returns the IANA name of the time zone the machine shows
// times in, for a command line that must send one: TZ when it is set,
// else the zone file that the link at localtime points to. TZ may name the
// zone, as in Europe/Prague, with or without a leading colon, or be a
// path: a zone file under a zoneinfo directory, named by its path there,
// or a link to one, such as :/etc/localtime, read as the default link is.
// An empty TZ is UTC. The name must be a zone the tz database holds
// ([tz.Known]). Anything else, such as a POSIX rule like JST-9 or
// CET-1CEST,M3.5.0,M10.5.0/3 or a localtime that is a copy rather than a
// link, fails with [ErrNoZoneName]: the name cannot be guessed.
func SystemZone(env Env, localtime string) (string, error) {
	v, ok := env.Lookup(EnvTZ)
	if !ok {
		return linkedZone(localtime, localtime+" is not a link to a zone file, and "+EnvTZ+" is not set")
	}
	v = strings.TrimPrefix(v, ":")
	if v == "" {
		return "UTC", nil
	}
	if !strings.HasPrefix(v, "/") {
		if tz.Known(v) {
			return v, nil
		}
		return "", noZoneName(EnvTZ + " is " + strconv.Quote(v) + ", which is not an IANA time zone name")
	}
	if name, ok := zoneOfPath(v); ok {
		return name, nil
	}
	return linkedZone(v, EnvTZ+" is "+strconv.Quote(v)+", which is neither the file of a zone under a zoneinfo "+
		"directory nor a link to one")
}

// linkedZone returns the zone of the zone file the link at path points
// to; notALink is the message when path is not a link.
func linkedZone(path, notALink string) (string, error) {
	target, err := os.Readlink(path)
	if err != nil {
		return "", noZoneName(notALink)
	}
	if name, ok := zoneOfPath(target); ok {
		return name, nil
	}
	return "", noZoneName(path + " points to " + target + ", which is not the file of a zone under a zoneinfo directory")
}

func noZoneName(message string) error { return errx.Classify(errors.New(message), ErrNoZoneName) }

// zoneOfPath returns the zone a zone file stands for: its path under the
// last zoneinfo directory, without the posix/ and right/ variants that
// some systems add, when that is a zone the tz database holds.
func zoneOfPath(p string) (string, bool) {
	const dir = "zoneinfo/"
	_, after, ok := strings.CutLast(p, dir)
	if !ok {
		return "", false
	}
	name := after
	for _, variant := range []string{"posix/", "right/"} {
		name = strings.TrimPrefix(name, variant)
	}
	return name, tz.Known(name)
}
