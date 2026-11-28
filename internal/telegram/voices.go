package telegram

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"slices"
	"strings"
	"sync"

	"vorleser/internal/jsonfile"

	"github.com/charmbracelet/log"

	"github.com/go-telegram/bot"
	"github.com/go-telegram/bot/models"
)

type prefs struct {
	path string

	mu     sync.Mutex
	voices map[int64]map[string]string
}

func loadPrefs(path string) *prefs {
	p := &prefs{path: path, voices: map[int64]map[string]string{}}
	if path == "" {
		return p
	}
	if err := jsonfile.Read(path, &p.voices); err != nil && !errors.Is(err, fs.ErrNotExist) {
		log.Warn("telegram: reading voice preferences failed", "path", path, "err", err)
	}
	return p
}

func (p *prefs) Voices(user int64) map[string]string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return maps.Clone(p.voices[user])
}

func (p *prefs) Set(user int64, lang, voice string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	m := p.voices[user]
	if voice == "" {
		delete(m, lang)
		if len(m) == 0 {
			delete(p.voices, user)
		}
	} else {
		if m == nil {
			m = map[string]string{}
			p.voices[user] = m
		}
		m[lang] = voice
	}
	if p.path == "" {
		return nil
	}
	return jsonfile.Write(p.path, p.voices)
}

// Telegram limits callback data to 64 bytes
const (
	cbMenu = "vm"
	cbList = "vl:"
	cbSet  = "vs:"
)

func (b *Bot) voiceCommand(ctx context.Context, msg *models.Message, args []string) {
	if len(args) == 0 {
		b.sendVoiceMenu(ctx, msg, "")
		return
	}
	lang := strings.ToLower(args[0])
	if b.cfg.Voices.Client(lang) == nil {
		b.reply(ctx, msg, fmt.Sprintf("Unknown language %q. Available: %s", args[0], strings.Join(b.cfg.Languages, ", ")))
		return
	}
	if len(args) == 1 {
		text, kb := b.voiceList(ctx, msg.From.ID, lang)
		b.send(ctx, msg, text, kb)
		return
	}
	name := strings.Join(args[1:], " ")
	reply, ok := b.setVoice(ctx, msg.From.ID, lang, name)
	if !ok {
		b.reply(ctx, msg, reply)
		return
	}
	b.sendVoiceMenu(ctx, msg, reply)
}

func (b *Bot) setVoice(ctx context.Context, user int64, lang, name string) (reply string, ok bool) {
	if strings.EqualFold(name, "default") || strings.EqualFold(name, b.cfg.Voices.DefaultVoice(lang)) {
		name = ""
	}
	if name != "" {
		names := b.cfg.Voices.Voices(ctx, lang)
		i := slices.IndexFunc(names, func(n string) bool { return strings.EqualFold(n, name) })
		switch {
		case names == nil:
			return fmt.Sprintf("The %s voice server is not reachable right now, try again later.", strings.ToUpper(lang)), false
		case i < 0:
			return fmt.Sprintf("There is no %s voice called %q. Send /voice %s to see the list.", strings.ToUpper(lang), name, lang), false
		}
		name = names[i]
	}
	if err := b.prefs.Set(user, lang, name); err != nil {
		log.Warn("telegram: saving voice preference failed", "err", err)
		return "Could not save the choice: " + err.Error(), false
	}
	return fmt.Sprintf("✓ %s voice: %s", strings.ToUpper(lang), b.voiceLabel(user, lang)), true
}

func (b *Bot) voiceLabel(user int64, lang string) string {
	if v := b.prefs.Voices(user)[lang]; v != "" {
		return v
	}
	return "default (" + b.cfg.Voices.DefaultVoice(lang) + ")"
}

func (b *Bot) voiceMenu(user int64, header string) (string, *models.InlineKeyboardMarkup) {
	var sb strings.Builder
	if header != "" {
		sb.WriteString(header)
		sb.WriteString("\n\n")
	}
	sb.WriteString("Your voices:")
	var row []models.InlineKeyboardButton
	for _, lang := range b.cfg.Languages {
		fmt.Fprintf(&sb, "\n%s: %s", strings.ToUpper(lang), b.voiceLabel(user, lang))
		row = append(row, models.InlineKeyboardButton{Text: "Change " + strings.ToUpper(lang), CallbackData: cbList + lang})
	}
	return sb.String(), &models.InlineKeyboardMarkup{InlineKeyboard: chunk(row, 3)}
}

func (b *Bot) voiceList(ctx context.Context, user int64, lang string) (string, *models.InlineKeyboardMarkup) {
	names := b.cfg.Voices.Alternatives(ctx, lang)
	current := b.prefs.Voices(user)[lang]
	back := []models.InlineKeyboardButton{{Text: "« Back", CallbackData: cbMenu}}
	if names == nil {
		return fmt.Sprintf("The %s voice server is not reachable right now.", strings.ToUpper(lang)),
			&models.InlineKeyboardMarkup{InlineKeyboard: [][]models.InlineKeyboardButton{back}}
	}

	mark := func(on bool, s string) string {
		if on {
			return "✓ " + s
		}
		return s
	}
	def := b.cfg.Voices.DefaultVoice(lang)
	rows := [][]models.InlineKeyboardButton{{{Text: mark(current == "", "Default ("+def+")"), CallbackData: cbSet + lang + ":"}}}
	var btns []models.InlineKeyboardButton
	for _, n := range names {
		data := cbSet + lang + ":" + n
		if len(data) > 64 {
			continue
		}
		btns = append(btns, models.InlineKeyboardButton{Text: mark(strings.EqualFold(n, current), n), CallbackData: data})
	}
	rows = append(rows, chunk(btns, 3)...)
	rows = append(rows, back)
	return fmt.Sprintf("Pick the voice for %s articles:", strings.ToUpper(lang)), &models.InlineKeyboardMarkup{InlineKeyboard: rows}
}

func (b *Bot) sendVoiceMenu(ctx context.Context, msg *models.Message, header string) {
	text, kb := b.voiceMenu(msg.From.ID, header)
	b.send(ctx, msg, text, kb)
}

func (b *Bot) send(ctx context.Context, msg *models.Message, text string, kb *models.InlineKeyboardMarkup) {
	_, err := b.api.SendMessage(ctx, &bot.SendMessageParams{
		ChatID:          msg.Chat.ID,
		Text:            text,
		ReplyMarkup:     kb,
		ReplyParameters: &models.ReplyParameters{MessageID: msg.ID, AllowSendingWithoutReply: true},
	})
	if err != nil {
		log.Warn("telegram: sending message failed", "err", err)
	}
}

func (b *Bot) handleCallback(ctx context.Context, q *models.CallbackQuery) {
	answer := ""
	defer func() {
		_, _ = b.api.AnswerCallbackQuery(ctx, &bot.AnswerCallbackQueryParams{CallbackQueryID: q.ID, Text: answer})
	}()
	if !b.cfg.Allowed[q.From.ID] {
		answer = "Not allowed."
		return
	}
	msg := q.Message.Message
	if msg == nil {
		return
	}

	var text string
	var kb *models.InlineKeyboardMarkup
	switch {
	case q.Data == cbMenu:
		text, kb = b.voiceMenu(q.From.ID, "")
	case strings.HasPrefix(q.Data, cbList):
		lang := strings.TrimPrefix(q.Data, cbList)
		if b.cfg.Voices.Client(lang) == nil {
			return
		}
		text, kb = b.voiceList(ctx, q.From.ID, lang)
	case strings.HasPrefix(q.Data, cbSet):
		lang, name, ok := strings.Cut(strings.TrimPrefix(q.Data, cbSet), ":")
		if !ok || b.cfg.Voices.Client(lang) == nil {
			return
		}
		reply, ok := b.setVoice(ctx, q.From.ID, lang, name)
		answer = reply
		if !ok {
			return
		}
		text, kb = b.voiceMenu(q.From.ID, reply)
	default:
		return
	}
	_, err := b.api.EditMessageText(ctx, &bot.EditMessageTextParams{
		ChatID:      msg.Chat.ID,
		MessageID:   msg.ID,
		Text:        text,
		ReplyMarkup: kb,
	})
	if err != nil && !strings.Contains(err.Error(), "message is not modified") {
		log.Debug("telegram: edit failed", "err", err)
	}
}

func chunk(btns []models.InlineKeyboardButton, n int) [][]models.InlineKeyboardButton {
	var rows [][]models.InlineKeyboardButton
	for len(btns) > 0 {
		k := min(n, len(btns))
		rows = append(rows, btns[:k])
		btns = btns[k:]
	}
	return rows
}
