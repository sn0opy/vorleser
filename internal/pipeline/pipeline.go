package pipeline

import (
	"cmp"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"strconv"
	"time"
	"unicode/utf8"

	"github.com/charmbracelet/log"

	"vorleser/internal/article"
	"vorleser/internal/audio"
	"vorleser/internal/config"
	"vorleser/internal/jobs"
	"vorleser/internal/speech"
	"vorleser/internal/tts"
)

// the server accepts 4096; shorter requests start the live stream sooner
const maxSegmentChars = 1200

type Pipeline struct {
	cfg     *config.Config
	jobs    *jobs.Manager
	fetcher *article.Fetcher
	voices  *tts.Catalog
}

func New(cfg *config.Config, m *jobs.Manager, voices *tts.Catalog) *Pipeline {
	return &Pipeline{
		cfg:     cfg,
		jobs:    m,
		fetcher: article.NewFetcher(cfg.UserAgent),
		voices:  voices,
	}
}

func (p *Pipeline) Process(ctx context.Context, id string) error {
	job, ok := p.jobs.Get(id)
	if !ok {
		return nil
	}
	logger := log.With("id", id, "url", job.URL)
	start := time.Now()

	p.update(id, func(j *jobs.Job) {
		j.Status, j.Error, j.Note = jobs.Fetching, "", ""
	})
	art, err := p.fetcher.Fetch(ctx, job.URL)
	if err != nil {
		return err
	}

	lang, note := p.pickLanguage(job.LangWish, art.Language)
	if limitChars(art, p.cfg.MaxChars) {
		note = joinNote(note, fmt.Sprintf("article cut off after %d characters", p.cfg.MaxChars))
	}
	voiceName, voiceNote := p.voices.Resolve(ctx, lang, job.VoiceWish[lang])
	note = joinNote(note, voiceNote)
	segs := speech.Script(art, lang, maxSegmentChars)
	chars := art.Chars()
	logger.Info("article extracted", "title", art.Title, "lang", lang, "detected", art.Language,
		"chars", chars, "segments", len(segs))

	p.update(id, func(j *jobs.Job) {
		j.Status = jobs.Speaking
		j.Title, j.Author, j.Site, j.Lang, j.Voice = art.Title, art.Author, art.Site, lang, voiceName
		j.Chars, j.Segments, j.SegmentsDone = chars, len(segs), 0
		j.Duration, j.Size, j.Note, j.HasCover = 0, 0, note, false
	})

	cover := p.cover(ctx, art, logger)
	if len(cover) > 0 {
		if err := os.WriteFile(p.jobs.CoverPath(id), cover, 0o644); err != nil {
			logger.Warn("saving cover failed", "err", err)
		} else {
			p.update(id, func(j *jobs.Job) { j.HasCover = true })
		}
	}

	path := p.jobs.AudioPath(id)
	w, err := audio.NewMP3Writer(path, p.cfg.SampleRate, p.cfg.Bitrate, audio.Tags{
		"title":  art.Title,
		"artist": cmp.Or(art.Author, art.Site),
		"album":  art.Site,
		"genre":  "Speech",
		"date":   yearOf(art),
	}, cover)
	if err != nil {
		return err
	}
	finished := false
	defer func() {
		if !finished {
			w.Abort()
			os.Remove(path)
		}
	}()

	client := p.voices.Client(lang)
	var samples int64
	for i, seg := range segs {
		pcm, err := p.speak(ctx, client, voiceName, seg.Text)
		if err != nil {
			return fmt.Errorf("speech generation failed at segment %d/%d: %w", i+1, len(segs), err)
		}
		silence := int(seg.Pause.Seconds() * float64(p.cfg.SampleRate))
		segSamples := toSamples(pcm, silence)
		if err := w.Write(segSamples); err != nil {
			return err
		}
		w.Flush()
		samples += int64(len(segSamples))
		done := i + 1
		p.update(id, func(j *jobs.Job) {
			j.SegmentsDone = done
			j.Duration = float64(samples) / float64(p.cfg.SampleRate)
			j.Size = fileSize(path)
		})
	}
	if err := w.Close(); err != nil {
		return err
	}
	finished = true
	size := fileSize(path)

	seconds := float64(samples) / float64(p.cfg.SampleRate)
	took := time.Since(start)
	logger.Info("audio finished", "audio", time.Duration(seconds*float64(time.Second)).Round(time.Second),
		"took", took.Round(time.Second), "realtime_factor", fmt.Sprintf("%.1fx", seconds/took.Seconds()),
		"bytes", size)

	p.update(id, func(j *jobs.Job) {
		j.Status = jobs.Done
		j.Duration = seconds
		j.Size = size
	})
	return nil
}

