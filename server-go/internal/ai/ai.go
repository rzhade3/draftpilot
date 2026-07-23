// Package ai wraps the GitHub Copilot Go SDK. It isolates all SDK usage behind a
// small Complete() primitive so the rest of the app stays transport/prompt focused.
package ai

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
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

// resolveCopilotPath finds the `copilot` executable. When Chrome launches the
// native messaging host it provides a minimal PATH (typically just /usr/bin:/bin)
// that omits Homebrew and user-local install locations, so a plain PATH lookup
// fails. We honor an explicit COPILOT_CLI_PATH override, then search PATH, then
// fall back to well-known install directories. Returns "" to let the SDK use its
// own default ("copilot" in PATH / embedded CLI).
func resolveCopilotPath() string {
	if p := os.Getenv("COPILOT_CLI_PATH"); p != "" {
		return p
	}
	if p, err := exec.LookPath("copilot"); err == nil {
		return p
	}
	candidates := []string{
		"/opt/homebrew/bin/copilot", // macOS Apple Silicon Homebrew
		"/usr/local/bin/copilot",    // macOS Intel Homebrew / common Unix
		"/usr/bin/copilot",
	}
	if home, err := os.UserHomeDir(); err == nil {
		candidates = append(candidates,
			filepath.Join(home, ".local", "bin", "copilot"),
			filepath.Join(home, "bin", "copilot"),
		)
	}
	for _, c := range candidates {
		if info, err := os.Stat(c); err == nil && !info.IsDir() {
			return c
		}
	}
	return ""
}

func (c *Client) ensureStarted(ctx context.Context) (*copilot.Client, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.started {
		return c.client, nil
	}
	opts := &copilot.ClientOptions{
		LogLevel: "error",
	}
	// Point the SDK at an explicit CLI path when we can find one, since the
	// host's inherited PATH may not include the copilot binary's location.
	if cliPath := resolveCopilotPath(); cliPath != "" {
		opts.Connection = copilot.StdioConnection{Path: cliPath}
	}
	client := copilot.NewClient(opts)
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
