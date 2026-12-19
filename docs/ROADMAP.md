# reta-apply Roadmap

## Core Engine & Patch Lifecycle
- [x] Standalone Go module (`reta-apply`) and library contract (`Run(args []string) error`)
- [x] AI Unified Diff parser with whitespace resilience, fuzzy line matching, and partial hunk application
- [x] Web Diff UI: embedded local web server providing visual side-by-side & inline diff review
- [x] Interactive hunk staging: selectively apply or reject individual code blocks
- [x] Background clipboard HUD watcher: monitors OS clipboard for AI-generated diffs and triggers interactive review
- [x] Patch history journaling with atomic file updates and rollback engine (`--undo`, `--redo`)
- [x] Unit, simulation, and integration test suites with CI workflows

## Phase 2: UX, Git Integration & Conflict Resolution
- [ ] Three-way merge conflict resolver for codebases that shifted between prompt generation and apply review
- [ ] Headless non-interactive application mode (`--yes` / `--force`) for CI and script execution
- [ ] Hotkey support and dark/light theme persistence in Web Diff UI
- [ ] Ephemeral clipboard HUD notifications (system tray / desktop toast notifications on patch detection)

## Host Integration Contract (Hooks for `reta`)
- [x] Primary CLI dispatch handler for `reta apply ...` (`Execute`, `Run`, `RunWithDeps`)
- [x] Dynamic shell completion hook (`Complete(ctx, words, cursorIdx)`) completing flags (`--undo`, `--redo`, `--stdin`, `--watch`, `--watch-*`) and file fallback
- [x] Diagnostic hook (`Diagnose(ctx, docCtx, deps)`) verifying Web UI port availability, browser launcher health, clipboard readiness, and watcher status
- [x] HUD watcher lifecycle manager (`StartWatcher()`, `StopWatcher()`, `WatcherStatus()`, `SetHUDWithDeps()`, `RestartArgs()`) consumed by host lifecycle routines