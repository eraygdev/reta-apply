# reta-apply Roadmap

## Core Engine & Patch Lifecycle
- [x] Standalone Go module (`reta-apply`) and library contract (`Run(args []string) error`)
- [x] AI Unified Diff parser with whitespace resilience, fuzzy line matching, and partial hunk application
- [x] Web Diff UI: embedded local HTTP server with SSE stream liveness, startup connect watchdog, and visual diff review (`server.go`, `web/app.js`)
- [x] Interactive hunk staging: selectively apply or reject individual code blocks (`web/app.js`, `web/common.js`)
- [x] Background clipboard HUD watcher: monitors OS clipboard with on-demand port release, lock-identity validation, and multi-orphan cleanup (`watch.go`, `web/hud.js`)
- [x] Patch history journaling with atomic file updates and rollback engine (`--undo`, `--redo`)
- [x] Unit, simulation, and integration test suites with CI workflows

## Host Integration Contract (Hooks for `reta`)
- [x] Primary CLI dispatch handler for `reta apply ...` (`Execute`, `Run`, `RunWithDeps`)
- [x] Dynamic shell completion hook (`Complete(ctx, words, cursorIdx)`) completing flags (`--undo`, `--redo`, `--stdin`, `--watch`, `--watch-*`) and file fallback
- [x] Diagnostic hook (`Diagnose(ctx, docCtx, deps)`) verifying Web UI port availability, browser launcher health, clipboard readiness, and watcher status
- [x] HUD watcher lifecycle manager (`StartWatcher()`, `StopWatcher()`, `WatcherStatus()`, `SetHUDWithDeps()`, `RestartArgs()`) consumed by host lifecycle routines