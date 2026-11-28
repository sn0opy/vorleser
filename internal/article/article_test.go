package article

import (
	"net/url"
	"strings"
	"testing"
)

const page = `<!doctype html>
<html lang="de"><head>
<title>Wie Bienen im Winter überleben | Naturblog</title>
<meta property="og:title" content="Wie Bienen im Winter überleben">
<meta property="og:site_name" content="Naturblog">
<meta name="author" content="Erika Mustermann">
</head><body>
<nav><ul><li><a href="/">Start</a></li><li><a href="/archiv">Archiv</a></li><li><a href="/kontakt">Kontakt</a></li></ul></nav>
<article>
<h1>Wie Bienen im Winter überleben</h1>
<p>Wenn die Temperaturen sinken, ziehen sich Honigbienen in ihren Stock zurück. Dort bilden sie eine dichte Wintertraube, in deren Mitte die Königin sitzt.</p>
<p>Die Arbeiterinnen erzeugen Wärme, indem sie ihre Flugmuskeln zittern lassen, ohne dabei die Flügel zu bewegen. So halten sie das Zentrum der Traube auf etwa fünfundzwanzig Grad.</p>
<h2>Vorräte sind entscheidend</h2>
<p>Für diese Arbeit brauchen die Bienen Energie. Ein Volk verbraucht über den Winter zwischen zehn und zwanzig Kilogramm Honig, je nach Witterung und Größe des Volkes.</p>
<figure><img src="biene.jpg"><figcaption>Foto: Eine Biene im Schnee</figcaption></figure>
<p>Imker achten deshalb im Herbst darauf, dass genügend Futter im Stock bleibt. Fehlt es daran, verhungert das Volk mitunter noch kurz vor dem Frühling.</p>
</article>
<footer>© 2026 Naturblog · Impressum · Datenschutz</footer>
</body></html>`

func TestExtract(t *testing.T) {
	u, _ := url.Parse("https://www.naturblog.example/bienen-winter")
	a, err := Extract(strings.NewReader(page), u)
	if err != nil {
		t.Fatal(err)
	}
	if a.Title != "Wie Bienen im Winter überleben" {
		t.Errorf("title = %q", a.Title)
	}
	if a.Author != "Erika Mustermann" {
		t.Errorf("author = %q", a.Author)
	}
	if a.Site != "Naturblog" {
		t.Errorf("site = %q", a.Site)
	}
	if a.Language != "de" {
		t.Errorf("language = %q", a.Language)
	}

	var headings, paragraphs int
	var all []string
	for _, b := range a.Blocks {
		all = append(all, b.Text)
		if b.Kind == Heading {
			headings++
		} else {
			paragraphs++
		}
	}
	text := strings.Join(all, "\n")
	if headings != 1 || paragraphs != 4 {
		t.Errorf("got %d headings and %d paragraphs:\n%s", headings, paragraphs, text)
	}
	for _, unwanted := range []string{"Archiv", "Impressum", "Foto:"} {
		if strings.Contains(text, unwanted) {
			t.Errorf("extracted text contains %q", unwanted)
		}
	}
	if strings.HasPrefix(text, "Wie Bienen") {
		t.Error("title heading should not be repeated in the body")
	}
}

func TestExtractEmpty(t *testing.T) {
	if _, err := Extract(strings.NewReader("<html><body><nav>Menu</nav></body></html>"), nil); err == nil {
		t.Fatal("expected an error for a page without article text")
	}
}

func TestCleanTitle(t *testing.T) {
	cases := []struct{ title, site, host, want string }{
		{"Westliche Honigbiene – Wikipedia", "Wikimedia Foundation, Inc.", "de.wikipedia.org", "Westliche Honigbiene"},
		{"Neue CPU vorgestellt | heise online", "Heise Online", "www.heise.de", "Neue CPU vorgestellt"},
		{"Spiegel - Ein Bericht", "Spiegel", "www.spiegel.de", "Ein Bericht"},
		{"A - B testing explained", "Example", "example.org", "A - B testing explained"},
		{"Online - Ein Bericht", "", "news.example", "Online - Ein Bericht"},
	}
	for _, c := range cases {
		u := &url.URL{Scheme: "https", Host: c.host}
		if got := cleanTitle(c.title, c.site, u); got != c.want {
			t.Errorf("cleanTitle(%q) = %q, want %q", c.title, got, c.want)
		}
	}
}
