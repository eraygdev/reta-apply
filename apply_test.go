package apply

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"

	"strconv"
)

func TestDetectLanguageAndHasElision(t *testing.T) {
	langCases := []struct {
		file  string
		fence string
		want  string
	}{
		{"cmd/app/main.go", "", "go"},
		{"src/app.tsx", "", "tsx"},
		{"Makefile", "", "makefile"},
		{"Dockerfile", "", "dockerfile"},
		{"Containerfile", "", "dockerfile"},
		{"notes.unknown", "Rust", "rust"},
		{"README", "", "plaintext"},
	}
	for _, tc := range langCases {
		t.Run("DetectLanguage/"+tc.file, func(t *testing.T) {
			if got := DetectLanguage(tc.file, tc.fence); got != tc.want {
				t.Fatalf("DetectLanguage(%q, %q) = %q, want %q", tc.file, tc.fence, got, tc.want)
			}
		})
	}

	elisionCases := []struct {
		name string
		code string
		want bool
	}{
		{"js_existing", "func a() {\n  // ... existing code ...\n}", true},
		{"py_rest", "def a():\n    # ... rest of file\n", true},
		{"bare_comment_dots", "// ...\n", true},
		{"turkish_elision", "... mevcut kod ...\n", true},
		{"normal_spread", "const arr = [...items, 1];\n", false},
		{"plain_code", "return nil\n", false},
	}
	for _, tc := range elisionCases {
		t.Run("HasElision/"+tc.name, func(t *testing.T) {
			if got := HasElision(tc.code); got != tc.want {
				t.Fatalf("HasElision() = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestParseMarkdownFormats(t *testing.T) {
	cases := []struct {
		name string
		md   string
		want []ParsedOp
	}{
		{
			name: "turkish_numbered_find_replace",
			md: strings.Join([]string{
				"### 1. `internal/app.go`",
				"Update `handleSave`:",
				"1. **Bul (Mevcut):**",
				"```go",
				"return 1",
				"```",
				"2. **Değiştir:**",
				"```go",
				"return 2",
				"```",
			}, "\n"),
			want: []ParsedOp{{
				Index:       1,
				FilePath:    "internal/app.go",
				Language:    "go",
				Kind:        OpReplace,
				Find:        "return 1",
				Replace:     "return 2",
				RawMarkdown: "### 1. `internal/app.go`\n\n1. **Bul (Mevcut):**\n```go\nreturn 1\n```\n\n2. **Değiştir:**\n```go\nreturn 2\n```",
				ScopeHint:   "handleSave",
			}},
		},
		{
			name: "english_labels_insert_delete_and_full_file",
			md: strings.Join([]string{
				"**File:** `.gitignore`:",
				"Insert After:",
				"```bash",
				"dist/",
				"```",
				"With:",
				"```bash",
				"coverage/",
				"```",
				"",
				"`old.py`",
				"Delete:",
				"```python",
				"dead()",
				"```",
				"",
				"```go:cmd/new.go",
				"package main",
				"```",
				"delete file legacy.txt",
			}, "\n"),
			want: []ParsedOp{
				{Index: 1, FilePath: ".gitignore", Language: "bash", Kind: OpInsertAfter, Find: "dist/", Replace: "coverage/", RawMarkdown: "**File:** `.gitignore`:\n\nInsert After:\n```bash\ndist/\n```\n\nWith:\n```bash\ncoverage/\n```"},
				{Index: 2, FilePath: "old.py", Language: "python", Kind: OpDelete, Find: "dead()", RawMarkdown: "`old.py`\n\nDelete:\n```python\ndead()\n```"},
				{Index: 3, FilePath: "cmd/new.go", Language: "go", Kind: OpWriteFile, Replace: "package main", RawMarkdown: "```go:cmd/new.go\npackage main\n```"},
				{Index: 4, FilePath: "legacy.txt", Language: "plaintext", Kind: OpDeleteFile, RawMarkdown: "delete file legacy.txt"},
			},
		},
		{
			name: "aider_search_replace_and_elision_in_find",
			md: strings.Join([]string{
				"```python file=src/calc.py",
				"<<<<<<< SEARCH",
				"# ... existing code ...",
				"x = 1",
				"=======",
				"x = 2",
				">>>>>>> REPLACE",
				"```",
			}, "\n"),
			want: []ParsedOp{{
				Index:       1,
				FilePath:    "src/calc.py",
				Language:    "python",
				Kind:        OpReplace,
				Find:        "# ... existing code ...\nx = 1",
				Replace:     "x = 2",
				RawMarkdown: "```python file=src/calc.py\n<<<<<<< SEARCH\n# ... existing code ...\nx = 1\n=======\nx = 2\n>>>>>>> REPLACE\n```",
				HasElision:  true,
			}},
		},
		{
			name: "unified_diff_multifile_create_modify_delete",
			md: strings.Join([]string{
				"```diff",
				"diff --git a/a.go b/a.go",
				"index 111..222 100644",
				"--- a/a.go",
				"+++ b/a.go",
				"@@ -1,2 +1,2 @@",
				"-old()",
				"+new()",
				" keep()",
				`\ No newline at end of file`,
				"diff --git a/new.go b/new.go",
				"--- /dev/null",
				"+++ b/new.go",
				"@@ -0,0 +1,1 @@",
				"+package newpkg",
				"diff --git a/drop.go b/drop.go",
				"--- a/drop.go",
				"+++ /dev/null",
				"```",
			}, "\n"),
			want: []ParsedOp{
				{Index: 1, FilePath: "a.go", Language: "go", Kind: OpReplace, Find: "old()\nkeep()", Replace: "new()\nkeep()", RawMarkdown: "--- a/a.go\n+++ b/a.go\n@@ -1,2 +1,2 @@\n-old()\n+new()\n keep()\n\\ No newline at end of file"},
				{Index: 2, FilePath: "new.go", Language: "go", Kind: OpWriteFile, Replace: "package newpkg", RawMarkdown: "--- /dev/null\n+++ b/new.go\n@@ -0,0 +1,1 @@\n+package newpkg"},
				{Index: 3, FilePath: "drop.go", Language: "go", Kind: OpDeleteFile, RawMarkdown: "--- a/drop.go\n+++ /dev/null"},
			},
		},
		{
			name: "unlabeled_pair_and_comment_file_hint",
			md: strings.Join([]string{
				"~~~~js",
				"// file: web/app.js",
				"const a = 1;",
				"~~~~",
				"",
				"```js",
				"const a = 2;",
				"```",
			}, "\n"),
			want: []ParsedOp{{
				Index:       1,
				FilePath:    "web/app.js",
				Language:    "javascript",
				Kind:        OpReplace,
				Find:        "// file: web/app.js\nconst a = 1;",
				Replace:     "const a = 2;",
				RawMarkdown: "~~~~js\n// file: web/app.js\nconst a = 1;\n~~~~\n\n```js\nconst a = 2;\n```",
				IsInferred:  true,
				Warnings:    []string{"Unlabeled consecutive code blocks inferred as Find -> Replace pair."},
			}},
		},
		{
			name: "single_line_new_file_headers",
			md: strings.Join([]string{
				"**New File:** `pkg/created.go`",
				"```go",
				"package pkg",
				"```",
				"Yeni Dosya: pkg/tr.go",
				"```go",
				"package pkg",
				"```",
			}, "\n"),
			want: []ParsedOp{
				{Index: 1, FilePath: "pkg/created.go", Language: "go", Kind: OpWriteFile, Replace: "package pkg", RawMarkdown: "**New File:** `pkg/created.go`\n```go\npackage pkg\n```"},
				{Index: 2, FilePath: "pkg/tr.go", Language: "go", Kind: OpWriteFile, Replace: "package pkg", RawMarkdown: "Yeni Dosya: pkg/tr.go\n```go\npackage pkg\n```"},
			},
		},
		{
			name: "replace_without_find_fallback",
			md: strings.Join([]string{
				"File: README.md",
				"Replace:",
				"````markdown",
				"# Title",
				"```sh",
				"echo hi",
				"```",
				"````",
			}, "\n"),
			want: []ParsedOp{{
				Index:       1,
				FilePath:    "README.md",
				Language:    "markdown",
				Kind:        OpWriteFile,
				Replace:     "# Title\n```sh\necho hi\n```",
				RawMarkdown: "File: README.md\n\nReplace:\n````markdown\n# Title\n```sh\necho hi\n```\n````",
				Warnings:    []string{"Replace block had no preceding Find block; treated as full-file write."},
			}},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := ParseMarkdown(tc.md)
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("ParseMarkdown() = %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestLocateMatchesTiersAndScopeHint(t *testing.T) {
	fileSrc := strings.Join([]string{
		"package demo",
		"",
		"func (s *svc) first() {",
		"\tval := 1000",
		"\treturn",
		"}",
		"",
		"func (s *svc) second() {",
		"\tval := 1000",
		"\treturn",
		"}",
		"",
		"func formatted(items []string) {",
		"\tcall(",
		"\t\t\"alpha\",",
		"\t\t\"beta\",",
		"\t)",
		"}",
		"",
		"func fuzzyTarget() {",
		"\talpha := computeValue(10)",
		"\tbeta := transformValue(alpha)",
		"\tgamma := finalizeResult(beta)",
		"}",
	}, "\n")

	cases := []struct {
		name       string
		op         ParsedOp
		wantMethod MatchMethod
		wantScore  int
		wantScope  string
		wantCount  int
		wantSubstr string
	}{
		{
			name:       "empty_search",
			op:         ParsedOp{Kind: OpReplace, Find: "   "},
			wantMethod: MethodNone,
			wantScore:  0,
			wantCount:  0,
		},
		{
			name:       "exact_with_receiver_scope_hint",
			op:         ParsedOp{Kind: OpReplace, Find: "\tval := 1000\n\treturn", Replace: "\tval := 2000\n\treturn", ScopeHint: "svc.second"},
			wantMethod: MethodExact,
			wantScore:  100,
			wantScope:  "second",
			wantCount:  2,
			wantSubstr: "\tval := 2000",
		},
		{
			name:       "indent_adjusted",
			op:         ParsedOp{Kind: OpReplace, Find: "    val := 1000\n    return", Replace: "    val := 42\n    return"},
			wantMethod: MethodIndent,
			wantScore:  100,
			wantCount:  2,
			wantSubstr: "\tval := 42\n\treturn",
		},
		{
			name:       "token_format_quotes_multiline_trailing_comma",
			op:         ParsedOp{Kind: OpReplace, Find: "call('alpha', 'beta')", Replace: "call('x', 'y')"},
			wantMethod: MethodTokenFormat,
			wantScore:  96,
			wantScope:  "formatted",
			wantCount:  1,
			wantSubstr: "\tcall('x', 'y')",
		},
		{
			name:       "fuzzy_near_match",
			op:         ParsedOp{Kind: OpReplace, Find: "\talpha := computeValue(10)\n\tbeta := transformValue(alpha)\n\tgamma := finalize(beta)", Replace: "\treturn nil"},
			wantMethod: MethodFuzzy,
			wantCount:  1,
		},
		{
			name:       "no_match",
			op:         ParsedOp{Kind: OpReplace, Find: "completelyUnrelatedIdentifierXYZ()"},
			wantMethod: MethodNone,
			wantScore:  0,
			wantCount:  0,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cands, score, method, _ := LocateMatches(fileSrc, tc.op)
			if method != tc.wantMethod || len(cands) != tc.wantCount {
				t.Fatalf("LocateMatches() = (len=%d, score=%d, method=%s), want (len=%d, method=%s)", len(cands), score, method, tc.wantCount, tc.wantMethod)
			}
			if tc.wantScore > 0 && score != tc.wantScore {
				t.Fatalf("score = %d, want %d", score, tc.wantScore)
			}
			if tc.wantScope != "" && cands[0].ScopeName != tc.wantScope {
				t.Fatalf("cands[0].ScopeName = %q, want %q", cands[0].ScopeName, tc.wantScope)
			}
			if tc.wantSubstr != "" && !strings.Contains(cands[0].ReplaceText, tc.wantSubstr) {
				t.Fatalf("ReplaceText = %q, want substr %q", cands[0].ReplaceText, tc.wantSubstr)
			}
		})
	}

	diff := BuildUnifiedDiff("a\nb", "a\nc\nd", 10)
	if len(diff) != 4 || diff[0].Type != DiffEqual || diff[1].Type != DiffDelete || diff[2].Type != DiffAdd || diff[3].OldLine != 0 {
		t.Fatalf("unexpected BuildUnifiedDiff result: %+v", diff)
	}
}

func TestResolveSafeProjectPathAndToken(t *testing.T) {
	dir := enterTempDir(t)
	root := resolveAbs(dir)

	tokA, err := GenerateSessionToken()
	tokB, err2 := GenerateSessionToken()
	if err != nil || err2 != nil || len(tokA) != 32 || tokA == tokB {
		t.Fatalf("unexpected session tokens: %q vs %q (%v, %v)", tokA, tokB, err, err2)
	}

	cases := []struct {
		name    string
		raw     string
		wantErr bool
	}{
		{"empty", "   ", true},
		{"parent_escape", "../secret.txt", true},
		{"dot_root", ".", true},
		{"dot_env", ".env", true},
		{"dot_env_prod", ".env.production", true},
		{"dot_retasign", ".retasign", true},
		{"go_sum", "go.sum", true},
		{"git_config", ".git/config", true},
		{"env_example_allowed", ".env.example", false},
		{"nested_new_file", "internal/sub/file.go", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, _, err := resolveSafeProjectPath(root, tc.raw)
			if (err != nil) != tc.wantErr {
				t.Fatalf("resolveSafeProjectPath(%q) err=%v, wantErr=%v", tc.raw, err, tc.wantErr)
			}
		})
	}

	if runtime.GOOS != "windows" {
		outside := t.TempDir()
		linkPath := filepath.Join(root, "escape-link")
		if symErr := os.Symlink(outside, linkPath); symErr == nil {
			if _, _, err := resolveSafeProjectPath(root, "escape-link/pwn.txt"); err == nil {
				t.Fatal("expected symlink escaping root to be rejected")
			}
		}
	}
}

func TestAnalyzeApplyAndUndoLifecycle(t *testing.T) {
	dir := enterTempDir(t)
	root := resolveAbs(dir)

	appPath := writeTestFile(t, filepath.Join(root, "app.go"), strings.Join([]string{
		"package main",
		"",
		"func first() int {",
		"\treturn 1",
		"}",
		"",
		"func second() int {",
		"\treturn 1",
		"}",
		"",
		"func third() int {",
		"\treturn 1",
		"}",
	}, "\n")+"\n")
	delPath := writeTestFile(t, filepath.Join(root, "obsolete.txt"), "remove me\n")

	rawOps := []ParsedOp{
		{Index: 1, FilePath: "app.go", Kind: OpReplace, Find: "\treturn 1", Replace: "\treturn 2", ScopeHint: "second"},
		{Index: 2, FilePath: "app.go", Kind: OpInsertBefore, Find: "func third() int {", Replace: "// third comment"},
		{Index: 3, FilePath: "created/sub.txt", Kind: OpWriteFile, Replace: "hello new\n"},
		{Index: 4, FilePath: "obsolete.txt", Kind: OpDeleteFile},
		{Index: 5, FilePath: "missing.txt", Kind: OpDeleteFile},
		{Index: 6, FilePath: "app.go", Kind: OpReplace, Find: "missing", Replace: "x", HasElision: true},
		{Index: 7, FilePath: "../escape.txt", Kind: OpWriteFile, Replace: "bad"},
	}

	res, err := AnalyzeWorkspace(root, rawOps)
	if err != nil {
		t.Fatalf("AnalyzeWorkspace failed: %v", err)
	}
	if res.Summary.Total != 7 || res.Summary.Green != 2 || res.Summary.Yellow != 2 || res.Summary.Red != 3 {
		t.Fatalf("unexpected summary: %+v", res.Summary)
	}
	if !res.Operations[4].Blocked {
		t.Fatal("missing DeleteFile must be marked Blocked")
	}

	appliedIDs, err := ApplySelected(root, rawOps, map[string]int{
		"op-1": 0,
		"op-2": 0,
		"op-3": 0,
		"op-4": 0,
		"op-5": 0,
		"op-6": 0,
	})
	if err != nil {
		t.Fatalf("ApplySelected failed: %v", err)
	}
	if len(appliedIDs) != 4 {
		t.Fatalf("appliedIDs = %v, want 4 applied ops", appliedIDs)
	}

	gotApp := readTestFile(t, appPath)
	assertContains(t, gotApp, "func second() int {\n\treturn 2\n}")
	assertContains(t, gotApp, "// third comment\nfunc third() int {")
	assertFileExists(t, filepath.Join(root, "created", "sub.txt"))
	assertFileNotExists(t, delPath)

	restored, err := UndoLatest(root)
	if err != nil || restored != 3 {
		t.Fatalf("UndoLatest() = (%d, %v), want (3, nil)", restored, err)
	}
	assertNotContains(t, readTestFile(t, appPath), "return 2")
	assertFileNotExists(t, filepath.Join(root, "created", "sub.txt"))
	if gotDel := readTestFile(t, delPath); gotDel != "remove me\n" {
		t.Fatalf("restored obsolete.txt = %q", gotDel)
	}

	if _, err := UndoLatest(root); err == nil {
		t.Fatal("expected error when no undo history remains")
	}
}

func TestApplyRejectsOverlapAndReplaceAll(t *testing.T) {
	dir := enterTempDir(t)
	root := resolveAbs(dir)

	filePath := writeTestFile(t, filepath.Join(root, "multi.txt"), "foo 1\nfoo 2\n")
	replaceAllOps := []ParsedOp{{Index: 1, FilePath: "multi.txt", Kind: OpReplaceAll, Find: "foo", Replace: "bar"}}
	ids, err := ApplySelected(root, replaceAllOps, map[string]int{"op-1": 0})
	if err != nil || len(ids) != 1 {
		t.Fatalf("OpReplaceAll failed: ids=%v err=%v", ids, err)
	}
	if got := readTestFile(t, filePath); got != "bar 1\nbar 2\n" {
		t.Fatalf("OpReplaceAll result = %q", got)
	}

	overlapOps := []ParsedOp{
		{Index: 1, FilePath: "multi.txt", Kind: OpReplace, Find: "bar 1\nbar 2", Replace: "x"},
		{Index: 2, FilePath: "multi.txt", Kind: OpReplace, Find: "bar 2", Replace: "y"},
	}
	if _, err := ApplySelected(root, overlapOps, map[string]int{"op-1": 0, "op-2": 0}); err == nil {
		t.Fatal("expected overlapping edits error")
	}

	mixedOps := []ParsedOp{
		{Index: 1, FilePath: "multi.txt", Kind: OpWriteFile, Replace: "fresh"},
		{Index: 2, FilePath: "multi.txt", Kind: OpReplace, Find: "bar 1", Replace: "z"},
	}
	if _, err := ApplySelected(root, mixedOps, map[string]int{"op-1": 0, "op-2": 0}); err == nil {
		t.Fatal("expected combining WriteFile and Replace on same file to fail")
	}
}

func TestServerHandlersAndTokenAuth(t *testing.T) {
	dir := enterTempDir(t)
	root := resolveAbs(dir)
	targetPath := writeTestFile(t, filepath.Join(root, "demo.txt"), "alpha\nbeta\n")

	state := &serverState{
		Root:        root,
		Token:       "secret-token",
		ShutdownSig: make(chan struct{}),
	}

	unauthReq := httptest.NewRequest(http.MethodGet, "/?token=wrong", nil)
	unauthRec := httptest.NewRecorder()
	state.handleIndex(unauthRec, unauthReq)
	if unauthRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d", unauthRec.Code)
	}

	idxReq := httptest.NewRequest(http.MethodGet, "/?token=secret-token", nil)
	idxRec := httptest.NewRecorder()
	state.handleIndex(idxRec, idxReq)
	if idxRec.Code != http.StatusOK || !strings.Contains(idxRec.Body.String(), "reta") {
		t.Fatalf("unexpected handleIndex response: code=%d", idxRec.Code)
	}

	md := "`demo.txt`\nFind:\n```text\nalpha\n```\nReplace:\n```text\nALPHA\n```"
	analyzeBody, _ := json.Marshal(map[string]string{"markdown": md})
	analyzeReq := httptest.NewRequest(http.MethodPost, "/api/analyze", bytes.NewReader(analyzeBody))
	analyzeReq.Header.Set("X-Reta-Token", "secret-token")
	analyzeRec := httptest.NewRecorder()
	state.handleAPIAnalyze(analyzeRec, analyzeReq)
	if analyzeRec.Code != http.StatusOK {
		t.Fatalf("handleAPIAnalyze code=%d body=%s", analyzeRec.Code, analyzeRec.Body.String())
	}

	getApplyReq := httptest.NewRequest(http.MethodGet, "/api/apply?token=secret-token", nil)
	getApplyRec := httptest.NewRecorder()
	state.handleAPIApply(getApplyRec, getApplyReq)
	if getApplyRec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("expected 405 for GET /api/apply, got %d", getApplyRec.Code)
	}

	applyBody := []byte(`{"selected":{"op-1":0}}`)
	applyReq := httptest.NewRequest(http.MethodPost, "/api/apply", bytes.NewReader(applyBody))
	applyReq.Header.Set("X-Reta-Token", "secret-token")
	applyRec := httptest.NewRecorder()
	state.handleAPIApply(applyRec, applyReq)
	if applyRec.Code != http.StatusOK {
		t.Fatalf("handleAPIApply code=%d body=%s", applyRec.Code, applyRec.Body.String())
	}
	var applyResp struct {
		AppliedCount int      `json:"applied_count"`
		AppliedIDs   []string `json:"applied_ids"`
	}
	if err := json.Unmarshal(applyRec.Body.Bytes(), &applyResp); err != nil {
		t.Fatal(err)
	}
	if applyResp.AppliedCount != 1 || len(applyResp.AppliedIDs) != 1 || applyResp.AppliedIDs[0] != "op-1" {
		t.Fatalf("unexpected applyResp: %+v", applyResp)
	}
	assertContains(t, readTestFile(t, targetPath), "ALPHA")

	undoReq := httptest.NewRequest(http.MethodPost, "/api/undo?token=secret-token", nil)
	undoRec := httptest.NewRecorder()
	state.handleAPIUndo(undoRec, undoReq)
	if undoRec.Code != http.StatusOK {
		t.Fatalf("handleAPIUndo code=%d body=%s", undoRec.Code, undoRec.Body.String())
	}
	assertNotContains(t, readTestFile(t, targetPath), "ALPHA")

	closeReq := httptest.NewRequest(http.MethodPost, "/api/close?token=secret-token", nil)
	closeRec := httptest.NewRecorder()
	state.handleAPIClose(closeRec, closeReq)
	if closeRec.Code != http.StatusOK {
		t.Fatalf("handleAPIClose code=%d", closeRec.Code)
	}
	select {
	case <-state.ShutdownSig:
	case <-time.After(2 * time.Second):
		t.Fatal("ShutdownSig was not closed after /api/close")
	}
}

func TestRunCLIValidationAndUndo(t *testing.T) {
	dir := enterTempDir(t)
	silenceStdio(t)

	cases := []struct {
		name string
		args []string
		code int
	}{
		{"help", []string{"--help"}, 0},
		{"unknown_flag", []string{"--unknown"}, 2},
		{"undo_and_redo", []string{"--undo", "--redo"}, 2},
		{"undo_with_file", []string{"--undo", "patch.md"}, 2},
		{"redo_with_file", []string{"--redo", "patch.md"}, 2},
		{"undo_with_stdin", []string{"--undo", "--stdin"}, 2},
		{"redo_with_stdin", []string{"--redo", "--stdin"}, 2},
		{"watch_with_undo", []string{"--watch", "--undo"}, 2},
		{"watch_with_file", []string{"-w", "patch.md"}, 2},
		{"watch_multiple", []string{"--watch", "--watch-stop"}, 2},
		{"watch_disabled", []string{"--watch"}, 1},
		{"watch_fg_disabled", []string{"--watch-fg"}, 1},
		{"watch_status", []string{"--watch-status"}, 0},
		{"watch_stop_when_idle", []string{"--watch-stop"}, 0},
		{"watch_ensure_when_disabled", []string{"--watch-ensure"}, 0},
		{"stdin_with_file", []string{"--stdin", "patch.md"}, 2},
		{"unsigned_project", []string{"--undo"}, 1},
		{"unsigned_redo", []string{"--redo"}, 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assertExitCode(t, Run(tc.args), tc.code)
		})
	}

	writeTestSignature(t, dir)
	assertExitCode(t, Run([]string{"--undo"}), 1)
	assertExitCode(t, Run([]string{"--redo"}), 1)
	assertExitCode(t, Run([]string{"missing.md"}), 1)
	assertExitCode(t, Run([]string{"a.md", "b.md"}), 2)

	root := resolveAbs(dir)
	target := writeTestFile(t, filepath.Join(root, "x.txt"), "before\n")
	if _, err := ApplySelected(root, []ParsedOp{{Index: 1, FilePath: "x.txt", Kind: OpReplace, Find: "before", Replace: "after"}}, map[string]int{"op-1": 0}); err != nil {
		t.Fatal(err)
	}
	assertExitCode(t, Run([]string{"--undo"}), 0)
	if got := readTestFile(t, target); got != "before\n" {
		t.Fatalf("x.txt after --undo = %q, want before\\n", got)
	}
	assertExitCode(t, Run([]string{"--redo"}), 0)
	if got := readTestFile(t, target); got != "after\n" {
		t.Fatalf("x.txt after --redo = %q, want after\\n", got)
	}

	if gotEditor := (Deps{}).editorName(); gotEditor != DefaultEditor {
		t.Fatalf("default Editor() = %q, want %q", gotEditor, DefaultEditor)
	}
}

func TestParseMarkdownExtendedFormats(t *testing.T) {
	cases := []struct {
		name string
		md   string
		want []ParsedOp
	}{
		{
			name: "bare_search_replace_outside_fence",
			md: strings.Join([]string{
				"File: bare.go",
				"<<<<<<< SEARCH",
				"old()",
				"=======",
				"new()",
				">>>>>>> REPLACE",
			}, "\n"),
			want: []ParsedOp{{
				Index:       1,
				FilePath:    "bare.go",
				Language:    "go",
				Kind:        OpReplace,
				Find:        "old()",
				Replace:     "new()",
				RawMarkdown: "File: bare.go\n\n<<<<<<< SEARCH\nold()\n=======\nnew()\n>>>>>>> REPLACE",
			}},
		},
		{
			name: "unclosed_fence_full_file",
			md:   "File: note.txt\nFull File:\n```text\nline1",
			want: []ParsedOp{{
				Index:       1,
				FilePath:    "note.txt",
				Language:    "text",
				Kind:        OpWriteFile,
				Replace:     "line1",
				RawMarkdown: "File: note.txt\n\n```text\nline1",
				ParseError:  "Code block fence is unclosed (missing closing fence).",
			}},
		},
		{
			name: "empty_replace_becomes_delete_and_replace_all_insert_before",
			md: strings.Join([]string{
				"File: app.go",
				"Find:",
				"```go",
				"dead()",
				"```",
				"Replace:",
				"```go",
				"```",
				"Replace All:",
				"```go",
				"foo",
				"```",
				"With:",
				"```go",
				"bar",
				"```",
				"Insert Before:",
				"```go",
				"func main()",
				"```",
				"With:",
				"```go",
				"// entry",
				"```",
			}, "\n"),
			want: []ParsedOp{
				{Index: 1, FilePath: "app.go", Language: "go", Kind: OpDelete, Find: "dead()", RawMarkdown: "File: app.go\n\nFind:\n```go\ndead()\n```\n\nReplace:\n```go\n```"},
				{Index: 2, FilePath: "app.go", Language: "go", Kind: OpReplaceAll, Find: "foo", Replace: "bar", RawMarkdown: "File: app.go\n\nReplace All:\n```go\nfoo\n```\n\nWith:\n```go\nbar\n```"},
				{Index: 3, FilePath: "app.go", Language: "go", Kind: OpInsertBefore, Find: "func main()", Replace: "// entry", RawMarkdown: "File: app.go\n\nInsert Before:\n```go\nfunc main()\n```\n\nWith:\n```go\n// entry\n```"},
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := ParseMarkdown(tc.md)
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("ParseMarkdown() = %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestApplyInsertAfterDeleteOverwriteAndMissingFile(t *testing.T) {
	dir := enterTempDir(t)
	root := resolveAbs(dir)

	srcPath := writeTestFile(t, filepath.Join(root, "src.txt"), "alpha\nremove_me\nomega\n")
	overwritePath := writeTestFile(t, filepath.Join(root, "overwrite.txt"), "old-content\n")

	ops := []ParsedOp{
		{Index: 1, FilePath: "src.txt", Kind: OpInsertAfter, Find: "alpha", Replace: "inserted"},
		{Index: 2, FilePath: "src.txt", Kind: OpDelete, Find: "remove_me"},
		{Index: 3, FilePath: "overwrite.txt", Kind: OpWriteFile, Replace: "new-content\n"},
		{Index: 4, FilePath: "missing.txt", Kind: OpReplace, Find: "x", Replace: "y"},
	}

	res, err := AnalyzeWorkspace(root, ops)
	if err != nil {
		t.Fatalf("AnalyzeWorkspace failed: %v", err)
	}
	if res.Operations[2].Method != MethodFullFile || res.Operations[2].Tier != TierYellow {
		t.Fatalf("expected overwrite OpWriteFile to be MethodFullFile/TierYellow, got %+v", res.Operations[2])
	}
	if !res.Operations[3].Blocked || res.Operations[3].Tier != TierRed {
		t.Fatalf("expected missing target file to be blocked TierRed, got %+v", res.Operations[3])
	}

	applied, err := ApplySelected(root, ops, map[string]int{"op-1": 0, "op-2": 0, "op-3": 0, "op-4": 0})
	if err != nil || len(applied) != 3 {
		t.Fatalf("ApplySelected() = (%v, %v), want 3 applied ops", applied, err)
	}
	if got := readTestFile(t, srcPath); got != "alpha\ninserted\n\nomega\n" {
		t.Fatalf("src.txt = %q", got)
	}
	if got := readTestFile(t, overwritePath); got != "new-content\n" {
		t.Fatalf("overwrite.txt = %q", got)
	}

	restored, err := UndoLatest(root)
	if err != nil || restored != 2 {
		t.Fatalf("UndoLatest() = (%d, %v), want (2, nil)", restored, err)
	}
	if got := readTestFile(t, overwritePath); got != "old-content\n" {
		t.Fatalf("overwrite.txt after undo = %q", got)
	}
}

func TestServerAdditionalEndpointsAndErrors(t *testing.T) {
	dir := enterTempDir(t)
	root := resolveAbs(dir)
	writeTestFile(t, filepath.Join(root, "demo.txt"), "hello\n")

	state := &serverState{
		Root:        root,
		Token:       "tok123",
		Markdown:    "`demo.txt`\nFind:\n```text\nhello\n```\nReplace:\n```text\nworld\n```",
		ShutdownSig: make(chan struct{}),
	}

	cssRec := httptest.NewRecorder()
	handleStaticAsset("web/styles.css", "text/css; charset=utf-8")(cssRec, httptest.NewRequest(http.MethodGet, "/styles.css", nil))
	if cssRec.Code != http.StatusOK || !strings.Contains(cssRec.Header().Get("Content-Type"), "text/css") {
		t.Fatalf("styles.css GET = %d (%s)", cssRec.Code, cssRec.Header().Get("Content-Type"))
	}

	commonRec := httptest.NewRecorder()
	handleStaticAsset("web/common.js", "application/javascript; charset=utf-8")(commonRec, httptest.NewRequest(http.MethodGet, "/common.js", nil))
	if commonRec.Code != http.StatusOK || !strings.Contains(commonRec.Body.String(), "RetaApplyCommon") {
		t.Fatalf("common.js GET = %d", commonRec.Code)
	}

	cssPostRec := httptest.NewRecorder()
	handleStaticAsset("web/styles.css", "text/css")(cssPostRec, httptest.NewRequest(http.MethodPost, "/styles.css", nil))
	if cssPostRec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("styles.css POST = %d, want 405", cssPostRec.Code)
	}

	missAssetRec := httptest.NewRecorder()
	handleStaticAsset("web/missing.css", "text/css")(missAssetRec, httptest.NewRequest(http.MethodGet, "/missing.css", nil))
	if missAssetRec.Code != http.StatusNotFound {
		t.Fatalf("missing asset = %d, want 404", missAssetRec.Code)
	}

	notFoundIdx := httptest.NewRecorder()
	state.handleIndex(notFoundIdx, httptest.NewRequest(http.MethodGet, "/other?token=tok123", nil))
	if notFoundIdx.Code != http.StatusNotFound {
		t.Fatalf("handleIndex(/other) = %d, want 404", notFoundIdx.Code)
	}

	getAnalyzeRec := httptest.NewRecorder()
	state.handleAPIAnalyze(getAnalyzeRec, httptest.NewRequest(http.MethodGet, "/api/analyze?token=tok123", nil))
	if getAnalyzeRec.Code != http.StatusOK || len(state.RawOps) != 1 {
		t.Fatalf("GET /api/analyze = %d, RawOps=%d", getAnalyzeRec.Code, len(state.RawOps))
	}

	badAnalyzeRec := httptest.NewRecorder()
	state.handleAPIAnalyze(badAnalyzeRec, httptest.NewRequest(http.MethodPost, "/api/analyze?token=tok123", strings.NewReader("{bad")))
	if badAnalyzeRec.Code != http.StatusBadRequest {
		t.Fatalf("POST invalid JSON /api/analyze = %d, want 400", badAnalyzeRec.Code)
	}

	badApplyRec := httptest.NewRecorder()
	state.handleAPIApply(badApplyRec, httptest.NewRequest(http.MethodPost, "/api/apply?token=tok123", strings.NewReader("{bad")))
	if badApplyRec.Code != http.StatusBadRequest {
		t.Fatalf("POST invalid JSON /api/apply = %d, want 400", badApplyRec.Code)
	}

	noUndoRec := httptest.NewRecorder()
	state.handleAPIUndo(noUndoRec, httptest.NewRequest(http.MethodPost, "/api/undo?token=tok123", nil))
	if noUndoRec.Code != http.StatusBadRequest {
		t.Fatalf("POST /api/undo without history = %d, want 400", noUndoRec.Code)
	}

	clipUnauthRec := httptest.NewRecorder()
	state.handleAPIClipboard(clipUnauthRec, httptest.NewRequest(http.MethodGet, "/api/clipboard", nil))
	if clipUnauthRec.Code != http.StatusUnauthorized {
		t.Fatalf("GET /api/clipboard unauth = %d, want 401", clipUnauthRec.Code)
	}

	openEscapeRec := httptest.NewRecorder()
	state.handleAPIOpen(openEscapeRec, httptest.NewRequest(http.MethodPost, "/api/open?token=tok123", strings.NewReader(`{"path":"../escape.txt","line":1}`)))
	if openEscapeRec.Code != http.StatusInternalServerError {
		t.Fatalf("POST /api/open escape = %d, want 500", openEscapeRec.Code)
	}

	openMissingRec := httptest.NewRecorder()
	state.handleAPIOpen(openMissingRec, httptest.NewRequest(http.MethodPost, "/api/open?token=tok123", strings.NewReader(`{"path":"missing.txt","line":2}`)))
	if openMissingRec.Code != http.StatusOK || !strings.Contains(openMissingRec.Body.String(), "does not exist") {
		t.Fatalf("POST /api/open missing = %d body=%s", openMissingRec.Code, openMissingRec.Body.String())
	}

	closeGetRec := httptest.NewRecorder()
	state.handleAPIClose(closeGetRec, httptest.NewRequest(http.MethodGet, "/api/close?token=tok123", nil))
	if closeGetRec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET /api/close = %d, want 405", closeGetRec.Code)
	}
}

func TestAlreadyAppliedMatches(t *testing.T) {
	fileSrc := strings.Join([]string{
		"package demo",
		"",
		"// header",
		"func main() {",
		"\treturn computeSum(a, b)",
		"}",
		"// footer",
	}, "\n")

	cases := []struct {
		name       string
		op         ParsedOp
		wantMethod MatchMethod
	}{
		{
			name:       "identical_find_and_replace",
			op:         ParsedOp{Kind: OpReplace, Find: "package demo", Replace: "package demo"},
			wantMethod: MethodAlreadyApplied,
		},
		{
			name:       "replace_already_present_multi_token",
			op:         ParsedOp{Kind: OpReplace, Find: "return oldCalc(a, b)", Replace: "\treturn computeSum(a, b)"},
			wantMethod: MethodAlreadyApplied,
		},
		{
			name:       "trivial_single_line_replace_not_false_positive",
			op:         ParsedOp{Kind: OpReplace, Find: "missingFunc()", Replace: "package demo"},
			wantMethod: MethodNone,
		},
		{
			name:       "insert_before_already_present",
			op:         ParsedOp{Kind: OpInsertBefore, Find: "func main() {", Replace: "// header"},
			wantMethod: MethodAlreadyApplied,
		},
		{
			name:       "insert_after_already_present",
			op:         ParsedOp{Kind: OpInsertAfter, Find: "}", Replace: "// footer"},
			wantMethod: MethodAlreadyApplied,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, _, method, _ := LocateMatches(fileSrc, tc.op)
			if method != tc.wantMethod {
				t.Fatalf("LocateMatches() method = %s, want %s", method, tc.wantMethod)
			}
		})
	}
}

func TestScopeIsolationRedoAndMaxUndoPruning(t *testing.T) {
	dir := enterTempDir(t)
	root := resolveAbs(dir)
	writeTestSignature(t, root)

	webFile := writeTestFile(t, filepath.Join(root, "web.txt"), "w0\n")
	hudFile := writeTestFile(t, filepath.Join(root, "hud.txt"), "h0\n")

	webOps := []ParsedOp{{Index: 1, FilePath: "web.txt", Kind: OpReplace, Find: "w0", Replace: "w1"}}
	hudOps := []ParsedOp{{Index: 1, FilePath: "hud.txt", Kind: OpReplace, Find: "h0", Replace: "h1"}}

	if _, err := ApplySelectedWithScope(ApplyRequest{Root: root, RawOps: webOps, SelectedIDs: map[string]int{"op-1": 0}, Scope: ScopeWeb}); err != nil {
		t.Fatal(err)
	}
	if _, err := ApplySelectedWithScope(ApplyRequest{Root: root, RawOps: hudOps, SelectedIDs: map[string]int{"op-1": 0}, Scope: ScopeHUD}); err != nil {
		t.Fatal(err)
	}

	if _, _, err := UndoScope(ScopeWeb, root); err != nil {
		t.Fatalf("UndoScope(ScopeWeb) failed: %v", err)
	}
	if got := readTestFile(t, webFile); got != "w0\n" {
		t.Fatalf("web.txt after ScopeWeb undo = %q, want w0\\n", got)
	}
	if got := readTestFile(t, hudFile); got != "h1\n" {
		t.Fatalf("hud.txt must stay unaffected by ScopeWeb undo, got %q", got)
	}

	if _, _, err := RedoScope(ScopeWeb, root); err != nil {
		t.Fatalf("RedoScope(ScopeWeb) failed: %v", err)
	}
	if got := readTestFile(t, webFile); got != "w1\n" {
		t.Fatalf("web.txt after ScopeWeb redo = %q, want w1\\n", got)
	}

	if _, _, err := UndoScope(ScopeWeb, root); err != nil {
		t.Fatal(err)
	}
	freshWebOps := []ParsedOp{{Index: 1, FilePath: "web.txt", Kind: OpReplace, Find: "w0", Replace: "w2"}}
	if _, err := ApplySelectedWithScope(ApplyRequest{Root: root, RawOps: freshWebOps, SelectedIDs: map[string]int{"op-1": 0}, Scope: ScopeWeb}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := RedoScope(ScopeWeb, root); err == nil {
		t.Fatal("expected new apply to invalidate ScopeWeb redo history")
	}

	if err := ClearScopeHistory(ScopeWeb); err != nil {
		t.Fatalf("ClearScopeHistory(ScopeWeb) failed: %v", err)
	}
	if _, _, err := UndoScope(ScopeWeb, root); err == nil {
		t.Fatal("expected empty ScopeWeb undo history after ClearScopeHistory")
	}

	countFile := writeTestFile(t, filepath.Join(root, "seq.txt"), "step-0\n")
	for step := 1; step <= maxUndoSteps+2; step++ {
		prev := "step-" + strconv.Itoa(step-1)
		next := "step-" + strconv.Itoa(step)
		seqOps := []ParsedOp{{Index: 1, FilePath: "seq.txt", Kind: OpReplace, Find: prev, Replace: next}}
		if _, err := ApplySelectedWithScope(ApplyRequest{Root: root, RawOps: seqOps, SelectedIDs: map[string]int{"op-1": 0}, Scope: ScopeWeb}); err != nil {
			t.Fatalf("step %d failed: %v", step, err)
		}
	}
	for i := 0; i < maxUndoSteps; i++ {
		if _, _, err := UndoScope(ScopeWeb, root); err != nil {
			t.Fatalf("undo %d failed: %v", i+1, err)
		}
	}
	if _, _, err := UndoScope(ScopeWeb, root); err == nil {
		t.Fatal("expected undo history to be capped at maxUndoSteps")
	}
	if got := readTestFile(t, countFile); got != "step-2\n" {
		t.Fatalf("seq.txt after maxUndoSteps undos = %q, want step-2\\n", got)
	}
}

func TestHUDAndRedoServerEndpoints(t *testing.T) {
	dir := enterTempDir(t)
	root := resolveAbs(dir)
	writeTestSignature(t, root)
	otherSigned := resolveAbs(t.TempDir())
	writeTestSignature(t, otherSigned)
	unsignedDir := resolveAbs(t.TempDir())

	targetPath := writeTestFile(t, filepath.Join(root, "demo.txt"), "alpha\n")
	md := "`demo.txt`\nFind:\n```text\nalpha\n```\nReplace:\n```text\nOMEGA\n```"

	state := &serverState{
		Root:          root,
		Token:         "hud-tok",
		Markdown:      md,
		RawOps:        ParseMarkdown(md),
		OpenProjects:  []string{root, otherSigned},
		HUDSizePreset: hudSizeMedium,
		ShutdownSig:   make(chan struct{}),
	}

	pingUnauth := httptest.NewRecorder()
	state.handleAPIPing(pingUnauth, httptest.NewRequest(http.MethodGet, "/api/ping", nil))
	if pingUnauth.Code != http.StatusUnauthorized {
		t.Fatalf("GET /api/ping unauth = %d, want 401", pingUnauth.Code)
	}
	pingRec := httptest.NewRecorder()
	state.handleAPIPing(pingRec, httptest.NewRequest(http.MethodGet, "/api/ping?token=hud-tok", nil))
	if pingRec.Code != http.StatusOK {
		t.Fatalf("GET /api/ping = %d, want 200", pingRec.Code)
	}

	hudRec := httptest.NewRecorder()
	state.handleHUD(hudRec, httptest.NewRequest(http.MethodGet, "/hud?token=hud-tok", nil))
	if hudRec.Code != http.StatusOK || !strings.Contains(hudRec.Body.String(), "reta apply HUD") {
		t.Fatalf("GET /hud = %d", hudRec.Code)
	}

	stateRec := httptest.NewRecorder()
	state.handleAPIHUDState(stateRec, httptest.NewRequest(http.MethodGet, "/api/hud/state?token=hud-tok", nil))
	if stateRec.Code != http.StatusOK || !strings.Contains(stateRec.Body.String(), filepath.Base(root)) || !strings.Contains(stateRec.Body.String(), `"dimensions"`) {
		t.Fatalf("GET /api/hud/state = %d body=%s", stateRec.Code, stateRec.Body.String())
	}

	badSizeRec := httptest.NewRecorder()
	state.handleAPIHUDSize(badSizeRec, httptest.NewRequest(http.MethodPost, "/api/hud/size?token=hud-tok", strings.NewReader(`{"size":"xl"}`)))
	if badSizeRec.Code != http.StatusBadRequest {
		t.Fatalf("POST /api/hud/size invalid = %d, want 400", badSizeRec.Code)
	}
	okSizeRec := httptest.NewRecorder()
	state.handleAPIHUDSize(okSizeRec, httptest.NewRequest(http.MethodPost, "/api/hud/size?token=hud-tok", strings.NewReader(`{"size":"lg"}`)))
	if okSizeRec.Code != http.StatusOK || state.HUDSizePreset != hudSizeLarge || loadHUDSizePref() != hudSizeLarge {
		t.Fatalf("POST /api/hud/size failed: code=%d preset=%q", okSizeRec.Code, state.HUDSizePreset)
	}

	unsignedProjRec := httptest.NewRecorder()
	state.handleAPIHUDProject(unsignedProjRec, httptest.NewRequest(http.MethodPost, "/api/hud/project?token=hud-tok", strings.NewReader(`{"root":"`+filepath.ToSlash(unsignedDir)+`"}`)))
	if unsignedProjRec.Code != http.StatusBadRequest {
		t.Fatalf("POST /api/hud/project unsigned = %d, want 400", unsignedProjRec.Code)
	}
	okProjRec := httptest.NewRecorder()
	state.handleAPIHUDProject(okProjRec, httptest.NewRequest(http.MethodPost, "/api/hud/project?token=hud-tok", strings.NewReader(`{"root":"`+filepath.ToSlash(otherSigned)+`"}`)))
	if okProjRec.Code != http.StatusOK || state.Root != otherSigned {
		t.Fatalf("POST /api/hud/project valid = %d root=%q", okProjRec.Code, state.Root)
	}

	state.Root = root
	applyRec := httptest.NewRecorder()
	state.handleAPIApply(applyRec, httptest.NewRequest(http.MethodPost, "/api/apply?token=hud-tok", strings.NewReader(`{"selected":{"op-1":0},"scope":"web"}`)))
	if applyRec.Code != http.StatusOK {
		t.Fatalf("POST /api/apply = %d body=%s", applyRec.Code, applyRec.Body.String())
	}
	undoRec := httptest.NewRecorder()
	state.handleAPIUndo(undoRec, httptest.NewRequest(http.MethodPost, "/api/undo?token=hud-tok", strings.NewReader(`{"scope":"web"}`)))
	if undoRec.Code != http.StatusOK {
		t.Fatalf("POST /api/undo = %d body=%s", undoRec.Code, undoRec.Body.String())
	}
	redoRec := httptest.NewRecorder()
	state.handleAPIRedo(redoRec, httptest.NewRequest(http.MethodPost, "/api/redo?token=hud-tok", strings.NewReader(`{"scope":"web"}`)))
	if redoRec.Code != http.StatusOK || !strings.Contains(redoRec.Body.String(), `"reapplied_count":1`) {
		t.Fatalf("POST /api/redo = %d body=%s", redoRec.Code, redoRec.Body.String())
	}
	if got := readTestFile(t, targetPath); got != "OMEGA\n" {
		t.Fatalf("demo.txt after /api/redo = %q, want OMEGA\\n", got)
	}

	staleDismissRec := httptest.NewRecorder()
	state.handleAPIHUDDismiss(staleDismissRec, httptest.NewRequest(http.MethodPost, "/api/hud/dismiss?token=hud-tok&hash=oldhash", nil))
	if staleDismissRec.Code != http.StatusOK || state.DismissedHash != "" {
		t.Fatalf("stale dismiss must not dismiss current markdown, got hash=%q", state.DismissedHash)
	}

	dismissRec := httptest.NewRecorder()
	state.handleAPIHUDDismiss(dismissRec, httptest.NewRequest(http.MethodPost, "/api/hud/dismiss?token=hud-tok", nil))
	if dismissRec.Code != http.StatusOK || state.DismissedHash != hashClipboardText(md) {
		t.Fatalf("POST /api/hud/dismiss failed: code=%d hash=%q", dismissRec.Code, state.DismissedHash)
	}

	state.IsWatchMode = true
	shutRec := httptest.NewRecorder()
	state.handleAPIHUDShutdown(shutRec, httptest.NewRequest(http.MethodPost, "/api/hud/shutdown?token=hud-tok", nil))
	if shutRec.Code != http.StatusOK {
		t.Fatalf("POST /api/hud/shutdown failed: code=%d", shutRec.Code)
	}
	select {
	case <-state.ShutdownSig:
	case <-time.After(2 * time.Second):
		t.Fatal("ShutdownSig was not closed after /api/hud/shutdown")
	}
}

func TestParseMarkdownMultilingualAndHeaderContext(t *testing.T) {
	cases := []struct {
		name string
		md   string
		want []ParsedOp
	}{
		{
			name: "turkish_uppercase_degistir_and_inline_dosya",
			md: strings.Join([]string{
				"**Dosya:** `internal/app.go` dosyasında:",
				"BUL:",
				"```go",
				"return 1",
				"```",
				"DEĞİŞTİR:",
				"```go",
				"return 2",
				"```",
			}, "\n"),
			want: []ParsedOp{{
				Index:       1,
				FilePath:    "internal/app.go",
				Language:    "go",
				Kind:        OpReplace,
				Find:        "return 1",
				Replace:     "return 2",
				RawMarkdown: "**Dosya:** `internal/app.go` dosyasında:\n\nBUL:\n```go\nreturn 1\n```\n\nDEĞİŞTİR:\n```go\nreturn 2\n```",
			}},
		},
		{
			name: "markdown_link_and_emoji_heading",
			md: strings.Join([]string{
				"### 📄 Update [parser.go](internal/apply/parser.go)",
				"Find:",
				"```go",
				"a := 1",
				"```",
				"Replace:",
				"```go",
				"a := 2",
				"```",
			}, "\n"),
			want: []ParsedOp{{
				Index:       1,
				FilePath:    "internal/apply/parser.go",
				Language:    "go",
				Kind:        OpReplace,
				Find:        "a := 1",
				Replace:     "a := 2",
				RawMarkdown: "### 📄 Update [parser.go](internal/apply/parser.go)\n\nFind:\n```go\na := 1\n```\n\nReplace:\n```go\na := 2\n```",
			}},
		},
		{
			name: "multilingual_labels_de_fr_es_pt_ru",
			md: strings.Join([]string{
				"Datei: a.py",
				"Suchen:",
				"```python",
				"a = 1",
				"```",
				"Ersetzen:",
				"```python",
				"a = 2",
				"```",
				"Fichier: b.py",
				"Rechercher:",
				"```python",
				"b = 1",
				"```",
				"Remplacer:",
				"```python",
				"b = 2",
				"```",
				"Archivo: c.py",
				"Buscar:",
				"```python",
				"c = 1",
				"```",
				"Reemplazar:",
				"```python",
				"c = 2",
				"```",
				"Arquivo: d.py",
				"Procurar:",
				"```python",
				"d = 1",
				"```",
				"Substituir:",
				"```python",
				"d = 2",
				"```",
				"Файл: e.py",
				"Найти:",
				"```python",
				"e = 1",
				"```",
				"Заменить:",
				"```python",
				"e = 2",
				"```",
			}, "\n"),
			want: []ParsedOp{
				{Index: 1, FilePath: "a.py", Language: "python", Kind: OpReplace, Find: "a = 1", Replace: "a = 2", RawMarkdown: "Datei: a.py\n\nSuchen:\n```python\na = 1\n```\n\nErsetzen:\n```python\na = 2\n```"},
				{Index: 2, FilePath: "b.py", Language: "python", Kind: OpReplace, Find: "b = 1", Replace: "b = 2", RawMarkdown: "Fichier: b.py\n\nRechercher:\n```python\nb = 1\n```\n\nRemplacer:\n```python\nb = 2\n```"},
				{Index: 3, FilePath: "c.py", Language: "python", Kind: OpReplace, Find: "c = 1", Replace: "c = 2", RawMarkdown: "Archivo: c.py\n\nBuscar:\n```python\nc = 1\n```\n\nReemplazar:\n```python\nc = 2\n```"},
				{Index: 4, FilePath: "d.py", Language: "python", Kind: OpReplace, Find: "d = 1", Replace: "d = 2", RawMarkdown: "Arquivo: d.py\n\nProcurar:\n```python\nd = 1\n```\n\nSubstituir:\n```python\nd = 2\n```"},
				{Index: 5, FilePath: "e.py", Language: "python", Kind: OpReplace, Find: "e = 1", Replace: "e = 2", RawMarkdown: "Файл: e.py\n\nНайти:\n```python\ne = 1\n```\n\nЗаменить:\n```python\ne = 2\n```"},
			},
		},
		{
			name: "heading_level_reset_prevents_leak",
			md: strings.Join([]string{
				"### `first.go`",
				"Find:",
				"```go",
				"x := 1",
				"```",
				"Replace:",
				"```go",
				"x := 2",
				"```",
				"### Summary",
				"```go",
				"orphan := true",
				"```",
			}, "\n"),
			want: []ParsedOp{{
				Index:       1,
				FilePath:    "first.go",
				Language:    "go",
				Kind:        OpReplace,
				Find:        "x := 1",
				Replace:     "x := 2",
				RawMarkdown: "### `first.go`\n\nFind:\n```go\nx := 1\n```\n\nReplace:\n```go\nx := 2\n```",
			}},
		},
		{
			name: "nested_subheading_keeps_parent_file",
			md: strings.Join([]string{
				"## `parent.go`",
				"### Step 1: Adjust helper",
				"Find:",
				"```go",
				"x := 1",
				"```",
				"Replace:",
				"```go",
				"x := 2",
				"```",
			}, "\n"),
			want: []ParsedOp{{
				Index:       1,
				FilePath:    "parent.go",
				Language:    "go",
				Kind:        OpReplace,
				Find:        "x := 1",
				Replace:     "x := 2",
				RawMarkdown: "## `parent.go`\n\nFind:\n```go\nx := 1\n```\n\nReplace:\n```go\nx := 2\n```",
			}},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := ParseMarkdown(tc.md)
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("ParseMarkdown() = %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestMatcherTokenCommentsBackticksAndMultiFuzzy(t *testing.T) {
	tokenSrc := "/* keep */\nconst msg = `hello world`;\n"
	cands, score, method, _ := LocateMatches(tokenSrc, ParsedOp{
		Kind:    OpReplace,
		Find:    "/* keep */ const msg = 'hello world';",
		Replace: "/* keep */ const msg = 'updated';",
	})
	if method != MethodTokenFormat || score != tokenFormatScore || len(cands) != 1 {
		t.Fatalf("LocateMatches() = (len=%d, score=%d, method=%s), want token_format", len(cands), score, method)
	}

	fuzzySrc := strings.Join([]string{
		"func alphaHandler() {",
		"\tstepOne()",
		"\tstepTwo()",
		"\tstepThree()",
		"\tstepFour()",
		"}",
		"",
		"func betaHandler() {",
		"\tstepOne()",
		"\tstepTwo()",
		"\tstepThree()",
		"\tstepFour()",
		"}",
	}, "\n")
	fuzzyCands, _, fuzzyMethod, _ := LocateMatches(fuzzySrc, ParsedOp{
		Kind:    OpReplace,
		Find:    "\tstepOne()\n\n\tstepTwo()\n\tstepThreeX()\n\tstepFour()",
		Replace: "\tstepDone()",
	})
	if fuzzyMethod != MethodFuzzy || len(fuzzyCands) != 2 {
		t.Fatalf("LocateMatches() = (len=%d, method=%s), want 2 fuzzy candidates", len(fuzzyCands), fuzzyMethod)
	}
}

func TestEngineBasenameShrinkOverlapAndFormatting(t *testing.T) {
	dir := enterTempDir(t)
	root := resolveAbs(dir)

	uniquePath := writeTestFile(t, filepath.Join(root, "internal", "sub", "nested.go"), "package sub\n\nfunc run() int {\n\treturn 1\n}\n")
	writeTestFile(t, filepath.Join(root, "a", "dup.go"), "package a\n")
	writeTestFile(t, filepath.Join(root, "b", "dup.go"), "package b\n")

	largeBody := strings.Repeat("line content here\n", 40)
	writeTestFile(t, filepath.Join(root, "shrink.txt"), largeBody)
	writeTestFile(t, filepath.Join(root, "overlap.txt"), "one\ntwo\nthree\n")

	ops := []ParsedOp{
		{Index: 1, FilePath: "nested.go", Kind: OpReplace, Find: "\treturn 1", Replace: "\treturn 2"},
		{Index: 2, FilePath: "dup.go", Kind: OpReplace, Find: "package a", Replace: "package x"},
		{Index: 3, FilePath: "shrink.txt", Kind: OpWriteFile, Replace: "tiny\n"},
		{Index: 4, FilePath: "overlap.txt", Kind: OpReplace, Find: "one\ntwo", Replace: "ONE\nTWO"},
		{Index: 5, FilePath: "overlap.txt", Kind: OpReplace, Find: "two\nthree", Replace: "TWO\nTHREE"},
	}

	res, err := AnalyzeWorkspace(root, ops)
	if err != nil {
		t.Fatalf("AnalyzeWorkspace failed: %v", err)
	}
	if res.Operations[0].FilePath != "internal/sub/nested.go" || res.Operations[0].Tier != TierYellow {
		t.Fatalf("expected unique basename resolution to TierYellow internal/sub/nested.go, got %+v", res.Operations[0])
	}
	if !res.Operations[1].Blocked || !strings.Contains(res.Operations[1].Reason, "Matching files:") {
		t.Fatalf("expected ambiguous basename error, got %+v", res.Operations[1])
	}
	if len(res.Operations[2].Warnings) == 0 || !strings.Contains(res.Operations[2].Warnings[0], "reduces file") {
		t.Fatalf("expected shrinkage warning, got %+v", res.Operations[2].Warnings)
	}
	if len(res.Operations[3].Warnings) == 0 || !strings.Contains(res.Operations[3].Warnings[0], "Overlaps") {
		t.Fatalf("expected overlap warning on op-4, got %+v", res.Operations[3].Warnings)
	}

	if _, err := ApplySelected(root, ops[:1], map[string]int{"op-1": 0}); err != nil {
		t.Fatalf("ApplySelected(op-1) failed: %v", err)
	}
	if got := readTestFile(t, uniquePath); !strings.Contains(got, "return 2") {
		t.Fatalf("nested.go = %q", got)
	}

	crlfPath := filepath.Join(root, "script.sh")
	crlfOrig := append([]byte(utf8BOM), []byte("#!/bin/sh\r\necho old\r\n")...)
	if err := os.WriteFile(crlfPath, crlfOrig, 0o755); err != nil {
		t.Fatal(err)
	}
	crlfOps := []ParsedOp{{Index: 1, FilePath: "script.sh", Kind: OpReplace, Find: "echo old", Replace: "echo new"}}
	if _, err := ApplySelected(root, crlfOps, map[string]int{"op-1": 0}); err != nil {
		t.Fatalf("ApplySelected(script.sh) failed: %v", err)
	}
	gotBytes, err := os.ReadFile(crlfPath)
	if err != nil {
		t.Fatal(err)
	}
	wantBytes := append([]byte(utf8BOM), []byte("#!/bin/sh\r\necho new\r\n")...)
	if !bytes.Equal(gotBytes, wantBytes) {
		t.Fatalf("script.sh bytes = %q, want %q", gotBytes, wantBytes)
	}
	if runtime.GOOS != "windows" {
		info, err := os.Stat(crlfPath)
		if err != nil || info.Mode().Perm()&0o111 == 0 {
			t.Fatalf("expected executable permission preserved, got %v (%v)", info.Mode().Perm(), err)
		}
	}
}

func TestParseMarkdownGuardsFenceAttrsAndDiffHeadingFallback(t *testing.T) {
	cases := []struct {
		name      string
		md        string
		wantCount int
		check     func(t *testing.T, ops []ParsedOp)
	}{
		{
			name: "fence_path_info_and_attribute_with_bash_noise_skipped",
			md: strings.Join([]string{
				"```src/direct.go",
				"package main",
				"```",
				"```bash",
				"go test ./...",
				"```",
				"```go path=src/attr.go",
				"package attr",
				"```",
			}, "\n"),
			wantCount: 2,
			check: func(t *testing.T, ops []ParsedOp) {
				if ops[0].FilePath != "src/direct.go" || ops[0].Kind != OpWriteFile {
					t.Fatalf("unexpected op[0]: %+v", ops[0])
				}
				if ops[1].FilePath != "src/attr.go" || ops[1].Kind != OpWriteFile {
					t.Fatalf("unexpected op[1]: %+v", ops[1])
				}
			},
		},
		{
			name: "incompatible_unlabeled_fence_pair_rejected",
			md: strings.Join([]string{
				"File: main.go",
				"```go",
				"package main",
				"```",
				"Run this command:",
				"```python",
				"print('ignore')",
				"```",
			}, "\n"),
			wantCount: 1,
			check: func(t *testing.T, ops []ParsedOp) {
				if ops[0].FilePath != "main.go" || ops[0].Kind != OpWriteFile || ops[0].IsInferred {
					t.Fatalf("expected non-inferred OpWriteFile for main.go, got %+v", ops[0])
				}
			},
		},
		{
			name: "explicit_find_without_replace_records_parse_error",
			md: strings.Join([]string{
				"File: main.go",
				"Find:",
				"```go",
				"oldFunc()",
				"```",
			}, "\n"),
			wantCount: 1,
			check: func(t *testing.T, ops []ParsedOp) {
				if ops[0].ParseError == "" {
					t.Fatal("expected ParseError for orphan Find block")
				}
			},
		},
		{
			name: "diff_fence_uses_heading_file_fallback",
			md: strings.Join([]string{
				"### `pkg/util.go`",
				"```diff",
				"@@ -1,1 +1,1 @@",
				"-return false",
				"+return true",
				"```",
			}, "\n"),
			wantCount: 1,
			check: func(t *testing.T, ops []ParsedOp) {
				if ops[0].FilePath != "pkg/util.go" || ops[0].Kind != OpReplace || ops[0].Find != "return false" || ops[0].Replace != "return true" {
					t.Fatalf("unexpected diff op: %+v", ops[0])
				}
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ops := ParseMarkdown(tc.md)
			if len(ops) != tc.wantCount {
				t.Fatalf("ParseMarkdown() len = %d, want %d: %+v", len(ops), tc.wantCount, ops)
			}
			if tc.check != nil {
				tc.check(t, ops)
			}
		})
	}
}

func TestMatcherOverlapLowFuzzyAndCandidateSelection(t *testing.T) {
	dir := enterTempDir(t)
	root := resolveAbs(dir)
	writeTestSignature(t, root)

	overlapSrc := "func init() {\n\tx := 1\n\ty := 2\n}\n"
	_, _, method, _ := LocateMatches(overlapSrc, ParsedOp{
		Kind:    OpReplace,
		Find:    "x := 1",
		Replace: "x := 1\ny := 2",
	})
	if method != MethodAlreadyApplied {
		t.Fatalf("expected overlapping prefix expansion to detect MethodAlreadyApplied, got %s", method)
	}

	writeTestFile(t, filepath.Join(root, "fuzzy.go"), strings.Join([]string{
		"func calc() int {",
		"\talpha := loadInputValue()",
		"\tbeta := validateInputValue(alpha)",
		"\tgamma := transformInputValue(beta)",
		"\tdelta := finalizeOutput(gamma)",
		"\treturn delta",
		"}",
	}, "\n")+"\n")
	writeTestFile(t, filepath.Join(root, "same.txt"), "exact\n")
	multiFile := writeTestFile(t, filepath.Join(root, "multi.go"), strings.Join([]string{
		"func a() { val := 1 }",
		"func b() { val := 1 }",
	}, "\n")+"\n")

	ops := []ParsedOp{
		{
			Index:    1,
			FilePath: "fuzzy.go",
			Kind:     OpReplace,
			Find:     "\talpha := loadInputValue()\n\tbeta := validateInputValue(alpha)\n\tgamma := transformOtherValue(beta)\n\tdelta := finalizeOtherOutput(gamma)\n\treturn delta",
			Replace:  "\treturn 0",
		},
		{
			Index:    2,
			FilePath: "same.txt",
			Kind:     OpWriteFile,
			Replace:  "exact\n",
		},
		{
			Index:    3,
			FilePath: "multi.go",
			Kind:     OpReplace,
			Find:     "val := 1",
			Replace:  "val := 99",
		},
		{
			Index:      4,
			FilePath:   "fuzzy.go",
			Kind:       OpReplace,
			Find:       "missing",
			ParseError: "Find block had no matching Replace block.",
		},
	}

	res, err := AnalyzeWorkspace(root, ops)
	if err != nil {
		t.Fatalf("AnalyzeWorkspace failed: %v", err)
	}
	if res.Operations[0].Tier != TierRed || res.Operations[0].Blocked || !res.Operations[0].CanApply {
		t.Fatalf("expected low fuzzy match to be TierRed and applicable, got %+v", res.Operations[0])
	}
	if res.Operations[1].Tier != TierBlue || res.Operations[1].Method != MethodAlreadyApplied || res.Operations[1].CanApply {
		t.Fatalf("expected identical OpWriteFile to be TierBlue, got %+v", res.Operations[1])
	}
	if !res.Operations[3].Blocked || res.Operations[3].Tier != TierRed {
		t.Fatalf("expected ParseError op to be blocked TierRed, got %+v", res.Operations[3])
	}

	applied, err := ApplySelected(root, ops, map[string]int{"op-2": 0, "op-3": 1, "op-4": 0})
	if err != nil {
		t.Fatalf("ApplySelected failed: %v", err)
	}
	if len(applied) != 1 || applied[0] != "op-3" {
		t.Fatalf("applied = %v, want [op-3]", applied)
	}
	gotMulti := readTestFile(t, multiFile)
	assertContains(t, gotMulti, "func a() { val := 1 }")
	assertContains(t, gotMulti, "func b() { val := 99 }")

	if err := os.Remove(filepath.Join(root, ".retasign")); err != nil {
		t.Fatal(err)
	}
	if _, err := UndoLatest(root); err != nil {
		t.Fatalf("UndoLatest fallback root failed: %v", err)
	}
	assertContains(t, readTestFile(t, multiFile), "func b() { val := 1 }")
}

func TestServerWatchCloseAndHUDErrorBranches(t *testing.T) {
	dir := enterTempDir(t)
	root := resolveAbs(dir)

	state := &serverState{
		Root:        root,
		Token:       "srv-tok",
		IsWatchMode: true,
		ShutdownSig: make(chan struct{}),
	}

	watchCloseRec := httptest.NewRecorder()
	state.handleAPIClose(watchCloseRec, httptest.NewRequest(http.MethodPost, "/api/close?beacon=1&token=srv-tok", nil))
	if watchCloseRec.Code != http.StatusOK {
		t.Fatalf("POST /api/close in watch mode = %d, want 200", watchCloseRec.Code)
	}
	select {
	case <-state.ShutdownSig:
		t.Fatal("ShutdownSig must not close on /api/close in watch mode")
	case <-time.After(150 * time.Millisecond):
	}

	nonWatch := &serverState{Root: root, Token: "srv-tok", IsWatchMode: false, ShutdownSig: make(chan struct{})}
	shutBadMode := httptest.NewRecorder()
	nonWatch.handleAPIHUDShutdown(shutBadMode, httptest.NewRequest(http.MethodPost, "/api/hud/shutdown?token=srv-tok", nil))
	if shutBadMode.Code != http.StatusBadRequest {
		t.Fatalf("POST /api/hud/shutdown outside watch mode = %d, want 400", shutBadMode.Code)
	}

	for _, tc := range []struct {
		name    string
		handler http.HandlerFunc
		method  string
		path    string
		body    string
		want    int
	}{
		{"hud_size_get", state.handleAPIHUDSize, http.MethodGet, "/api/hud/size?token=srv-tok", "", http.StatusMethodNotAllowed},
		{"hud_size_bad_json", state.handleAPIHUDSize, http.MethodPost, "/api/hud/size?token=srv-tok", "{", http.StatusBadRequest},
		{"hud_size_sm_ok", state.handleAPIHUDSize, http.MethodPost, "/api/hud/size?token=srv-tok", `{"size":"sm"}`, http.StatusOK},
		{"hud_project_get", state.handleAPIHUDProject, http.MethodGet, "/api/hud/project?token=srv-tok", "", http.StatusMethodNotAllowed},
		{"hud_project_bad_json", state.handleAPIHUDProject, http.MethodPost, "/api/hud/project?token=srv-tok", "{", http.StatusBadRequest},
		{"open_get", state.handleAPIOpen, http.MethodGet, "/api/open?token=srv-tok", "", http.StatusMethodNotAllowed},
		{"open_unauth", state.handleAPIOpen, http.MethodPost, "/api/open", `{"path":"a.go","line":1}`, http.StatusUnauthorized},
		{"open_bad_json", state.handleAPIOpen, http.MethodPost, "/api/open?token=srv-tok", "{", http.StatusBadRequest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			tc.handler(rec, httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body)))
			if rec.Code != tc.want {
				t.Fatalf("%s = %d, want %d", tc.name, rec.Code, tc.want)
			}
		})
	}
}
