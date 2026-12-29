package server

import (
	"bufio"
	"context"
	"strings"
	"testing"
)

func TestReplyReportsStdoutReadError(t *testing.T) {
	tooLong := strings.Repeat("x", maxLineBytes+1)

	pi := &piRPCBackend{agentProcess: &agentProcess{stdin: &bufferWriteCloser{}}, events: make(chan piJSONEvent)}
	claude := &claudeRPCBackend{agentProcess: &agentProcess{stdin: &bufferWriteCloser{}}, events: make(chan claudeJSONEvent)}
	pi.readStdout(strings.NewReader(tooLong))
	claude.readStdout(strings.NewReader(tooLong))

	for name, backend := range map[string]chatBackend{"pi": pi, "claude": claude} {
		t.Run(name, func(t *testing.T) {
			_, err := backend.Reply(context.Background(), "doc.md", "hi", nil)
			if err == nil || !strings.Contains(err.Error(), bufio.ErrTooLong.Error()) {
				t.Fatalf("Reply error = %v, want it to include %q", err, bufio.ErrTooLong)
			}
		})
	}
}
