package server

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/fsnotify/fsnotify"

	"github.com/owenrumney/mdview/internal/browser"
	"github.com/owenrumney/mdview/render"
)

// Chat agents accepted in render.Options.ChatAgent.
const (
	AgentPi         = "pi"
	AgentClaude     = "claude"
	AgentWatchtower = "watchtower"
)

func Run(ctx context.Context, path string, opts render.Options) error {
	abs, err := filepath.Abs(path)
	if err != nil {
		return fmt.Errorf("resolve path: %w", err)
	}
	info, err := os.Stat(abs)
	if err != nil {
		return fmt.Errorf("stat %s: %w", abs, err)
	}
	doc := servedDocument{root: abs, dir: info.IsDir()}
	if doc.dir {
		opts.Contents = true
		doc.files, err = markdownFiles(abs)
		if err != nil {
			return err
		}
		if len(doc.files) == 0 {
			return fmt.Errorf("directory %s contains no markdown files", abs)
		}
	}

	hub := newReloadHub()
	chatToken := ""
	if opts.Chat {
		chatToken, err = newChatToken()
		if err != nil {
			return err
		}
	}
	backend, err := newChatBackend(ctx, abs, opts)
	if err != nil {
		return err
	}
	if backend != nil {
		defer func() { _ = backend.Close() }()
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/", handleIndex(doc, chatToken, opts))
	mux.HandleFunc("/document", handleDocument(doc, opts))
	mux.HandleFunc("/assets/mermaid.min.js", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		_, _ = w.Write(render.MermaidJS)
	})
	mux.HandleFunc("/events", hub.handleSSE)
	if opts.Chat {
		mux.HandleFunc("/chat", handleChat(doc, chatToken, opts, backend))
	}

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return fmt.Errorf("listen: %w", err)
	}
	url := "http://" + listener.Addr().String()

	srv := &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
	}

	watcher, watchTarget, err := startWatcher(doc)
	if err != nil {
		return err
	}
	defer func() { _ = watcher.Close() }()

	go watchLoop(ctx, watcher, watchTarget, hub)

	// Closing the tab does not end the process, so exit when idle.
	ctx, stopIdle := context.WithCancel(ctx)
	defer stopIdle()
	go watchIdle(ctx, hub, opts.Idle, stopIdle)

	serverErr := make(chan error, 1)
	go func() {
		err := srv.Serve(listener)
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			serverErr <- err
			return
		}
		serverErr <- nil
	}()

	slog.Info("mdview live", "url", url, "file", abs)
	if err := browser.Open(url); err != nil {
		slog.Warn("could not open browser", "err", err)
	}

	select {
	case <-ctx.Done():
	case err := <-serverErr:
		if err != nil {
			return fmt.Errorf("serve: %w", err)
		}
	}

	slog.Info("shutting down")
	hub.close()
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil && !errors.Is(err, context.DeadlineExceeded) {
		return fmt.Errorf("shut down server: %w", err)
	}
	return nil
}

// newChatBackend returns nil when chat is off.
func newChatBackend(ctx context.Context, path string, opts render.Options) (chatBackend, error) {
	if !opts.Chat {
		return nil, nil
	}
	switch opts.ChatAgent {
	case AgentPi:
		return newPiRPCBackend(ctx, path)
	case AgentClaude:
		return newClaudeRPCBackend(ctx, path, opts.ChatSession)
	case AgentWatchtower:
		return watchtowerBackend{session: opts.ChatSession}, nil
	}
	return nil, fmt.Errorf("unknown chat agent %q", opts.ChatAgent)
}

func handleIndex(doc servedDocument, chatToken string, opts render.Options) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			http.NotFound(w, r)
			return
		}
		reqDoc, err := doc.withFreshFiles()
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		current := ""
		if reqDoc.dir {
			if file := r.URL.Query().Get("file"); file != "" {
				if _, current, err = reqDoc.selectedFile(file); err != nil {
					http.Error(w, err.Error(), http.StatusBadRequest)
					return
				}
			}
		} else {
			current = filepath.Base(reqDoc.root)
		}
		reqOpts := opts
		reqOpts.WatchMode = true
		reqOpts.ChatToken = chatToken
		reqOpts.CurrentFile = current
		reqOpts.DirFiles = reqDoc.fileTree(current)
		var body []byte
		if reqDoc.dir {
			body, err = render.Shell(filepath.Base(reqDoc.root), reqOpts)
		} else {
			body, err = render.File(reqDoc.root, reqOpts)
		}
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		_, _ = w.Write(body)
	}
}

