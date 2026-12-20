package apply

import "testing"

func TestDetectLanguageAndElision(t *testing.T) {
	langCases := []struct {
		path  string
		fence string
		want  string
	}{
		{"main.go", "", "go"},
		{"Dockerfile", "", "dockerfile"},
		{".env.example", "", "bash"},
		{"UNKNOWN.PY", "", "python"},
		{"notes.custom", "typescript", "typescript"},
		{"notes.custom", "", "plaintext"},
	}
	for _, tc := range langCases {
		if got := DetectLanguage(tc.path, tc.fence); got != tc.want {
			t.Fatalf("DetectLanguage(%q, %q) = %q, want %q", tc.path, tc.fence, got, tc.want)
		}
	}

	elisionCases := []struct {
		code string
		want bool
	}{
		{"func a() {\n\t// ... existing code ...\n}", true},
		{"def f():\n    # ... rest of function\n", true},
		{"// ...\nreturn 1", true},
		{"... existing code", true},
		{"const x = '...';\nreturn x;", false},
	}
	for _, tc := range elisionCases {
		if got := HasElision(tc.code); got != tc.want {
			t.Fatalf("HasElision(%q) = %v, want %v", tc.code, got, tc.want)
		}
	}
}

func TestParseMarkdownMultilingualLabelsAndKinds(t *testing.T) {
	tests := []struct {
		name     string
		markdown string
		wantKind OpKind
		wantFile string
		wantFind string
		wantRep  string
		wantWarn bool
		wantErr  bool
	}{
		{
			name: "turkish replace",
			markdown: "### 1. `app.go`\n" +
				"Bul:\n```go\nold()\n```\n" +
				"Değiştir:\n```go\nnew()\n```\n",
			wantKind: OpReplace,
			wantFile: "app.go",
			wantFind: "old()",
			wantRep:  "new()",
		},
		{
			name: "replace all",
			markdown: "File: `app.go`\n" +
				"**Replace All:**\n```go\nfoo\n```\n" +
				"**With:**\n```go\nbar\n```\n",
			wantKind: OpReplaceAll,
			wantFile: "app.go",
			wantFind: "foo",
			wantRep:  "bar",
		},
		{
			name: "insert before",
			markdown: "Update `app.go`:\n" +
				"Insert Before:\n```go\nfunc main() {}\n```\n" +
				"Replace With:\n```go\n// entry\n```\n",
			wantKind: OpInsertBefore,
			wantFile: "app.go",
			wantFind: "func main() {}",
			wantRep:  "// entry",
		},
		{
			name: "insert after",
			markdown: "In `app.go`:\n" +
				"Sonrasına ekle:\n```go\npackage main\n```\n" +
				"Yeni kod:\n```go\nimport \"fmt\"\n```\n",
			wantKind: OpInsertAfter,
			wantFile: "app.go",
			wantFind: "package main",
			wantRep:  "import \"fmt\"",
		},
		{
			name: "delete block via delete label",
			markdown: "File: `app.go`\n" +
				"Sil:\n```go\ndeadCode()\n```\n",
			wantKind: OpDelete,
			wantFile: "app.go",
			wantFind: "deadCode()",
		},
		{
			name: "empty replace converts to delete",
			markdown: "File: `app.go`\n" +
				"Find:\n```go\nremoveMe()\n```\n" +
				"Replace:\n```go\n\n```\n",
			wantKind: OpDelete,
			wantFile: "app.go",
			wantFind: "removeMe()",
			wantRep:  "",
		},
		{
			name: "full file intent in header",
			markdown: "New file: `cmd/tool.go`\n" +
				"```go\npackage main\n```\n",
			wantKind: OpWriteFile,
			wantFile: "cmd/tool.go",
			wantRep:  "package main",
		},
		{
			name:     "delete file directive",
			markdown: "Delete file: `legacy/old.go`\n",
			wantKind: OpDeleteFile,
			wantFile: "legacy/old.go",
		},
		{
			name: "replace without find warns and writes file",
			markdown: "File: `app.go`\n" +
				"Replace:\n```go\npackage main\n```\n",
			wantKind: OpWriteFile,
			wantFile: "app.go",
			wantRep:  "package main",
			wantWarn: true,
		},
		{
			name: "find without replace records parse error",
			markdown: "File: `app.go`\n" +
				"Find:\n```go\nfunc a() {}\n```\n",
			wantKind: OpReplace,
			wantFile: "app.go",
			wantFind: "func a() {}",
			wantErr:  true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ops := ParseMarkdown(tc.markdown)
			if len(ops) != 1 {
				t.Fatalf("got %d ops, want 1 (%+v)", len(ops), ops)
			}
			op := ops[0]
			if op.Kind != tc.wantKind || op.FilePath != tc.wantFile {
				t.Fatalf("op = (kind=%s, file=%q), want (%s, %q)", op.Kind, op.FilePath, tc.wantKind, tc.wantFile)
			}
			if op.Find != tc.wantFind || op.Replace != tc.wantRep {
				t.Fatalf("find/replace = (%q, %q), want (%q, %q)", op.Find, op.Replace, tc.wantFind, tc.wantRep)
			}
			if tc.wantWarn && len(op.Warnings) == 0 {
				t.Fatal("expected warning on op")
			}
			if tc.wantErr && op.ParseError == "" {
				t.Fatal("expected ParseError on op")
			}
		})
	}
}

