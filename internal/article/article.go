package article

import (
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/markusmobius/go-trafilatura/v2"
	"golang.org/x/net/html"
)

type BlockKind int

const (
	Paragraph BlockKind = iota
	Heading
)

type Block struct {
	Kind BlockKind
	Text string
}

type Article struct {
	URL       string
	Title     string
	Author    string
	Site      string
	Language  string
	Published time.Time
	Image     string
	Blocks    []Block
}

func (a *Article) Chars() int {
	n := 0
	for _, b := range a.Blocks {
		n += utf8.RuneCountInString(b.Text)
	}
	return n
}

const (
	maxPageBytes    = 15 << 20
	minArticleChars = 100
)

type Fetcher struct {
	client    *http.Client
	userAgent string
}

func NewFetcher(userAgent string) *Fetcher {
	return &Fetcher{
		client:    &http.Client{Timeout: 45 * time.Second},
		userAgent: userAgent,
	}
}

func ParseURL(raw string) (*url.URL, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, fmt.Errorf("not a valid http(s) URL: %q", raw)
	}
	return u, nil
}

func (f *Fetcher) Fetch(ctx context.Context, rawURL string) (*Article, error) {
	u, err := ParseURL(rawURL)
	if err != nil {
		return nil, err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", f.userAgent)
	req.Header.Set("Accept", "text/html,application/xhtml+xml;q=0.9,*/*;q=0.8")
	req.Header.Set("Accept-Language", "de,en;q=0.8")

	resp, err := f.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("download failed: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("download failed: HTTP %d", resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); ct != "" {
		mt, _, _ := mime.ParseMediaType(ct)
		if mt != "text/html" && mt != "application/xhtml+xml" {
			return nil, fmt.Errorf("unsupported content type %q (only HTML pages are supported)", mt)
		}
	}

	return Extract(io.LimitReader(resp.Body, maxPageBytes), resp.Request.URL)
}

func Extract(r io.Reader, pageURL *url.URL) (*Article, error) {
	res, err := trafilatura.Extract(r, trafilatura.Options{
		OriginalURL:     pageURL,
		EnableFallback:  true,
		ExcludeComments: true,
		ExcludeTables:   true,
		Deduplicate:     true,
		// the full-page date search is slow, and the year from the metadata is enough
		HtmlDateMode:  trafilatura.Disabled,
		PruneSelector: pruneSelector,
	})
	if err != nil {
		return nil, fmt.Errorf("extraction failed: %w", err)
	}

	m := res.Metadata
	a := &Article{
		Title:     clean(m.Title),
		Author:    clean(m.Author),
		Site:      clean(m.Sitename),
		Language:  normalizeLang(m.Language),
		Published: m.Date,
		Image:     resolveImage(m.Image, pageURL),
		Blocks:    collectBlocks(res.ContentNode),
	}
	if pageURL != nil {
		a.URL = pageURL.String()
		if a.Site == "" {
			a.Site = strings.TrimPrefix(pageURL.Hostname(), "www.")
		}
	}
	a.Title = cleanTitle(a.Title, a.Site, pageURL)
	a.Blocks = dropTitleHeading(a.Blocks, &a.Title)
	if a.Title == "" {
		a.Title = a.Site
	}
	if a.Chars() < minArticleChars {
		return nil, errors.New("no article text found on this page")
	}
	return a, nil
}

// exact class names only: [class*=share] can match a wrapper of the whole article
const pruneSelector = "aside, nav, form, figcaption, button, " +
	"[role=complementary], [role=navigation], " +
	".newsletter, .related, .related-articles, .share, .social-share, .paywall"

func resolveImage(src string, base *url.URL) string {
	src = strings.TrimSpace(src)
	if src == "" {
		return ""
	}
	u, err := url.Parse(src)
	if err != nil {
		return ""
	}
	if base != nil {
		u = base.ResolveReference(u)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return ""
	}
	return u.String()
}

var titleSeparators = []string{" | ", " \u2013 ", " \u2014 ", " - ", " \u00b7 ", " :: ", " // "}

func cleanTitle(title, site string, pageURL *url.URL) string {
	var host string
	if pageURL != nil {
		host = strings.ToLower(pageURL.Hostname())
	}
	isSiteName := func(part string) bool {
		p := strings.ToLower(strings.TrimSpace(part))
		if p == "" {
			return false
		}
		if strings.EqualFold(p, site) {
			return true
		}
		if host == "" {
			return false
		}
		compact := strings.ReplaceAll(p, " ", "")
		short := strings.TrimSuffix(compact, "online")
		return (len(compact) >= 3 && strings.Contains(host, compact)) ||
			(len(short) >= 3 && strings.Contains(host, short))
	}
	for _, sep := range titleSeparators {
		if i := strings.LastIndex(title, sep); i > 0 && isSiteName(title[i+len(sep):]) {
			return strings.TrimSpace(title[:i])
		}
		if i := strings.Index(title, sep); i > 0 && isSiteName(title[:i]) {
			return strings.TrimSpace(title[i+len(sep):])
		}
	}
	return title
}

func dropTitleHeading(blocks []Block, title *string) []Block {
	for i := 0; i < len(blocks) && i < 3; i++ {
		b := blocks[i]
		if b.Kind != Heading {
			if i == 0 && strings.EqualFold(b.Text, *title) {
				return blocks[1:]
			}
			return blocks
		}
		t := strings.ToLower(*title)
		h := strings.ToLower(b.Text)
		if h == t || (len(h) >= 8 && strings.Contains(t, h)) || (len(t) >= 8 && strings.Contains(h, t)) {
			if len(h) >= 8 {
				*title = b.Text
			}
			return append(blocks[:i:i], blocks[i+1:]...)
		}
	}
	return blocks
}

func normalizeLang(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	if i := strings.IndexAny(s, "-_"); i >= 0 {
		s = s[:i]
	}
	return s
}

var skipTags = map[string]bool{
	"pre": true, "table": true, "figure": true, "figcaption": true,
	"script": true, "style": true, "noscript": true, "svg": true, "img": true,
}

var blockTags = map[string]bool{
	"address": true, "article": true, "aside": true, "blockquote": true, "dd": true,
	"div": true, "dl": true, "dt": true, "footer": true, "form": true, "header": true,
	"h1": true, "h2": true, "h3": true, "h4": true, "h5": true, "h6": true,
	"hr": true, "li": true, "main": true, "nav": true, "ol": true, "p": true,
	"section": true, "summary": true, "td": true, "th": true, "tr": true, "ul": true,
}

func isHeading(tag string) bool {
	return len(tag) == 2 && tag[0] == 'h' && tag[1] >= '1' && tag[1] <= '6'
}

func collectBlocks(root *html.Node) []Block {
	if root == nil {
		return nil
	}
	var blocks []Block
	var buf strings.Builder

	flush := func(heading bool) {
		text := clean(buf.String())
		buf.Reset()
		if text == "" {
			return
		}
		kind := Paragraph
		if heading {
			kind = Heading
		}
		blocks = append(blocks, Block{Kind: kind, Text: text})
	}

	var walk func(n *html.Node, inHeading bool)
	walk = func(n *html.Node, inHeading bool) {
		switch n.Type {
		case html.TextNode:
			buf.WriteString(n.Data)
			return
		case html.ElementNode:
			tag := n.Data
			if skipTags[tag] {
				return
			}
			if tag == "br" {
				buf.WriteByte(' ')
				return
			}
			block := blockTags[tag]
			heading := inHeading || isHeading(tag)
			if block {
				flush(inHeading)
			}
			for c := n.FirstChild; c != nil; c = c.NextSibling {
				walk(c, heading)
			}
			if block {
				flush(heading)
			}
			return
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c, inHeading)
		}
	}
	walk(root, false)
	flush(false)
	return blocks
}

func clean(s string) string {
	return strings.Join(strings.Fields(strings.ReplaceAll(s, "\u200b", "")), " ")
}