func (p *Pipeline) cover(ctx context.Context, art *article.Article, logger *log.Logger) []byte {
	if art.Image == "" {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	img, err := p.fetcher.FetchCover(ctx, art.Image)
	if err != nil {
		logger.Info("no cover image", "image", art.Image, "err", err)
		return nil
	}
	logger.Info("cover image", "bytes", len(img))
	return img
}

func (p *Pipeline) update(id string, fn func(*jobs.Job)) {
	if _, err := p.jobs.Update(id, fn); err != nil {
		log.Warn("saving job state failed", "id", id, "err", err)
	}
}

func (p *Pipeline) pickLanguage(wish, detected string) (lang, note string) {
	if p.voices.Client(wish) != nil {
		return wish, ""
	}
	if p.voices.Client(detected) != nil {
		return detected, ""
	}
	if detected == "" {
		return p.cfg.DefaultLanguage, "language not detected, using " + p.cfg.DefaultLanguage
	}
	return p.cfg.DefaultLanguage, fmt.Sprintf("no voice for language %q, using %s", detected, p.cfg.DefaultLanguage)
}

var retryDelays = []time.Duration{
	time.Second, 2 * time.Second, 5 * time.Second, 10 * time.Second,
	20 * time.Second, 30 * time.Second, 30 * time.Second, 30 * time.Second,
}

func (p *Pipeline) speak(ctx context.Context, c *tts.Client, voice, text string) ([]byte, error) {
	for attempt := 0; ; attempt++ {
		pcm, err := c.Speak(ctx, voice, text)
		if err == nil {
			return pcm, nil
		}
		if !tts.Retryable(err) || attempt >= len(retryDelays) || ctx.Err() != nil {
			if errors.Is(ctx.Err(), context.Canceled) {
				return nil, ctx.Err()
			}
			return nil, err
		}
		log.Warn("TTS request failed, retrying", "server", c.BaseURL, "attempt", attempt+1,
			"in", retryDelays[attempt], "err", err)
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(retryDelays[attempt]):
		}
	}
}

func toSamples(pcm []byte, silence int) []int16 {
	n := len(pcm) / 2
	out := make([]int16, n+silence)
	for i := range n {
		out[i] = int16(binary.LittleEndian.Uint16(pcm[2*i:]))
	}
	return out
}

func limitChars(a *article.Article, limit int) bool {
	if limit <= 0 {
		return false
	}
	n := 0
	for i, b := range a.Blocks {
		n += utf8.RuneCountInString(b.Text)
		if n > limit {
			a.Blocks = a.Blocks[:max(i, 1)]
			return true
		}
	}
	return false
}

func joinNote(a, b string) string {
	if a == "" {
		return b
	}
	if b == "" {
		return a
	}
	return a + "; " + b
}

func fileSize(path string) int64 {
	if fi, err := os.Stat(path); err == nil {
		return fi.Size()
	}
	return 0
}

func yearOf(a *article.Article) string {
	if a.Published.IsZero() {
		return ""
	}
	return strconv.Itoa(a.Published.Year())
}
