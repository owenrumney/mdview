package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/owenrumney/mdview/render"
)

func TestOutputPaths(t *testing.T) {
	tests := []struct {
		name string
		src  string
		pdf  string
		html string
	}{
		{
			name: "markdown file",
			src:  "notes.md",
			pdf:  "notes.pdf",
			html: "notes.html",
		},
		{
			name: "nested markdown file",
			src:  filepath.Join("docs", "guide.markdown"),
			pdf:  filepath.Join("docs", "guide.pdf"),
			html: filepath.Join("docs", "guide.html"),
		},
		{
			name: "no extension",
			src:  "README",
			pdf:  "README.pdf",
			html: "README.html",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := pdfOutputPath(tt.src); got != tt.pdf {
				t.Fatalf("pdfOutputPath() = %q, want %q", got, tt.pdf)
			}
			if got := htmlOutputPath(tt.src); got != tt.html {
				t.Fatalf("htmlOutputPath() = %q, want %q", got, tt.html)
			}
		})
	}
}

func TestWriteOutputFileForceBehavior(t *testing.T) {
	tests := []struct {
		name     string
		existing bool
		force    bool
		wantErr  string
		wantData string
	}{
		{
			name:     "new file without force",
			existing: false,
			force:    false,
			wantData: "new",
		},
		{
			name:     "new file with force",
			existing: false,
			force:    true,
			wantData: "new",
		},
		{
			name:     "existing file without force",
			existing: true,
			force:    false,
			wantErr:  "already exists; use --force",
			wantData: "old",
		},
		{
			name:     "existing file with force",
			existing: true,
			force:    true,
			wantData: "new",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "out.html")
			if tt.existing {
				require.NoError(t, os.WriteFile(path, []byte("old"), 0o600))
			}

			err := writeOutputFile(path, strings.NewReader("new"), tt.force)
			if tt.wantErr != "" {
				require.ErrorContains(t, err, tt.wantErr)
			} else {
				require.NoError(t, err)
			}

			got, err := os.ReadFile(path)
			require.NoError(t, err)
			require.Equal(t, tt.wantData, string(got))
		})
	}
}

func TestWriteOutputFileDoesNotReplaceDirectory(t *testing.T) {
	tests := []struct {
		name  string
		force bool
	}{
		{name: "without force", force: false},
		{name: "with force", force: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "out.html")
			require.NoError(t, os.Mkdir(path, 0o700))

			err := writeOutputFile(path, strings.NewReader("new"), tt.force)
			require.ErrorContains(t, err, "is a directory")

			info, err := os.Stat(path)
			require.NoError(t, err)
			require.True(t, info.IsDir(), "output directory was replaced")
		})
	}
}

func TestWriteOutputFileSymlink(t *testing.T) {
	tests := []struct {
		name           string
		force          bool
		wantErr        string
		wantSymlink    bool
		wantOutputData string
	}{
		{
			name:        "without force",
			force:       false,
			wantErr:     "already exists; use --force",
			wantSymlink: true,
		},
		{
			name:           "with force",
			force:          true,
			wantOutputData: "new",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			target := filepath.Join(dir, "target.txt")
			path := filepath.Join(dir, "out.html")
			require.NoError(t, os.WriteFile(target, []byte("target"), 0o600))
			if err := os.Symlink(target, path); err != nil {
				t.Skipf("symlinks unavailable: %v", err)
			}

			err := writeOutputFile(path, strings.NewReader("new"), tt.force)
			if tt.wantErr != "" {
				require.ErrorContains(t, err, tt.wantErr)
			} else {
				require.NoError(t, err)
			}

			targetData, err := os.ReadFile(target)
			require.NoError(t, err)
			require.Equal(t, "target", string(targetData))

			info, err := os.Lstat(path)
			require.NoError(t, err)
			gotSymlink := info.Mode()&os.ModeSymlink != 0
			require.Equal(t, tt.wantSymlink, gotSymlink)
			if tt.wantOutputData != "" {
				got, err := os.ReadFile(path)
				require.NoError(t, err)
				require.Equal(t, tt.wantOutputData, string(got))
			}
		})
	}
}

func TestRootCmdPromptsToCreateMissingFile(t *testing.T) {
	dir := t.TempDir()
	mdPath := filepath.Join(dir, "notes.md")
	opened := ""
	stubOpenBrowser(t, func(path string) error {
		opened = path
		return nil
	})

	var stderr bytes.Buffer
	cmd := newRootCmd()
	cmd.SetArgs([]string{mdPath})
	cmd.SetIn(strings.NewReader("yes\n"))
	cmd.SetOut(io.Discard)
	cmd.SetErr(&stderr)

	if err := cmd.Execute(); err != nil {
		t.Fatalf("Execute() unexpected error: %v", err)
	}
	if opened == "" {
		t.Fatal("openBrowser was not called after creating missing file")
	}
	got, err := os.ReadFile(mdPath)
	if err != nil {
		t.Fatalf("read created markdown: %v", err)
	}
	if string(got) != "" {
		t.Fatalf("created markdown = %q, want empty file", got)
	}
	if !strings.Contains(stderr.String(), "Create it? [y/N]") {
		t.Fatalf("stderr = %q, want create prompt", stderr.String())
	}
}

