package evaluation_test

import (
	"encoding/json/v2"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
)

var recordedRunPath = flag.String("context-run", "", "score a JSON recording of an independent context run")

// recordedRun describes a system's observations, using only IDs available
// in the input corpus. Label-only obligation IDs are never required.
type recordedRun struct {
	Corpus         string           `json:"corpus"`
	Partition      string           `json:"partition"`
	Recorder       string           `json:"recorder"`
	Acquisition    *recordedUsage   `json:"acquisition,omitempty"`
	Interpretation *recordedUsage   `json:"interpretation,omitempty"`
	Scenarios      []recordedStream `json:"scenarios"`
}

type recordedUsage struct {
	Calls        *int64 `json:"calls,omitempty"`
	InputTokens  *int64 `json:"input_tokens,omitempty"`
	OutputTokens *int64 `json:"output_tokens,omitempty"`
	CostMicros   *int64 `json:"cost_micros,omitempty"`
	Estimated    bool   `json:"estimated,omitzero"`
}

type recordedStream struct {
	ID          string               `json:"id"`
	Open        []string             `json:"open_references"`
	Important   []recordedChange     `json:"important_changes"`
	Suggestions []recordedSuggestion `json:"suggestions"`
	Alerts      []string             `json:"alerts"`
	ReviewSteps int                  `json:"review_steps"`
}

type recordedChange struct {
	Event     string    `json:"event"`
	VisibleAt time.Time `json:"visible_at,omitzero"`
}

type recordedSuggestion struct {
	Event     string `json:"event"`
	Reference string `json:"reference"`
}

type retrieval struct {
	TruePositive int      `json:"true_positive"`
	Predicted    int      `json:"predicted"`
	Expected     int      `json:"expected"`
	Precision    *float64 `json:"precision,omitempty"`
	Recall       *float64 `json:"recall,omitempty"`
}

func (r *retrieval) ratios() {
	if r.Predicted > 0 {
		r.Precision = new(float64(r.TruePositive) / float64(r.Predicted))
	}
	if r.Expected > 0 {
		r.Recall = new(float64(r.TruePositive) / float64(r.Expected))
	}
}

type runScore struct {
	Tasks                retrieval      `json:"open_tasks"`
	Important            retrieval      `json:"important_changes"`
	DuplicateTaskRows    int            `json:"duplicate_task_rows"`
	DuplicateSuggestions int            `json:"duplicate_suggestions"`
	ObsoleteSuggestions  int            `json:"obsolete_suggestions"`
	NoActionAlerts       int            `json:"alerts_on_abstentions_or_replays"`
	Alerts               int            `json:"alerts"`
	ReviewSteps          int            `json:"review_steps"`
	VisibleDelayMillis   []int64        `json:"matched_change_visibility_delays_ms"`
	Acquisition          *recordedUsage `json:"acquisition,omitempty"`
	Interpretation       *recordedUsage `json:"interpretation,omitempty"`
}

// TestScoreRecordedContext is an opt-in diagnostic. The recorder receives
// only the input corpus. The scorer loads the reference labels afterwards.
func TestScoreRecordedContext(t *testing.T) {
	t.Parallel()
	if *recordedRunPath == "" {
		t.Skip("pass -context-run with independently recorded outputs")
	}
	run := loadRecordedRun(t, *recordedRunPath)
	result, err := scoreRecordedRun(readCorpus[scenario](t, inputData), readCorpus[truth](t, labelData), run)
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("%s / %s / %s: %s", run.Corpus, run.Partition, run.Recorder, encoded)
}

func loadRecordedRun(t *testing.T, path string) recordedRun {
	t.Helper()
	f, err := os.Open(path) // #nosec G304 -- the caller explicitly selects the recording with -context-run
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if closeErr := f.Close(); closeErr != nil {
			t.Error(closeErr)
		}
	})
	const limit = 1 << 20
	raw, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil || len(raw) > limit {
		t.Fatal("cannot read the recorded run within its size limit", err)
	}
	var run recordedRun
	if err := json.Unmarshal(raw, &run, json.RejectUnknownMembers(true)); err != nil {
		t.Fatal(err)
	}
	return run
}

