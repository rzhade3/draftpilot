// DraftPilot Chrome Native Messaging host (Go).
//
// Chrome launches this binary on demand (chrome.runtime.connectNative) and
// speaks the native messaging protocol over stdin/stdout. There is no network
// port; the host manifest's allowed_origins pins DraftPilot's extension ID, so
// only the extension can connect.
//
// Wire format: [4-byte length in native byte order][UTF-8 JSON message]
//
//	Request:  { id, type, payload }
//	Response: { id, ok: true, data } | { id, ok: false, error }
//
// This is a single static binary — no Node, nvm, launcher script, or PATH
// dependency. The manifest path points directly at it.
package main

import (
	"bufio"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"unsafe"

	"github.com/rzhade3/draftpilot/server-go/internal/ai"
	"github.com/rzhade3/draftpilot/server-go/internal/app"
	"github.com/rzhade3/draftpilot/server-go/internal/store"
)

// Chrome caps host -> extension messages at 1 MB.
const maxMessageBytes = 1024 * 1024

var nativeOrder = nativeByteOrder()

func nativeByteOrder() binary.ByteOrder {
	var i uint16 = 1
	if (*[2]byte)(unsafe.Pointer(&i))[0] == 1 {
		return binary.LittleEndian
	}
	return binary.BigEndian
}

type request struct {
	ID      json.RawMessage `json:"id"`
	Type    string          `json:"type"`
	Payload json.RawMessage `json:"payload"`
}

type response struct {
	ID    json.RawMessage `json:"id,omitempty"`
	OK    bool            `json:"ok"`
	Data  any             `json:"data,omitempty"`
	Error string          `json:"error,omitempty"`
}

var stdoutMu sync.Mutex

func send(w io.Writer, msg response) {
	data, err := json.Marshal(msg)
	if err != nil {
		data, _ = json.Marshal(response{ID: msg.ID, OK: false, Error: "failed to encode response"})
	}
	if len(data) > maxMessageBytes {
		data, _ = json.Marshal(response{
			ID:    msg.ID,
			OK:    false,
			Error: fmt.Sprintf("Response too large for native messaging (%d bytes > 1 MB limit)", len(data)),
		})
	}
	stdoutMu.Lock()
	defer stdoutMu.Unlock()
	var lenBuf [4]byte
	nativeOrder.PutUint32(lenBuf[:], uint32(len(data)))
	w.Write(lenBuf[:])
	w.Write(data)
}

func dbPath() string {
	if p := os.Getenv("DRAFTPILOT_DB"); p != "" {
		return p
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "draftpilot.db"
	}
	dir := filepath.Join(home, ".draftpilot")
	_ = os.MkdirAll(dir, 0o755)
	return filepath.Join(dir, "draftpilot.db")
}

// augmentPATH ensures common executable install directories are on PATH.
// Chrome launches native messaging hosts with a minimal environment (often just
// /usr/bin:/bin), which can prevent the Copilot CLI — and any tools it spawns —
// from being found. This prepends well-known locations without clobbering any
// PATH Chrome did provide.
func augmentPATH() {
	if runtime.GOOS == "windows" {
		return
	}
	extra := []string{"/opt/homebrew/bin", "/usr/local/bin", "/usr/bin", "/bin"}
	if home, err := os.UserHomeDir(); err == nil {
		extra = append(extra, filepath.Join(home, ".local", "bin"), filepath.Join(home, "bin"))
	}
	existing := filepath.SplitList(os.Getenv("PATH"))
	seen := make(map[string]bool, len(existing)+len(extra))
	var merged []string
	for _, dir := range append(extra, existing...) {
		if dir == "" || seen[dir] {
			continue
		}
		seen[dir] = true
		merged = append(merged, dir)
	}
	os.Setenv("PATH", strings.Join(merged, string(os.PathListSeparator)))
}

func main() {
	augmentPATH()

	st, err := store.Open(dbPath())
	if err != nil {
		fmt.Fprintf(os.Stderr, "failed to open database: %v\n", err)
		os.Exit(1)
	}
	defer st.Close()

	client := ai.New()
	defer client.Stop()

	application := app.New(st, client)
	ctx := context.Background()

	fmt.Fprintln(os.Stderr, "DraftPilot native messaging host (Go) started")

	reader := bufio.NewReader(os.Stdin)
	var wg sync.WaitGroup

	for {
		var lenBuf [4]byte
		if _, err := io.ReadFull(reader, lenBuf[:]); err != nil {
			break // EOF: Chrome closed the port
		}
		length := nativeOrder.Uint32(lenBuf[:])
		body := make([]byte, length)
		if _, err := io.ReadFull(reader, body); err != nil {
			break
		}

		var req request
		if err := json.Unmarshal(body, &req); err != nil {
			send(os.Stdout, response{OK: false, Error: "Malformed JSON message"})
			continue
		}

		// Dispatch concurrently; responses are correlated by id.
		wg.Add(1)
		go func(req request) {
			defer wg.Done()
			handle(ctx, application, req)
		}(req)
	}

	wg.Wait()
}

func handle(ctx context.Context, application *app.App, req request) {
	defer func() {
		if r := recover(); r != nil {
			send(os.Stdout, response{ID: req.ID, OK: false, Error: fmt.Sprintf("internal error: %v", r)})
		}
	}()

	if req.Type == "" {
		send(os.Stdout, response{ID: req.ID, OK: false, Error: "Request is missing a 'type'"})
		return
	}
	data, err := application.Dispatch(ctx, req.Type, req.Payload)
	if err != nil {
		send(os.Stdout, response{ID: req.ID, OK: false, Error: err.Error()})
		return
	}
	send(os.Stdout, response{ID: req.ID, OK: true, Data: data})
}