func TestParseMarkdownSearchReplaceAndDiffs(t *testing.T) {
	srMD := "```go\n// filepath: pkg/util.go\n" +
		"<<<<<<< SEARCH\nreturn 1\n=======\nreturn 2\n>>>>>>> REPLACE\n\n" +
		"<<<<<<< SEARCH\nreturn 3\n=======\nreturn 4\n>>>>>>> REPLACE\n```\n\n" +
		"File: `standalone.py`\n" +
		"<<<<<<< SEARCH\nx = 1\n=======\nx = 2\n>>>>>>> REPLACE\n"

	srOps := ParseMarkdown(srMD)
	if len(srOps) != 3 {
		t.Fatalf("got %d SR ops, want 3", len(srOps))
	}
	if srOps[0].FilePath != "pkg/util.go" || srOps[1].FilePath != "pkg/util.go" || srOps[0].Find != "return 1" || srOps[1].Replace != "return 4" {
		t.Fatalf("unexpected fenced SR ops: %+v", srOps[:2])
	}
	if srOps[2].FilePath != "standalone.py" || srOps[2].Language != "python" || srOps[2].Replace != "x = 2" {
		t.Fatalf("unexpected standalone SR op: %+v", srOps[2])
	}

	diffMD := "```diff\n" +
		"--- a/mod.go\n+++ b/mod.go\n" +
		"@@ -1,3 +1,3 @@\n" +
		" package main\n-var v = 1\n+var v = 2\n func f() {}\n" +
		"--- /dev/null\n+++ b/new.go\n" +
		"@@ -0,0 +1,2 @@\n+package main\n+var ok = true\n" +
		"\\ No newline at end of file\n" +
		"--- a/gone.go\n+++ /dev/null\n" +
		"```\n"

	diffOps := ParseMarkdown(diffMD)
	if len(diffOps) != 3 {
		t.Fatalf("got %d diff ops, want 3 (%+v)", len(diffOps), diffOps)
	}
	if diffOps[0].Kind != OpReplace || diffOps[0].FilePath != "mod.go" || diffOps[0].Find != "package main\nvar v = 1\nfunc f() {}" {
		t.Fatalf("diff op 0 = %+v", diffOps[0])
	}
	if diffOps[1].Kind != OpWriteFile || diffOps[1].FilePath != "new.go" || diffOps[1].Replace != "package main\nvar ok = true" {
		t.Fatalf("diff op 1 = %+v", diffOps[1])
	}
	if diffOps[2].Kind != OpDeleteFile || diffOps[2].FilePath != "gone.go" {
		t.Fatalf("diff op 2 = %+v", diffOps[2])
	}
}

func TestParseMarkdownUnlabeledUnclosedAndSectionResets(t *testing.T) {
	inferredMD := "### `service.go`\n" +
		"Updated `processOrder`:\n" +
		"```go\nfunc processOrder() int { return 1 }\n```\n" +
		"```go\nfunc processOrder() int { return 2 }\n```\n"
	inferred := ParseMarkdown(inferredMD)
	if len(inferred) != 1 || inferred[0].Kind != OpReplace || !inferred[0].IsInferred || inferred[0].ScopeHint != "processOrder" {
		t.Fatalf("inferred op = %+v", inferred)
	}

	mismatchMD := "File: `a.go`\n" +
		"```go\npackage a\n```\n" +
		"```python\nprint(1)\n```\n" +
		"## Unrelated Section\n" +
		"```bash\ngo test ./...\n```\n"
	mismatched := ParseMarkdown(mismatchMD)
	if len(mismatched) != 1 || mismatched[0].Kind != OpWriteFile || mismatched[0].FilePath != "a.go" {
		t.Fatalf("mismatched ops = %+v", mismatched)
	}

	unclosedMD := "File: `broken.go`\n```go\npackage broken\n"
	unclosed := ParseMarkdown(unclosedMD)
	if len(unclosed) != 1 || unclosed[0].ParseError == "" {
		t.Fatalf("expected unclosed fence ParseError, got %+v", unclosed)
	}

	elidedMD := "File: `elided.go`\nFind:\n```go\na()\n```\nReplace:\n```go\n// ... existing code ...\nb()\n```\n"
	elided := ParseMarkdown(elidedMD)
	if len(elided) != 1 || !elided[0].HasElision {
		t.Fatalf("expected HasElision=true, got %+v", elided)
	}

	numericMD := "v1.0:\n```go\nfunc ok() {}\n```\n"
	numericOps := ParseMarkdown(numericMD)
	if len(numericOps) != 1 || numericOps[0].FilePath != "" {
		t.Fatalf("numeric header should not resolve as FilePath: %+v", numericOps)
	}

	multiDiffMD := "```diff\n" +
		"diff --git a/created.go b/created.go\n" +
		"--- /dev/null\n+++ b/created.go\n" +
		"@@ -0,0 +1,1 @@\n+package created\n" +
		"diff --git a/updated.go b/updated.go\n" +
		"+++ b/updated.go\n" +
		"@@ -1,1 +1,1 @@\n-oldLine()\n\n+newLine()\n" +
		"```\n"
	multiDiffOps := ParseMarkdown(multiDiffMD)
	if len(multiDiffOps) != 2 || multiDiffOps[0].Kind != OpWriteFile || multiDiffOps[1].Kind != OpReplace {
		t.Fatalf("multiDiffOps = %+v, want [write_file, replace]", multiDiffOps)
	}
}