func handleDocument(doc servedDocument, opts render.Options) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !doc.dir {
			http.NotFound(w, r)
			return
		}
		reqDoc, err := doc.withFreshFiles()
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		selected, current, err := reqDoc.selectedFile(r.URL.Query().Get("file"))
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		reqOpts := opts
		reqOpts.CurrentFile = current
		rendered, err := render.Document(selected, reqOpts)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		_ = json.NewEncoder(w).Encode(documentResponse{File: current, Title: rendered.Title, Body: string(rendered.Body), TOC: rendered.TOC})
	}
}

// startWatcher returns the watcher and the single file to filter events on,
// which is empty when doc is a directory.
func startWatcher(doc servedDocument) (*fsnotify.Watcher, string, error) {
	watcher, err := fsnotify.NewWatcher()
	if err != nil {
		return nil, "", fmt.Errorf("fsnotify: %w", err)
	}
	if doc.dir {
		if err := watchDirs(watcher, doc.root); err != nil {
			_ = watcher.Close()
			return nil, "", err
		}
		return watcher, "", nil
	}
	if err := watcher.Add(doc.root); err != nil {
		_ = watcher.Close()
		return nil, "", fmt.Errorf("watch file: %w", err)
	}
	if err := watcher.Add(filepath.Dir(doc.root)); err != nil {
		_ = watcher.Close()
		return nil, "", fmt.Errorf("watch dir: %w", err)
	}
	return watcher, doc.root, nil
}

type servedDocument struct {
	root  string
	dir   bool
	files []string
}

func (d servedDocument) withFreshFiles() (servedDocument, error) {
	if !d.dir {
		return d, nil
	}
	files, err := markdownFiles(d.root)
	if err != nil {
		return d, err
	}
	d.files = files
	return d, nil
}

func (d servedDocument) selectedFile(name string) (string, string, error) {
	if !d.dir {
		return d.root, filepath.Base(d.root), nil
	}
	name = cleanRelativeFile(name)
	if name == "" {
		return "", "", errors.New("file is required")
	}
	for _, file := range d.files {
		if file == name {
			return filepath.Join(d.root, filepath.FromSlash(name)), name, nil
		}
	}
	return "", "", fmt.Errorf("unknown markdown file %q", name)
}

func (d servedDocument) fileTree(current string) []render.FileEntry {
	if !d.dir {
		return nil
	}
	return buildFileTree(d.files, current)
}

func cleanRelativeFile(name string) string {
	name = strings.TrimSpace(strings.ReplaceAll(name, "\\", "/"))
	if name == "" {
		return ""
	}
	name = path.Clean(name)
	if name == "." || strings.HasPrefix(name, "../") || strings.HasPrefix(name, "/") {
		return ""
	}
	return name
}

func buildFileTree(files []string, current string) []render.FileEntry {
	root := &fileNode{children: map[string]*fileNode{}}
	for _, file := range files {
		parts := strings.Split(file, "/")
		parent := root
		for i, part := range parts {
			if part == "" {
				continue
			}
			isFile := i == len(parts)-1
			if isFile {
				parent.children[part] = &fileNode{entry: render.FileEntry{Name: part, Path: file, Selected: file == current}}
				continue
			}
			child := parent.children[part]
			if child == nil {
				child = &fileNode{entry: render.FileEntry{Name: part, Dir: true}, children: map[string]*fileNode{}}
				parent.children[part] = child
			}
			parent = child
		}
	}
	return root.sortedEntries()
}

type fileNode struct {
	entry    render.FileEntry
	children map[string]*fileNode
}

// sortedEntries lists directories first, then files, each case-insensitively.
func (n *fileNode) sortedEntries() []render.FileEntry {
	keys := make([]string, 0, len(n.children))
	for key := range n.children {
		keys = append(keys, key)
	}
	slices.SortFunc(keys, func(a, b string) int {
		ad := n.children[a].entry.Dir
		bd := n.children[b].entry.Dir
		if ad != bd {
			if ad {
				return -1
			}
			return 1
		}
		return strings.Compare(strings.ToLower(a), strings.ToLower(b))
	})
	out := make([]render.FileEntry, 0, len(keys))
	for _, key := range keys {
		child := n.children[key]
		entry := child.entry
		if entry.Dir {
			entry.Children = child.sortedEntries()
		}
		out = append(out, entry)
	}
	return out
}

