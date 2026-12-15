package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"time"
)

// AIConfig controls the AI features (LLM-powered summaries, NL query).
type AIConfig struct {
	Enabled bool      `yaml:"enabled" json:"enabled"`
	LLM     LLMConfig `yaml:"llm" json:"llm"`
}

// LLMConfig points at an OpenAI-compatible chat/completions endpoint.
type LLMConfig struct {
	Endpoint string `yaml:"endpoint" json:"endpoint"` // full URL to chat/completions
	APIKey   string `yaml:"api_key" json:"-"`
	Model    string `yaml:"model" json:"model"`
}

// LLMClient calls an OpenAI-compatible chat/completions API.
type LLMClient struct {
	cfg    LLMConfig
	logger *slog.Logger
	client *http.Client
}

// NewLLMClient builds the client; nil if not configured.
func NewLLMClient(cfg AIConfig, logger *slog.Logger) *LLMClient {
	if !cfg.Enabled || cfg.LLM.Endpoint == "" {
		return nil
	}
	return &LLMClient{
		cfg:    cfg.LLM,
		logger: logger,
		client: &http.Client{Timeout: 60 * time.Second},
	}
}

// ChatMessage is one message in the conversation.
type ChatMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

// llmResponse mirrors the OpenAI-compatible response shape.
type llmResponse struct {
	Choices []struct {
		Message struct {
			Content          string `json:"content"`
			ReasoningContent string `json:"reasoning_content"`
		} `json:"message"`
	} `json:"choices"`
	Error *struct {
		Message string `json:"message"`
	} `json:"error"`
}

// Chat sends messages to the LLM and returns the assistant's reply.
func (c *LLMClient) Chat(messages []ChatMessage) (string, error) {
	body := map[string]any{
		"model":      c.cfg.Model,
		"messages":   messages,
		"max_tokens": 2000,
	}
	data, err := json.Marshal(body)
	if err != nil {
		return "", err
	}
	req, err := http.NewRequest("POST", c.cfg.Endpoint, bytes.NewReader(data))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+c.cfg.APIKey)

	resp, err := c.client.Do(req)
	if err != nil {
		return "", fmt.Errorf("LLM request failed: %w", err)
	}
	defer resp.Body.Close()

	var out llmResponse
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return "", fmt.Errorf("LLM response decode failed: %w", err)
	}
	if out.Error != nil {
		return "", fmt.Errorf("LLM error: %s", out.Error.Message)
	}
	if len(out.Choices) == 0 {
		return "", fmt.Errorf("LLM returned no choices")
	}
	content := out.Choices[0].Message.Content
	if content == "" {
		// Some reasoning models put the answer in reasoning_content.
		content = out.Choices[0].Message.ReasoningContent
	}
	return content, nil
}

// Summarize generates a summary for an event using the LLM.
func (c *LLMClient) Summarize(systemPrompt, userPrompt string) (string, error) {
	messages := []ChatMessage{
		{Role: "system", Content: systemPrompt},
		{Role: "user", Content: userPrompt},
	}
	return c.Chat(messages)
}
