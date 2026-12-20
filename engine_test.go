package apply

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestResolveSafeProjectPathAndProtectedTargets(t *testing.T) {
	root := resolveAbs(t.TempDir())

	protected := []string{
		".env",
		".env.local",
		".env.production",
		".retasign",
		"go.sum",
		".git/config",
		"sub/.git/HEAD",
		"../outside.go",
		"",
		"   ",
	}
	for _, p := range protected {
		if _, _, err := resolveSafeProjectPath(root, p); err == nil {
			t.Fatalf("expected protected/unsafe path %q to fail", p)
		}
	}

	abs, rel, err := resolveSafeProjectPath(root, "`.env.example`")
	if err != nil || rel != ".env.example" || abs != filepath.Join(root, ".env.example") {
		t.Fatalf("resolveSafeProjectPath(.env.example) = (%q, %q, %v)", abs, rel, err)
	}
}

func TestAnalyzeAndApplyWriteDeleteAndFormattingPreservation(t *testing.T) {
	setupTestEnv(t)

	root := setupApplyWorkspace(t, map[string]string{
		"existing.txt": utf8BOM + "first\r\nsecond\r\nthird\r\n",
		"same.txt":     "already here\n",
		"remove.txt":   "bye\n",
		"big.txt":      strings.Repeat("line of existing content\n", 30),
		"nested/a.go":  "package nested\nfunc uniq() {}\n",
		"dup/x.go":     "package dup\n",
		"other/x.go":   "package other\n",
	})
	if runtime.GOOS != "windows" {
		if err := os.Chmod(filepath.Join(root, "existing.txt"), 0o755); err != nil {
			t.Fatal(err)
		}
	}

	ops := []ParsedOp{
		{Index: 1, FilePath: "created/new.go", Language: "go", Kind: OpWriteFile, Replace: "package created\n"},
		{Index: 2, FilePath: "same.txt", Kind: OpWriteFile, Replace: "already here"},
		{Index: 3, FilePath: "big.txt", Kind: OpWriteFile, Replace: "short"},
		{Index: 4, FilePath: "remove.txt", Kind: OpDeleteFile},
		{Index: 5, FilePath: "missing.txt", Kind: OpDeleteFile},
		{Index: 6, FilePath: "existing.txt", Kind: OpReplace, Find: "second", Replace: "updated"},
		{Index: 7, FilePath: "a.go", Language: "go", Kind: OpReplace, Find: "func uniq() {}", Replace: "func uniq() int { return 1 }"},
		{Index: 8, FilePath: "x.go", Language: "go", Kind: OpReplace, Find: "package dup", Replace: "package d2"},
		{Index: 9, FilePath: "err.go", ParseError: "broken block"},
		{Index: 10, FilePath: "elide.go", HasElision: true, Replace: "..."},
	}

	res, err := AnalyzeWorkspaceWithDeps(root, ops, ScopeWeb, Deps{})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Operations) != 10 {
		t.Fatalf("got %d ops, want 10", len(res.Operations))
	}
	if res.Operations[0].Tier != TierGreen || res.Operations[0].Method != MethodNewFile {
		t.Fatalf("op1 = %+v, want green new_file", res.Operations[0])
	}
	if res.Operations[1].Tier != TierBlue || res.Operations[1].Method != MethodAlreadyApplied {
		t.Fatalf("op2 = %+v, want blue already_applied", res.Operations[1])
	}
	if res.Operations[2].Tier != TierYellow || len(res.Operations[2].Warnings) == 0 {
		t.Fatalf("op3 = %+v, want yellow with truncation warning", res.Operations[2])
	}
	if res.Operations[3].Tier != TierYellow || res.Operations[3].Method != MethodDeleteFile {
		t.Fatalf("op4 = %+v, want yellow delete_file", res.Operations[3])
	}
	if res.Operations[4].Tier != TierRed || !res.Operations[4].Blocked {
		t.Fatalf("op5 = %+v, want blocked red", res.Operations[4])
	}
	if res.Operations[6].Tier != TierYellow || res.Operations[6].FilePath != "nested/a.go" {
		t.Fatalf("op7 basename resolve = %+v", res.Operations[6])
	}
	if res.Operations[7].Tier != TierRed || !res.Operations[7].Blocked || !strings.Contains(res.Operations[7].Reason, "dup/x.go") {
		t.Fatalf("op8 ambiguous basename = %+v", res.Operations[7])
	}
	if res.Operations[8].Tier != TierRed || !res.Operations[8].Blocked || res.Operations[9].Tier != TierRed || !res.Operations[9].Blocked {
		t.Fatalf("parse/elision ops should be blocked red")
	}

	applied, err := ApplySelectedWithScope(ApplyRequest{
		Root:        root,
		RawOps:      ops,
		SelectedIDs: map[string]int{"op-1": 0, "op-4": 0, "op-6": 0},
		Scope:       ScopeWeb,
	})
	if err != nil || len(applied) != 3 {
		t.Fatalf("ApplySelectedWithScope = (%v, %v)", applied, err)
	}

	if got := readTestFile(t, filepath.Join(root, "created", "new.go")); got != "package created\n" {
		t.Fatalf("created file = %q", got)
	}
	assertFileNotExists(t, filepath.Join(root, "remove.txt"))

	gotExisting := readTestFile(t, filepath.Join(root, "existing.txt"))
	if gotExisting != utf8BOM+"first\r\nupdated\r\nthird\r\n" {
		t.Fatalf("BOM/CRLF not preserved: %q", gotExisting)
	}
	if runtime.GOOS != "windows" {
		info, statErr := os.Stat(filepath.Join(root, "existing.txt"))
		if statErr != nil || info.Mode().Perm() != 0o755 {
			t.Fatalf("file mode = %v (err=%v), want 0755", info.Mode().Perm(), statErr)
		}
	}
}

