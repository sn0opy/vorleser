package jobs

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/charmbracelet/log"

	"vorleser/internal/jsonfile"
)

type Status string

const (
	Queued   Status = "queued"
	Fetching Status = "fetching"
	Speaking Status = "speaking"
	Done     Status = "done"
	Failed   Status = "failed"
)

func (s Status) Terminal() bool { return s == Done || s == Failed }

type TelegramRef struct {
	ChatID    int64 `json:"chat_id"`
	ReplyTo   int   `json:"reply_to"`
	StatusMsg int   `json:"status_msg"`
}

type Job struct {
	ID        string            `json:"id"`
	URL       string            `json:"url"`
	LangWish  string            `json:"lang_wish,omitempty"`
	VoiceWish map[string]string `json:"voice_wish,omitempty"`

	Status Status `json:"status"`
	Error  string `json:"error,omitempty"`
	Note   string `json:"note,omitempty"`

	Title  string `json:"title,omitempty"`
	Author string `json:"author,omitempty"`
	Site   string `json:"site,omitempty"`
	Lang   string `json:"lang,omitempty"`
	Voice  string `json:"voice,omitempty"`

	Chars        int     `json:"chars,omitempty"`
	Segments     int     `json:"segments,omitempty"`
	SegmentsDone int     `json:"segments_done,omitempty"`
	Duration     float64 `json:"duration,omitempty"`
	Size         int64   `json:"size,omitempty"`
	HasCover     bool    `json:"has_cover,omitempty"`

	Created  time.Time `json:"created"`
	Updated  time.Time `json:"updated"`
	Finished time.Time `json:"finished,omitzero"`

	Telegram *TelegramRef `json:"telegram,omitempty"`

	Replaces string `json:"replaces,omitempty"`
}

func (j Job) DisplayTitle() string {
	if j.Title != "" {
		return j.Title
	}
	return j.URL
}

func (j Job) Progress() int {
	if j.Segments == 0 {
		return 0
	}
	return 100 * j.SegmentsDone / j.Segments
}

var reUnsafe = regexp.MustCompile(`[^\pL\pN._ -]+`)

func (j Job) FileName() string {
	name := strings.TrimSpace(reUnsafe.ReplaceAllString(j.Title, ""))
	if r := []rune(name); len(r) > 80 {
		name = strings.TrimSpace(string(r[:80]))
	}
	if name == "" {
		name = j.ID
	}
	return name + ".mp3"
}

type Processor func(ctx context.Context, id string) error

type entry struct {
	job     Job
	changed chan struct{}
	cancel  context.CancelFunc
}

type Manager struct {
	dir string

	mu        sync.Mutex
	jobs      map[string]*entry
	queue     []string
	wake      chan struct{}
	listeners []func(Job)
	deleted   []func(old Job, by *Job)
}

func Open(dir string) (*Manager, error) {
	jobsDir := filepath.Join(dir, "jobs")
	if err := os.MkdirAll(jobsDir, 0o755); err != nil {
		return nil, err
	}
	m := &Manager{
		dir:  jobsDir,
		jobs: map[string]*entry{},
		wake: make(chan struct{}, 1),
	}

	dirs, err := os.ReadDir(jobsDir)
	if err != nil {
		return nil, err
	}
	var pending []Job
	for _, d := range dirs {
		if !d.IsDir() {
			continue
		}
		var j Job
		if err := jsonfile.Read(filepath.Join(jobsDir, d.Name(), "job.json"), &j); err != nil || j.ID != d.Name() {
			log.Warn("skipping invalid job", "dir", d.Name(), "err", err)
			continue
		}
		if !j.Status.Terminal() {
			j.Status, j.SegmentsDone, j.Duration, j.Size = Queued, 0, 0, 0
			pending = append(pending, j)
		}
		m.jobs[j.ID] = &entry{job: j, changed: make(chan struct{})}
	}
	for _, j := range m.List() {
		if j.Status == Done {
			m.replaced(j) // the restart came between finishing this job and deleting the old one
		}
	}
	slices.SortFunc(pending, func(a, b Job) int { return a.Created.Compare(b.Created) })
	for _, j := range pending {
		m.queue = append(m.queue, j.ID)
	}
	if len(pending) > 0 {
		log.Info("resuming unfinished jobs", "count", len(pending))
	}
	return m, nil
}