func markdownFiles(dir string) ([]string, error) {
	var files []string
	err := filepath.WalkDir(dir, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			return nil
		}
		if !isMarkdownPath(path) {
			return nil
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		files = append(files, filepath.ToSlash(rel))
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("walk dir %s: %w", dir, err)
	}
	slices.SortFunc(files, func(a, b string) int {
		return strings.Compare(strings.ToLower(a), strings.ToLower(b))
	})
	return files, nil
}

func newChatToken() (string, error) {
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("generate chat token: %w", err)
	}
	return hex.EncodeToString(b[:]), nil
}

type documentResponse struct {
	File  string            `json:"file"`
	Title string            `json:"title"`
	Body  string            `json:"body"`
	TOC   []render.TOCEntry `json:"toc"`
}

type chatRequest struct {
	Message   string         `json:"message"`
	Selection *chatSelection `json:"selection,omitempty"`
	File      string         `json:"file,omitempty"`
}

type chatSelection struct {
	Text   string `json:"text"`
	Anchor string `json:"anchor,omitempty"`
	URL    string `json:"url,omitempty"`
}

type chatResponse struct {
	Reply     string `json:"reply"`
	ReplyHTML string `json:"replyHtml,omitempty"`
}

type chatBackend interface {
	Reply(ctx context.Context, path, message string, selection *chatSelection) (string, error)
	Close() error
}

func handleChat(doc servedDocument, token string, opts render.Options, backend chatBackend) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		if token == "" || r.Header.Get("X-Mdview-Token") != token {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}

		req, err := decodeChatRequest(w, r)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}

		reqDoc, err := doc.withFreshFiles()
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		path, _, err := reqDoc.selectedFile(req.File)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		reply, err := backend.Reply(r.Context(), path, req.Message, req.Selection)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}

		replyHTML := ""
		chatRenderOpts := render.Options{Theme: opts.Theme}
		if html, err := render.Markdown([]byte(reply), chatRenderOpts); err == nil {
			replyHTML = string(html)
		}

		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		_ = json.NewEncoder(w).Encode(chatResponse{Reply: reply, ReplyHTML: replyHTML})
	}
}

func decodeChatRequest(w http.ResponseWriter, r *http.Request) (chatRequest, error) {
	r.Body = http.MaxBytesReader(w, r.Body, 256*1024)
	defer func() { _ = r.Body.Close() }()
	var req chatRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		return chatRequest{}, errors.New("invalid json")
	}
	if req.Message == "" {
		return chatRequest{}, errors.New("message is required")
	}
	return req, nil
}

func commandStderr(stderr string) string {
	stderr = strings.TrimSpace(stderr)
	if stderr == "" {
		return ""
	}
	if len(stderr) > 4000 {
		stderr = stderr[len(stderr)-4000:]
	}
	return "\nstderr:\n" + stderr
}

func isMarkdownPath(path string) bool {
	ext := strings.ToLower(filepath.Ext(path))
	return ext == ".md" || ext == ".markdown"
}

func watchDirs(w *fsnotify.Watcher, root string) error {
	err := filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !entry.IsDir() {
			return nil
		}
		if err := w.Add(path); err != nil {
			return fmt.Errorf("watch dir %s: %w", path, err)
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("walk dir %s: %w", root, err)
	}
	return nil
}

// idleCheck is how often an unwatched mdview notices it has been left.
const idleCheck = 30 * time.Second

// idleGrace is the shortest a watch-mode run will ever live. Opening a browser
// takes a moment, and exiting before it connects would look like a crash.
var idleGrace = 15 * time.Second

