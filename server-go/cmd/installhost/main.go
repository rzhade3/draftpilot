// Command installhost builds the DraftPilot native messaging host binary and
// registers its manifest for the current user, so Chrome can launch it on
// demand. Unlike the Node host, the manifest points directly at the compiled
// Go binary — no launcher script and no runtime dependency.
//
// Usage (from the server-go directory):
//
//	go run ./cmd/installhost
//	go run ./cmd/installhost --extension-id=<id>
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	copilot "github.com/github/copilot-sdk/go"
)

const (
	hostName           = "com.draftpilot.host"
	defaultExtensionID = "gmfmgdnpejmnpaeddkbefajafmfgecbp"
)

type hostManifest struct {
	Name           string   `json:"name"`
	Description    string   `json:"description"`
	Path           string   `json:"path"`
	Type           string   `json:"type"`
	AllowedOrigins []string `json:"allowed_origins"`
}

func fail(format string, a ...any) {
	fmt.Fprintf(os.Stderr, "\n\u2716 "+format+"\n\n", a...)
	os.Exit(1)
}

func main() {
	extensionID := defaultExtensionID
	for _, arg := range os.Args[1:] {
		if strings.HasPrefix(arg, "--extension-id=") {
			extensionID = strings.TrimPrefix(arg, "--extension-id=")
		}
	}
	if env := os.Getenv("DRAFTPILOT_EXTENSION_ID"); env != "" && extensionID == defaultExtensionID {
		extensionID = env
	}

	// Locate the module root (parent of cmd/installhost).
	wd, err := os.Getwd()
	if err != nil {
		fail("cannot determine working directory: %v", err)
	}
	moduleRoot := wd // `go run ./cmd/installhost` runs with CWD = module root

	// 1. Build the host binary.
	binName := "draftpilot-host"
	if runtime.GOOS == "windows" {
		binName += ".exe"
	}
	binDir := filepath.Join(moduleRoot, "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		fail("cannot create bin dir: %v", err)
	}
	binPath := filepath.Join(binDir, binName)

	fmt.Println("Building host binary...")
	build := exec.Command("go", "build", "-o", binPath, ".")
	build.Dir = moduleRoot
	build.Stdout = os.Stderr
	build.Stderr = os.Stderr
	if err := build.Run(); err != nil {
		fail("go build failed: %v", err)
	}

	// 2. Build the manifest.
	manifest := hostManifest{
		Name:           hostName,
		Description:    "DraftPilot native messaging host",
		Path:           binPath,
		Type:           "stdio",
		AllowedOrigins: []string{fmt.Sprintf("chrome-extension://%s/", extensionID)},
	}
	manifestJSON, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		fail("cannot encode manifest: %v", err)
	}

	// 3. Install into each browser's NativeMessagingHosts location.
	written, err := install(manifestJSON, moduleRoot)
	if err != nil {
		fail("%v", err)
	}

	// 4. Scaffold a config file with working model IDs (best-effort).
	configPath, configNote := ensureConfig()

	fmt.Println("\n\u2714 DraftPilot native messaging host installed")
	fmt.Printf("  binary:     %s\n", binPath)
	fmt.Printf("  extension:  chrome-extension://%s/\n", extensionID)
	fmt.Println("  registered:")
	for _, w := range written {
		fmt.Printf("              %s\n", w)
	}
	if configPath != "" {
		fmt.Printf("  config:     %s\n", configPath)
	}
	if configNote != "" {
		fmt.Printf("\n%s\n", configNote)
	}
	fmt.Println("\nReload the DraftPilot extension in chrome://extensions and reopen the side panel.")
}

// ensureConfig writes ~/.draftpilot/config.json (if absent) with model IDs the
// current account can actually use. Chrome-launched hosts don't inherit shell
// env vars, so this file is the reliable way to configure models. It returns the
// config path and an optional human-readable note. All failures are non-fatal.
func ensureConfig() (string, string) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", ""
	}
	dir := filepath.Join(home, ".draftpilot")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", ""
	}
	path := filepath.Join(dir, "config.json")
	if _, err := os.Stat(path); err == nil {
		return path, "" // don't clobber an existing user config
	}

	analyze, mini := pickModels()
	cfg := map[string]any{
		"models": map[string]string{
			"analyze": analyze,
			"chat":    analyze,
			"extract": mini,
			"verify":  analyze,
			"seo":     analyze,
		},
	}
	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return "", ""
	}
	if err := os.WriteFile(path, append(data, '\n'), 0o644); err != nil {
		return "", ""
	}
	note := fmt.Sprintf("Wrote model config with %q / %q. Edit %s to change models.", analyze, mini, path)
	return path, note
}

