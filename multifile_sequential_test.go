package apply

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func setupApplyWorkspace(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	for rel, content := range files {
		writeTestFile(t, filepath.Join(root, filepath.FromSlash(rel)), content)
	}
	return root
}

func TestParseMarkdownMultiFileHeaders(t *testing.T) {
	tests := []struct {
		name           string
		markdown       string
		wantCount      int
		wantPrimary    string
		wantCandidates []string
	}{
		{
			name: "heading with ampersand",
			markdown: "### 10. `internal/apply/web/index.html` & `internal/apply/web/hud.html`\n" +
				"Bul:\n```html\n<title>old</title>\n```\n" +
				"Değiştir:\n```html\n<title>new</title>\n```\n",
			wantCount:      1,
			wantPrimary:    "internal/apply/web/index.html",
			wantCandidates: []string{"internal/apply/web/index.html", "internal/apply/web/hud.html"},
		},
		{
			name: "heading with commas",
			markdown: "### 18. `internal/envfile/common.go`, `internal/envfile/env.go`, `internal/envfile/init_env.go`\n" +
				"Bul:\n```go\nconst x = 1\n```\n" +
				"Değiştir:\n```go\nconst x = 2\n```\n",
			wantCount:      1,
			wantPrimary:    "internal/envfile/common.go",
			wantCandidates: []string{"internal/envfile/common.go", "internal/envfile/env.go", "internal/envfile/init_env.go"},
		},
		{
			name: "bold numbered multi-file line",
			markdown: "**10. `a.go`, `b.go`**\n" +
				"Find:\n```go\nfunc old() {}\n```\n" +
				"Replace:\n```go\nfunc updated() {}\n```\n",
			wantCount:      1,
			wantPrimary:    "a.go",
			wantCandidates: []string{"a.go", "b.go"},
		},
		{
			name: "prose mentioning two files is ignored as header",
			markdown: "1. `a.go` and `b.go` were causing an issue during startup.\n" +
				"Find:\n```go\nfunc old() {}\n```\n" +
				"Replace:\n```go\nfunc updated() {}\n```\n",
			wantCount:   1,
			wantPrimary: "",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ops := ParseMarkdown(tc.markdown)
			if len(ops) != tc.wantCount {
				t.Fatalf("got %d ops, want %d", len(ops), tc.wantCount)
			}
			if ops[0].FilePath != tc.wantPrimary {
				t.Fatalf("FilePath = %q, want %q", ops[0].FilePath, tc.wantPrimary)
			}
			if !stringSlicesEqual(ops[0].CandidateFiles, tc.wantCandidates) {
				t.Fatalf("CandidateFiles = %v, want %v", ops[0].CandidateFiles, tc.wantCandidates)
			}
		})
	}
}

func TestAnalyzeMultiFileAndPathlessFallback(t *testing.T) {
	root := setupApplyWorkspace(t, map[string]string{
		"internal/envfile/common.go":   "package envfile\n\nfunc sharedHelper() int {\n\treturn 0\n}\n",
		"internal/envfile/env.go":      "package envfile\n\nfunc runEnvCommand() int {\n\treturn 0\n}\n",
		"internal/envfile/init_env.go": "package envfile\n\nfunc runInitCommand() int {\n\treturn 0\n}\n",
		"dup/one.go":                   "package dup\n\nfunc sameSnippet() {\n\tprintln(1)\n}\n",
		"dup/two.go":                   "package dup\n\nfunc sameSnippet() {\n\tprintln(1)\n}\n",
	})

	md := `### 18. ` + "`internal/envfile/common.go`" + `, ` + "`internal/envfile/env.go`" + `, ` + "`internal/envfile/init_env.go`" + `

Bul:
` + "```go\nfunc runEnvCommand() int {\n\treturn 0\n}\n```" + `
Değiştir:
` + "```go\nfunc runEnvCommand() int {\n\treturn 1\n}\n```" + `

---

Bul:
` + "```go\nfunc runInitCommand() int {\n\treturn 0\n}\n```" + `
Değiştir:
` + "```go\nfunc runInitCommand() int {\n\treturn 2\n}\n```" + `

### Other Changes

Bul:
` + "```go\nfunc sharedHelper() int {\n\treturn 0\n}\n```" + `
Değiştir:
` + "```go\nfunc sharedHelper() int {\n\treturn 3\n}\n```" + `

Bul:
` + "```go\nfunc sameSnippet() {\n\tprintln(1)\n}\n```" + `
Değiştir:
` + "```go\nfunc sameSnippet() {\n\tprintln(2)\n}\n```" + `
`

	ops := ParseMarkdown(md)
	res, err := AnalyzeWorkspaceForScope(root, ops, ScopeWeb)
	if err != nil {
		t.Fatalf("AnalyzeWorkspaceForScope: %v", err)
	}
	if len(res.Operations) != 4 {
		t.Fatalf("got %d analyzed ops, want 4", len(res.Operations))
	}

	op1 := res.Operations[0]
	if op1.FilePath != "internal/envfile/env.go" || op1.Tier != TierGreen || !op1.CanApply {
		t.Fatalf("op1 = %+v, want resolved env.go green", op1)
	}

	op2 := res.Operations[1]
	if op2.FilePath != "internal/envfile/init_env.go" || op2.Tier != TierGreen || !op2.CanApply {
		t.Fatalf("op2 = %+v, want header preserved across --- as init_env.go green", op2)
	}

	op3 := res.Operations[2]
	if op3.FilePath != "internal/envfile/common.go" || op3.Tier != TierYellow || !op3.CanApply {
		t.Fatalf("op3 = %+v, want pathless fallback common.go yellow", op3)
	}

	op4 := res.Operations[3]
	if op4.Tier != TierRed || !op4.Blocked || !strings.Contains(op4.Reason, "dup/one.go") {
		t.Fatalf("op4 = %+v, want blocked red listing matching files", op4)
	}
}

