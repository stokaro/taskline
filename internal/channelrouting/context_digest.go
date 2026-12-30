package channelrouting

import (
	"strings"
	"time"

	"github.com/stokaro/taskline/internal/domain"
)

// MaxDigestChanges bounds both the manifest and the rendered message.
// Twelve 240-rune lines plus separators and the heading fit MaxText.
const MaxDigestChanges = 12

// DigestChange is one context update and the origins of its subject and citations.
type DigestChange struct {
	Urgency     domain.Urgency
	Sequence    int64
	Title, Text string
	Origins     domain.NoteOrigins
}

func routeChanges(to Target, changes []DigestChange, now time.Time) DigestDecision {
	var out DigestDecision
	r := to.Channel.Record()
	var lines strings.Builder
	for i := range changes {
		change := &changes[i]
		if !r.Audience.Carries(change.Origins) || !change.Urgency.AtLeast(r.MinUrgency) {
			continue
		}
		if len(out.IncludedChanges) == MaxDigestChanges {
			break
		}
		out.IncludedChanges = append(out.IncludedChanges, change.Sequence)
		if r.Content == domain.ContentGeneric {
			continue
		}
		line := clip(change.Title, 100)
		if r.Content == domain.ContentFull {
			line += ": " + change.Text
		}
		lines.WriteString("\n- " + clip(strings.Join(strings.Fields(line), " "), 240))
	}
	n := len(out.IncludedChanges)
	if n == 0 {
		out.Decision = refuse(RefusedEmpty)
	} else if end, quiet := to.quiet(now); quiet {
		out.Decision = deferTo(end)
	} else {
		out.Decision = send(to.message(KindDigest, "Taskline digest: "+plural(n, "change", "changes")+lines.String()))
	}
	return out
}
