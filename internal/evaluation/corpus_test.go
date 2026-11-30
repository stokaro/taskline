package evaluation_test

import (
	_ "embed"
	"encoding/json/v2"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"
)

//go:embed testdata/context-v1-inputs.json
var inputData []byte

//go:embed testdata/context-v1-labels.json
var labelData []byte

type corpus[T any] struct {
	Version   string `json:"version"`
	Scenarios []T    `json:"scenarios"`
}

type scenario struct {
	ID        string   `json:"id"`
	Partition string   `json:"partition"`
	Initial   []string `json:"initial_obligations"`
	Events    []event  `json:"events"`
}

type event struct {
	ID       string    `json:"id"`
	Source   string    `json:"source"`
	Language string    `json:"language"`
	Record   string    `json:"record"`
	Coverage string    `json:"coverage"`
	Text     string    `json:"text"`
	Actor    string    `json:"actor"`
	Received time.Time `json:"received_at"`
	SourceAt time.Time `json:"source_at"`
}

type truth struct {
	ID        string   `json:"id"`
	Tags      []string `json:"tags"`
	Labels    []label  `json:"labels"`
	Open      []string `json:"open_obligations"`
	Important []string `json:"important_changes"`
}

type label struct {
	Event      string    `json:"event"`
	Kind       string    `json:"kind"`
	Quote      string    `json:"quote"`
	Obligation string    `json:"obligation"`
	Owner      string    `json:"owner"`
	DueDate    string    `json:"due_date"`
	DueAt      time.Time `json:"due_at"`
}

// TestContextCorpusV1 checks the fixture manifest and the reference labels.
// Its denominators describe the corpus. No inference provider is called.
func TestContextCorpusV1(t *testing.T) {
	t.Parallel()
	inputs := readCorpus[scenario](t, inputData)
	labels := readCorpus[truth](t, labelData)
	if inputs.Version != "taskline-context-v1" || inputs.Version != labels.Version || len(labels.Scenarios) != len(inputs.Scenarios) {
		t.Fatal("the inputs and reference labels must describe the same frozen corpus version")
	}
	checkPartitions(t, inputs.Scenarios, labels.Scenarios)
	seen := map[string]bool{}
	for i := range inputs.Scenarios {
		input, held := &inputs.Scenarios[i], &labels.Scenarios[i]
		if input.ID == "" || input.ID != held.ID || seen[input.ID] {
			t.Fatalf("missing, mismatched, or repeated scenario ID %q", input.ID)
		}
		seen[input.ID] = true
		t.Run(input.ID, func(t *testing.T) {
			t.Parallel()
			checkScenario(t, input, held)
		})
	}
}

func checkPartitions(t *testing.T, inputs []scenario, labels []truth) {
	t.Helper()
	partitions, languages := map[string]int{}, map[string]int{}
	streams, tags := map[string]int{}, map[string]int{}
	for i := range inputs {
		input, held := &inputs[i], &labels[i]
		streams[input.Partition]++
		partitions[input.Partition] += len(input.Events)
		for i := range input.Events {
			languages[input.Events[i].Language]++
		}
		for _, tag := range held.Tags {
			tags[tag]++
		}
	}
	if !maps.Equal(streams, map[string]int{"development": 5, "held-out": 5}) ||
		!maps.Equal(partitions, map[string]int{"development": 18, "held-out": 18}) {
		t.Fatalf("changed corpus denominators: scenarios %v, events %v", streams, partitions)
	}
	for _, lang := range []string{"en", "cs", "ru", "mixed"} {
		if languages[lang] == 0 {
			t.Errorf("the corpus has no %s event", lang)
		}
	}
	for _, tag := range requiredTags {
		if tags[tag] == 0 {
			t.Errorf("the corpus is missing a %s scenario", tag)
		}
	}
}

var requiredTags = []string{
	"explicit", "inferred", "duplicate", "delegate", "rejected", "negation", "joke", "old-quote", "completed",
	"uncertain-owner", "timezones", "dependency", "injection", "decision", "new-later", "cancel", "failure", "partial",
}

