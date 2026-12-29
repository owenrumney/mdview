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
	"time"
)

// piRPCBackend keeps one `pi` process alive across messages, which avoids
// startup cost per message and preserves turn context.
type piRPCBackend struct {
	sessionDir string
	*agentProcess
	events chan piJSONEvent
	mu     sync.Mutex
	// readErr is set before events is closed, so read it only after that.
	readErr error
}

// piReply accumulates the events of one Pi turn into its reply text.
type piReply struct {
	id            string
	deltas        strings.Builder
	lastAssistant string
}

func newPiRPCBackend(ctx context.Context, path string) (*piRPCBackend, error) {
	bin, err := resolveBinary("MDVIEW_PI_BIN", "pi")
	if err != nil {
		return nil, err
	}
	sessionDir, err := os.MkdirTemp("", "mdview-pi-")
	if err != nil {
		return nil, fmt.Errorf("create pi session dir: %w", err)
	}
	cmd := exec.CommandContext(ctx, bin, "--mode", "rpc", "--session-dir", sessionDir, "--append-system-prompt", mdviewSystemPrompt(path)) // #nosec G204,G702 -- pi binary is resolved from PATH/env by user request.
	process, err := startAgentProcess(cmd, path)
	if err != nil {
		_ = os.RemoveAll(sessionDir)
		return nil, fmt.Errorf("start pi: %w", err)
	}
	backend := &piRPCBackend{sessionDir: sessionDir, agentProcess: process, events: make(chan piJSONEvent, 64)}
	go backend.readStdout(process.stdout)
	return backend, nil
}

func (b *piRPCBackend) readStdout(r io.Reader) {
	defer close(b.events)
	b.readErr = scanJSONLines(r, func(event piJSONEvent) { b.events <- event })
}

func (b *piRPCBackend) Reply(ctx context.Context, path, message string, selection *chatSelection) (string, error) {
	b.mu.Lock()
	defer b.mu.Unlock()

	id := fmt.Sprintf("mdview-%d", time.Now().UnixNano())
	payload, err := json.Marshal(map[string]any{
		"id":      id,
		"type":    "prompt",
		"message": mdviewPrompt(path, message, selection),
	})
	if err != nil {
		return "", err
	}
	payload = append(payload, '\n')
	if _, err := b.stdin.Write(payload); err != nil {
		return "", fmt.Errorf("send prompt to pi rpc: %w%s", err, b.stderrTail())
	}

	reply := piReply{id: id}
	for {
		select {
		case <-ctx.Done():
			b.abortAndDrain()
			return "", ctx.Err()
		case err := <-b.done:
			if err != nil {
				return "", fmt.Errorf("pi rpc exited: %w%s", err, b.stderrTail())
			}
			return "", fmt.Errorf("pi rpc exited%s", b.stderrTail())
		case event, ok := <-b.events:
			if !ok {
				if b.readErr != nil {
					return "", fmt.Errorf("pi rpc closed: %w%s", b.readErr, b.stderrTail())
				}
				return "", fmt.Errorf("pi rpc closed%s", b.stderrTail())
			}
			if text, done, err := reply.handle(event); done {
				return text, err
			}
		}
	}
}

// handle folds one event into the reply; done reports that the turn is over.
func (r *piReply) handle(event piJSONEvent) (text string, done bool, err error) {
	if event.Type == "response" && event.ID == r.id && !event.Success {
		if event.Error != "" {
			return "", true, errors.New(event.Error)
		}
		return "", true, errors.New("pi rejected prompt")
	}
	if event.AssistantMessageEvent != nil && event.AssistantMessageEvent.Type == "text_delta" {
		r.deltas.WriteString(event.AssistantMessageEvent.Delta)
		return "", false, nil
	}
	switch event.Type {
	case "message_end":
		if event.Message.Role == "assistant" {
			if text := piContentText(event.Message.Content); text != "" {
				r.lastAssistant = text
			}
		}
	case "agent_end":
		text, err := r.finalText(event.Messages)
		return text, true, err
	}
	return "", false, nil
}

func (r *piReply) finalText(messages []piAgentMessage) (string, error) {
	if text := strings.TrimSpace(r.deltas.String()); text != "" {
		return text, nil
	}
	if text := lastPiAssistantText(messages); text != "" {
		return text, nil
	}
	if text := strings.TrimSpace(r.lastAssistant); text != "" {
		return text, nil
	}
	return "", errors.New("pi completed without assistant text")
}

func (b *piRPCBackend) abortAndDrain() {
	_, _ = b.stdin.Write([]byte(`{"type":"abort"}` + "\n"))
	drainUntil(b.events, func(event piJSONEvent) bool { return event.Type == "agent_end" })
}

func (b *piRPCBackend) Close() error {
	err := b.agentProcess.Close()
	_ = os.RemoveAll(b.sessionDir)
	return err
}

func mdviewSystemPrompt(path string) string {
	return fmt.Sprintf("You are assisting from an mdview browser chat sidebar for the Markdown document %s. The browser live-reloads this file. If the user asks for document changes, edit this Markdown file directly. Keep replies concise and focused on the document.", path)
}

func mdviewPrompt(path, message string, selection *chatSelection) string {
	parts := []string{"mdview document: " + path}
	if selection != nil && strings.TrimSpace(selection.Text) != "" {
		detail := "The user selected this rendered text"
		if selection.Anchor != "" {
			detail += " under heading: " + selection.Anchor
		}
		if selection.URL != "" {
			detail += " (" + selection.URL + ")"
		}
		parts = append(parts, detail+":\n\n~~~\n"+selection.Text+"\n~~~")
	}
	parts = append(parts, "User message:\n"+message)
	return strings.Join(parts, "\n\n")
}

type piJSONEvent struct {
	ID                    string                 `json:"id,omitempty"`
	Type                  string                 `json:"type"`
	Success               bool                   `json:"success,omitempty"`
	Error                 string                 `json:"error,omitempty"`
	AssistantMessageEvent *assistantMessageEvent `json:"assistantMessageEvent,omitempty"`
	Message               piAgentMessage         `json:"message,omitempty"`
	Messages              []piAgentMessage       `json:"messages,omitempty"`
}

type assistantMessageEvent struct {
	Type  string `json:"type"`
	Delta string `json:"delta,omitempty"`
}

type piAgentMessage struct {
	Role    string          `json:"role"`
	Content json.RawMessage `json:"content"`
}

func lastPiAssistantText(messages []piAgentMessage) string {
	for i := len(messages) - 1; i >= 0; i-- {
		if messages[i].Role != "assistant" {
			continue
		}
		if text := piContentText(messages[i].Content); text != "" {
			return text
		}
	}
	return ""
}

func piContentText(raw json.RawMessage) string {
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return s
	}
	var blocks []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if err := json.Unmarshal(raw, &blocks); err != nil {
		return ""
	}
	var out strings.Builder
	for _, block := range blocks {
		if block.Type == "text" && block.Text != "" {
			out.WriteString(block.Text)
		}
	}
	return out.String()
}
