# reta-apply

> Go library powering `reta apply` — LLM Markdown edit parsing, formatting-tolerant code matching, scoped undo/redo, Web Diff UI, and clipboard HUD watcher.

![Go](https://img.shields.io/badge/Go-1.26+-00ADD8?logo=go&logoColor=white)
![Platform](https://img.shields.io/badge/platform-Linux%20%7C%20macOS%20%7C%20Windows-lightgrey)

---

## Overview

`reta-apply` (`package apply`) provides the core edit-application engine used by [reta-toolkit](https://github.com/eraygdev/reta-toolkit). It parses LLM-generated Markdown patches, locates targets in a workspace with formatting-tolerant matching, applies changes safely with scoped undo/redo snapshots, and serves an embedded local Web Diff UI and background clipboard HUD.

Host-specific integrations (clipboard, config, `.retasign` checks, cache paths, notifications) are injected via `apply.Deps` so the library stays decoupled from the host CLI.

## Features

- **Multi-format Markdown parser** — extracts fenced `Find`/`Replace` blocks (multilingual labels), `SEARCH`/`REPLACE` blocks, unified diffs, full-file writes, and delete directives.
- **4-tier workspace matcher** — scores edits across exact, indentation-adjusted, token-format, code-token, and fuzzy matching (`green`, `yellow`, `blue`, `red`), with pathless fallback and sequential virtual file tracking.
- **Safe apply & scoped undo/redo** — validates root boundaries and protected paths (`.env*`, `.git`, `.retasign`, `go.sum`), preserves BOM/CRLF/permissions, and maintains isolated `web`, `hud`, and `global` undo/redo stacks.
- **Embedded Web Diff UI & HUD** — serves local HTTP review UIs via `embed.FS` with token auth and clickable file/line links (`code`, `cursor`, `zed`).
- **Cross-platform clipboard watcher** — monitors clipboard changes on Linux (X11/Wayland), macOS, and Windows and launches a compact HUD when a `.retasign` project is open.

## Installation

Requires Go 1.26+.

```bash
go get github.com/eraygdev/reta-apply
```

## Usage

### Library

```go
package main

import (
	"log"

	apply "github.com/eraygdev/reta-apply"
)

func main() {
	deps := apply.Deps{
		Config: func() apply.RuntimeConfig {
			return apply.RuntimeConfig{Editor: apply.DefaultEditor}
		},
	}

	ops := apply.ParseMarkdown(markdownText)
	res, err := apply.AnalyzeWorkspaceWithDeps(".", ops, apply.ScopeGlobal, deps)
	if err != nil {
		log.Fatal(err)
	}

	selected := map[string]int{}
	for _, op := range res.Operations {
		if op.Tier == apply.TierGreen && op.CanApply {
			selected[op.ID] = 0
		}
	}

	_, err = apply.ApplySelectedWithScope(apply.ApplyRequest{
		Root:        ".",
		RawOps:      ops,
		SelectedIDs: selected,
		Scope:       apply.ScopeGlobal,
		Deps:        deps,
	})
	if err != nil {
		log.Fatal(err)
	}
}
```

Key entrypoints by workflow:

- **Parse & match:** `ParseMarkdown`, `LocateMatches`, `AnalyzeWorkspaceWithDeps`
- **Apply & history:** `ApplySelectedWithScope`, `UndoScopeWithDeps`, `RedoScopeWithDeps`
- **Web Diff UI:** `StartInteractiveUIWithDeps`
- **HUD watcher:** `RunWatchWithDeps`, `StartBackgroundWatchWithDeps`, `StopBackgroundWatchWithDeps`, `GetWatchStatusWithDeps`

## Project Structure

```text
reta-apply/
├── deps.go            # Deps injection struct, RuntimeConfig, and HUD/scope constants
├── types.go           # ParsedOp, AnalyzedOp, MatchCandidate, and DiffLine models
├── parser.go          # Markdown, SEARCH/REPLACE, and unified diff parser
├── matcher.go         # Multi-stage code matcher and unified diff builder
├── engine.go          # Workspace analyzer, sequential patcher, and scoped undo/redo
├── server.go          # Embedded HTTP server for Web Diff UI and HUD endpoints
├── editor.go          # Editor CLI lookup, running-process check, and --goto launcher
├── watch.go           # Background clipboard watcher and HUD window launcher
├── watch_*.go         # OS-specific monitor, terminal, lock, and clipboard hooks
├── helpers.go         # Path safety, JSON/file helpers, and language detection
└── web/               # Embedded Web Diff UI and HUD assets (HTML/CSS/JS)
```

## Testing

```bash
go test -v ./...
```
