package main

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"github.com/owenrumney/mdview/internal/browser"
	"github.com/owenrumney/mdview/internal/pdf"
	"github.com/owenrumney/mdview/internal/server"
	"github.com/owenrumney/mdview/render"
)

type cliFlags struct {
	watch       bool
	light       bool
	unsafe      bool
	pdf         bool
	html        bool
	force       bool
	contents    bool
	chat        bool
	chatAgent   string
	chatSession string
	idle        time.Duration
}

var (
	version     = "dev"
	commit      = "none"
	date        = "unknown"
	openBrowser = browser.Open
)

func main() {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err := newRootCmd().ExecuteContext(ctx)
	cancel()
	if err != nil {
		os.Exit(1)
	}
}

func newRootCmd() *cobra.Command {
	var flags cliFlags

	cmd := &cobra.Command{
		Use:   "mdview <file-or-directory>",
		Short: "Render markdown in your browser (GFM + Mermaid + syntax highlighting)",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			path := args[0]
			info, err := ensureInputPath(cmd, path)
			if err != nil {
				return err
			}
			opts, err := flags.validate(info.IsDir())
			if err != nil {
				return err
			}
			switch {
			case flags.watch:
				return server.Run(cmd.Context(), path, opts)
			case flags.pdf:
				return runPDF(cmd.Context(), path, opts, flags.force)
			case flags.html:
				return runHTML(path, opts, flags.force)
			}
			return runOnce(path, opts)
		},
	}
	cmd.Flags().BoolVarP(&flags.watch, "watch", "w", false, "watch the file and reload the browser on changes")
	cmd.Flags().BoolVarP(&flags.light, "light", "l", false, "render in light mode (default is dark)")
	cmd.Flags().BoolVar(&flags.unsafe, "unsafe", false, "allow raw HTML in markdown and relaxed mermaid security (only use on trusted files)")
	cmd.Flags().BoolVar(&flags.pdf, "pdf", false, "render to PDF (requires Chrome/Chromium/Edge/Brave) and open it")
	cmd.Flags().BoolVar(&flags.html, "html", false, "render to HTML next to the input file and open it")
	cmd.Flags().BoolVar(&flags.force, "force", false, "overwrite an existing output file when using --pdf or --html")
	cmd.Flags().BoolVarP(&flags.contents, "contents", "c", false, "show a table-of-contents sidebar with header links")
	cmd.Flags().BoolVar(&flags.chat, "chat", false, "show an experimental document chat sidebar and imply watch mode")
	cmd.Flags().StringVar(&flags.chatAgent, "chat-agent", "", "chat backend to use with --chat: pi (default), claude, or watchtower (experimental)")
	cmd.Flags().StringVar(&flags.chatSession, "chat-session", "", "existing session id to resume; for --chat-agent claude it maps to claude --resume, for watchtower to --session (experimental)")
	cmd.Flags().DurationVar(&flags.idle, "idle", 30*time.Minute,
		"in watch mode, exit after this long with no browser attached (0 to stay up)")
	cmd.MarkFlagsMutuallyExclusive("watch", "pdf", "html")
	cmd.Version = fmt.Sprintf("%s (commit %s, built %s)", version, commit, date)
	cmd.SilenceUsage = true
	return cmd
}

// validate rejects conflicting flags and returns the render options. It turns
// on watch and contents where the input or another flag implies them.
func (f *cliFlags) validate(isDir bool) (render.Options, error) {
	outputMode := f.pdf || f.html
	if isDir {
		if outputMode {
			return render.Options{}, fmt.Errorf("directory input cannot be used with --pdf or --html")
		}
		f.watch = true
		f.contents = true
	}
	if f.chat {
		if outputMode {
			return render.Options{}, fmt.Errorf("--chat cannot be used with --pdf or --html")
		}
		f.watch = true
		switch f.chatAgent {
		case "":
			f.chatAgent = server.AgentPi
		case server.AgentPi, server.AgentClaude, server.AgentWatchtower:
		default:
			return render.Options{}, fmt.Errorf("unknown --chat-agent %q: use pi, claude or watchtower", f.chatAgent)
		}
	} else if f.chatAgent != "" || f.chatSession != "" {
		return render.Options{}, fmt.Errorf("--chat-agent and --chat-session require --chat")
	}
	theme := render.ThemeDark
	if f.light || f.pdf {
		theme = render.ThemeLight
	}
	return render.Options{
		Theme: theme, Unsafe: f.unsafe, Contents: f.contents,
		Chat: f.chat, ChatAgent: f.chatAgent, ChatSession: f.chatSession,
		Idle: f.idle,
	}, nil
}

func ensureInputPath(cmd *cobra.Command, path string) (os.FileInfo, error) {
	info, err := os.Stat(path)
	if err == nil {
		return info, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("stat %s: %w", path, err)
	}

	create, err := confirmCreateInputFile(cmd, path)
	if err != nil {
		return nil, err
	}
	if !create {
		return nil, fmt.Errorf("file %s does not exist", path)
	}
	if err := createInputFile(path); err != nil {
		return nil, err
	}
	info, err = os.Stat(path)
	if err != nil {
		return nil, fmt.Errorf("stat %s: %w", path, err)
	}
	return info, nil
}

