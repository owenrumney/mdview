package server

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
)

// watchtowerBackend runs one `watchtower chat prompt` per message against a
// managed session, so there is no process to keep alive.
type watchtowerBackend struct {
	session string
}

func (b watchtowerBackend) Reply(ctx context.Context, path, message string, selection *chatSelection) (string, error) {
	if b.session == "" {
		return "", errors.New("watchtower chat requires --chat-session")
	}
	bin, err := resolveBinary("MDVIEW_WATCHTOWER_BIN", "watchtower")
	if err != nil {
		return "", err
	}
	args := []string{"chat", "prompt", "--session", b.session, "--file", path}
	if selection != nil && strings.TrimSpace(selection.Text) != "" {
		args = append(args, "--selection", selection.Text)
		if selection.Anchor != "" {
			args = append(args, "--selection-anchor", selection.Anchor)
		}
		if selection.URL != "" {
			args = append(args, "--selection-url", selection.URL)
		}
	}
	cmd := exec.CommandContext(ctx, bin, args...) // #nosec G204,G702 -- watchtower binary is resolved from PATH/env by user request.
	cmd.Stdin = strings.NewReader(message)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("watchtower chat failed: %w%s", err, commandStderr(stderr.String()))
	}
	reply := strings.TrimSpace(stdout.String())
	if reply == "" {
		return "", errors.New("watchtower chat returned an empty response")
	}
	return reply, nil
}

func (watchtowerBackend) Close() error { return nil }
