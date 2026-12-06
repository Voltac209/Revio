// Package llm talks to a language model over the OpenAI-style chat API.
// Groq, Google Gemini, OpenRouter and Ollama all accept this format, so the
// provider is chosen by settings (address, key, model), not by code.
package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// Message is one turn in the conversation with the model.
type Message struct {
	Role       string     `json:"role"`                   // "system", "user", "assistant" or "tool"
	Content    string     `json:"content"`                // the text
	ToolCalls  []ToolCall `json:"tool_calls,omitempty"`   // tools the model wants to use (assistant only)
	ToolCallID string     `json:"tool_call_id,omitempty"` // which call this answers (tool only)
}

// ToolCall is the model asking to use one of our tools.
type ToolCall struct {
	ID       string `json:"id"`
	Type     string `json:"type"` // always "function"
	Function struct {
		Name      string `json:"name"`
		Arguments string `json:"arguments"` // JSON text; may be invalid, so check it
	} `json:"function"`
}

// Tool describes a tool the model may use.
type Tool struct {
	Name        string
	Description string
	Parameters  json.RawMessage // JSON Schema for the arguments
}

// Usage is how many tokens a call used.
type Usage struct {
	PromptTokens     int `json:"prompt_tokens"`
	CompletionTokens int `json:"completion_tokens"`
	TotalTokens      int `json:"total_tokens"`
}

// Reply is the model's answer to one call.
type Reply struct {
	Message      Message
	FinishReason string // e.g. "stop", "tool_calls", "length"
	Usage        Usage
}

// ErrRejected means the provider refused the request in a way retrying
// won't fix: a bad API key (401), no access (403) or an unknown model (404).
var ErrRejected = errors.New("llm request rejected")

// Client calls one model at one provider.
type Client struct {
	BaseURL   string // e.g. https://api.groq.com/openai/v1
	APIKey    string
	Model     string // e.g. openai/gpt-oss-120b
	MaxTokens int    // longest answer allowed (default 4096)
	HTTP      *http.Client

	// When the provider says "too many requests", wait as long as it asks
	// (up to MaxWait) and try again, at most MaxRetries times.
	MaxRetries int
	MaxWait    time.Duration
	sleep      func(ctx context.Context, d time.Duration) error
}

// chatRequest is the body we send to the chat API.
type chatRequest struct {
	Model     string     `json:"model"`
	Messages  []Message  `json:"messages"`
	Tools     []wireTool `json:"tools,omitempty"`
	MaxTokens int        `json:"max_tokens,omitempty"`
}

// wireTool is how a tool is described to the chat API.
type wireTool struct {
	Type     string `json:"type"`
	Function struct {
		Name        string          `json:"name"`
		Description string          `json:"description"`
		Parameters  json.RawMessage `json:"parameters"`
	} `json:"function"`
}

// chatResponse is the part of the chat API's reply we read.
type chatResponse struct {
	Choices []struct {
		Message      Message `json:"message"`
		FinishReason string  `json:"finish_reason"`
	} `json:"choices"`
	Usage Usage `json:"usage"`
}

// Chat sends the conversation and returns the model's next message.
func (c *Client) Chat(ctx context.Context, messages []Message, tools []Tool) (Reply, error) {
	req := chatRequest{Model: c.Model, Messages: messages, MaxTokens: c.MaxTokens}
	if req.MaxTokens <= 0 {
		req.MaxTokens = 4096
	}
	for _, t := range tools {
		var w wireTool
		w.Type = "function"
		w.Function.Name, w.Function.Description, w.Function.Parameters = t.Name, t.Description, t.Parameters
		req.Tools = append(req.Tools, w)
	}
	body, err := json.Marshal(req)
	if err != nil {
		return Reply{}, err
	}

	retries, maxWait, sleep := c.MaxRetries, c.MaxWait, c.sleep
	if retries <= 0 {
		retries = 2
	}
	if maxWait <= 0 {
		maxWait = 60 * time.Second
	}
	if sleep == nil {
		sleep = sleepCtx
	}

	for attempt := 0; ; attempt++ {
		reply, wait, err := c.send(ctx, body)
		if wait == 0 || attempt >= retries || wait > maxWait {
			return reply, err
		}
		if err := sleep(ctx, wait); err != nil {
			return Reply{}, err
		}
	}
}

// send makes one HTTP call. If the provider asks us to slow down, it
// returns how long to wait (wait > 0) along with the error.
func (c *Client) send(ctx context.Context, body []byte) (reply Reply, wait time.Duration, err error) {
	url := strings.TrimSuffix(c.BaseURL, "/") + "/chat/completions"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return Reply{}, 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	if c.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+c.APIKey)
	}
	client := c.HTTP
	if client == nil {
		client = &http.Client{Timeout: 90 * time.Second}
	}

	resp, err := client.Do(req)
	if err != nil {
		return Reply{}, 0, fmt.Errorf("llm: %w", err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 10<<20))
	if err != nil {
		return Reply{}, 0, fmt.Errorf("llm: read reply: %w", err)
	}

	switch {
	case resp.StatusCode == http.StatusTooManyRequests:
		return Reply{}, retryAfter(resp.Header.Get("Retry-After")), fmt.Errorf("llm: rate limited: %s", snippet(data))
	case resp.StatusCode >= 500:
		return Reply{}, 0, fmt.Errorf("llm: provider error %s: %s", resp.Status, snippet(data))
	case resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusNotFound:
		return Reply{}, 0, fmt.Errorf("%w: %s: %s", ErrRejected, resp.Status, snippet(data))
	case resp.StatusCode >= 400:
		// Other 4xx, e.g. Groq's 400 "tool_use_failed" when the model writes a
		// broken tool call. That's usually a one-off, so the job retries later.
		return Reply{}, 0, fmt.Errorf("llm: request failed %s: %s", resp.Status, snippet(data))
	}

	var cr chatResponse
	if err := json.Unmarshal(data, &cr); err != nil {
		return Reply{}, 0, fmt.Errorf("llm: bad reply: %w", err)
	}
	if len(cr.Choices) == 0 {
		return Reply{}, 0, errors.New("llm: reply had no message")
	}
	return Reply{Message: cr.Choices[0].Message, FinishReason: cr.Choices[0].FinishReason, Usage: cr.Usage}, 0, nil
}

// retryAfter reads the Retry-After header (seconds). Missing or odd values
// mean "wait a few seconds".
func retryAfter(v string) time.Duration {
	if secs, err := strconv.ParseFloat(v, 64); err == nil && secs > 0 {
		return time.Duration(secs * float64(time.Second))
	}
	return 5 * time.Second
}

// snippet shortens an error body for messages and logs.
func snippet(b []byte) string {
	s := strings.TrimSpace(string(b))
	if len(s) > 300 {
		s = s[:300] + "…"
	}
	return s
}

// sleepCtx waits for d, or stops early if ctx is cancelled.
func sleepCtx(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