func TestRootCmdDoesNotCreateMissingFileWhenDeclined(t *testing.T) {
	mdPath := filepath.Join(t.TempDir(), "notes.md")
	opened := ""
	stubOpenBrowser(t, func(path string) error {
		opened = path
		return nil
	})

	var stderr bytes.Buffer
	cmd := newRootCmd()
	cmd.SetArgs([]string{mdPath})
	cmd.SetIn(strings.NewReader("no\n"))
	cmd.SetOut(io.Discard)
	cmd.SetErr(&stderr)

	err := cmd.Execute()
	if err == nil {
		t.Fatal("Execute() error = nil, want missing file error")
	}
	if !strings.Contains(err.Error(), "does not exist") {
		t.Fatalf("Execute() error = %q, want missing file error", err)
	}
	if opened != "" {
		t.Fatalf("opened = %q, want browser not opened", opened)
	}
	if _, statErr := os.Stat(mdPath); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("created file stat error = %v, want not exist", statErr)
	}
	if !strings.Contains(stderr.String(), "Create it? [y/N]") {
		t.Fatalf("stderr = %q, want create prompt", stderr.String())
	}
}

func TestRootCmdRejectsFlagCombinations(t *testing.T) {
	const (
		exclusive  = "none of the others"
		chatOutput = "--chat cannot be used with --pdf or --html"
	)
	tests := []struct {
		name    string
		args    []string
		wantErr string
	}{
		{name: "chat and pdf", args: []string{"--chat", "--pdf"}, wantErr: chatOutput},
		{name: "chat backend flags without chat", args: []string{"--watch", "--chat-agent", "watchtower", "--chat-session", "wt-test"}, wantErr: "require --chat"},
		{name: "unknown chat agent", args: []string{"--chat", "--chat-agent", "nope"}, wantErr: `unknown --chat-agent "nope"`},
		{name: "watch and pdf", args: []string{"--watch", "--pdf"}, wantErr: exclusive},
		{name: "watch and html", args: []string{"--watch", "--html"}, wantErr: exclusive},
		{name: "pdf and html", args: []string{"--pdf", "--html"}, wantErr: exclusive},
		{name: "all output modes", args: []string{"--watch", "--pdf", "--html"}, wantErr: exclusive},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mdPath := filepath.Join(t.TempDir(), "notes.md")
			require.NoError(t, os.WriteFile(mdPath, []byte("# Notes\n"), 0o600))

			cmd := newRootCmd()
			cmd.SetArgs(append(tt.args, mdPath))
			cmd.SetOut(io.Discard)
			cmd.SetErr(io.Discard)

			require.ErrorContains(t, cmd.Execute(), tt.wantErr)
		})
	}
}

func TestRunHTML(t *testing.T) {
	tests := []struct {
		name         string
		existingHTML bool
		force        bool
		wantErr      string
		wantOpened   bool
		wantOldHTML  bool
	}{
		{
			name:       "new output",
			wantOpened: true,
		},
		{
			name:         "existing output without force",
			existingHTML: true,
			wantErr:      "already exists; use --force",
			wantOldHTML:  true,
		},
		{
			name:         "existing output with force",
			existingHTML: true,
			force:        true,
			wantOpened:   true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			mdPath := filepath.Join(dir, "notes.md")
			htmlPath := filepath.Join(dir, "notes.html")
			require.NoError(t, os.WriteFile(mdPath, []byte("# Hello\n"), 0o600))
			if tt.existingHTML {
				require.NoError(t, os.WriteFile(htmlPath, []byte("old"), 0o600))
			}

			opened := ""
			stubOpenBrowser(t, func(path string) error {
				opened = path
				return nil
			})

			err := runHTML(mdPath, render.Options{Theme: render.ThemeDark}, tt.force)
			if tt.wantErr != "" {
				require.ErrorContains(t, err, tt.wantErr)
			} else {
				require.NoError(t, err)
			}

			require.Equal(t, tt.wantOpened, opened != "")
			if tt.wantOpened {
				wantOpened, err := filepath.Abs(htmlPath)
				require.NoError(t, err)
				require.Equal(t, wantOpened, opened)
			}

			got, err := os.ReadFile(htmlPath)
			require.NoError(t, err)
			if tt.wantOldHTML {
				require.Equal(t, "old", string(got))
				return
			}
			require.Contains(t, string(got), "Hello")
		})
	}
}

func TestRunPDFRequiresForceForExistingOutput(t *testing.T) {
	dir := t.TempDir()
	mdPath := filepath.Join(dir, "notes.md")
	pdfPath := filepath.Join(dir, "notes.pdf")
	if err := os.WriteFile(mdPath, []byte("# Hello\n"), 0o600); err != nil {
		t.Fatalf("write markdown: %v", err)
	}
	if err := os.WriteFile(pdfPath, []byte("old pdf"), 0o600); err != nil {
		t.Fatalf("write existing pdf: %v", err)
	}

	err := runPDF(context.Background(), mdPath, render.Options{Theme: render.ThemeLight}, false)
	if err == nil {
		t.Fatal("runPDF() error = nil, want existing output error")
	}
	if !strings.Contains(err.Error(), "already exists; use --force") {
		t.Fatalf("runPDF() error = %q, want existing output error", err)
	}

	got, err := os.ReadFile(pdfPath)
	if err != nil {
		t.Fatalf("read existing pdf: %v", err)
	}
	if string(got) != "old pdf" {
		t.Fatalf("existing pdf = %q, want it preserved", got)
	}
}

func TestOpenFileUsesAbsolutePath(t *testing.T) {
	opened := ""
	stubOpenBrowser(t, func(path string) error {
		opened = path
		return nil
	})

	if err := openFile("notes.html"); err != nil {
		t.Fatalf("openFile() unexpected error: %v", err)
	}
	if opened == "" {
		t.Fatal("openBrowser was not called")
	}
	if !filepath.IsAbs(opened) {
		t.Fatalf("opened path = %q, want absolute path", opened)
	}
}

func stubOpenBrowser(t *testing.T, fn func(string) error) {
	t.Helper()
	old := openBrowser
	openBrowser = fn
	t.Cleanup(func() {
		openBrowser = old
	})
}
