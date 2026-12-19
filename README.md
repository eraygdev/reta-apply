# reta-apply

> Copy AI-generated Markdown edits and apply them straight to your project — in one click from a compact floating HUD.

![Go](https://img.shields.io/badge/Go-1.26+-00ADD8?logo=go&logoColor=white)
![Platform](https://img.shields.io/badge/platform-Linux%20%7C%20macOS%20%7C%20Windows-lightgrey)

`reta-apply` (`package apply`) is the Go library powering `reta apply` in [reta-toolkit](https://github.com/eraygdev/reta-toolkit).

When you copy code changes from an AI chat, `reta-apply` parses the Markdown, finds the matching lines in your project, and lets you apply them immediately through a lightweight floating HUD — or open the full Web Diff UI for line-by-line review.

## Features

- **Clipboard-to-project integration** — turns copied `Find`/`Replace` blocks, `SEARCH`/`REPLACE` blocks, unified diffs, and full-file writes directly into workspace edits.
- **Quick-apply floating HUD** — watches your clipboard in the background (Linux, macOS, Windows) and pops up a compact window when a `.retasign` project is open so you can apply changes in seconds.
- **Smart matching & Web Diff UI** — tolerates indentation, formatting, and comment differences with confidence tiers (`green`, `yellow`, `blue`, `red`), plus a local diff viewer with clickable editor links (`code`, `cursor`, `zed`).
- **Safe & reversible** — blocks edits to sensitive files (`.env*`, `.git`, `.retasign`, `go.sum`), preserves line endings and permissions, and keeps isolated `web`, `hud`, and `global` undo/redo history.
- **Decoupled host hooks** — injects clipboard, config, cache paths, and project checks via `apply.Deps`.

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

- **CLI & host hooks:** `Execute`, `Run`, `RunWithDeps`, `Complete`, `Diagnose`, `ShouldSkipTemplateNotice`, `SetHUDWithDeps`, `RestartArgs`
- **Parse & match:** `ParseMarkdown`, `LocateMatches`, `AnalyzeWorkspaceWithDeps`
- **Apply & history:** `ApplySelectedWithScope`, `UndoScopeWithDeps`, `RedoScopeWithDeps`
- **Web Diff UI:** `StartInteractiveUIWithDeps`
- **HUD watcher:** `RunWatchWithDeps`, `StartWatcher`, `StopWatcher`, `WatcherStatus`

## Testing

```bash
go test -v ./...
```
