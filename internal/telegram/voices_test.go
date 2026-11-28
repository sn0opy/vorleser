package telegram

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"vorleser/internal/tts"
)

func TestPrefsPersist(t *testing.T) {
	path := filepath.Join(t.TempDir(), "voices.json")
	p := loadPrefs(path)
	if err := p.Set(1, "de", "Nele"); err != nil {
		t.Fatal(err)
	}
	if err := p.Set(1, "en", "Zoey"); err != nil {
		t.Fatal(err)
	}
	if err := p.Set(1, "en", ""); err != nil {
		t.Fatal(err)
	}
	got := loadPrefs(path).Voices(1)
	if len(got) != 1 || got["de"] != "Nele" {
		t.Fatalf("got %v, want only de=Nele", got)
	}
}

func TestSetVoiceMatchesServerNames(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"voices":["Nele","Jette"]}`))
	}))
	defer srv.Close()
	b := &Bot{
		cfg: Config{
			Languages: []string{"de"},
			Voices:    tts.NewCatalog(map[string]*tts.Client{"de": tts.New(srv.URL, "default")}),
		},
		prefs: loadPrefs(""),
	}
	ctx := context.Background()
	if reply, ok := b.setVoice(ctx, 7, "de", "jette"); !ok {
		t.Fatal(reply)
	}
	if got := b.prefs.Voices(7)["de"]; got != "Jette" {
		t.Errorf("stored %q, want the server's spelling Jette", got)
	}
	if _, ok := b.setVoice(ctx, 7, "de", "Nobody"); ok {
		t.Error("unknown voice accepted")
	}
	if reply, ok := b.setVoice(ctx, 7, "de", "default"); !ok {
		t.Fatal(reply)
	}
	if got := b.prefs.Voices(7); len(got) != 0 {
		t.Errorf("default should clear the choice, got %v", got)
	}

	_, kb := b.voiceList(ctx, 7, "de")
	if n := len(kb.InlineKeyboard); n != 3 {
		t.Errorf("keyboard has %d rows, want 3", n)
	}
}

func TestCommand(t *testing.T) {
	cmd, args := command("/voice@VorleserBot de Zoey")
	if cmd != "/voice" || len(args) != 2 || args[1] != "Zoey" {
		t.Fatalf("got %q %q", cmd, args)
	}
}
