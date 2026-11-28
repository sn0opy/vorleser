package config

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
)

type Voice struct {
	URL   string
	Voice string
}

type Config struct {
	DataDir   string
	HTTPAddr  string
	PublicURL string

	WebUser     string
	WebPassword string

	TelegramToken   string
	TelegramAllowed map[int64]bool
	TelegramAPIURL  string

	Languages       []string
	DefaultLanguage string
	Voices          map[string]Voice

	SampleRate    int
	Bitrate       int
	MaxChars      int
	UserAgent     string
	RetentionDays int
}

const defaultUserAgent = "Mozilla/5.0 (X11; Linux x86_64; rv:140.0) Gecko/20100101 Firefox/140.0"

func Load() (*Config, error) {
	c := &Config{
		DataDir:        env("DATA_DIR", "./data"),
		HTTPAddr:       env("HTTP_ADDR", ":8080"),
		PublicURL:      strings.TrimRight(env("PUBLIC_URL", ""), "/"),
		WebUser:        env("WEB_USER", "vorleser"),
		WebPassword:    env("WEB_PASSWORD", ""),
		TelegramToken:  env("TELEGRAM_BOT_TOKEN", ""),
		TelegramAPIURL: env("TELEGRAM_API_URL", ""),
		UserAgent:      env("FETCH_USER_AGENT", defaultUserAgent),
		Voices:         map[string]Voice{},
	}

	var err error
	if c.SampleRate, err = envInt("PHONON_SAMPLE_RATE", 24000); err != nil {
		return nil, err
	}
	if c.Bitrate, err = envInt("MP3_BITRATE", 64); err != nil {
		return nil, err
	}
	if c.MaxChars, err = envInt("MAX_ARTICLE_CHARS", 150000); err != nil {
		return nil, err
	}
	if c.RetentionDays, err = envInt("RETENTION_DAYS", 0); err != nil {
		return nil, err
	}

	allowed, err := parseIDs(env("TELEGRAM_ALLOWED_USERS", ""))
	if err != nil {
		return nil, fmt.Errorf("TELEGRAM_ALLOWED_USERS: %w", err)
	}
	c.TelegramAllowed = allowed

	for lang := range strings.SplitSeq(env("LANGUAGES", "de,en"), ",") {
		lang = strings.ToLower(strings.TrimSpace(lang))
		if lang == "" {
			continue
		}
		key := strings.ToUpper(lang)
		c.Languages = append(c.Languages, lang)
		c.Voices[lang] = Voice{
			URL:   strings.TrimRight(env("PHONON_"+key+"_URL", "http://phonon-"+lang+":8880"), "/"),
			Voice: env("PHONON_"+key+"_VOICE", "default"),
		}
	}
	if len(c.Languages) == 0 {
		return nil, errors.New("LANGUAGES must name at least one language")
	}
	c.DefaultLanguage = strings.ToLower(env("DEFAULT_LANGUAGE", c.Languages[0]))
	if _, ok := c.Voices[c.DefaultLanguage]; !ok {
		return nil, fmt.Errorf("DEFAULT_LANGUAGE %q is not in LANGUAGES", c.DefaultLanguage)
	}
	return c, nil
}

func env(key, def string) string {
	if v, ok := os.LookupEnv(key); ok && strings.TrimSpace(v) != "" {
		return strings.TrimSpace(v)
	}
	return def
}

func envInt(key string, def int) (int, error) {
	v := env(key, "")
	if v == "" {
		return def, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 0 {
		return 0, fmt.Errorf("%s: expected a non-negative integer, got %q", key, v)
	}
	return n, nil
}

func parseIDs(s string) (map[int64]bool, error) {
	ids := map[int64]bool{}
	for _, part := range strings.FieldsFunc(s, func(r rune) bool { return r == ',' || r == ' ' || r == ';' }) {
		id, err := strconv.ParseInt(part, 10, 64)
		if err != nil {
			return nil, fmt.Errorf("invalid user id %q", part)
		}
		ids[id] = true
	}
	return ids, nil
}
