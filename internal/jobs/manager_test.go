package jobs

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"
)

// waiting for Run keeps its last job.json write from racing with the TempDir cleanup
func runInBackground(t *testing.T, m *Manager, process Processor) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		m.Run(ctx, process)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
}

func TestRestartRequeuesUnfinishedJobs(t *testing.T) {
	dir := t.TempDir()
	m, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	done, _ := m.Submit("https://example.org/done", Wish{}, nil)
	running, _ := m.Submit("https://example.org/running", Wish{Lang: "en"}, &TelegramRef{ChatID: 1, ReplyTo: 2, StatusMsg: 3})
	if _, err := m.Update(done.ID, func(j *Job) { j.Status = Done; j.Title = "Fertig" }); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Update(running.ID, func(j *Job) { j.Status = Speaking; j.SegmentsDone = 4 }); err != nil {
		t.Fatal(err)
	}

	m2, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if j, _ := m2.Get(done.ID); j.Status != Done || j.Title != "Fertig" {
		t.Errorf("done job not restored: %+v", j)
	}
	j, _ := m2.Get(running.ID)
	if j.Status != Queued || j.SegmentsDone != 0 || j.Telegram == nil || j.Telegram.StatusMsg != 3 {
		t.Errorf("running job not requeued correctly: %+v", j)
	}

	processed := make(chan string, 10)
	runInBackground(t, m2, func(_ context.Context, id string) error {
		processed <- id
		return nil
	})
	select {
	case id := <-processed:
		if id != running.ID {
			t.Errorf("processed %s, want %s", id, running.ID)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("requeued job was not processed")
	}
	select {
	case id := <-processed:
		t.Errorf("finished job %s was processed again", id)
	case <-time.After(100 * time.Millisecond):
	}
}

func TestRunMarksFailures(t *testing.T) {
	m, _ := Open(t.TempDir())
	j, _ := m.Submit("https://example.org/x", Wish{}, nil)

	changed := m.Changed(j.ID)
	runInBackground(t, m, func(context.Context, string) error { return errors.New("boom") })

	deadline := time.After(5 * time.Second)
	for {
		select {
		case <-changed:
		case <-deadline:
			t.Fatal("job was not marked failed")
		}
		got, _ := m.Get(j.ID)
		if got.Status == Failed {
			if got.Error != "boom" || got.Finished.IsZero() {
				t.Errorf("unexpected job state: %+v", got)
			}
			return
		}
		changed = m.Changed(j.ID)
	}
}

func TestRegenerateReplacesOnlyOnSuccess(t *testing.T) {
	dir := t.TempDir()
	m, _ := Open(dir)
	old, _ := m.Submit("https://example.org/a", Wish{}, &TelegramRef{ChatID: 1, ReplyTo: 2, StatusMsg: 3})

	if _, err := m.Regenerate(old.ID, Wish{}); !errors.Is(err, ErrNotFinished) {
		t.Fatalf("regenerating unfinished job: err = %v", err)
	}
	if _, err := m.Regenerate("nope", Wish{}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("regenerating unknown job: err = %v", err)
	}
	if _, err := m.Update(old.ID, func(j *Job) { j.Status = Done }); err != nil {
		t.Fatal(err)
	}

	failing, err := m.Regenerate(old.ID, Wish{Lang: "en"})
	if err != nil {
		t.Fatal(err)
	}
	if failing.URL != old.URL || failing.Replaces != old.ID || failing.LangWish != "en" ||
		failing.Telegram == nil || failing.Telegram.ReplyTo != 2 || failing.Telegram.StatusMsg != 0 {
		t.Fatalf("new job = %+v", failing)
	}
	working, _ := m.Regenerate(old.ID, Wish{Voices: map[string]string{"en": "Emma"}})

	finished := make(chan string, 2)
	runInBackground(t, m, func(_ context.Context, id string) error {
		defer func() { finished <- id }()
		if id == failing.ID {
			return errors.New("boom")
		}
		_, err := m.Update(id, func(j *Job) { j.Status = Done })
		return err
	})
	for range 2 {
		select {
		case <-finished:
		case <-time.After(5 * time.Second):
			t.Fatal("jobs were not processed")
		}
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, ok := m.Get(old.ID); !ok {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("replaced job still exists after the new one finished")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if j, ok := m.Get(working.ID); !ok || j.Status != Done {
		t.Errorf("new job = %+v, %v", j, ok)
	}
}

func TestOpenRemovesJobReplacedBeforeRestart(t *testing.T) {
	dir := t.TempDir()
	m, _ := Open(dir)
	old, _ := m.Submit("https://example.org/a", Wish{}, nil)
	_, _ = m.Update(old.ID, func(j *Job) { j.Status = Done })
	j, _ := m.Regenerate(old.ID, Wish{})
	_, _ = m.Update(j.ID, func(j *Job) { j.Status = Done })

	m2, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := m2.Get(old.ID); ok {
		t.Error("replaced job survived the restart")
	}
	if _, ok := m2.Get(j.ID); !ok {
		t.Error("new job missing after restart")
	}
}

func TestRetryKeepsReplacesAndOnlyTakesFailedJobs(t *testing.T) {
	m, _ := Open(t.TempDir())
	old, _ := m.Submit("https://example.org/a", Wish{}, nil)
	_, _ = m.Update(old.ID, func(j *Job) { j.Status = Done })
	if _, err := m.Retry(old.ID); !errors.Is(err, ErrNotFailed) {
		t.Fatalf("retrying a finished job: err = %v", err)
	}

	regen, _ := m.Regenerate(old.ID, Wish{Lang: "en"})
	_, _ = m.Update(regen.ID, func(j *Job) { j.Status = Failed })
	retried, err := m.Retry(regen.ID)
	if err != nil {
		t.Fatal(err)
	}
	if retried.Replaces != old.ID || retried.LangWish != "en" || retried.Status != Queued {
		t.Errorf("retried job = %+v", retried)
	}
	if _, ok := m.Get(regen.ID); ok {
		t.Error("failed job kept after retry")
	}
}

func TestSecondRegenerationReplacesTheFirst(t *testing.T) {
	m, _ := Open(t.TempDir())
	old, _ := m.Submit("https://example.org/a", Wish{}, nil)
	_, _ = m.Update(old.ID, func(j *Job) { j.Status = Done })
	first, _ := m.Regenerate(old.ID, Wish{Lang: "en"})
	second, _ := m.Regenerate(old.ID, Wish{Lang: "de"})

	finished := make(chan string, 10) // old is still queued too, so three jobs run
	runInBackground(t, m, func(_ context.Context, id string) error {
		defer func() { finished <- id }()
		_, err := m.Update(id, func(j *Job) { j.Status = Done })
		return err
	})
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, ok := m.Get(first.ID); !ok {
			if _, ok := m.Get(old.ID); !ok {
				break
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("jobs left: %+v", m.List())
		}
		time.Sleep(10 * time.Millisecond)
	}
	if all := m.List(); len(all) != 1 || all[0].ID != second.ID {
		t.Errorf("want only the last version, got %+v", all)
	}
}

func TestRegenerationStartsWithOldTitleAndCover(t *testing.T) {
	m, _ := Open(t.TempDir())
	old, _ := m.Submit("https://example.org/a", Wish{}, nil)
	if err := os.WriteFile(m.CoverPath(old.ID), []byte("jpeg"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, _ = m.Update(old.ID, func(j *Job) { j.Status, j.Title, j.Site, j.HasCover = Done, "Titel", "Site", true })

	j, err := m.Regenerate(old.ID, Wish{})
	if err != nil {
		t.Fatal(err)
	}
	if j.Title != "Titel" || j.Site != "Site" || !j.HasCover {
		t.Errorf("new job = %+v", j)
	}
	if raw, err := os.ReadFile(m.CoverPath(j.ID)); err != nil || string(raw) != "jpeg" {
		t.Errorf("cover = %q, %v", raw, err)
	}
}
