package telegram

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf16"

	"vorleser/internal/jobs"
	"vorleser/internal/tts"

	"github.com/charmbracelet/log"

	"github.com/go-telegram/bot"
	"github.com/go-telegram/bot/models"
)

const maxUploadBytes = 50 << 20

const progressInterval = 15 * time.Second

type Config struct {
	Token     string
	APIURL    string
	Allowed   map[int64]bool
	PublicURL string
	Languages []string
	Voices    *tts.Catalog
	DataDir   string
}

type Bot struct {
	cfg    Config
	api    *bot.Bot
	jobs   *jobs.Manager
	events chan jobs.Job
	prefs  *prefs

	mu       sync.Mutex
	lastEdit map[string]time.Time
	lastText map[string]string
}

func New(cfg Config, m *jobs.Manager) (*Bot, error) {
	b := &Bot{
		cfg:      cfg,
		jobs:     m,
		events:   make(chan jobs.Job, 1024),
		prefs:    loadPrefs(prefsPath(cfg.DataDir)),
		lastEdit: map[string]time.Time{},
		lastText: map[string]string{},
	}
	opts := []bot.Option{
		bot.WithDefaultHandler(b.handle),
		bot.WithHTTPClient(time.Minute, &http.Client{Timeout: 10 * time.Minute}),
		bot.WithErrorsHandler(func(err error) { log.Warn("telegram", "err", err) }),
	}
	if cfg.APIURL != "" {
		opts = append(opts, bot.WithServerURL(cfg.APIURL))
	}
	api, err := bot.New(cfg.Token, opts...)
	if err != nil {
		return nil, fmt.Errorf("telegram: %w", err)
	}
	b.api = api

	m.OnUpdate(func(j jobs.Job) {
		if j.Telegram == nil {
			return
		}
		select {
		case b.events <- j:
		default:
			if j.Status.Terminal() {
				b.events <- j // never drop the final result
			}
		}
	})
	return b, nil
}

func (b *Bot) Run(ctx context.Context) {
	if len(b.cfg.Allowed) == 0 {
		log.Warn("TELEGRAM_ALLOWED_USERS is empty: the bot answers everyone with their user id and does nothing else")
	}
	go b.deliver(ctx)
	_, err := b.api.SetMyCommands(ctx, &bot.SetMyCommandsParams{Commands: []models.BotCommand{
		{Command: "voice", Description: "Pick the voice per language"},
		{Command: "queue", Description: "Show what is being worked on"},
		{Command: "help", Description: "How to use this bot"},
	}})
	if err != nil {
		log.Warn("telegram: setting the command menu failed", "err", err)
	}
	b.api.Start(ctx)
}

func prefsPath(dataDir string) string {
	if dataDir == "" {
		return ""
	}
	return filepath.Join(dataDir, "telegram-voices.json")
}

func (b *Bot) handle(ctx context.Context, _ *bot.Bot, u *models.Update) {
	if u.CallbackQuery != nil {
		b.handleCallback(ctx, u.CallbackQuery)
		return
	}
	msg := u.Message
	if msg == nil || msg.From == nil {
		return
	}
	text, entities := msg.Text, msg.Entities
	if text == "" {
		text, entities = msg.Caption, msg.CaptionEntities
	}

	if !b.cfg.Allowed[msg.From.ID] {
		log.Info("telegram: message from unknown user", "user_id", msg.From.ID, "username", msg.From.Username)
		b.reply(ctx, msg, fmt.Sprintf("Sorry, you are not on the list. Your Telegram user id is %d.", msg.From.ID))
		return
	}

	if strings.HasPrefix(text, "/start") || strings.HasPrefix(text, "/help") {
		b.reply(ctx, msg, b.helpText())
		return
	}
	if strings.HasPrefix(text, "/queue") {
		b.reply(ctx, msg, b.queueText())
		return
	}
	if cmd, args := command(text); cmd == "/voice" || cmd == "/voices" {
		b.voiceCommand(ctx, msg, args)
		return
	}

	urls := extractURLs(text, entities)
	if len(urls) == 0 {
		b.reply(ctx, msg, "Send me a link to an article and I will read it to you.")
		return
	}
	lang := b.langWish(text, urls)

	for _, link := range urls {
		status, err := b.api.SendMessage(ctx, &bot.SendMessageParams{
			ChatID:             msg.Chat.ID,
			Text:               "⏳ Queued",
			ReplyParameters:    &models.ReplyParameters{MessageID: msg.ID, AllowSendingWithoutReply: true},
			LinkPreviewOptions: noPreview(),
		})
		if err != nil {
			log.Warn("telegram: sending status failed", "err", err)
			continue
		}
		ref := &jobs.TelegramRef{ChatID: msg.Chat.ID, ReplyTo: msg.ID, StatusMsg: status.ID}
		wish := jobs.Wish{Lang: lang, Voices: b.prefs.Voices(msg.From.ID)}
		if _, err := b.jobs.Submit(link, wish, ref); err != nil {
			b.edit(ctx, ref, "Could not queue this link: "+err.Error())
		}
	}
}

