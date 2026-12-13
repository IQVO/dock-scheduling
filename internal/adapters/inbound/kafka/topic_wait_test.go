package kafka

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"
)

// The topic wait (ADR 0018) is a busy loop only in shape: it must exit the
// moment every topic exists, keep retrying while it does not (no upper
// bound), log the wait at most every ~10 s, and turn a cancelled context
// into a clean stop. lazyReader must defer the reader — and so the
// group join, which happens inside kafkago.NewReader — until after the wait.

// probeStub scripts what the broker answers and counts the polls.
type probeStub struct {
	calls  int
	answer func(call int) (map[string]bool, error)
}

func (p *probeStub) probe(_ context.Context, _ []string, _ []string) (map[string]bool, error) {
	p.calls++
	return p.answer(p.calls)
}

// sleepStub records the backoff delays without sleeping.
type sleepStub struct{ delays []time.Duration }

func (s *sleepStub) sleep(_ context.Context, d time.Duration) error {
	s.delays = append(s.delays, d)
	return nil
}

func waitWithProbe(probe func(int) (map[string]bool, error)) (topicWait, *probeStub, *sleepStub) {
	stub := &probeStub{answer: probe}
	s := &sleepStub{}
	return topicWait{
		brokers: []string{"b:9092"}, topics: []string{"t"},
		logger: quiet(), probe: stub.probe, sleep: s.sleep, logEvery: time.Hour,
	}, stub, s
}

func TestTopicWaitReturnsOnceEveryTopicExists(t *testing.T) {
	w, probe, sleeps := waitWithProbe(func(int) (map[string]bool, error) {
		return map[string]bool{"t": true}, nil
	})
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := w.await(ctx); err != nil {
		t.Fatalf("await = %v, want nil", err)
	}
	if probe.calls != 1 || len(sleeps.delays) != 0 {
		t.Fatalf("calls=%d sleeps=%v, want 1 poll and no sleep", probe.calls, sleeps.delays)
	}
}

func TestTopicWaitRetriesUntilTheTopicAppears(t *testing.T) {
	w, probe, sleeps := waitWithProbe(func(call int) (map[string]bool, error) {
		if call < 4 {
			return nil, nil // missing on the first three polls
		}
		return map[string]bool{"t": true}, nil
	})
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := w.await(ctx); err != nil {
		t.Fatalf("await = %v, want nil", err)
	}
	if probe.calls != 4 {
		t.Fatalf("polls = %d, want 4", probe.calls)
	}
	want := []time.Duration{topicWaitInitial, 2 * topicWaitInitial, 4 * topicWaitInitial}
	if len(sleeps.delays) != len(want) {
		t.Fatalf("delays = %v, want %v", sleeps.delays, want)
	}
	for i := range want {
		if sleeps.delays[i] != want[i] {
			t.Fatalf("delay %d = %v, want %v (doubling backoff)", i, sleeps.delays[i], want[i])
		}
	}
}

func TestTopicWaitBackoffIsCapped(t *testing.T) {
	w, _, sleeps := waitWithProbe(func(int) (map[string]bool, error) { return nil, nil })
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	_ = w.await(ctx) // never succeeds; the timeout ends it
	if len(sleeps.delays) == 0 {
		t.Fatal("no sleeps recorded")
	}
	for _, d := range sleeps.delays {
		if d > topicWaitMax {
			t.Fatalf("delay %v exceeds the cap %v", d, topicWaitMax)
		}
	}
}

func TestTopicWaitSurvivesProbeErrorsAndExitsCleanOnCancel(t *testing.T) {
	w, probe, _ := waitWithProbe(func(int) (map[string]bool, error) {
		return nil, errors.New("broker unreachable") // e.g. broker down at boot
	})
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	err := w.await(ctx)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("await = %v, want the context error (clean exit, never a hard failure)", err)
	}
	if probe.calls < 2 {
		t.Fatalf("polls = %d, want retries despite probe errors", probe.calls)
	}
}

func TestTopicWaitCancelledContextIsACleanStop(t *testing.T) {
	// The sleep is real: the cancellation must cut it short.
	w := topicWait{
		brokers: []string{"b:9092"}, topics: []string{"t"}, logger: quiet(),
		probe:    func(context.Context, []string, []string) (map[string]bool, error) { return nil, nil },
		logEvery: time.Hour,
	}
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(20 * time.Millisecond)
		cancel()
	}()
	start := time.Now()
	if err := w.await(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("await = %v, want context.Canceled", err)
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("await took %v; cancellation must cut the sleep short", elapsed)
	}
}