func (m *Manager) OnUpdate(fn func(Job)) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.listeners = append(m.listeners, fn)
}

func (m *Manager) OnDelete(fn func(old Job, by *Job)) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.deleted = append(m.deleted, fn)
}

func newID() string {
	var b [3]byte
	_, _ = rand.Read(b[:])
	return time.Now().UTC().Format("20060102-150405") + "-" + hex.EncodeToString(b[:])
}

var (
	ErrNotFound    = errors.New("job not found")
	ErrNotFinished = errors.New("only finished jobs can be regenerated")
	ErrNotFailed   = errors.New("only failed jobs can be retried")
)

type Wish struct {
	Lang   string
	Voices map[string]string
}

func (m *Manager) Submit(url string, wish Wish, tg *TelegramRef) (Job, error) {
	return m.submit(newJob(url, wish, tg))
}

func (m *Manager) Regenerate(id string, wish Wish) (Job, error) {
	old, ok := m.Get(id)
	if !ok {
		return Job{}, ErrNotFound
	}
	if old.Status != Done {
		return Job{}, ErrNotFinished
	}
	var tg *TelegramRef
	if old.Telegram != nil {
		// the status message is gone; the new audio becomes another reply
		tg = &TelegramRef{ChatID: old.Telegram.ChatID, ReplyTo: old.Telegram.ReplyTo}
	}
	for _, other := range m.List() {
		if other.Replaces == id && other.Status != Done {
			_ = m.Delete(other.ID)
		}
	}
	j := newJob(old.URL, wish, tg)
	j.Replaces, j.Title, j.Site = old.ID, old.Title, old.Site
	if old.HasCover {
		_ = os.MkdirAll(filepath.Join(m.dir, j.ID), 0o755)
		j.HasCover = os.Link(m.CoverPath(old.ID), m.CoverPath(j.ID)) == nil
	}
	return m.submit(j)
}

func (m *Manager) Retry(id string) (Job, error) {
	old, ok := m.Get(id)
	if !ok {
		return Job{}, ErrNotFound
	}
	if old.Status != Failed {
		return Job{}, ErrNotFailed
	}
	j := newJob(old.URL, Wish{Lang: old.LangWish, Voices: old.VoiceWish}, nil)
	j.Replaces = old.Replaces
	j, err := m.submit(j)
	if err != nil {
		return Job{}, err
	}
	if err := m.Delete(id); err != nil && !errors.Is(err, ErrNotFound) {
		log.Warn("deleting retried job failed", "id", id, "err", err)
	}
	return j, nil
}

func newJob(url string, wish Wish, tg *TelegramRef) Job {
	now := time.Now().UTC()
	var voices map[string]string
	for lang, v := range wish.Voices {
		if v != "" {
			if voices == nil {
				voices = map[string]string{}
			}
			voices[lang] = v
		}
	}
	return Job{
		ID:        newID(),
		URL:       url,
		LangWish:  wish.Lang,
		VoiceWish: voices,
		Status:    Queued,
		Created:   now,
		Updated:   now,
		Telegram:  tg,
	}
}

func (m *Manager) submit(j Job) (Job, error) {
	if err := os.MkdirAll(filepath.Join(m.dir, j.ID), 0o755); err != nil {
		return Job{}, err
	}
	if err := m.save(j); err != nil {
		return Job{}, err
	}

	m.mu.Lock()
	m.jobs[j.ID] = &entry{job: j, changed: make(chan struct{})}
	m.queue = append(m.queue, j.ID)
	listeners := m.listeners
	m.mu.Unlock()

	select {
	case m.wake <- struct{}{}:
	default:
	}
	for _, fn := range listeners {
		fn(j)
	}
	return j, nil
}

func (m *Manager) Get(id string) (Job, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	e, ok := m.jobs[id]
	if !ok {
		return Job{}, false
	}
	return e.job, true
}

func (m *Manager) List() []Job {
	m.mu.Lock()
	out := make([]Job, 0, len(m.jobs))
	for _, e := range m.jobs {
		out = append(out, e.job)
	}
	m.mu.Unlock()
	slices.SortFunc(out, func(a, b Job) int { return b.Created.Compare(a.Created) })
	return out
}

func (m *Manager) QueuePosition(id string) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return max(slices.Index(m.queue, id), 0)
}

