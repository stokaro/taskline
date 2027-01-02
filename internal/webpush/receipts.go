package webpush

import (
	"errors"
	"slices"
	"time"
)

const (
	maxAttempts = 3
	noticeLimit = 512
	unknown     = "unknown"
	accepted    = "accepted"
	rejected    = "rejected"
	deferred    = "deferred"
)

type delivery struct {
	ID             string    `json:"id"`
	State          string    `json:"state"`
	Attempts       int       `json:"attempts"`
	Due            time.Time `json:"due"`
	EarlierUnknown bool      `json:"earlier_unknown,omitzero"`
}

func (d *device) lookup(id string) *delivery {
	i := slices.IndexFunc(d.Receipts, func(entry delivery) bool { return entry.ID == id })
	if i < 0 {
		return nil
	}
	return &d.Receipts[i]
}

func (d *device) openable(id string) bool {
	r := d.lookup(id)
	return r != nil && (r.State == unknown || r.State == accepted || r.EarlierUnknown)
}

func (d *device) ready(id string, now time.Time) bool {
	r := d.lookup(id)
	if r == nil {
		return true
	}
	return (r.State == unknown || r.State == deferred) && r.Attempts < maxAttempts && !now.Before(r.Due)
}

// Persist unknown before sending. A crash or lost reply leaves the click
// valid and consumes an attempt, including across a service restart.
func (d *device) mark(n notice, now time.Time, active map[string]bool) bool {
	if n.Kind == testKind {
		if now.Before(d.NextTest) {
			return false
		}
		d.NextTest = now.Add(time.Minute)
		return true
	}
	if !d.ready(n.Receipt, now) {
		return false
	}
	record := d.lookup(n.Receipt)
	if record == nil {
		if !d.makeRoom(active) {
			return false
		}
		d.Receipts = append(d.Receipts, delivery{ID: n.Receipt})
		record = &d.Receipts[len(d.Receipts)-1]
	}
	record.EarlierUnknown = record.EarlierUnknown || record.State == unknown
	record.State = unknown
	record.Attempts++
	record.Due = now.Add(time.Duration(record.Attempts) * 5 * time.Minute)
	return true
}

func (r *delivery) finish(cause error) {
	switch {
	case cause == nil:
		r.State = accepted
	case errors.Is(cause, errInvalid):
		r.State = rejected
	case errors.Is(cause, errRetry):
		r.State = deferred
	default:
		r.State = unknown
	}
}

func (d *device) makeRoom(active map[string]bool) bool {
	if len(d.Receipts) < noticeLimit {
		return true
	}
	for i := range d.Receipts {
		if !active[d.Receipts[i].ID] {
			d.Receipts = slices.Delete(d.Receipts, i, i+1)
			return true
		}
	}
	return false
}