// watchIdle ends the process once no browser has been attached for idle. A
// zero idle keeps it up, for a terminal you are sitting in front of.
func watchIdle(ctx context.Context, hub *reloadHub, idle time.Duration, stop context.CancelFunc) {
	if idle <= 0 {
		return
	}

	// Check often enough that the answer is not stale by most of the window:
	// a 30s poll against --idle 1m means anything from one to two minutes.
	every := idleCheck
	if idle < every {
		every = idle
	}
	if every < time.Millisecond {
		every = time.Millisecond
	}

	ticker := time.NewTicker(every)
	defer ticker.Stop()

	// Measured from the last time anyone was watching, or from startup if
	// nobody ever has.
	started := time.Now()
	lastSeen := started

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if hub.attached() > 0 {
				lastSeen = time.Now()
				continue
			}
			// A floor on the whole lifetime as well, so a browser that is slow
			// to open is not raced by a short --idle.
			if time.Since(started) < idleGrace {
				continue
			}
			if quiet := time.Since(lastSeen); quiet >= idle {
				slog.Info("no browser attached, shutting down", "for", quiet.Round(time.Second))
				stop()
				return
			}
		}
	}
}

func watchLoop(ctx context.Context, w *fsnotify.Watcher, target string, hub *reloadHub) {
	reload := debouncer{delay: 80 * time.Millisecond, fn: func() {
		n := hub.broadcast()
		slog.Info("reload", "file", target, "clients", n)
	}}
	for {
		select {
		case <-ctx.Done():
			return
		case ev, ok := <-w.Events:
			if !ok {
				return
			}
			if shouldReload(w, target, ev) {
				reload.trigger()
			}
		case err, ok := <-w.Errors:
			if !ok {
				return
			}
			slog.Warn("watcher error", "err", err)
		}
	}
}

// shouldReload reports whether ev affects the served document. It also re-adds
// a replaced target file and starts watching newly created directories.
func shouldReload(w *fsnotify.Watcher, target string, ev fsnotify.Event) bool {
	if target != "" {
		if filepath.Clean(ev.Name) != target {
			return false
		}
		if ev.Has(fsnotify.Remove) || ev.Has(fsnotify.Rename) {
			time.AfterFunc(50*time.Millisecond, func() { _ = w.Add(target) })
		}
		return true
	}
	if ev.Has(fsnotify.Create) {
		if info, err := os.Stat(ev.Name); err == nil && info.IsDir() {
			_ = watchDirs(w, ev.Name)
			return true
		}
	}
	return isMarkdownPath(ev.Name)
}

// debouncer runs fn once, delay after the first trigger in a burst.
type debouncer struct {
	delay   time.Duration
	fn      func()
	mu      sync.Mutex
	pending bool
}

func (d *debouncer) trigger() {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.pending {
		return
	}
	d.pending = true
	time.AfterFunc(d.delay, func() {
		d.mu.Lock()
		d.pending = false
		d.mu.Unlock()
		d.fn()
	})
}

type reloadHub struct {
	mu      sync.Mutex
	clients map[chan struct{}]struct{}
	done    chan struct{}
}

func newReloadHub() *reloadHub {
	return &reloadHub{
		clients: make(map[chan struct{}]struct{}),
		done:    make(chan struct{}),
	}
}

func (h *reloadHub) close() {
	h.mu.Lock()
	defer h.mu.Unlock()
	select {
	case <-h.done:
		return
	default:
		close(h.done)
	}
}

func (h *reloadHub) subscribe() chan struct{} {
	ch := make(chan struct{}, 1)
	h.mu.Lock()
	h.clients[ch] = struct{}{}
	h.mu.Unlock()
	return ch
}

func (h *reloadHub) unsubscribe(ch chan struct{}) {
	h.mu.Lock()
	delete(h.clients, ch)
	h.mu.Unlock()
	close(ch)
}

// attached is how many browsers are listening. A tab that has gone takes its
// SSE connection with it, so this is what "somebody is watching" means.
func (h *reloadHub) attached() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.clients)
}

func (h *reloadHub) broadcast() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	for ch := range h.clients {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
	return len(h.clients)
}

func (h *reloadHub) handleSSE(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")

	ch := h.subscribe()
	defer h.unsubscribe(ch)

	_, _ = fmt.Fprint(w, ": connected\n\n")
	flusher.Flush()

	keepalive := time.NewTicker(20 * time.Second)
	defer keepalive.Stop()

	for {
		select {
		case <-r.Context().Done():
			return
		case <-h.done:
			return
		case <-ch:
			_, _ = fmt.Fprint(w, "event: reload\ndata: 1\n\n")
			flusher.Flush()
		case <-keepalive.C:
			_, _ = fmt.Fprint(w, ": keepalive\n\n")
			flusher.Flush()
		}
	}
}
