package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"
)

// claudeRPCBackend keeps one `claude` process alive across messages, which
// avoids startup cost per message and preserves turn context.
type claudeRPCBackend struct {
	*agentProcess
	events chan claudeJSONEvent
	mu     sync.Mutex
	// readErr is set before events is closed, so read it only after that.
	readErr error
}

func newClaudeRPCBackend(ctx context.Context, path, session string) (*claudeRPCBackend, error) {
	bin, err := resolveBinary("MDVIEW_CLAUDE_BIN", "claude")
	if err != nil {
		return nil, err
	}
	args := []string{
		"-p",
		"--input-format", "stream-json",
		"--output-format", "stream-json",
		"--verbose", // required by Claude Code when --print uses stream-json output
		"--append-system-prompt", mdviewSystemPrompt(path),
	}
	if session != "" {
		args = append(args, "--resume", session)
	}
	cmd := exec.CommandContext(ctx, bin, args...) // #nosec G204,G702 -- claude binary is resolved from PATH/env by user request.
	cmd.Env = withoutAnthropicKeys(os.Environ())
	process, err := startAgentProcess(cmd, path)
	if err != nil {
		return nil, fmt.Errorf("start claude: %w", err)
	}
	backend := &claudeRPCBackend{agentProcess: process, events: make(chan claudeJSONEvent, 64)}
	go backend.readStdout(process.stdout)
	return backend, nil
}

func (b *claudeRPCBackend) readStdout(r io.Reader) {
	defer close(b.events)
	b.readErr = scanJSONLines(r, func(event claudeJSONEvent) { b.events <- event })
}

func (b *claudeRPCBackend) Reply(ctx context.Context, path, message string, selection *chatSelection) (string, error) {
	b.mu.Lock()
	defer b.mu.Unlock()

	payload, err := json.Marshal(map[string]any{
		"type": "user",
		"message": map[string]any{
			"role":    "user",
			"content": mdviewPrompt(path, message, selection),
		},
	})
	if err != nil {
		return "", err
	}
	payload = append(payload, '\n')
	if _, err := b.stdin.Write(payload); err != nil {
		return "", fmt.Errorf("send prompt to claude: %w%s", err, b.stderrTail())
	}

	// Turns are serialized by b.mu, so the next "result" event is this turn's.
	for {
		select {
		case <-ctx.Done():
			b.abortAndDrain()
			return "", ctx.Err()
		case err := <-b.done:
			if err != nil {
				return "", fmt.Errorf("claude exited: %w%s", err, b.stderrTail())
			}
			return "", fmt.Errorf("claude exited%s", b.stderrTail())
		case event, ok := <-b.events:
			if !ok {
				if b.readErr != nil {
					return "", fmt.Errorf("claude closed: %w%s", b.readErr, b.stderrTail())
				}
				return "", fmt.Errorf("claude closed%s", b.stderrTail())
			}
			if event.Type != "result" {
				continue
			}
			return claudeResultText(event)
		}
	}
}

func (b *claudeRPCBackend) abortAndDrain() {
	_, _ = b.stdin.Write([]byte(`{"type":"control_request","request_id":"mdview-abort","request":{"subtype":"interrupt"}}` + "\n"))
	drainUntil(b.events, func(event claudeJSONEvent) bool { return event.Type == "result" })
}

func claudeResultText(event claudeJSONEvent) (string, error) {
	text := strings.TrimSpace(event.Result)
	switch {
	case event.IsError && text != "":
		return "", errors.New(text)
	case event.IsError && event.Subtype != "":
		return "", fmt.Errorf("claude turn failed: %s", event.Subtype)
	case event.IsError:
		return "", errors.New("claude turn failed")
	case text == "":
		return "", errors.New("claude completed without assistant text")
	}
	return text, nil
}

// withoutAnthropicKeys drops the API credentials from env, which would switch
// claude from the user's subscription login to API billing.
func withoutAnthropicKeys(env []string) []string {
	out := env[:0:0]
	for _, kv := range env {
		key, _, _ := strings.Cut(kv, "=")
		switch key {
		case "ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN":
			continue
		}
		out = append(out, kv)
	}
	return out
}

type claudeJSONEvent struct {
	Type    string `json:"type"`
	Subtype string `json:"subtype,omitempty"`
	IsError bool   `json:"is_error,omitempty"`
	Result  string `json:"result,omitempty"`
}
