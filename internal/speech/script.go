package speech

import (
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"vorleser/internal/article"
)

type Segment struct {
	Text  string
	Pause time.Duration
}

const (
	pauseIntro         = 1200 * time.Millisecond
	pauseHeading       = 700 * time.Millisecond
	pauseParagraph     = 450 * time.Millisecond
	pauseBeforeHeading = 900 * time.Millisecond
)

type phrases struct {
	by, from string
}

var localized = map[string]phrases{
	"de": {by: "Von %s", from: "Quelle: %s"},
	"en": {by: "By %s", from: "From %s"},
	"fr": {by: "Par %s", from: "Source : %s"},
	"es": {by: "Por %s", from: "Fuente: %s"},
	"pt": {by: "Por %s", from: "Fonte: %s"},
}

func Script(a *article.Article, lang string, maxLen int) []Segment {
	p, ok := localized[lang]
	if !ok {
		p = localized["en"]
	}

	var segs []Segment
	add := func(text string, pause time.Duration) {
		parts := split(text, maxLen)
		for i, part := range parts {
			var d time.Duration
			if i == len(parts)-1 {
				d = pause
			}
			segs = append(segs, Segment{Text: part, Pause: d})
		}
	}

	intro := []string{sentence(a.Title)}
	if a.Author != "" {
		intro = append(intro, sentence(strings.ReplaceAll(p.by, "%s", a.Author)))
	}
	if a.Site != "" && !strings.EqualFold(a.Site, a.Title) {
		intro = append(intro, sentence(strings.ReplaceAll(p.from, "%s", a.Site)))
	}
	add(strings.Join(intro, " "), pauseIntro)

	for _, b := range a.Blocks {
		text := tidy(b.Text)
		if text == "" || isNoise(text) {
			continue
		}
		if b.Kind == article.Heading {
			if isBackMatter(text) {
				break
			}
			if n := len(segs); n > 0 && segs[n-1].Pause < pauseBeforeHeading {
				segs[n-1].Pause = pauseBeforeHeading
			}
			add(sentence(text), pauseHeading)
			continue
		}
		add(sentence(text), pauseParagraph)
	}

	segs[len(segs)-1].Pause = 0
	return segs
}

var (
	reEditLink = regexp.MustCompile(`(?i)\[\s*(?:bearbeiten|edit|quelltext bearbeiten)[^\]]{0,40}\]`)
	reURL      = regexp.MustCompile(`(?i)\b(?:https?://|www\.)\S+`)
	reFootnote = regexp.MustCompile(`\[\d{1,3}\]`)
)

func tidy(s string) string {
	s = reEditLink.ReplaceAllString(s, "")
	s = reURL.ReplaceAllString(s, "")
	s = reFootnote.ReplaceAllString(s, "")
	s = strings.NewReplacer("( )", "", "()", "", " ,", ",", " .", ".").Replace(s)
	s = strings.Join(strings.Fields(s), " ")
	if !strings.ContainsFunc(s, unicode.IsLetter) {
		return ""
	}
	return s
}

var noise = map[string]bool{
	"anzeige": true, "werbung": true, "advertisement": true, "sponsored": true,
	"weiterlesen": true, "mehr lesen": true, "lesen sie auch": true, "mehr zum thema": true,
	"read more": true, "continue reading": true, "related": true, "related articles": true,
	"share": true, "teilen": true, "share this article": true, "artikel teilen": true,
	"newsletter": true, "jetzt abonnieren": true, "subscribe": true, "eigenwerbung": true,
}

var backMatter = map[string]bool{
	"einzelnachweise": true, "literatur": true, "weblinks": true, "siehe auch": true,
	"anmerkungen": true, "quellen": true, "fu\u00dfnoten": true, "kommentare": true,
	"references": true, "external links": true, "see also": true, "further reading": true,
	"notes": true, "footnotes": true, "sources": true, "comments": true, "bibliography": true,
}

func isBackMatter(heading string) bool {
	return backMatter[normalizeKey(heading)]
}

func normalizeKey(s string) string {
	return strings.ToLower(strings.TrimFunc(s, func(r rune) bool {
		return unicode.IsPunct(r) || unicode.IsSpace(r) || unicode.IsSymbol(r)
	}))
}

func isNoise(s string) bool {
	if utf8.RuneCountInString(s) > 40 {
		return false
	}
	return noise[normalizeKey(s)]
}

func sentence(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return s
	}
	last, _ := utf8.DecodeLastRuneInString(s)
	if unicode.IsLetter(last) || unicode.IsDigit(last) {
		return s + "."
	}
	return s
}

func split(text string, maxLen int) []string {
	if utf8.RuneCountInString(text) <= maxLen {
		return []string{text}
	}
	var out []string
	var cur strings.Builder
	curLen := 0
	push := func() {
		if t := strings.TrimSpace(cur.String()); t != "" {
			out = append(out, t)
		}
		cur.Reset()
		curLen = 0
	}
	for _, s := range sentences(text) {
		n := utf8.RuneCountInString(s)
		if n > maxLen {
			push()
			out = append(out, splitLong(s, maxLen)...)
			continue
		}
		if curLen > 0 && curLen+1+n > maxLen {
			push()
		}
		if curLen > 0 {
			cur.WriteByte(' ')
			curLen++
		}
		cur.WriteString(s)
		curLen += n
	}
	push()
	return out
}

func sentences(text string) []string {
	var out []string
	runes := []rune(text)
	start := 0
	for i, r := range runes {
		if (r == '.' || r == '!' || r == '?' || r == '…') && i+1 < len(runes) && unicode.IsSpace(runes[i+1]) {
			out = append(out, strings.TrimSpace(string(runes[start:i+1])))
			start = i + 1
		}
	}
	if rest := strings.TrimSpace(string(runes[start:])); rest != "" {
		out = append(out, rest)
	}
	return out
}

func splitLong(s string, maxLen int) []string {
	var out []string
	runes := []rune(s)
	for len(runes) > maxLen {
		cut := -1
		for i := maxLen - 1; i > maxLen/2; i-- {
			if (runes[i] == ',' || runes[i] == ';' || runes[i] == ':') && i+1 < len(runes) && runes[i+1] == ' ' {
				cut = i + 1
				break
			}
		}
		if cut < 0 {
			for i := maxLen - 1; i > 0; i-- {
				if runes[i] == ' ' {
					cut = i
					break
				}
			}
		}
		if cut <= 0 {
			cut = maxLen
		}
		out = append(out, strings.TrimSpace(string(runes[:cut])))
		runes = []rune(strings.TrimSpace(string(runes[cut:])))
	}
	if len(runes) > 0 {
		out = append(out, string(runes))
	}
	return out
}