func (m *Manager) Changed(id string) <-chan struct{} {
	m.mu.Lock()
	defer m.mu.Unlock()
	if e, ok := m.jobs[id]; ok {
		return e.changed
	}
	c := make(chan struct{})
	close(c)
	return c
}

func (m *Manager) Update(id string, fn func(*Job)) (Job, error) {
	m.mu.Lock()
	e, ok := m.jobs[id]
	if !ok {
		m.mu.Unlock()
		return Job{}, fmt.Errorf("job %s not found", id)
	}
	fn(&e.job)
	e.job.Updated = time.Now().UTC()
	if e.job.Status.Terminal() && e.job.Finished.IsZero() {
		e.job.Finished = e.job.Updated
	}
	j := e.job
	close(e.changed)
	e.changed = make(chan struct{})
	listeners := m.listeners
	m.mu.Unlock()

	err := m.save(j)
	for _, fn := range listeners {
		fn(j)
	}
	return j, err
}

func (m *Manager) Delete(id string) error {
	return m.delete(id, nil)
}

func (m *Manager) delete(id string, by *Job) error {
	m.mu.Lock()
	e, ok := m.jobs[id]
	if !ok {
		m.mu.Unlock()
		return ErrNotFound
	}
	if e.cancel != nil {
		e.cancel()
	}
	delete(m.jobs, id)
	if i := slices.Index(m.queue, id); i >= 0 {
		m.queue = slices.Delete(m.queue, i, i+1)
	}
	close(e.changed)
	deleted := m.deleted
	m.mu.Unlock()
	err := os.RemoveAll(filepath.Join(m.dir, id))
	for _, fn := range deleted {
		fn(e.job, by)
	}
	return err
}

func (m *Manager) AudioPath(id string) string {
	return filepath.Join(m.dir, id, "audio.mp3")
}

func (m *Manager) CoverPath(id string) string {
	return filepath.Join(m.dir, id, "cover.jpg")
}

func (m *Manager) save(j Job) error {
	err := jsonfile.Write(filepath.Join(m.dir, j.ID, "job.json"), j)
	if errors.Is(err, fs.ErrNotExist) {
		return nil // deleted meanwhile
	}
	return err
}

func (m *Manager) Run(ctx context.Context, process Processor) {
	for {
		id, jobCtx, ok := m.next(ctx)
		if !ok {
			return
		}
		err := process(jobCtx, id)

		m.mu.Lock()
		e, exists := m.jobs[id]
		if exists && e.cancel != nil {
			e.cancel()
			e.cancel = nil
		}
		if len(m.queue) > 0 && m.queue[0] == id {
			m.queue = m.queue[1:]
		}
		m.mu.Unlock()

		if !exists || ctx.Err() != nil {
			continue
		}
		if err != nil {
			log.Warn("job failed", "id", id, "err", err)
			_, _ = m.Update(id, func(j *Job) {
				j.Status = Failed
				j.Error = err.Error()
			})
			continue
		}
		if j, ok := m.Get(id); ok && j.Status == Done {
			m.replaced(j)
		}
	}
}

func (m *Manager) replaced(j Job) {
	if j.Replaces == "" {
		return
	}
	if err := m.delete(j.Replaces, &j); err != nil && !errors.Is(err, ErrNotFound) {
		log.Warn("deleting replaced job failed", "id", j.Replaces, "err", err)
	}
}

func (m *Manager) next(ctx context.Context) (string, context.Context, bool) {
	for {
		m.mu.Lock()
		for len(m.queue) > 0 {
			id := m.queue[0]
			if e, ok := m.jobs[id]; ok {
				jobCtx, cancel := context.WithCancel(ctx)
				e.cancel = cancel
				m.mu.Unlock()
				return id, jobCtx, true
			}
			m.queue = m.queue[1:]
		}
		m.mu.Unlock()

		select {
		case <-ctx.Done():
			return "", nil, false
		case <-m.wake:
		}
	}
}

func (m *Manager) Cleanup(maxAge time.Duration) {
	cutoff := time.Now().Add(-maxAge)
	for _, j := range m.List() {
		if j.Status.Terminal() && j.Finished.Before(cutoff) {
			if err := m.Delete(j.ID); err != nil {
				log.Warn("cleanup failed", "id", j.ID, "err", err)
			} else {
				log.Info("deleted old job", "id", j.ID, "title", j.Title)
			}
		}
	}
}