func scoreRecordedRun(inputs corpus[scenario], labels corpus[truth], run recordedRun) (runScore, error) {
	if err := checkRecording(inputs, labels, run); err != nil {
		return runScore{}, err
	}
	byID := make(map[string]recordedStream, len(run.Scenarios))
	for _, row := range run.Scenarios {
		if _, exists := byID[row.ID]; exists || row.ReviewSteps < 0 {
			return runScore{}, fmt.Errorf("invalid or repeated recording for %q", row.ID)
		}
		byID[row.ID] = row
	}
	out := runScore{Acquisition: run.Acquisition, Interpretation: run.Interpretation}
	for i := range inputs.Scenarios {
		input := &inputs.Scenarios[i]
		if input.Partition != run.Partition {
			continue
		}
		row, ok := byID[input.ID]
		if !ok {
			return runScore{}, fmt.Errorf("missing recording for %q", input.ID)
		}
		delete(byID, input.ID)
		if err := out.scoreStream(input, &labels.Scenarios[i], &row); err != nil {
			return runScore{}, fmt.Errorf("scenario %q: %w", input.ID, err)
		}
	}
	if len(byID) != 0 {
		return runScore{}, errors.New("the recording includes streams outside its partition")
	}
	out.Tasks.ratios()
	out.Important.ratios()
	slices.Sort(out.VisibleDelayMillis)
	return out, nil
}

func checkRecording(inputs corpus[scenario], labels corpus[truth], run recordedRun) error {
	if run.Corpus != inputs.Version || inputs.Version != labels.Version || strings.TrimSpace(run.Recorder) == "" ||
		(run.Partition != "development" && run.Partition != "held-out") {
		return errors.New("the recording must identify the frozen corpus, partition and recorder")
	}
	if len(inputs.Scenarios) != len(labels.Scenarios) {
		return errors.New("frozen labels do not cover the same streams as the inputs")
	}
	if !validUsage(run.Acquisition) || !validUsage(run.Interpretation) {
		return errors.New("recorded usage cannot be negative")
	}
	return nil
}

func validUsage(usage *recordedUsage) bool {
	if usage == nil {
		return true
	}
	for _, value := range []*int64{usage.Calls, usage.InputTokens, usage.OutputTokens, usage.CostMicros} {
		if value != nil && *value < 0 {
			return false
		}
	}
	return true
}

type references struct {
	byID     map[string]string
	position map[string]int
	closed   map[string]int
}

func streamReferences(input *scenario, labels *truth) references {
	r := references{byID: map[string]string{}, position: map[string]int{}, closed: map[string]int{}}
	for _, id := range input.Initial {
		ref := "initial/" + id
		r.byID[ref], r.position[ref] = id, -1
	}
	for index, l := range labels.Labels {
		r.byID[l.Event], r.position[l.Event] = l.Obligation, index
		if l.Kind == "fulfilled" || l.Kind == "cancel" {
			r.closed[l.Obligation] = index
		}
	}
	return r
}

func (s *runScore) scoreStream(input *scenario, truth *truth, row *recordedStream) error {
	if input.ID != truth.ID || len(input.Events) != len(truth.Labels) {
		return errors.New("frozen labels do not match the stream")
	}
	for i := range input.Events {
		if input.Events[i].ID != truth.Labels[i].Event {
			return errors.New("frozen labels are out of sequence")
		}
	}
	refs := streamReferences(input, truth)
	if err := s.scoreOpen(truth.Open, row.Open, refs); err != nil {
		return err
	}
	if err := s.scoreImportant(input, truth.Important, row.Important, refs); err != nil {
		return err
	}
	if err := s.scoreSuggestions(row.Suggestions, refs); err != nil {
		return err
	}
	for _, id := range row.Alerts {
		i, ok := refs.position[id]
		if !ok || i < 0 {
			return fmt.Errorf("alert names an unknown event %q", id)
		}
		kind := truth.Labels[i].Kind
		if kind == "abstain" || kind == "replay" {
			s.NoActionAlerts++
		}
		s.Alerts++
	}
	s.ReviewSteps += row.ReviewSteps
	return nil
}

func (s *runScore) scoreOpen(expected, predicted []string, refs references) error {
	s.Tasks.Expected += len(expected)
	s.Tasks.Predicted += len(predicted)
	seen := map[string]bool{}
	for _, ref := range predicted {
		id, ok := refs.byID[ref]
		if !ok {
			return fmt.Errorf("open task names an unknown reference %q", ref)
		}
		if id == "" {
			continue
		}
		if seen[id] {
			s.DuplicateTaskRows++
		} else if slices.Contains(expected, id) {
			s.Tasks.TruePositive++
		}
		seen[id] = true
	}
	return nil
}