// pickModels returns (primary, mini) model IDs. It prefers the TypeScript
// defaults (gpt-4.1 / gpt-4.1-mini) when the account exposes them; otherwise it
// probes available models via the SDK and falls back to a sensible choice. If
// probing fails (e.g. not authenticated), it returns the defaults so the file is
// still written and the user can edit it.
func pickModels() (string, string) {
	const (
		defPrimary = "gpt-4.1"
		defMini    = "gpt-4.1-mini"
	)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	client := copilot.NewClient(&copilot.ClientOptions{LogLevel: "error"})
	if err := client.Start(ctx); err != nil {
		return defPrimary, defMini
	}
	defer client.Stop()

	infos, err := client.ListModels(ctx)
	if err != nil || len(infos) == 0 {
		return defPrimary, defMini
	}
	available := make(map[string]bool, len(infos))
	for _, m := range infos {
		available[m.ID] = true
	}
	if available[defPrimary] {
		mini := defMini
		if !available[mini] {
			mini = defPrimary
		}
		return defPrimary, mini
	}

	// gpt-4.1 unavailable: prefer a GPT model, then any non-"auto" model, else "auto".
	primary := ""
	for _, m := range infos {
		if strings.HasPrefix(m.ID, "gpt-") && !strings.Contains(m.ID, "mini") {
			primary = m.ID
			break
		}
	}
	if primary == "" {
		for _, m := range infos {
			if m.ID != "auto" {
				primary = m.ID
				break
			}
		}
	}
	if primary == "" {
		primary = "auto"
	}
	mini := primary
	for _, m := range infos {
		if strings.Contains(m.ID, "mini") {
			mini = m.ID
			break
		}
	}
	return primary, mini
}

func install(manifestJSON []byte, moduleRoot string) ([]string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, fmt.Errorf("cannot determine home directory: %v", err)
	}

	if runtime.GOOS == "windows" {
		return installWindows(manifestJSON, moduleRoot)
	}

	var browserDirs []string
	switch runtime.GOOS {
	case "darwin":
		base := filepath.Join(home, "Library", "Application Support")
		browserDirs = []string{
			filepath.Join(base, "Google", "Chrome"),
			filepath.Join(base, "Chromium"),
			filepath.Join(base, "Microsoft Edge"),
		}
	default: // linux
		base := filepath.Join(home, ".config")
		browserDirs = []string{
			filepath.Join(base, "google-chrome"),
			filepath.Join(base, "chromium"),
			filepath.Join(base, "microsoft-edge"),
		}
	}

	// Install into every browser dir that exists; if none exist, default to the
	// first (Chrome) so a fresh setup still works.
	var existing []string
	for _, d := range browserDirs {
		if info, err := os.Stat(d); err == nil && info.IsDir() {
			existing = append(existing, d)
		}
	}
	if len(existing) == 0 {
		existing = browserDirs[:1]
	}

	var written []string
	for _, browserDir := range existing {
		hostsDir := filepath.Join(browserDir, "NativeMessagingHosts")
		if err := os.MkdirAll(hostsDir, 0o755); err != nil {
			return nil, fmt.Errorf("cannot create %s: %v", hostsDir, err)
		}
		target := filepath.Join(hostsDir, hostName+".json")
		if err := os.WriteFile(target, manifestJSON, 0o644); err != nil {
			return nil, fmt.Errorf("cannot write %s: %v", target, err)
		}
		written = append(written, target)
	}
	return written, nil
}

func installWindows(manifestJSON []byte, moduleRoot string) ([]string, error) {
	manifestPath := filepath.Join(moduleRoot, "bin", hostName+".json")
	if err := os.WriteFile(manifestPath, manifestJSON, 0o644); err != nil {
		return nil, fmt.Errorf("cannot write manifest: %v", err)
	}
	regRoots := []string{
		`HKCU\Software\Google\Chrome\NativeMessagingHosts`,
		`HKCU\Software\Microsoft\Edge\NativeMessagingHosts`,
	}
	var written []string
	for _, root := range regRoots {
		key := root + `\` + hostName
		cmd := exec.Command("reg", "add", key, "/ve", "/t", "REG_SZ", "/d", manifestPath, "/f")
		if err := cmd.Run(); err == nil {
			written = append(written, key)
		}
	}
	if len(written) == 0 {
		return nil, fmt.Errorf("failed to register any native messaging host in the registry")
	}
	return written, nil
}
