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

func TestTierClassificationSafeguardsAndMatching(t *testing.T) {
	t.Run("comment and blank line matching", func(t *testing.T) {
		fileContent := "package demo\n\nfunc calc(a, b int) int {\n\t// existing comment\n\tx := a + b\n\n\treturn x * 2\n}\n"

		codeTokOp := ParsedOp{
			FilePath: "demo.go",
			Language: "go",
			Kind:     OpReplace,
			Find:     "func calc(a, b int) int {\n\tx := a + b\n\n\treturn x * 2\n}",
			Replace:  "func calc(a, b int) int {\n\treturn (a + b) * 2\n}",
		}
		cands, score, method, _ := LocateMatches(fileContent, codeTokOp)
		if len(cands) != 1 || method != MethodCodeTokens || score != codeTokenFormatScore {
			t.Fatalf("LocateMatches(comment diff) = (len=%d, %d, %s), want (1, %d, %s)", len(cands), score, method, codeTokenFormatScore, MethodCodeTokens)
		}

		blankOp := ParsedOp{
			FilePath: "demo.go",
			Language: "go",
			Kind:     OpReplace,
			Find:     "x := a + b\nreturn x * 2",
			Replace:  "return (a + b) * 2",
		}
		bCands, bScore, bMethod, _ := LocateMatches(fileContent, blankOp)
		if len(bCands) != 1 || bMethod != MethodIndent || bScore != blankDiffMatchScore {
			t.Fatalf("LocateMatches(blank diff) = (len=%d, %d, %s), want (1, %d, %s)", len(bCands), bScore, bMethod, blankDiffMatchScore, MethodIndent)
		}
	})

	t.Run("semantic mismatch penalized below yellow", func(t *testing.T) {
		fileContent := "package demo\n\nfunc connect(host string) int {\n\ttimeout := 60\n\tif host != \"\" {\n\t\treturn timeout\n\t}\n\treturn 0\n}\n"
		op := ParsedOp{
			FilePath: "demo.go",
			Language: "go",
			Kind:     OpReplace,
			Find:     "func connect(host string) int {\n\ttimeout := 30\n\tif host == \"\" {\n\t\treturn timeout\n\t}\n\treturn 0\n}",
			Replace:  "func connect(host string) int {\n\treturn 1\n}",
		}
		cands, score, method, reason := LocateMatches(fileContent, op)
		if len(cands) == 0 || method != MethodFuzzy || score >= minYellowScore {
			t.Fatalf("LocateMatches(semantic mismatch) = (len=%d, %d, %s, %q), want Fuzzy < %d", len(cands), score, method, reason, minYellowScore)
		}
	})

	t.Run("rust lifetime and quote sensitivity", func(t *testing.T) {
		rustFile := "fn parse<'a>(input: &'a str) -> &'a str {\n    input.trim()\n}\n"
		rustOp := ParsedOp{
			FilePath: "lib.rs",
			Language: "rust",
			Kind:     OpReplace,
			Find:     "fn parse<'a>(input: &'a str) -> &'a str { input.trim() }",
			Replace:  "fn parse<'a>(input: &'a str) -> &'a str { input }",
		}
		cands, _, method, _ := LocateMatches(rustFile, rustOp)
		if len(cands) != 1 || method != MethodTokenFormat {
			t.Fatalf("Rust lifetime token match = (len=%d, %s), want (1, token_format)", len(cands), method)
		}

		goFile := "package main\nvar r = 'a'\n"
		goOp := ParsedOp{
			FilePath: "main.go",
			Language: "go",
			Kind:     OpReplace,
			Find:     `var r = "a"`,
			Replace:  `var r = "b"`,
		}
		_, _, goMethod, _ := LocateMatches(goFile, goOp)
		if goMethod == MethodTokenFormat {
			t.Fatalf("Go single vs double quote should not match as MethodTokenFormat")
		}
	})

	t.Run("safeguards weak anchor scope mismatch overlap and multi-insert", func(t *testing.T) {
		t.Setenv("HOME", t.TempDir())
		root := setupApplyWorkspace(t, map[string]string{
			"main.go": "package main\n\nfunc handleAuth() error {\n\treturn nil\n}\n\nfunc handleAdmin() error {\n\tprintln(1)\n\treturn errSentinel\n}\n",
		})

		ops := []ParsedOp{
			{
				Index: 1, FilePath: "main.go", Language: "go", Kind: OpReplace,
				Find: "return nil", Replace: "return errAuth",
			},
			{
				Index: 2, FilePath: "main.go", Language: "go", Kind: OpReplace,
				ScopeHint: "handleAuth",
				Find:      "\tprintln(1)\n\treturn errSentinel",
				Replace:   "\tprintln(2)\n\treturn errSentinel",
			},
			{
				Index: 3, FilePath: "main.go", Language: "go", Kind: OpReplace,
				Find:    "\tprintln(1)\n\treturn errSentinel",
				Replace: "\tprintln(3)\n\treturn errSentinel",
			},
		}
		res, err := AnalyzeWorkspaceForScope(root, ops, ScopeWeb)
		if err != nil {
			t.Fatalf("AnalyzeWorkspaceForScope: %v", err)
		}
		if res.Operations[0].Tier != TierYellow {
			t.Fatalf("weak anchor tier = %s, want yellow", res.Operations[0].Tier)
		}
		if res.Operations[1].Tier != TierYellow {
			t.Fatalf("scope mismatch tier = %s, want yellow", res.Operations[1].Tier)
		}
		if res.Operations[2].Tier != TierYellow {
			t.Fatalf("overlapping edit tier = %s, want yellow", res.Operations[2].Tier)
		}

		insertOps := []ParsedOp{
			{Index: 1, FilePath: "main.go", Language: "go", Kind: OpInsertBefore, Find: "\tprintln(1)", Replace: "\t// first"},
			{Index: 2, FilePath: "main.go", Language: "go", Kind: OpInsertBefore, Find: "\tprintln(1)", Replace: "\t// second"},
		}
		if _, err := ApplySelectedWithScope(ApplyRequest{Root: root, RawOps: insertOps, SelectedIDs: map[string]int{"op-1": 0, "op-2": 0}, Scope: ScopeWeb}); err != nil {
			t.Fatalf("dual insert before failed: %v", err)
		}
		got := readTestFile(t, filepath.Join(root, "main.go"))
		assertContains(t, got, "\t// first\n\t// second\n\tprintln(1)")
	})
}