func (s *runScore) scoreImportant(input *scenario, expected []string, predicted []recordedChange, refs references) error {
	s.Important.Expected += len(expected)
	s.Important.Predicted += len(predicted)
	seen := map[string]bool{}
	for _, change := range predicted {
		i, ok := refs.position[change.Event]
		if !ok || i < 0 {
			return fmt.Errorf("important change names an unknown event %q", change.Event)
		}
		if !change.VisibleAt.IsZero() && change.VisibleAt.Before(input.Events[i].Received) {
			return fmt.Errorf("visibility precedes receipt of event %q", change.Event)
		}
		if !seen[change.Event] && slices.Contains(expected, change.Event) {
			s.Important.TruePositive++
			if !change.VisibleAt.IsZero() {
				s.VisibleDelayMillis = append(s.VisibleDelayMillis, change.VisibleAt.Sub(input.Events[i].Received).Milliseconds())
			}
		}
		seen[change.Event] = true
	}
	return nil
}

func (s *runScore) scoreSuggestions(rows []recordedSuggestion, refs references) error {
	seen := map[string]bool{}
	for _, suggestion := range rows {
		at, known := refs.position[suggestion.Event]
		source, exists := refs.position[suggestion.Reference]
		if !known || at < 0 || !exists || source > at {
			return fmt.Errorf("suggestion at %q cites an unknown or later reference %q", suggestion.Event, suggestion.Reference)
		}
		id := refs.byID[suggestion.Reference]
		if id == "" {
			continue
		}
		if seen[id] {
			s.DuplicateSuggestions++
		}
		if closed, found := refs.closed[id]; found && closed <= at {
			s.ObsoleteSuggestions++
		}
		seen[id] = true
	}
	return nil
}

func TestRecordedScoreKeepsHeldOutDenominators(t *testing.T) {
	t.Parallel()
	inputs, labels := readCorpus[scenario](t, inputData), readCorpus[truth](t, labelData)
	visibility := inputs.Scenarios[8].Events[3].Received.Add(3 * time.Second)
	run := recordedRun{
		Corpus: inputs.Version, Partition: "held-out", Recorder: "scoring fixture",
		Acquisition: &recordedUsage{Calls: new(int64(0))},
		Scenarios: []recordedStream{
			{
				ID:   "russian-new-later-work",
				Open: []string{"russian-new-later-work-4", "russian-new-later-work-1"},
				Suggestions: []recordedSuggestion{
					{Event: "russian-new-later-work-1", Reference: "russian-new-later-work-1"},
					{Event: "russian-new-later-work-3", Reference: "russian-new-later-work-1"},
				},
				Alerts: []string{"russian-new-later-work-3"},
			},
			{ID: "czech-distractors"},
			{
				ID: "mixed-decision-and-injection", Important: []recordedChange{{Event: "mixed-decision-and-injection-2"}},
				Alerts: []string{"mixed-decision-and-injection-2"}, ReviewSteps: 2,
			},
			{
				ID: "fulfillment-and-a-coverage-hole", Open: []string{"initial/supplier-choice"},
				Important: []recordedChange{{Event: "fulfillment-and-a-coverage-hole-4", VisibleAt: visibility}},
			},
			{
				ID:   "similar-titles-separate-contexts",
				Open: []string{"similar-titles-separate-contexts-1", "similar-titles-separate-contexts-2", "similar-titles-separate-contexts-3"},
			},
		},
	}
	got, err := scoreRecordedRun(inputs, labels, run)
	if err != nil {
		t.Fatal(err)
	}
	assertRetrieval(t, got.Tasks, 4, 6, 5)
	assertRetrieval(t, got.Important, 1, 2, 5)
	if got.DuplicateTaskRows != 1 || got.DuplicateSuggestions != 1 || got.ObsoleteSuggestions != 1 ||
		got.Alerts != 2 || got.NoActionAlerts != 2 || got.ReviewSteps != 2 ||
		!slices.Equal(got.VisibleDelayMillis, []int64{3000}) {
		t.Fatalf("wrong diagnostic counts: %+v", got)
	}
	if got.Acquisition == nil || got.Acquisition.Calls == nil || *got.Acquisition.Calls != 0 || got.Interpretation != nil {
		t.Fatal("known zero and unknown usage collapsed")
	}
	run.Scenarios = run.Scenarios[:len(run.Scenarios)-1]
	if _, err := scoreRecordedRun(inputs, labels, run); err == nil {
		t.Fatal("a recording with a missing stream changed the denominator")
	}
}

func assertRetrieval(t *testing.T, got retrieval, hits, predicted, expected int) {
	t.Helper()
	if got.TruePositive != hits || got.Predicted != predicted || got.Expected != expected ||
		got.Precision == nil || *got.Precision != float64(hits)/float64(predicted) ||
		got.Recall == nil || *got.Recall != float64(hits)/float64(expected) {
		t.Fatalf("retrieval = %+v, want %d/%d predicted and %d/%d expected", got, hits, predicted, hits, expected)
	}
}
