<div align="center">

# mdview

**Read, discuss and edit Markdown in your browser, with an agent alongside.**

[![Test](https://github.com/owenrumney/mdview/actions/workflows/test.yml/badge.svg)](https://github.com/owenrumney/mdview/actions/workflows/test.yml)
[![Release](https://img.shields.io/github/v/release/owenrumney/mdview)](https://github.com/owenrumney/mdview/releases/latest)
[![Go version](https://img.shields.io/github/go-mod/go-version/owenrumney/mdview)](go.mod)
[![License: MIT](https://img.shields.io/github/license/owenrumney/mdview)](LICENSE)

<img src=".github/images/chat.png" alt="mdview with a paragraph selected and attached to the chat sidebar, where the user is asking for it to be rewritten" width="900">

</div>

## Quick start

```bash
brew tap owenrumney/tools
brew install --cask mdview

mdview README.md         # read it
mdview --chat README.md  # work through it with an agent
```

## Work through a document with chat

Open a file with `--chat` and an agent sits beside it. You read the rendered page, and the agent answers questions and edits the Markdown for you.

```bash
mdview --chat docs/guide.md                      # Pi
mdview --chat --chat-agent claude docs/guide.md  # Claude Code
```

1. **Select** any text in the page. It attaches to your next message, along with the heading it sits under.
2. **Ask** a question or request a change, such as "rewrite this for someone new to the project". Enter sends, Shift+Enter adds a line.
3. **See the result.** If the agent edits the file, the page reloads once its reply is in, and your conversation stays put.
4. **Keep going.** The agent remembers earlier messages, so you can refine a section or move on to the next.

To work through a whole folder, run `mdview --chat docs`. The chat follows the file you have open, and each file keeps its own conversation in the sidebar.

Edits are written straight to your file, so commit first if you want an easy way back. Chat is experimental; see [chat setup](#chat-setup) for what each agent needs.

## Features

- **Document chat** (experimental): ask Pi or Claude about the text you select, and have them edit it
- **GitHub-flavored Markdown**: tables, task lists, strikethrough, autolinks, footnotes and definition lists
- **Mermaid diagrams**: bundled, so no network is required
- **Syntax highlighting**: with copy buttons on code blocks
- **Live reload**: save the file and the browser updates
- **Directory mode**: browse a folder of Markdown from a collapsible file tree
- **Export**: PDF with heading bookmarks, or HTML
- **Click to zoom**: for images and diagrams; press Esc to close

### Browse a directory

<img src=".github/images/directory.png" alt="mdview showing a directory of Markdown files, with a file tree, table of contents, Mermaid diagram and highlighted Go code" width="900">

### Dark and light themes

| Dark (default) | Light (`--light`) |
| :---: | :---: |
| <img src=".github/images/dark.png" alt="mdview dark theme"> | <img src=".github/images/light.png" alt="mdview light theme"> |

## Install

**Homebrew (macOS)**

```bash
brew tap owenrumney/tools
brew install --cask mdview
```

**Go**

```bash
go install github.com/owenrumney/mdview/cmd/mdview@latest
```

**Binaries** for Linux, macOS and Windows are on the [releases page](https://github.com/owenrumney/mdview/releases).

**From source**

```bash
make install
```

## Usage

| Command | What it does |
| --- | --- |
| `mdview notes.md` | Render once and open in the browser |
| `mdview -w notes.md` | Live preview while you edit |
| `mdview docs` | Browse a directory, with file tree and live reload |
| `mdview -c notes.md` | Add a table-of-contents sidebar |
| `mdview --light notes.md` | Use the light theme |
| `mdview --pdf notes.md` | Write `notes.pdf` next to the input and open it |
| `mdview --html notes.md` | Write `notes.html` next to the input and open it |
| `mdview --chat notes.md` | Read and edit with an agent in the chat sidebar |

If the input file does not exist, mdview offers to create it.

### Flags

| Flag | Description |
| --- | --- |
| `-w`, `--watch` | Serve the file over a local HTTP server and reload the browser on changes |
| `--idle` | In watch mode, exit after this long with no browser attached (default `30m`, `0` to stay up) |
| `-c`, `--contents` | Show a table-of-contents sidebar with links to each heading |
| `-l`, `--light` | Light theme (default is dark) |
| `--pdf` | Render to PDF and open it. Requires Chrome, Chromium, Edge or Brave |
| `--html` | Render to HTML and open it |
| `--force` | Overwrite an existing output file when using `--pdf` or `--html` |
| `--chat` | Show the experimental chat sidebar; implies `--watch` |
| `--chat-agent` | Chat backend: `pi` (default), `claude` or `watchtower` |
| `--chat-session` | Existing session ID for the `claude` or `watchtower` backend |
| `--unsafe` | Allow raw HTML and relaxed Mermaid security. Only use on trusted files |
| `-v`, `--version` | Print version info |
| `-h`, `--help` | Show help |

`--watch`, `--pdf` and `--html` are mutually exclusive. Directories and `--chat` cannot be combined with `--pdf` or `--html`.

### Environment variables

| Variable | Description |
| --- | --- |
| `MDVIEW_BROWSER` | Browser to use instead of the OS default, e.g. `Firefox` on macOS |
| `MDVIEW_PI_BIN` | Path to `pi` if it is not on `PATH` |
| `MDVIEW_CLAUDE_BIN` | Path to `claude` if it is not on `PATH` |
| `MDVIEW_WATCHTOWER_BIN` | Path to `watchtower` if it is not on `PATH` |

## Chat setup

Install and log in to `pi` or `claude` first. mdview keeps one agent process alive until it exits.

- **Pi** is the default.
- **Claude** uses your Claude Code login and permission settings. mdview does not grant it any extra permissions, so it can only edit the file if your settings allow that. mdview also removes `ANTHROPIC_API_KEY` and `ANTHROPIC_AUTH_TOKEN` from its environment so it does not switch to API billing. Resume a session with `--chat-session <id>`.
- **Watchtower** bridges prompts to a managed session: `--chat-agent watchtower --chat-session <id>`.

<details>
<summary>How the Pi bridge works</summary>

When you run `mdview --chat file.md`, mdview:

1. starts the watch server and opens the document in your browser;
2. creates a private token for the browser chat endpoint;
3. starts `pi --mode rpc --session-dir <temp-dir> --append-system-prompt <mdview prompt>`;
4. forwards each browser chat message to Pi as a JSONL `prompt` command;
5. returns Pi's reply to the browser and renders it as Markdown.

The code lives in `internal/server/pi_bridge.go`.

</details>

## Development

```bash
make build           # build to ./bin/mdview
make test            # go test ./...
make fmt             # gofmt -s -w .
make vet             # go vet ./...
make lint            # golangci-lint run
make tidy            # go mod tidy
make update-mermaid  # refresh bundled mermaid.min.js
make release-snapshot
make clean
```

The bundled Mermaid version is controlled by `MERMAID_VERSION` in the Makefile.

```
cmd/mdview/         # CLI entrypoint
render/             # Markdown -> HTML, embedded assets, Mermaid extension
internal/server/    # Watch-mode HTTP server, live reload, chat backends
internal/pdf/       # Headless-browser PDF generation
internal/browser/   # Cross-platform "open URL" helper
examples/           # Sample markdown
```

## License

MIT. See [LICENSE](LICENSE).