func TestTopicWaitLogsTheMissingTopicsAtMostEveryLogEvery(t *testing.T) {
	logs := &bytes.Buffer{}
	w := topicWait{
		brokers: []string{"b:9092"}, topics: []string{"t"}, logger: slog.New(slog.NewTextHandler(logs, nil)),
		probe:    func(context.Context, []string, []string) (map[string]bool, error) { return nil, nil },
		sleep:    func(context.Context, time.Duration) error { return nil },
		logEvery: time.Hour, // one log for the first miss, none after
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	_ = w.await(ctx)
	n := strings.Count(logs.String(), "consumed topics do not exist yet")
	if n != 1 {
		t.Fatalf("logged %d times, want exactly 1 (first miss; then at most once per logEvery)", n)
	}
	if !strings.Contains(logs.String(), "missing_topics=[t]") {
		t.Fatalf("log line does not name the missing topic: %s", logs.String())
	}
}

func TestTopicWaitZeroValueIsANoop(t *testing.T) {
	// Struct-literal consumers (every unit test) must not wait.
	w := topicWait{}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	start := time.Now()
	if err := w.await(ctx); err != nil {
		t.Fatalf("await = %v, want nil", err)
	}
	if time.Since(start) > 10*time.Millisecond {
		t.Fatal("zero-value wait slept; it must be a no-op")
	}
}

// lazyOver builds a lazyReader whose wait over topic "t" uses probe.
func lazyOver(probe func(context.Context, []string, []string) (map[string]bool, error), build func() Reader) *lazyReader {
	return &lazyReader{
		wait: topicWait{
			brokers: []string{"b:9092"}, topics: []string{"t"}, logger: quiet(), probe: probe,
			sleep: func(context.Context, time.Duration) error { return nil }, logEvery: time.Hour,
		},
		build: build,
	}
}

func present(context.Context, []string, []string) (map[string]bool, error) {
	return map[string]bool{"t": true}, nil
}

func TestLazyReaderBuildsNothingUntilTheFirstFetchAndOnlyAfterTheWait(t *testing.T) {
	polls, builds := 0, 0
	l := lazyOver(func(context.Context, []string, []string) (map[string]bool, error) {
		polls++
		if polls < 3 {
			return nil, nil // the topic is missing on the first two polls
		}
		return map[string]bool{"t": true}, nil
	}, func() Reader {
		if polls < 3 {
			t.Error("the reader was built before the topic existed: the group would join against nothing")
		}
		builds++
		return newFakeReader([]byte("v1"))
	})
	if builds != 0 || polls != 0 {
		t.Fatalf("constructing the lazy reader polled %d / built %d; it must do neither", polls, builds)
	}
	m, err := l.FetchMessage(context.Background())
	if err != nil || string(m.Value) != "v1" {
		t.Fatalf("FetchMessage = %q, %v", m.Value, err)
	}
	if err := l.CommitMessages(context.Background(), m); err != nil {
		t.Fatalf("CommitMessages = %v", err)
	}
	if builds != 1 || polls != 3 {
		t.Fatalf("builds=%d polls=%d, want one reader after three polls", builds, polls)
	}
	if _, err := l.FetchMessage(context.Background()); !errors.Is(err, errDrained) {
		t.Fatalf("second fetch = %v, want the built reader's own answer (no second build)", err)
	}
	if builds != 1 {
		t.Fatalf("builds = %d after the second fetch, want 1", builds)
	}
	if err := l.Close(); err != nil {
		t.Fatalf("Close = %v", err)
	}
}

func TestLazyReaderCancelledDuringTheWaitIsACleanStopAndBuildsNothing(t *testing.T) {
	built := false
	l := lazyOver(func(context.Context, []string, []string) (map[string]bool, error) { return nil, nil },
		func() Reader { built = true; return newFakeReader() })
	l.wait.sleep = nil // the real, cancellable sleep
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(20 * time.Millisecond)
		cancel()
	}()
	if _, err := l.FetchMessage(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("FetchMessage = %v, want context.Canceled", err)
	}
	if built {
		t.Fatal("a reader was built although the topic never appeared")
	}
	if err := l.Close(); err != nil {
		t.Fatalf("Close before any reader = %v, want nil", err)
	}
}

func TestLazyReaderClosedBeforeTheFetchNeverBuilds(t *testing.T) {
	l := lazyOver(present, func() Reader { t.Error("built after Close"); return newFakeReader() })
	if err := l.Close(); err != nil {
		t.Fatalf("Close = %v", err)
	}
	if _, err := l.FetchMessage(context.Background()); !errors.Is(err, io.ErrClosedPipe) {
		t.Fatalf("FetchMessage after Close = %v, want io.ErrClosedPipe", err)
	}
	if err := l.CommitMessages(context.Background()); !errors.Is(err, errReaderNotOpened) {
		t.Fatalf("CommitMessages before any fetch = %v, want errReaderNotOpened", err)
	}
}

func TestLazyReaderCloseReleasesTheBuiltReader(t *testing.T) {
	fake := newFakeReader([]byte("v"))
	l := lazyOver(present, func() Reader { return fake })
	if _, err := l.FetchMessage(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := l.Close(); err != nil || !fake.closed {
		t.Fatalf("Close = %v, closed=%v; want the built reader closed", err, fake.closed)
	}
}

// NewTransport hands every consumer a lazyReader over ITS OWN topic, and
// building one dials nothing.
func TestNewTransportReadersAreLazyAndPerTopic(t *testing.T) {
	tr := NewTransport([]string{"127.0.0.1:1"}, quiet())
	a, b := tr.Readers("topic-a", "g"), tr.Readers("topic-b", "g")
	la, okA := a.(*lazyReader)
	lb, okB := b.(*lazyReader)
	if !okA || !okB {
		t.Fatalf("readers are %T and %T, want *lazyReader (no group join at construction)", a, b)
	}
	if len(la.wait.topics) != 1 || la.wait.topics[0] != "topic-a" || lb.wait.topics[0] != "topic-b" {
		t.Fatalf("wait topics = %v / %v, want one wait per reader topic", la.wait.topics, lb.wait.topics)
	}
	if la.built != nil || lb.built != nil {
		t.Fatal("a kafka-go reader was built at construction")
	}
	if err := a.Close(); err != nil {
		t.Fatalf("Close before any fetch = %v", err)
	}
}

func TestMissingTopicsNamesOnlyTheAbsentOnes(t *testing.T) {
	got := missingTopics([]string{"a", "b"}, map[string]bool{"b": true})
	if len(got) != 1 || got[0] != "a" {
		t.Fatalf("missingTopics = %v, want [a]", got)
	}
}

// quiet is a logger that discards everything.
func quiet() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }
