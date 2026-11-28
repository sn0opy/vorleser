package tts

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"
)

type Client struct {
	BaseURL string
	Voice   string
	HTTP    *http.Client
}

func New(baseURL, voice string) *Client {
	return &Client{
		BaseURL: baseURL,
		Voice:   voice,
		HTTP:    &http.Client{Timeout: 10 * time.Minute},
	}
}

type Error struct {
	Status  int
	Code    string
	Message string
}

func (e *Error) Error() string {
	if e.Code != "" {
		return fmt.Sprintf("phonon: HTTP %d %s: %s", e.Status, e.Code, e.Message)
	}
	return fmt.Sprintf("phonon: HTTP %d: %s", e.Status, e.Message)
}

func Retryable(err error) bool {
	if err == nil || errors.Is(err, context.Canceled) {
		return false
	}
	if e, ok := errors.AsType[*Error](err); ok {
		return e.Status == http.StatusTooManyRequests || e.Status >= 500
	}
	return true
}

type speechRequest struct {
	Model          string `json:"model"`
	Input          string `json:"input"`
	Voice          string `json:"voice"`
	ResponseFormat string `json:"response_format"`
}

func (c *Client) Speak(ctx context.Context, voice, text string) ([]byte, error) {
	if voice == "" {
		voice = c.Voice
	}
	body, err := json.Marshal(speechRequest{Model: "tts-1", Input: text, Voice: voice, ResponseFormat: "pcm"})
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.BaseURL+"/v1/audio/speech", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := c.HTTP.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		e := &Error{Status: resp.StatusCode, Message: string(bytes.TrimSpace(raw))}
		var parsed struct {
			Error struct {
				Message string `json:"message"`
				Code    string `json:"code"`
			} `json:"error"`
		}
		if json.Unmarshal(raw, &parsed) == nil && parsed.Error.Message != "" {
			e.Message, e.Code = parsed.Error.Message, parsed.Error.Code
		}
		return nil, e
	}

	pcm, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("phonon: reading audio: %w", err)
	}
	return pcm[:len(pcm)&^1], nil // whole 16-bit samples only
}
