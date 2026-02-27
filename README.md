# godocrepo

A command-line tool that generates godoc-style markdown documentation for Go packages.

## Overview

godocrepo extracts documentation from Go source files and generates clean, readable markdown output. It focuses on exported (public) types, functions, methods, constants, and variables, preserving comments and struct field documentation.

## Features

- **Package scanning**: Recursively scans directories for Go packages
- **Git repository support**: Clone and document remote repositories with `-g`
- **Smart filtering**: Only documents exported identifiers
- **Struct field comments**: Preserves documentation for struct fields
- **Package exclusion**: Filter out packages with `-x`
- **Multiple output modes**: Clipboard, stdout, or file output
- **Clean formatting**: Multiline comments are joined into single lines

## Installation

```bash
go install github.com/akhenakh/godocrepo@latest
```

## Usage

```
godocrepo [options] <path1> [path2 ...]
```

### Arguments

Paths to Go packages (directories containing `.go` files). Use `./...` to recursively scan from current directory.

### Options

| Flag | Description |
|------|-------------|
| `-g <url>` | Git repository URL to clone and process (shallow clone) |
| `-o <dir>` | Output directory for generated markdown files |
| `-s` | Output to stdout instead of clipboard |
| `-t` | Use terminal-aware clipboard (OSC 52, kitty), ideal for SSH |
| `-x <patterns>` | Comma-separated list of package path patterns to exclude |

### Examples

Document all packages in current directory (outputs to clipboard):
```bash
godocrepo ./...
```

Document a specific package:
```bash
godocrepo ./internal/myapp
```

Clone and document a remote repository:
```bash
godocrepo -g https://github.com/user/repo
```

Output to files instead of clipboard:
```bash
godocrepo -o ./docs ./...
```

Exclude internal packages:
```bash
godocrepo -x internal/,test/ ./...
```

Use terminal-aware clipboard over SSH:
```bash
godocrepo -t ./...
```

Pipe to other tools:
```bash
godocrepo -s ./... | head -50
```

## Clipboard Support

By default, output is copied to the system clipboard. The tool supports multiple clipboard methods:

1. **Terminal-aware** (`-t`): OSC 52 escape codes for SSH/tmux/kitty sessions
2. **Kitty**: Native kitty clipboard via `+kitten clipboard`
3. **Wayland**: `wl-copy`
4. **X11**: `xclip` or `xsel`
5. **Fallback**: `golang.design/x/clipboard` library

## License

MIT