func (b *Bot) helpText() string {
	var sb strings.Builder
	sb.WriteString("Send me a link to an article and I will send you back an audio file of it.\n\n")
	sb.WriteString("The language is detected automatically. To force one, add it to the message, e.g. \"en https://…\".\n")
	fmt.Fprintf(&sb, "Available: %s\n\n", strings.Join(b.cfg.Languages, ", "))
	sb.WriteString("/voice picks the voice per language.\n")
	sb.WriteString("/queue shows what is being worked on.")
	if b.cfg.PublicURL != "" {
		fmt.Fprintf(&sb, "\n\nWeb player: %s/", b.cfg.PublicURL)
	}
	return sb.String()
}

func (b *Bot) queueText() string {
	var lines []string
	for _, j := range b.jobs.List() {
		if j.Status.Terminal() {
			continue
		}
		lines = append(lines, fmt.Sprintf("• %s (%s)", j.DisplayTitle(), j.Status))
	}
	if len(lines) == 0 {
		return "Nothing in the queue."
	}
	return strings.Join(lines, "\n")
}

func (b *Bot) langWish(text string, urls []string) string {
	for _, u := range urls {
		text = strings.ReplaceAll(text, u, " ")
	}
	for _, word := range strings.FieldsFunc(strings.ToLower(text), func(r rune) bool {
		return !unicode.IsLetter(r)
	}) {
		if slices.Contains(b.cfg.Languages, word) {
			return word
		}
	}
	return ""
}

func command(text string) (string, []string) {
	f := strings.Fields(text)
	if len(f) == 0 || !strings.HasPrefix(f[0], "/") {
		return "", nil
	}
	cmd, _, _ := strings.Cut(strings.ToLower(f[0]), "@")
	return cmd, f[1:]
}

var reURL = regexp.MustCompile(`https?://[^\s<>"]+`)

func extractURLs(text string, entities []models.MessageEntity) []string {
	var out []string
	seen := map[string]bool{}
	add := func(u string) {
		u = strings.TrimRight(u, ".,;:!?)»“”'\"")
		if !strings.HasPrefix(u, "http://") && !strings.HasPrefix(u, "https://") {
			u = "https://" + u
		}
		if !seen[u] {
			seen[u] = true
			out = append(out, u)
		}
	}
	units := utf16.Encode([]rune(text))
	for _, e := range entities {
		switch e.Type {
		case models.MessageEntityTypeTextLink:
			add(e.URL)
		case models.MessageEntityTypeURL:
			if e.Offset >= 0 && e.Offset+e.Length <= len(units) {
				add(string(utf16.Decode(units[e.Offset : e.Offset+e.Length])))
			}
		}
	}
	if len(out) == 0 {
		for _, u := range reURL.FindAllString(text, -1) {
			add(u)
		}
	}
	return out
}

func (b *Bot) deliver(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case j := <-b.events:
			b.onUpdate(ctx, j)
		}
	}
}

func (b *Bot) onUpdate(ctx context.Context, j jobs.Job) {
	ref := j.Telegram
	switch j.Status {
	case jobs.Fetching:
		b.editThrottled(ctx, j, "📰 Fetching article…", true)
	case jobs.Speaking:
		b.editThrottled(ctx, j, b.progressText(j), j.SegmentsDone == 0)
	case jobs.Failed:
		b.edit(ctx, ref, "Failed: "+j.Error)
		b.forget(j.ID)
	case jobs.Done:
		b.sendAudio(ctx, j)
		b.forget(j.ID)
	}
}

