package speech

import (
	"strings"
	"testing"
	"unicode/utf8"

	"vorleser/internal/article"
)

func TestSplitRespectsLimit(t *testing.T) {
	text := strings.Repeat("Das ist ein Satz mit einigen Wörtern, der ziemlich lang ist. ", 60)
	parts := split(strings.TrimSpace(text), 300)
	if len(parts) < 2 {
		t.Fatalf("expected several parts, got %d", len(parts))
	}
	for _, p := range parts {
		if n := utf8.RuneCountInString(p); n > 300 {
			t.Errorf("part has %d runes", n)
		}
		if !strings.HasSuffix(p, ".") {
			t.Errorf("part does not end at a sentence boundary: %q", p[len(p)-20:])
		}
	}
	if got, want := strings.Join(parts, " "), strings.TrimSpace(text); got != want {
		t.Error("splitting lost or changed text")
	}
}

func TestSplitLongSentenceWithoutPunctuation(t *testing.T) {
	text := strings.Repeat("wort ", 500)
	for _, p := range split(strings.TrimSpace(text), 200) {
		if utf8.RuneCountInString(p) > 200 {
			t.Fatalf("part too long: %d", utf8.RuneCountInString(p))
		}
	}
}

func TestScript(t *testing.T) {
	a := &article.Article{
		Title:  "Ein Titel",
		Author: "Erika Mustermann",
		Site:   "Beispiel",
		Blocks: []article.Block{
			{Kind: article.Paragraph, Text: "Erster Absatz [1] mit Link https://example.org/x hier."},
			{Kind: article.Paragraph, Text: "Anzeige"},
			{Kind: article.Heading, Text: "Zwischentitel"},
			{Kind: article.Paragraph, Text: "Zweiter Absatz"},
		},
	}
	segs := Script(a, "de", 1000)
	var texts []string
	for _, s := range segs {
		texts = append(texts, s.Text)
	}
	want := []string{
		"Ein Titel. Von Erika Mustermann. Quelle: Beispiel.",
		"Erster Absatz mit Link hier.",
		"Zwischentitel.",
		"Zweiter Absatz.",
	}
	if strings.Join(texts, "|") != strings.Join(want, "|") {
		t.Fatalf("got  %q\nwant %q", texts, want)
	}
	if segs[1].Pause != pauseBeforeHeading {
		t.Errorf("paragraph before heading should get the longer pause, got %v", segs[1].Pause)
	}
	if segs[len(segs)-1].Pause != 0 {
		t.Errorf("last segment should have no pause")
	}
}
