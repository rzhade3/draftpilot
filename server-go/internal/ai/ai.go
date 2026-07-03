// Package ai wraps the GitHub Copilot Go SDK. It isolates all SDK usage behind a
// small Complete() primitive so the rest of the app stays transport/prompt focused.
package ai

import (
	"context"
	"sync"
	"time"

	copilot "github.com/github/copilot-sdk/go"
)

// Client lazily starts a single Copilot CLI-backed client and keeps it warm for
// the lifetime of the native messaging host process.
type Client struct {
	mu      sync.Mutex
	client  *copilot.Client
	started bool
}

func New() *Client {
	return &Client{}
}

func (c *Client) ensureStarted(ctx context.Context) (*copilot.Client, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.started {
		return c.client, nil
	}
	client := copilot.NewClient(&copilot.ClientOptions{
		LogLevel: "error",
	})
	if err := client.Start(ctx); err != nil {
		return nil, err
	}
	c.client = client
	c.started = true
	return client, nil
}

// Complete runs a single-turn prompt in a fresh session and returns the
// assistant's text content. tools is the allow-list of tool names (nil/empty
// means no tools).
func (c *Client) Complete(ctx context.Context, model string, tools []string, prompt string) (string, error) {
	client, err := c.ensureStarted(ctx)
	if err != nil {
		return "", err
	}

	cfg := &copilot.SessionConfig{
		ClientName:          "DraftPilot",
		Model:               model,
		AvailableTools:      tools,
		OnPermissionRequest: copilot.PermissionHandler.ApproveAll,
	}
	session, err := client.CreateSession(ctx, cfg)
	if err != nil {
		return "", err
	}
	defer session.Disconnect()

	// Web-search backed calls (fact-check) can take a while; give them headroom.
	sendCtx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()

	event, err := session.SendPromptAndWait(sendCtx, prompt)
	if err != nil {
		return "", err
	}
	if event == nil {
		return "", nil
	}
	if data, ok := event.Data.(*copilot.AssistantMessageData); ok {
		return data.Content, nil
	}
	return "", nil
}

// Stop shuts down the underlying Copilot client if it was started.
func (c *Client) Stop() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.started && c.client != nil {
		_ = c.client.Stop()
		c.started = false
	}
}