func TestScopedUndoRedoSyncPruningAndOverlaps(t *testing.T) {
	setupTestEnv(t)
	root := setupApplyWorkspace(t, map[string]string{
		"counter.txt": "0\n",
	})
	writeTestSignature(t, root)

	if _, err := UndoLatest(root); err == nil {
		t.Fatal("expected error when undoing empty global history")
	}
	if _, err := RedoLatest(root); err == nil {
		t.Fatal("expected error when redoing empty global history")
	}

	ops1 := []ParsedOp{{Index: 1, FilePath: "counter.txt", Kind: OpReplace, Find: "0", Replace: "1"}}
	if _, err := ApplySelected(root, ops1, map[string]int{"op-1": 0}); err != nil {
		t.Fatal(err)
	}

	webUndo, webRedo := scopeUndoRedoFlags(ScopeWeb, Deps{})
	globUndo, globRedo := scopeUndoRedoFlags(ScopeGlobal, Deps{})
	if !webUndo || webRedo || !globUndo || globRedo {
		t.Fatalf("unexpected undo/redo flags web=(%v,%v) global=(%v,%v)", webUndo, webRedo, globUndo, globRedo)
	}

	count, err := UndoLatest(root)
	if err != nil || count != 1 {
		t.Fatalf("UndoLatest = (%d, %v)", count, err)
	}
	if got := readTestFile(t, filepath.Join(root, "counter.txt")); got != "0\n" {
		t.Fatalf("after global undo = %q", got)
	}
	webUndo, webRedo = scopeUndoRedoFlags(ScopeWeb, Deps{})
	if webUndo || !webRedo {
		t.Fatalf("expected global undo to sync web flags, got (%v, %v)", webUndo, webRedo)
	}

	// New apply must clear global and target scope redo stacks.
	ops2 := []ParsedOp{{Index: 1, FilePath: "counter.txt", Kind: OpReplace, Find: "0", Replace: "2"}}
	if _, err := ApplySelectedWithScope(ApplyRequest{
		Root: root, RawOps: ops2, SelectedIDs: map[string]int{"op-1": 0}, Scope: ScopeHUD,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := RedoLatest(root); err == nil {
		t.Fatal("expected global redo history to be cleared after new apply")
	}
	if _, _, err := RedoScope(ScopeHUD, root); err == nil {
		t.Fatal("expected hud redo history to be empty after new apply")
	}

	if _, _, err := UndoScope(ScopeHUD, root); err != nil {
		t.Fatal(err)
	}
	if _, _, err := RedoScope(ScopeHUD, root); err != nil {
		t.Fatal(err)
	}
	if got := readTestFile(t, filepath.Join(root, "counter.txt")); got != "2\n" {
		t.Fatalf("after HUD redo = %q", got)
	}

	if err := ClearScopeHistory(ScopeHUD); err != nil {
		t.Fatal(err)
	}
	hudUndo, hudRedo := scopeUndoRedoFlags(ScopeHUD, Deps{})
	if hudUndo || hudRedo {
		t.Fatal("expected ClearScopeHistory to remove HUD flags")
	}

	// Verify overlapping edits fail cleanly without mutating disk.
	overlapOps := []ParsedOp{
		{Index: 1, FilePath: "counter.txt", Kind: OpReplace, Find: "2", Replace: "a"},
		{Index: 2, FilePath: "counter.txt", Kind: OpReplace, Find: "2", Replace: "b"},
	}
	if _, err := ApplySelected(root, overlapOps, map[string]int{"op-1": 0, "op-2": 0}); err == nil {
		t.Fatal("expected overlapping edits error")
	}

	// Verify maxUndoSteps pruning.
	for i := 0; i < maxUndoSteps+3; i++ {
		cur := readTestFile(t, filepath.Join(root, "counter.txt"))
		next := strings.TrimSpace(cur) + "x"
		stepOps := []ParsedOp{{Index: 1, FilePath: "counter.txt", Kind: OpReplace, Find: strings.TrimSpace(cur), Replace: next}}
		if _, err := ApplySelected(root, stepOps, map[string]int{"op-1": 0}); err != nil {
			t.Fatalf("step %d apply failed: %v", i, err)
		}
	}
	scopeDir, err := scopeDirPath(ScopeWeb, Deps{})
	if err != nil {
		t.Fatal(err)
	}
	idx, err := loadScopeIndex(scopeDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(idx.Undo) != maxUndoSteps {
		t.Fatalf("undo history len = %d, want capped at %d", len(idx.Undo), maxUndoSteps)
	}
}

func TestAnalyzeBothFindAndReplaceElsewhereAndBinaryAndReplaceAllOverlap(t *testing.T) {
	setupTestEnv(t)
	root := setupApplyWorkspace(t, map[string]string{
		"demo.go": "package main\n\nfunc a() int {\n\tx := oldCall(1)\n\treturn x + 1\n}\n\nfunc b() int {\n\tx := newCall(2)\n\treturn x + 2\n}\n",
		"bin.dat": "abc\x00def",
	})

	if _, _, err := resolveSafeProjectPath(root, "/etc/passwd"); err == nil {
		t.Fatal("expected absolute path to be rejected by resolveSafeProjectPath")
	}

	ops := []ParsedOp{
		{
			Index:    1,
			FilePath: "demo.go",
			Language: "go",
			Kind:     OpReplace,
			Find:     "x := oldCall(1)\nreturn x + 1",
			Replace:  "x := newCall(2)\nreturn x + 2",
		},
		{
			Index:    2,
			FilePath: "bin.dat",
			Kind:     OpWriteFile,
			Replace:  "plain",
		},
		{
			Index:    3,
			FilePath: "demo.go",
			Language: "go",
			Kind:     OpReplaceAll,
			Find:     "x :=",
			Replace:  "y :=",
		},
		{
			Index:    4,
			FilePath: "demo.go",
			Language: "go",
			Kind:     OpReplace,
			Find:     "x := newCall(2)",
			Replace:  "z := newCall(2)",
		},
	}

	res, err := AnalyzeWorkspaceWithDeps(root, ops, ScopeWeb, Deps{})
	if err != nil {
		t.Fatal(err)
	}
	if res.Operations[0].Tier != TierYellow || len(res.Operations[0].Warnings) == 0 {
		t.Fatalf("op1 = %+v, want yellow with elsewhere-replace warning", res.Operations[0])
	}
	if res.Operations[1].Tier != TierRed || !res.Operations[1].Blocked {
		t.Fatalf("op2 binary write = %+v, want blocked red", res.Operations[1])
	}
	if res.Operations[3].Tier != TierYellow {
		t.Fatalf("op4 overlapping replace_all second match = %+v, want yellow", res.Operations[3])
	}
}
