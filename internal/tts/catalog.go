package tts

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/charmbracelet/log"

	"vorleser/internal/config"
)

const (
	voiceListTTL   = 10 * time.Minute
	voiceListRetry = 30 * time.Second
)

type Catalog struct {
	clients map[string]*Client

	mu    sync.Mutex
	lists map[string]voiceList
}

type voiceList struct {
	names   []string
	fetched time.Time
}

func NewCatalog(clients map[string]*Client) *Catalog {
	return &Catalog{clients: clients, lists: map[string]voiceList{}}
}

func (c *Catalog) Client(lang string) *Client { return c.clients[lang] }

func (c *Catalog) DefaultVoice(lang string) string {
	if cl := c.clients[lang]; cl != nil {
		return cl.Voice
	}
	return ""
}

func (c *Catalog) Alternatives(ctx context.Context, lang string) []string {
	names := c.Voices(ctx, lang)
	if names == nil {
		return nil
	}
	def := c.DefaultVoice(lang)
	return slices.DeleteFunc(slices.Clone(names), func(n string) bool { return strings.EqualFold(n, def) })
}

func (c *Catalog) Voices(ctx context.Context, lang string) []string {
	cl := c.clients[lang]
	if cl == nil {
		return nil
	}
	c.mu.Lock()
	cached := c.lists[lang]
	c.mu.Unlock()
	if time.Since(cached.fetched) < voiceListTTL {
		return cached.names
	}

	names, err := cl.ListVoices(ctx)
	if err != nil {
		log.Debug("listing voices failed", "lang", lang, "err", err)
		c.mu.Lock()
		c.lists[lang] = voiceList{names: cached.names, fetched: time.Now().Add(voiceListRetry - voiceListTTL)}
		c.mu.Unlock()
		return cached.names
	}
	c.mu.Lock()
	c.lists[lang] = voiceList{names: names, fetched: time.Now()}
	c.mu.Unlock()
	return names
}

func (c *Catalog) Resolve(ctx context.Context, lang, wish string) (voice, note string) {
	def := c.DefaultVoice(lang)
	if wish == "" || strings.EqualFold(wish, def) {
		return def, ""
	}
	names := c.Voices(ctx, lang)
	if names == nil {
		return wish, ""
	}
	for _, n := range names {
		if strings.EqualFold(n, wish) {
			return n, ""
		}
	}
	return def, fmt.Sprintf("voice %q not available for %s, using %s", wish, strings.ToUpper(lang), def)
}

func (c *Client) ListVoices(ctx context.Context) ([]string, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.BaseURL+"/v1/audio/voices", nil)
	if err != nil {
		return nil, err
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("phonon: listing voices: HTTP %d", resp.StatusCode)
	}
	var body struct {
		Voices []string `json:"voices"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		return nil, fmt.Errorf("phonon: listing voices: %w", err)
	}
	names := make([]string, 0, len(body.Voices))
	for _, v := range body.Voices {
		if v = strings.TrimSpace(v); v != "" {
			names = append(names, v)
		}
	}
	slices.SortFunc(names, func(a, b string) int { return strings.Compare(strings.ToLower(a), strings.ToLower(b)) })
	return names, nil
}

func NewCatalogFromConfig(cfg *config.Config) *Catalog {
	clients := map[string]*Client{}
	for lang, v := range cfg.Voices {
		clients[lang] = New(v.URL, v.Voice)
	}
	return NewCatalog(clients)
}
