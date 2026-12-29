package server

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// agentProcess is the long-lived chat agent subprocess behind a chatBackend.
type agentProcess struct {
	cmd      *exec.Cmd
	stdin    io.WriteCloser
	stdout   io.Reader
	done     chan error
	stderrMu sync.Mutex
	stderr   bytes.Buffer
}

const (
	initialLineBuffer = 1024 * 1024
	maxLineBytes      = 10 * 1024 * 1024
)

// startAgentProcess runs cmd in the directory of the document at path. The
// caller must read stdout.
func startAgentProcess(cmd *exec.Cmd, path string) (*agentProcess, error) {
	cmd.Dir = filepath.Dir(path)
	if info, err := os.Stat(path); err == nil && info.IsDir() {
		cmd.Dir = path
	}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, fmt.Errorf("open stdin: %w", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, fmt.Errorf("open stdout: %w", err)
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return nil, fmt.Errorf("open stderr: %w", err)
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	p := &agentProcess{cmd: cmd, stdin: stdin, stdout: stdout, done: make(chan error, 1)}
	go p.readStderr(stderr)
	go func() {
		p.done <- cmd.Wait()
	}()
	return p, nil
}

func (p *agentProcess) readStderr(r io.Reader) {
	buf := make([]byte, 4096)
	for {
		n, err := r.Read(buf)
		if n > 0 {
			p.stderrMu.Lock()
			_, _ = p.stderr.Write(buf[:n])
			if p.stderr.Len() > 8192 {
				data := p.stderr.Bytes()
				p.stderr.Reset()
				_, _ = p.stderr.Write(data[len(data)-4096:])
			}
			p.stderrMu.Unlock()
		}
		if err != nil {
			return
		}
	}
}

func (p *agentProcess) stderrTail() string {
	p.stderrMu.Lock()
	defer p.stderrMu.Unlock()
	return commandStderr(p.stderr.String())
}

func (p *agentProcess) Close() error {
	_ = p.stdin.Close()
	_ = p.cmd.Process.Kill()
	return nil
}

// resolveBinary returns the path in envVar, or finds name on PATH.
func resolveBinary(envVar, name string) (string, error) {
	if bin := strings.TrimSpace(os.Getenv(envVar)); bin != "" {
		return bin, nil
	}
	bin, err := exec.LookPath(name)
	if err != nil {
		return "", fmt.Errorf("find %s: %w", name, err)
	}
	return bin, nil
}

// scanJSONLines emits each line of r that decodes as an E, skipping the rest.
func scanJSONLines[E any](r io.Reader, emit func(E)) error {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 0, initialLineBuffer), maxLineBytes)
	for scanner.Scan() {
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 {
			continue
		}
		var event E
		if err := json.Unmarshal(line, &event); err != nil {
			continue
		}
		emit(event)
	}
	return scanner.Err()
}

// drainUntil discards events up to the terminal one, giving up after 5s.
func drainUntil[E any](events <-chan E, isTerminal func(E) bool) {
	timer := time.NewTimer(5 * time.Second)
	defer timer.Stop()
	for {
		select {
		case <-timer.C:
			return
		case event, ok := <-events:
			if !ok || isTerminal(event) {
				return
			}
		}
	}
}