func readCorpus[T any](t *testing.T, raw []byte) corpus[T] {
	t.Helper()
	var result corpus[T]
	if err := json.Unmarshal(raw, &result, json.RejectUnknownMembers(true)); err != nil {
		t.Fatal(err)
	}
	return result
}

func checkScenario(t *testing.T, input *scenario, held *truth) {
	t.Helper()
	if len(input.Events) != len(held.Labels) || len(input.Events) == 0 {
		t.Fatal("each event needs a reference label")
	}
	open, seen := map[string]bool{}, map[string]bool{}
	for _, id := range input.Initial {
		open[id] = true
	}
	records := map[string]*event{}
	var last time.Time
	for i := range input.Events {
		e, l := &input.Events[i], &held.Labels[i]
		if e.ID == "" || e.ID != l.Event || seen[e.ID] || !e.Received.After(last) {
			t.Fatalf("unexpected event identity, label, or delivery order at %q", e.ID)
		}
		seen[e.ID], last = true, e.Received
		checkLabel(t, e, l)
		checkReplay(t, records, e, l.Kind)
		applyLabel(t, open, l)
	}
	if actual := slices.Sorted(maps.Keys(open)); !slices.Equal(actual, sorted(held.Open)) {
		t.Errorf("open obligations = %v, want %v", actual, held.Open)
	}
	for _, id := range held.Important {
		if !seen[id] {
			t.Errorf("important change %q does not name a source event", id)
		}
	}
}

func checkReplay(t *testing.T, records map[string]*event, e *event, kind string) {
	t.Helper()
	prior := records[e.Record]
	if prior == nil {
		if kind == "replay" {
			t.Fatalf("%q claims to replay a missing revision", e.ID)
		}
		records[e.Record] = e
		return
	}
	if kind != "replay" || e.Text != prior.Text || e.Actor != prior.Actor || !e.SourceAt.Equal(prior.SourceAt) {
		t.Fatalf("%q is not an exact replay of %q", e.ID, prior.ID)
	}
}

func checkLabel(t *testing.T, e *event, l *label) {
	t.Helper()
	if e.Source == "" || e.Record == "" || e.Language == "" || e.SourceAt.IsZero() || e.SourceAt.After(e.Received) {
		t.Fatalf("event %q lacks source identity or valid timestamps", e.ID)
	}
	if (e.Coverage == "blocked") != (l.Kind == "failure") || (e.Coverage == "partial") != (l.Kind == "partial") {
		t.Fatalf("event %q has an inconsistent coverage label", e.ID)
	}
	if l.Kind != "failure" && (l.Quote == "" || strings.Count(e.Text, l.Quote) != 1) {
		t.Fatalf("event %q has no exact and unambiguous evidence span", e.ID)
	}
	checkLabelPrecision(t, l)
}

func checkLabelPrecision(t *testing.T, l *label) {
	t.Helper()
	if l.Kind == "uncertain" && (l.Owner != "" || l.DueDate != "" || !l.DueAt.IsZero()) {
		t.Fatalf("event %q assigns uncertain work or timing", l.Event)
	}
	if l.DueDate != "" {
		if _, err := time.Parse(time.DateOnly, l.DueDate); err != nil || !l.DueAt.IsZero() {
			t.Fatalf("event %q has inconsistent deadline precision", l.Event)
		}
	}
}

func applyLabel(t *testing.T, open map[string]bool, l *label) {
	t.Helper()
	switch l.Kind {
	case "commitment":
		if l.Obligation == "" || open[l.Obligation] {
			t.Fatalf("%q does not name a new obligation", l.Event)
		}
		open[l.Obligation] = true
	case "cancel", "fulfilled", "delegate", "deadline", "duplicate", "wait", "response":
		if !open[l.Obligation] {
			t.Fatalf("%q does not identify an open obligation", l.Event)
		}
		if l.Kind == "cancel" || l.Kind == "fulfilled" {
			delete(open, l.Obligation)
		}
	case "decision", "failure", "partial", "abstain", "uncertain", "replay":
		return
	default:
		t.Fatalf("%q uses an unknown label kind %q", l.Event, l.Kind)
	}
}

func sorted(items []string) []string {
	cloned := slices.Clone(items)
	slices.Sort(cloned)
	return cloned
}
