package pipeline

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"vorleser/internal/config"
	"vorleser/internal/jobs"
	"vorleser/internal/tts"

	ffmpeg "github.com/linuxmatters/ffmpeg-statigo"
	"github.com/linuxmatters/ffmpeg-statigo/av"
)

const articleHTML = `<!doctype html><html lang="en"><head>
<meta property="og:title" content="A Test Article"><meta property="og:site_name" content="Example News">
</head><body><article>
<p>This is the first paragraph of the test article. It has enough words to count as real content for the extractor, and it keeps going for a while so that the page looks like a normal article.</p>
<h2>A heading</h2>
<p>And this is the second paragraph, which is also long enough to be kept by the extraction step of the pipeline. Short pages are flattened by the extractor, so the test needs some length.</p>
</article></body></html>`

func fakePhonon(t *testing.T, rate int) (*httptest.Server, *[]string, *[]string) {
	var mu sync.Mutex
	var inputs, voices []string
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/audio/voices" {
			_, _ = w.Write([]byte(`{"voices":["Zoey","Harper"],"aliases":{}}`))
			return
		}
		if r.URL.Path != "/v1/audio/speech" {
			http.NotFound(w, r)
			return
		}
		if calls.Add(1) == 1 {
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"error":{"message":"busy","code":"server_busy"}}`))
			return
		}
		var req struct {
			Input          string `json:"input"`
			Voice          string `json:"voice"`
			ResponseFormat string `json:"response_format"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.ResponseFormat != "pcm" {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		mu.Lock()
		inputs = append(inputs, req.Input)
		voices = append(voices, req.Voice)
		mu.Unlock()
		n := len([]rune(req.Input)) * rate / 100
		pcm := make([]byte, 2*n)
		for i := range n {
			v := int16(6000 * math.Sin(2*math.Pi*220*float64(i)/float64(rate)))
			binary.LittleEndian.PutUint16(pcm[2*i:], uint16(v))
		}
		_, _ = w.Write(pcm)
	}))
	t.Cleanup(srv.Close)
	return srv, &inputs, &voices
}

func TestProcess(t *testing.T) {
	retryDelays[0] = 0

	const rate = 24000
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(articleHTML))
	}))
	defer site.Close()
	phonon, inputs, voices := fakePhonon(t, rate)

	cfg := &config.Config{
		Languages:       []string{"de", "en"},
		DefaultLanguage: "de",
		Voices: map[string]config.Voice{
			"de": {URL: "http://127.0.0.1:1", Voice: "default"},
			"en": {URL: phonon.URL, Voice: "default"},
		},
		SampleRate: rate,
		Bitrate:    64,
		MaxChars:   100000,
		UserAgent:  "test",
	}
	m, err := jobs.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	j, _ := m.Submit(site.URL+"/article", jobs.Wish{Voices: map[string]string{"en": "zoey", "de": "Nele"}}, nil)

	if err := New(cfg, m, tts.NewCatalogFromConfig(cfg)).Process(context.Background(), j.ID); err != nil {
		t.Fatal(err)
	}

	got, _ := m.Get(j.ID)
	if got.Status != jobs.Done || got.Lang != "en" || got.Title != "A Test Article" || got.Site != "Example News" {
		t.Fatalf("unexpected job: %+v", got)
	}
	if got.Voice != "Zoey" || got.Note != "" {
		t.Errorf("voice %q, note %q; want Zoey and no note", got.Voice, got.Note)
	}
	for _, v := range *voices {
		if v != "Zoey" {
			t.Fatalf("TTS request with voice %q, want Zoey", v)
		}
	}
	if got.SegmentsDone != got.Segments || got.Segments != 4 {
		t.Errorf("segments %d/%d, want 4/4", got.SegmentsDone, got.Segments)
	}
	if !strings.HasPrefix((*inputs)[0], "A Test Article. From Example News.") {
		t.Errorf("unexpected TTS inputs: %q", *inputs)
	}

	chars := 0
	for _, in := range *inputs {
		chars += len([]rune(in))
	}
	pauses := pauseIntroSec + pauseBeforeHeadingSec + pauseHeadingSec
	want := float64(chars)/100 + pauses
	if math.Abs(got.Duration-want) > 0.05 {
		t.Errorf("job duration %.2fs, want %.2fs", got.Duration, want)
	}

	in, err := av.Open(m.AudioPath(j.ID))
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	fileDur := float64(in.Raw().Duration()) / float64(ffmpeg.AVTimeBase)
	if math.Abs(fileDur-want) > 0.2 {
		t.Errorf("file duration %.2fs, want %.2fs", fileDur, want)
	}
}

const (
	pauseIntroSec         = 1.2
	pauseBeforeHeadingSec = 0.9
	pauseHeadingSec       = 0.7
)