func (b *Bot) progressText(j jobs.Job) string {
	var sb strings.Builder
	var meta []string
	if j.Lang != "" {
		meta = append(meta, strings.ToUpper(j.Lang))
	}
	if j.Segments > 0 {
		meta = append(meta, fmt.Sprintf("%d%%", j.Progress()))
	}
	if j.Duration > 0 {
		meta = append(meta, formatDuration(j.Duration)+" so far")
	}
	fmt.Fprintf(&sb, "🎙 %s", strings.Join(meta, " · "))
	if b.cfg.PublicURL != "" {
		fmt.Fprintf(&sb, "\n▶️ Listen live: %s/?play=%s", b.cfg.PublicURL, j.ID)
	}
	return sb.String()
}

func (b *Bot) sendAudio(ctx context.Context, j jobs.Job) {
	ref := j.Telegram
	link := ""
	if b.cfg.PublicURL != "" {
		link = "\n" + b.cfg.PublicURL + "/audio/" + j.ID + ".mp3"
	}
	if b.cfg.APIURL == "" && j.Size > maxUploadBytes {
		b.edit(ctx, ref, fmt.Sprintf("The audio is %.0f MB, too large for Telegram (50 MB).%s",
			float64(j.Size)/(1<<20), link))
		return
	}

	f, err := os.Open(b.jobs.AudioPath(j.ID))
	if err != nil {
		b.edit(ctx, ref, "Audio file missing: "+err.Error())
		return
	}
	defer f.Close()

	_, _ = b.api.SendChatAction(ctx, &bot.SendChatActionParams{ChatID: ref.ChatID, Action: models.ChatActionUploadVoice})

	_, err = b.api.SendAudio(ctx, &bot.SendAudioParams{
		ChatID:          ref.ChatID,
		Audio:           &models.InputFileUpload{Filename: j.FileName(), Data: f},
		Title:           truncate(j.Title, 200),
		Duration:        int(j.Duration + 0.5),
		ReplyParameters: &models.ReplyParameters{MessageID: ref.ReplyTo, AllowSendingWithoutReply: true},
	})
	if err != nil {
		log.Warn("telegram: sending audio failed", "id", j.ID, "err", err)
		b.edit(ctx, ref, "Could not send the audio: "+err.Error()+link)
		return
	}
	if ref.StatusMsg != 0 {
		_, _ = b.api.DeleteMessage(ctx, &bot.DeleteMessageParams{ChatID: ref.ChatID, MessageID: ref.StatusMsg})
	}
}

func (b *Bot) editThrottled(ctx context.Context, j jobs.Job, text string, force bool) {
	b.mu.Lock()
	last, same := b.lastEdit[j.ID], b.lastText[j.ID] == text
	due := force || time.Since(last) >= progressInterval
	if same || !due {
		b.mu.Unlock()
		return
	}
	b.lastEdit[j.ID], b.lastText[j.ID] = time.Now(), text
	b.mu.Unlock()
	b.edit(ctx, j.Telegram, text)
}

func (b *Bot) forget(id string) {
	b.mu.Lock()
	delete(b.lastEdit, id)
	delete(b.lastText, id)
	b.mu.Unlock()
}

func (b *Bot) edit(ctx context.Context, ref *jobs.TelegramRef, text string) {
	if ref.StatusMsg == 0 {
		return
	}
	_, err := b.api.EditMessageText(ctx, &bot.EditMessageTextParams{
		ChatID:             ref.ChatID,
		MessageID:          ref.StatusMsg,
		Text:               truncate(text, 4000),
		LinkPreviewOptions: noPreview(),
	})
	if err != nil && !strings.Contains(err.Error(), "message is not modified") {
		log.Debug("telegram: edit failed", "err", err)
	}
}

func (b *Bot) reply(ctx context.Context, msg *models.Message, text string) {
	_, err := b.api.SendMessage(ctx, &bot.SendMessageParams{
		ChatID:             msg.Chat.ID,
		Text:               text,
		ReplyParameters:    &models.ReplyParameters{MessageID: msg.ID, AllowSendingWithoutReply: true},
		LinkPreviewOptions: noPreview(),
	})
	if err != nil {
		log.Warn("telegram: reply failed", "err", err)
	}
}

func noPreview() *models.LinkPreviewOptions {
	return &models.LinkPreviewOptions{IsDisabled: new(true)}
}

func formatDuration(sec float64) string {
	d := time.Duration(sec) * time.Second
	if d >= time.Hour {
		return fmt.Sprintf("%d:%02d:%02d", int(d.Hours()), int(d.Minutes())%60, int(d.Seconds())%60)
	}
	return fmt.Sprintf("%d:%02d", int(d.Minutes()), int(d.Seconds())%60)
}

func truncate(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n-1]) + "…"
}
