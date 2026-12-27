package schedule

import (
	"cmp"
	"errors"
	"math/bits"
	"strconv"
	"strings"
	"time"
)

// Cron is a parsed five-field cron expression: minute, hour, day of the
// month, month and day of the week. Each field is *, a number, a range
// a-b, a step */n or a-b/n, or a comma-separated list of those. A day of
// the week is 0 to 7, where 0 and 7 are Sunday. Names, @-macros and the
// L, W and # extensions are refused.
//
// When both day fields are restricted, a day matches when either one
// does, as in Vixie cron.
type Cron struct {
	minute, hour, dom, month, dow uint64
	domAny, dowAny                bool
}

// cronField describes one field: its name and its bounds.
type cronField struct {
	name     string
	min, max int
}

func cronFields() [5]cronField {
	return [5]cronField{
		{"minute", 0, 59}, {"hour", 0, 23}, {"day of the month", 1, 31}, {"month", 1, 12}, {"day of the week", 0, 7},
	}
}

// MaxCronLength is the longest cron expression accepted, in bytes.
const MaxCronLength = 200

// ParseCron parses a five-field cron expression.
func ParseCron(expr string) (Cron, error) {
	if len(expr) > MaxCronLength {
		return Cron{}, errors.New("the cron expression is longer than " + strconv.Itoa(MaxCronLength) + " bytes")
	}
	fields, specs := strings.Fields(expr), cronFields()
	if len(fields) != len(specs) {
		return Cron{}, errors.New("a cron expression has five fields: minute, hour, day of the month, month and day of the week")
	}
	var sets [5]uint64
	for i, f := range fields {
		set, err := parseCronField(f, specs[i])
		if err != nil {
			return Cron{}, err
		}
		sets[i] = set
	}
	// Sunday is both 0 and 7.
	if sets[4]&(1<<7) != 0 {
		sets[4] = sets[4]&^(1<<7) | 1
	}
	c := Cron{minute: sets[0], hour: sets[1], dom: sets[2], month: sets[3], dow: sets[4]}
	c.domAny, c.dowAny = fields[2] == "*", fields[4] == "*"
	return c, nil
}

func parseCronField(f string, d cronField) (uint64, error) {
	var set uint64
	for part := range strings.SplitSeq(f, ",") {
		r, why := parseCronPart(part, d)
		if why != "" {
			return 0, errors.New("the " + d.name + " field " + strconv.Quote(f) + " " + why)
		}
		set |= r.set()
	}
	return set, nil
}

// cronRange is the values from lo to hi by step.
type cronRange struct{ lo, hi, step int }

// set returns the values of the range as bits. The zero range, which
// names no step, has the value 0 alone.
func (r cronRange) set() uint64 {
	var set uint64
	for v := r.lo; v <= r.hi; v += max(r.step, 1) {
		set |= 1 << v
	}
	return set
}

// parseCronPart parses one element of a field's list, or says why it is
// refused.
func parseCronPart(part string, d cronField) (cronRange, string) {
	rng, stepText, hasStep := strings.Cut(part, "/")
	r := cronRange{lo: d.min, hi: d.max, step: 1}
	if hasStep {
		n, err := strconv.Atoi(stepText)
		if err != nil || n < 1 || n > d.max {
			return cronRange{}, "has a step that is not a number from 1 to " + strconv.Itoa(d.max)
		}
		r.step = n
	}
	switch {
	case rng == "*":
	case strings.Contains(rng, "-"):
		a, b, _ := strings.Cut(rng, "-")
		var errA, errB error
		r.lo, errA = cronNumber(a, d)
		r.hi, errB = cronNumber(b, d)
		if err := cmp.Or(errA, errB); err != nil {
			return cronRange{}, err.Error()
		}
		if r.lo > r.hi {
			return cronRange{}, "has a range that runs backward"
		}
	default:
		n, err := cronNumber(rng, d)
		if err != nil {
			return cronRange{}, err.Error()
		}
		r.lo, r.hi = n, n
		if hasStep {
			r.hi = d.max
		}
	}
	return r, ""
}

func cronNumber(s string, d cronField) (int, error) {
	n, err := strconv.Atoi(s)
	if err != nil || s == "" || s[0] == '+' || s[0] == '-' || n < d.min || n > d.max {
		return 0, errors.New("has a value that is not a number from " + strconv.Itoa(d.min) + " to " + strconv.Itoa(d.max))
	}
	return n, nil
}

// matchesDay reports whether the cron runs on the day.
func (c Cron) matchesDay(t time.Time) bool {
	if c.month&(1<<int(t.Month())) == 0 {
		return false
	}
	dom, dow := c.dom&(1<<t.Day()) != 0, c.dow&(1<<int(t.Weekday())) != 0
	switch {
	case c.domAny && c.dowAny:
		return true
	case c.domAny:
		return dow
	case c.dowAny:
		return dom
	default:
		return dom || dow
	}
}

// times returns the local hours and minutes of a day the cron runs at,
// in order.
func (c Cron) times() [][2]int {
	out := make([][2]int, 0, bits.OnesCount64(c.hour)*bits.OnesCount64(c.minute))
	for h := range 24 {
		if c.hour&(1<<h) == 0 {
			continue
		}
		for m := range 60 {
			if c.minute&(1<<m) != 0 {
				out = append(out, [2]int{h, m})
			}
		}
	}
	return out
}
