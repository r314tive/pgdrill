package historyquery

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/r314tive/pgdrill/internal/history"
)

func TestServiceListAppliesDefaultAndExplicitBounds(t *testing.T) {
	reader := &fakeReader{summaries: make([]history.AttemptSummary, DefaultListLimit+2)}
	for index := range reader.summaries {
		reader.summaries[index].AttemptID = fmt.Sprintf("attempt-%d", index)
	}
	service := Service{Reader: reader}

	got, err := service.List(context.Background(), ListOptions{})
	if err != nil {
		t.Fatalf("List() error = %v", err)
	}
	if len(got) != DefaultListLimit {
		t.Fatalf("List() count = %d, want %d", len(got), DefaultListLimit)
	}
	got[0].AttemptID = "changed"
	if reader.summaries[0].AttemptID == "changed" {
		t.Fatal("List() returned the reader's mutable slice")
	}

	got, err = service.List(context.Background(), ListOptions{Limit: 1})
	if err != nil {
		t.Fatalf("List(limit) error = %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("List(limit) count = %d, want 1", len(got))
	}

	short := &fakeReader{summaries: []history.AttemptSummary{{AttemptID: "only"}}}
	got, err = (Service{Reader: short}).List(context.Background(), ListOptions{Limit: 2})
	if err != nil || len(got) != 1 || got[0].AttemptID != "only" {
		t.Fatalf("List(short) = %#v, %v", got, err)
	}
}

func TestServiceListRejectsInvalidBoundsBeforeReading(t *testing.T) {
	reader := &fakeReader{}
	service := Service{Reader: reader}
	for _, limit := range []int{-1, MaxListLimit + 1} {
		if _, err := service.List(context.Background(), ListOptions{Limit: limit}); err == nil {
			t.Fatalf("List(limit=%d) unexpectedly succeeded", limit)
		}
	}
	if reader.listCalls != 0 {
		t.Fatalf("List() reader calls = %d, want 0", reader.listCalls)
	}
}

func TestServiceListPropagatesReaderErrors(t *testing.T) {
	want := errors.New("read failed")
	_, err := (Service{Reader: &fakeReader{listErr: want}}).List(context.Background(), ListOptions{})
	if !errors.Is(err, want) {
		t.Fatalf("List() error = %v, want %v", err, want)
	}
}

func TestServiceShowRoutesRunAndAttemptQueries(t *testing.T) {
	reader := &fakeReader{}
	service := Service{Reader: reader}

	run, err := service.Show(context.Background(), ShowOptions{RunID: "run-1"})
	if err != nil {
		t.Fatalf("Show(run) error = %v", err)
	}
	if run.RunID != "run-1" || reader.showCalls != 1 || reader.showAttemptCalls != 0 {
		t.Fatalf("Show(run) result/calls = %#v, %d, %d", run, reader.showCalls, reader.showAttemptCalls)
	}

	attempt, err := service.Show(context.Background(), ShowOptions{RunID: "run-1", AttemptID: "attempt-2"})
	if err != nil {
		t.Fatalf("Show(attempt) error = %v", err)
	}
	if attempt.RunID != "run-1" || len(attempt.Attempts) != 1 || attempt.Attempts[0].AttemptID != "attempt-2" || reader.showAttemptCalls != 1 {
		t.Fatalf("Show(attempt) result/calls = %#v, %d", attempt, reader.showAttemptCalls)
	}
}

func TestServiceRequiresReader(t *testing.T) {
	if _, err := (Service{}).List(context.Background(), ListOptions{}); !errors.Is(err, ErrReaderRequired) {
		t.Fatalf("List() error = %v, want ErrReaderRequired", err)
	}
	if _, err := (Service{}).Show(context.Background(), ShowOptions{}); !errors.Is(err, ErrReaderRequired) {
		t.Fatalf("Show() error = %v, want ErrReaderRequired", err)
	}
}

type fakeReader struct {
	summaries        []history.AttemptSummary
	listErr          error
	listCalls        int
	showCalls        int
	showAttemptCalls int
}

func (r *fakeReader) List(context.Context) ([]history.AttemptSummary, error) {
	r.listCalls++
	return r.summaries, r.listErr
}

func (r *fakeReader) Show(_ context.Context, runID string) (history.RunRecord, error) {
	r.showCalls++
	return history.RunRecord{RunID: runID}, nil
}

func (r *fakeReader) ShowAttempt(_ context.Context, runID, attemptID string) (history.RunRecord, error) {
	r.showAttemptCalls++
	return history.RunRecord{
		RunID: runID,
		Attempts: []history.AttemptRecord{{
			AttemptID: attemptID,
		}},
	}, nil
}
