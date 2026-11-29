package cli

import (
	"errors"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/platform/tz"
	"github.com/stokaro/taskline/internal/transport/local"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

// dueFlags set a task's deadline: a date with --due, an instant with
// --due-at or a wall-clock time with --due-local, each in the zone of
// --tz, or none with --no-due where a deadline can be removed. Without
// --tz the zone is the system's, by IANA name, and a line on standard
// error says so; the core never guesses a zone, so the command line names
// the one it chose.
type dueFlags struct {
	date, at, local, zone string
	none                  bool
}

// register adds the flags that set a deadline, for a command that cannot
// remove one.
func (d *dueFlags) register(cmd *cobra.Command) {
	d.flags(cmd)
	cmd.MarkFlagsMutuallyExclusive("due", "due-at", "due-local")
}

// registerRemovable adds the flags that set a deadline and --no-due.
func (d *dueFlags) registerRemovable(cmd *cobra.Command) {
	d.flags(cmd)
	cmd.Flags().BoolVar(&d.none, "no-due", false, "remove the deadline")
	cmd.MarkFlagsMutuallyExclusive("due", "due-at", "due-local", "no-due")
	cmd.MarkFlagsMutuallyExclusive("no-due", "tz")
}

func (d *dueFlags) flags(cmd *cobra.Command) {
	f := cmd.Flags()
	f.StringVar(&d.date, "due", "", "the due date, YYYY-MM-DD: due on that day in the zone of --tz")
	f.StringVar(&d.at, "due-at", "", "the due instant, RFC 3339 with an offset, such as 2026-12-04T14:30:00+01:00")
	f.StringVar(&d.local, "due-local", "", `the due time on the clock of the zone of --tz, "YYYY-MM-DD HH:MM"`)
	f.StringVar(&d.zone, "tz", "", "the IANA time zone of the deadline, such as Europe/Prague (default the system zone)")
}

// given reports whether a deadline flag other than --tz was given.
func (d *dueFlags) given(cmd *cobra.Command) bool {
	f := cmd.Flags()
	return f.Changed("due") || f.Changed("due-at") || f.Changed("due-local") || d.none
}

// spec returns the deadline the flags set, or nil when they set none;
// none is true for --no-due.
func (d *dueFlags) spec(cmd *cobra.Command, env Env) (spec *ipc.DeadlineSpec, none bool, err error) {
	f := cmd.Flags()
	if !d.given(cmd) {
		if f.Changed("tz") {
			return nil, false, errors.New("--tz needs --due, --due-at or --due-local")
		}
		return nil, false, nil
	}
	if d.none {
		return nil, true, nil
	}
	zone := d.zone
	if !f.Changed("tz") {
		if zone, err = systemZone(env); err != nil {
			return nil, false, err
		}
		if err := write(env.Stderr, "taskline: the deadline is in "+zone+", the system time zone; pass --tz to choose another\n"); err != nil {
			return nil, false, err
		}
	}
	s := &ipc.DeadlineSpec{Kind: ipc.DeadlineKind(domain.DeadlineDatetime), TimeZone: zone}
	switch {
	case f.Changed("due"):
		s.Kind, s.Date = ipc.DeadlineKind(domain.DeadlineDate), d.date
	case f.Changed("due-at"):
		s.At = dueAt(d.at)
	default:
		// The core takes the wall-clock time with a T between the date and
		// the time, as RFC 3339 writes it.
		s.Local = strings.Replace(strings.TrimSpace(d.local), " ", "T", 1)
	}
	return s, false, nil
}

// patch returns the deadline member of an update: null for --no-due, the
// deadline the flags set, or absent.
func (d *dueFlags) patch(cmd *cobra.Command, env Env) (ipc.Patch[ipc.DeadlineSpec], error) {
	spec, none, err := d.spec(cmd, env)
	if err != nil {
		return ipc.Patch[ipc.DeadlineSpec]{}, err
	}
	if none {
		return ipc.Null[ipc.DeadlineSpec](), nil
	}
	if spec != nil {
		return ipc.Set(*spec), nil
	}
	return ipc.Patch[ipc.DeadlineSpec]{}, nil
}

// dueAt returns the instant of --due-at as the core takes it. The flag
// takes RFC 3339 and also an offset with seconds, the form in which the
// command line prints an instant in a zone whose offset had them, such as
// Europe/Dublin in 1916 ([domain.FormatInstant]). RFC 3339 has no seconds
// in an offset, so such an instant goes to the core in UTC; any other
// value goes as it is, and the core judges it.
func dueAt(s string) string {
	const (
		shortest = len("2006-01-02T15:04:05+00:00:00")
		offset   = len("+00:00:00")
	)
	if len(s) < shortest {
		return s
	}
	n := len(s) - offset
	if (s[n] != '+' && s[n] != '-') || s[len(s)-3] != ':' {
		return s
	}
	sec := s[len(s)-2:]
	if sec[0] < '0' || sec[0] > '5' || sec[1] < '0' || sec[1] > '9' {
		return s
	}
	t, err := domain.ParseInstant(s[:len(s)-3])
	if err != nil {
		return s
	}
	d := time.Duration(int(sec[0]-'0')*10+int(sec[1]-'0')) * time.Second
	if s[n] == '+' {
		d = -d
	}
	return t.Add(d).Format(time.RFC3339Nano)
}

func systemZone(env Env) (string, error) {
	if env.Zone == nil {
		return "", errors.New("the system time zone is unknown; pass --tz, such as --tz Europe/Prague")
	}
	zone, err := env.Zone()
	if err != nil {
		return "", errors.New(err.Error() + "; pass --tz, such as --tz Europe/Prague")
	}
	return zone, nil
}

// dueText describes a deadline for the text output: "due 2026-12-04
// (Europe/Prague)" for a date, and the instant on the clock of its zone,
// with the offset, for a datetime. It is empty for none.
func dueText(d ipc.Deadline) string {
	if s := deadlineText(d); s != "" {
		return "due " + s
	}
	return ""
}

// deadlineText is dueText without its "due".
func deadlineText(d ipc.Deadline) string {
	switch domain.DeadlineKind(d.Kind) {
	case domain.DeadlineDate:
		return d.Date + " (" + d.TimeZone + ")"
	case domain.DeadlineDatetime:
		at := d.At
		if loc, err := (tz.Database{}).Load(d.TimeZone); err == nil {
			at = at.In(loc)
		}
		return domain.FormatInstant(at) + " (" + d.TimeZone + ")"
	case domain.DeadlineNone:
	}
	return ""
}

// dueHint tells a person who gave a wall-clock time that a clock change
// repeats or skips which instant to pass instead.
func dueHint(ce *local.CallError) string {
	if ce.Err.Data == nil {
		return ""
	}
	var out strings.Builder
	for _, fe := range ce.Err.Data.Fields {
		if fe.Field != "deadline.local" || len(fe.Candidates) == 0 {
			continue
		}
		pass := make([]string, len(fe.Candidates))
		for i, c := range fe.Candidates {
			pass[i] = "--due-at " + domain.FormatInstant(c)
		}
		switch fe.Reason {
		case domain.ReasonAmbiguousTime:
			out.WriteString("\nto choose one, pass " + strings.Join(pass, " or ") + " in place of --due-local")
		case domain.ReasonNonexistentTime:
			out.WriteString("\nto take the next valid time, pass " + strings.Join(pass, " or ") + " in place of --due-local")
		}
	}
	return out.String()
}