func TestSequentialWriteFileAndPatch(t *testing.T) {
	t.Setenv("HOME", t.TempDir())

	root := setupApplyWorkspace(t, map[string]string{
		"editor.go": "package main\n\nfunc existing() {}\n",
	})

	md := "File: `editor.go` (full file)\n" +
		"```go\npackage main\n\nfunc newHelper() int {\n\treturn 1\n}\n```\n\n" +
		"Bul:\n```go\nfunc newHelper() int {\n\treturn 1\n}\n```\n" +
		"Değiştir:\n```go\nfunc newHelper() int {\n\treturn 42\n}\n```\n"

	ops := ParseMarkdown(md)
	res, err := AnalyzeWorkspaceForScope(root, ops, ScopeWeb)
	if err != nil {
		t.Fatalf("AnalyzeWorkspaceForScope: %v", err)
	}
	if len(res.Operations) != 2 {
		t.Fatalf("got %d ops, want 2", len(res.Operations))
	}

	op2 := res.Operations[1]
	if op2.Tier != TierYellow || !op2.CanApply || len(op2.DependsOn) != 1 || op2.DependsOn[0] != "op-1" {
		t.Fatalf("op2 = %+v, want yellow dependent on op-1", op2)
	}

	if _, depErr := ApplySelectedWithScope(ApplyRequest{Root: root, RawOps: ops, SelectedIDs: map[string]int{"op-2": 0}, Scope: ScopeWeb}); depErr == nil {
		t.Fatalf("expected error applying op-2 without op-1")
	}

	applied, err := ApplySelectedWithScope(ApplyRequest{Root: root, RawOps: ops, SelectedIDs: map[string]int{"op-1": 0, "op-2": 0}, Scope: ScopeWeb})
	if err != nil {
		t.Fatalf("ApplySelectedWithScope: %v", err)
	}
	if len(applied) != 2 {
		t.Fatalf("applied = %v, want 2 ops", applied)
	}

	gotBytes, err := os.ReadFile(filepath.Join(root, "editor.go"))
	if err != nil {
		t.Fatalf("read editor.go: %v", err)
	}
	if !strings.Contains(string(gotBytes), "return 42") {
		t.Fatalf("editor.go missing sequential patch:\n%s", string(gotBytes))
	}

	if _, _, undoErr := UndoScope(ScopeWeb, root); undoErr != nil {
		t.Fatalf("UndoScope: %v", undoErr)
	}
	restored, err := os.ReadFile(filepath.Join(root, "editor.go"))
	if err != nil {
		t.Fatalf("read editor.go after undo: %v", err)
	}
	if !strings.Contains(string(restored), "func existing() {}") {
		t.Fatalf("expected original content after undo, got:\n%s", string(restored))
	}
}
