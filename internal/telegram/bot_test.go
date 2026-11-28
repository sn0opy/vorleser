package telegram

import (
	"strings"
	"testing"
	"unicode/utf16"

	"github.com/go-telegram/bot/models"
)

func utf16Len(s string) int { return len(utf16.Encode([]rune(s))) }

func TestExtractURLsUsesUTF16Offsets(t *testing.T) {
	prefix := "Schau mal 🐝 hier: "
	link := "https://example.org/bienen?x=1"
	text := prefix + link + " und " + "Text"
	entities := []models.MessageEntity{
		{Type: models.MessageEntityTypeURL, Offset: utf16Len(prefix), Length: utf16Len(link)},
		{Type: models.MessageEntityTypeTextLink, Offset: utf16Len(prefix + link + " und "), Length: 4, URL: "https://example.org/zwei"},
	}
	got := extractURLs(text, entities)
	want := []string{link, "https://example.org/zwei"}
	if strings.Join(got, " ") != strings.Join(want, " ") {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestExtractURLsFallback(t *testing.T) {
	got := extractURLs("lies das: https://example.org/a.html.", nil)
	if len(got) != 1 || got[0] != "https://example.org/a.html" {
		t.Fatalf("got %q", got)
	}
}

func TestLangWish(t *testing.T) {
	b := &Bot{cfg: Config{Languages: []string{"de", "en"}}}
	u := "https://example.org/en/news"
	if got := b.langWish("en "+u, []string{u}); got != "en" {
		t.Errorf("got %q, want en", got)
	}
	if got := b.langWish(u, []string{u}); got != "" {
		t.Errorf("language inside the URL must not count, got %q", got)
	}
}