func confirmCreateInputFile(cmd *cobra.Command, path string) (bool, error) {
	_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "%s does not exist. Create it? [y/N] ", path)
	answer, err := bufio.NewReader(cmd.InOrStdin()).ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return false, fmt.Errorf("read confirmation: %w", err)
	}
	answer = strings.ToLower(strings.TrimSpace(answer))
	return answer == "y" || answer == "yes", nil
}

func createInputFile(path string) error {
	dir := filepath.Dir(path)
	if dir != "." && dir != "" {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return fmt.Errorf("create parent directory %s: %w", dir, err)
		}
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600) // #nosec G304 -- path is an intentional CLI input path
	if err != nil {
		return fmt.Errorf("create %s: %w", path, err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("close %s: %w", path, err)
	}
	return nil
}

func runOnce(path string, opts render.Options) error {
	out, err := renderToTemp(path, opts)
	if err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "rendered %s\n", out)
	return openFile(out)
}

func runPDF(ctx context.Context, path string, opts render.Options, force bool) error {
	pdfPath := pdfOutputPath(path)
	if err := checkOutputPath(pdfPath, force); err != nil {
		return err
	}
	htmlPath, err := renderToTemp(path, opts)
	if err != nil {
		return err
	}
	tmpPDFPath, cleanup, err := tempOutputPath("out.pdf")
	if err != nil {
		return err
	}
	defer cleanup()
	if err := pdf.Generate(ctx, htmlPath, tmpPDFPath); err != nil {
		return err
	}
	if err := copyOutputFile(tmpPDFPath, pdfPath, force); err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "wrote %s\n", pdfPath)
	return openFile(pdfPath)
}

func runHTML(path string, opts render.Options, force bool) error {
	htmlPath := htmlOutputPath(path)
	if err := checkOutputPath(htmlPath, force); err != nil {
		return err
	}
	html, err := render.File(path, opts)
	if err != nil {
		return err
	}
	if err := writeOutputFile(htmlPath, bytes.NewReader(html), force); err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "wrote %s\n", htmlPath)
	return openFile(htmlPath)
}

// renderToTemp renders path to its temp HTML file and returns where that is.
func renderToTemp(path string, opts render.Options) (string, error) {
	html, err := render.File(path, opts)
	if err != nil {
		return "", err
	}
	out, err := render.TempFilePath(path)
	if err != nil {
		return "", err
	}
	if err := writeOutputFile(out, bytes.NewReader(html), true); err != nil {
		return "", err
	}
	return out, nil
}

func pdfOutputPath(source string) string {
	return outputPath(source, ".pdf")
}

func htmlOutputPath(source string) string {
	return outputPath(source, ".html")
}

func outputPath(source, newExt string) string {
	dir := filepath.Dir(source)
	base := filepath.Base(source)
	ext := filepath.Ext(base)
	name := base[:len(base)-len(ext)] + newExt
	return filepath.Join(dir, name)
}

func openFile(path string) error {
	absPath, err := filepath.Abs(path)
	if err != nil {
		return fmt.Errorf("resolve open path %s: %w", path, err)
	}
	return openBrowser(absPath)
}

func tempOutputPath(name string) (string, func(), error) {
	dir, err := os.MkdirTemp("", "mdview-")
	if err != nil {
		return "", nil, fmt.Errorf("create temp output dir: %w", err)
	}
	cleanup := func() {
		_ = os.RemoveAll(dir)
	}
	return filepath.Join(dir, name), cleanup, nil
}

func writeOutputFile(path string, src io.Reader, force bool) error {
	out, err := createOutputFile(path, force)
	if err != nil {
		return err
	}
	success := false
	defer func() {
		if !success {
			_ = os.Remove(path)
		}
	}()
	if _, err := io.Copy(out, src); err != nil {
		_ = out.Close()
		return fmt.Errorf("write %s: %w", path, err)
	}
	if err := out.Close(); err != nil {
		return fmt.Errorf("close %s: %w", path, err)
	}
	success = true
	return nil
}

func copyOutputFile(source, dest string, force bool) error {
	in, err := os.Open(source) // #nosec G304 -- source is an internally created temp file
	if err != nil {
		return fmt.Errorf("open %s: %w", source, err)
	}
	defer func() {
		_ = in.Close()
	}()
	return writeOutputFile(dest, in, force)
}

func createOutputFile(path string, force bool) (*os.File, error) {
	if force {
		if err := removeExistingOutput(path); err != nil {
			return nil, err
		}
	} else if err := checkOutputPath(path, false); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600) // #nosec G304 -- path is an intentional CLI output path
	if err != nil {
		if errors.Is(err, os.ErrExist) {
			if force {
				return nil, fmt.Errorf("create %s: output already exists", path)
			}
			return nil, existingOutputError(path)
		}
		return nil, fmt.Errorf("create %s: %w", path, err)
	}
	return f, nil
}

func checkOutputPath(path string, force bool) error {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("check output %s: %w", path, err)
	}
	if info.IsDir() {
		return fmt.Errorf("output %s is a directory", path)
	}
	if !force {
		return existingOutputError(path)
	}
	return nil
}

func removeExistingOutput(path string) error {
	if err := checkOutputPath(path, true); err != nil {
		return err
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("remove existing output %s: %w", path, err)
	}
	return nil
}

func existingOutputError(path string) error {
	return fmt.Errorf("output %s already exists; use --force to overwrite", path)
}