func TestParseMarkdownMakefileFenceLanguage(t *testing.T) {
	tests := []struct {
		name         string
		markdown     string
		wantFilePath string
		wantLang     string
	}{
		{
			name: "makefile header with lowercase fence language",
			markdown: "Makefile\n" +
				"Bul:\n```makefile\nTEST_CMD = old\n```\n" +
				"Değiştir:\n```makefile\nTEST_CMD = new\n```\n",
			wantFilePath: "Makefile",
			wantLang:     "makefile",
		},
		{
			name: "nested makefile heading with lowercase fence language",
			markdown: "### `build/Makefile`\n" +
				"Bul:\n```makefile\nall:\n\techo old\n```\n" +
				"Değiştir:\n```makefile\nall:\n\techo new\n```\n",
			wantFilePath: "build/Makefile",
			wantLang:     "makefile",
		},
		{
			name: "language followed by explicit Makefile token",
			markdown: "Bul:\n```makefile Makefile\nTEST_CMD = old\n```\n" +
				"Değiştir:\n```makefile Makefile\nTEST_CMD = new\n```\n",
			wantFilePath: "Makefile",
			wantLang:     "makefile",
		},
		{
			name: "justfile header with lowercase fence language",
			markdown: "Justfile\n" +
				"Bul:\n```justfile\ntest:\n\tgo test ./...\n```\n" +
				"Değiştir:\n```justfile\ntest:\n\tgo test -v ./...\n```\n",
			wantFilePath: "Justfile",
			wantLang:     "makefile",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ops := ParseMarkdown(tc.markdown)
			if len(ops) != 1 {
				t.Fatalf("got %d ops, want 1", len(ops))
			}
			if ops[0].FilePath != tc.wantFilePath {
				t.Fatalf("FilePath = %q, want %q", ops[0].FilePath, tc.wantFilePath)
			}
			if ops[0].Language != tc.wantLang {
				t.Fatalf("Language = %q, want %q", ops[0].Language, tc.wantLang)
			}
		})
	}
}
