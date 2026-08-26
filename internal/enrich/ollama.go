package enrich

// Package enrich attaches human-authored meaning (descriptions, examples,
// tags) to operations that were already discovered from source code.
//
// The model is never allowed to invent endpoints, parameters, or status codes:
// it only annotates facts the AST stage already proved exist. That constraint
// is what makes small local models safe to use here.

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"
)

// Model produces a JSON completion for a prompt.
type Model interface {
	Name() string
	Complete(ctx context.Context, system, user string) (string, error)
}

// Ollama talks to a local Ollama daemon.
type Ollama struct {
	BaseURL string
	ModelID string
	Client  *http.Client
}

// NewOllama returns a client for a local Ollama instance.
func NewOllama(baseURL, model string, timeout time.Duration) *Ollama {
	if baseURL == "" {
		baseURL = "http://localhost:11434"
	}
	if timeout <= 0 {
		timeout = 90 * time.Second
	}
	return &Ollama{
		BaseURL: strings.TrimSuffix(baseURL, "/"),
		ModelID: model,
		Client:  &http.Client{Timeout: timeout},
	}
}

func (o *Ollama) Name() string { return "ollama/" + o.ModelID }

type chatRequest struct {
	Model    string        `json:"model"`
	Messages []chatMessage `json:"messages"`
	Stream   bool          `json:"stream"`
	Format   string        `json:"format"`
	Options  chatOptions   `json:"options"`
}

type chatMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type chatOptions struct {
	Temperature float64 `json:"temperature"`
	NumCtx      int     `json:"num_ctx"`
}

type chatResponse struct {
	Message chatMessage `json:"message"`
	Error   string      `json:"error"`
}

// Complete sends a chat request constrained to JSON output.
func (o *Ollama) Complete(ctx context.Context, system, user string) (string, error) {
	payload, err := json.Marshal(chatRequest{
		Model: o.ModelID,
		Messages: []chatMessage{
			{Role: "system", Content: system},
			{Role: "user", Content: user},
		},
		Stream:  false,
		Format:  "json",
		Options: chatOptions{Temperature: 0, NumCtx: 8192},
	})
	if err != nil {
		return "", err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, o.BaseURL+"/api/chat", bytes.NewReader(payload))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := o.Client.Do(req)
	if err != nil {
		return "", fmt.Errorf("ollama unreachable at %s: %w", o.BaseURL, err)
	}
	defer resp.Body.Close()

	var out chatResponse
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return "", fmt.Errorf("decode ollama response: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		if out.Error != "" {
			return "", fmt.Errorf("ollama: %s", out.Error)
		}
		return "", fmt.Errorf("ollama returned %s", resp.Status)
	}
	return out.Message.Content, nil
}

// Ping verifies the daemon is up and the model is present before a long run.
func (o *Ollama) Ping(ctx context.Context) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, o.BaseURL+"/api/tags", nil)
	if err != nil {
		return err
	}
	resp, err := o.Client.Do(req)
	if err != nil {
		return fmt.Errorf("ollama unreachable at %s (is it running?): %w", o.BaseURL, err)
	}
	defer resp.Body.Close()

	var body struct {
		Models []struct {
			Name string `json:"name"`
		} `json:"models"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		return fmt.Errorf("decode model list: %w", err)
	}
	for _, m := range body.Models {
		if m.Name == o.ModelID || strings.HasPrefix(m.Name, o.ModelID+":") {
			return nil
		}
	}
	return fmt.Errorf("model %q is not installed (run: ollama pull %s)", o.ModelID, o.ModelID)
}
