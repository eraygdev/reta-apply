package apply

import (
	"fmt"
	"strings"
	"testing"
)

func TestLocateMatchesInsertDeleteReplaceAllAndIndentConversion(t *testing.T) {
	src := "package app\n\nfunc run() {\n    if ok {\n        stepOne()\n    }\n}\n"

	insBefore := ParsedOp{
		Language: "go",
		Kind:     OpInsertBefore,
		Find:     "  if ok {\n    stepOne()\n  }",
		Replace:  "// guard",
	}
	cands, score, method, _ := LocateMatches(src, insBefore)
	if len(cands) != 1 || score != exactMatchScore || method != MethodIndent {
		t.Fatalf("insert_before = (len=%d, %d, %s)", len(cands), score, method)
	}
	if cands[0].StartByte != cands[0].EndByte || cands[0].ReplaceText != "    // guard\n" {
		t.Fatalf("insert_before span/replace = (%d..%d, %q)", cands[0].StartByte, cands[0].EndByte, cands[0].ReplaceText)
	}

	alreadyBeforeSrc := "package app\n\nfunc run() {\n    // guard\n    if ok {\n        stepOne()\n    }\n}\n"
	_, _, alreadyMethod, _ := LocateMatches(alreadyBeforeSrc, insBefore)
	if alreadyMethod != MethodAlreadyApplied {
		t.Fatalf("expected MethodAlreadyApplied for insert_before, got %s", alreadyMethod)
	}

	insAfter := ParsedOp{
		Language: "go",
		Kind:     OpInsertAfter,
		Find:     "stepOne()",
		Replace:  "stepTwo()",
	}
	aCands, _, aMethod, _ := LocateMatches(src, insAfter)
	if len(aCands) != 1 || aMethod != MethodExact || aCands[0].ReplaceText != "\n        stepTwo()" {
		t.Fatalf("insert_after = (len=%d, %s, %+v)", len(aCands), aMethod, aCands)
	}

	alreadyAfterSrc := "package app\n\nfunc run() {\n    if ok {\n        stepOne()\n        stepTwo()\n    }\n}\n"
	_, _, afterMethod, _ := LocateMatches(alreadyAfterSrc, insAfter)
	if afterMethod != MethodAlreadyApplied {
		t.Fatalf("expected MethodAlreadyApplied for insert_after, got %s", afterMethod)
	}

	delOp := ParsedOp{Language: "go", Kind: OpDelete, Find: "  if ok {\n    stepOne()\n  }"}
	dCands, _, dMethod, _ := LocateMatches(src, delOp)
	if len(dCands) != 1 || dMethod != MethodIndent || dCands[0].ReplaceText != "" {
		t.Fatalf("delete = (len=%d, %s, %+v)", len(dCands), dMethod, dCands)
	}

	repAllSrc := "a := oldVal\nb := oldVal\n"
	repAll := ParsedOp{Language: "go", Kind: OpReplaceAll, Find: "oldVal", Replace: "newVal"}
	rCands, rScore, rMethod, _ := LocateMatches(repAllSrc, repAll)
	if len(rCands) != 2 || rScore != exactMatchScore || rMethod != MethodExact {
		t.Fatalf("replace_all = (len=%d, %d, %s)", len(rCands), rScore, rMethod)
	}
}

func TestLocateMatchesTokenFormatAlreadyAppliedAndFuzzyScope(t *testing.T) {
	jsFile := "const items = [\n  'alpha',\n  'beta',\n];\n"
	jsOp := ParsedOp{
		Language: "javascript",
		Kind:     OpReplace,
		Find:     `const items = ["alpha", "beta"]`,
		Replace:  `const items = ["alpha", "gamma"]`,
	}
	tCands, tScore, tMethod, _ := LocateMatches(jsFile, jsOp)
	if len(tCands) != 1 || tMethod != MethodTokenFormat || tScore != tokenFormatScore {
		t.Fatalf("token format JS = (len=%d, %d, %s)", len(tCands), tScore, tMethod)
	}

	appliedSrc := "func keep() int {\n\treturn 42\n}\n"
	appliedOp := ParsedOp{
		Language: "go",
		Kind:     OpReplace,
		Find:     "func keep() int {\n\treturn 1\n}",
		Replace:  "func keep() int {\n\treturn 42\n}",
	}
	_, _, aMethod, _ := LocateMatches(appliedSrc, appliedOp)
	if aMethod != MethodAlreadyApplied {
		t.Fatalf("expected MethodAlreadyApplied, got %s", aMethod)
	}

	noopOp := ParsedOp{Language: "go", Kind: OpReplace, Find: "return 42", Replace: "return 42"}
	_, _, noopMethod, _ := LocateMatches(appliedSrc, noopOp)
	if noopMethod != MethodAlreadyApplied {
		t.Fatalf("expected MethodAlreadyApplied for identical find/replace, got %s", noopMethod)
	}

	multiScopeSrc := "package main\n\n" +
		"func alpha() {\n\tx := compute(1)\n\ty := finalize(x)\n\tlogResult(y)\n}\n\n" +
		"func beta() {\n\tx := compute(1)\n\ty := finalize(x)\n\tlogDone(y)\n}\n"
	fuzzyOp := ParsedOp{
		Language:  "go",
		Kind:      OpReplace,
		ScopeHint: "beta",
		Find:      "x := compute(1)\ny := finalize(x)\nlogDone(x)",
		Replace:   "x := compute(2)",
	}
	fCands, _, fMethod, _ := LocateMatches(multiScopeSrc, fuzzyOp)
	if len(fCands) == 0 || fMethod != MethodFuzzy || fCands[0].ScopeName != "beta" {
		t.Fatalf("expected fuzzy match prioritized for beta, got method=%s cands=%+v", fMethod, fCands)
	}

	emptyFind := ParsedOp{Kind: OpReplace, Find: "   ", Replace: "x"}
	if c, _, m, _ := LocateMatches(appliedSrc, emptyFind); c != nil || m != MethodNone {
		t.Fatalf("expected MethodNone for empty find, got (%v, %s)", c, m)
	}

	unrelated := ParsedOp{Language: "go", Kind: OpReplace, Find: "completelyDifferentSymbolName(one, two, three)", Replace: "x"}
	if c, _, m, _ := LocateMatches(appliedSrc, unrelated); c != nil || m != MethodNone {
		t.Fatalf("expected MethodNone for unrelated snippet, got (%v, %s)", c, m)
	}
}

func TestLocateMatchesSubspanDeletionAndFormatChanges(t *testing.T) {
	delFind := "const syncChannel = typeof BroadcastChannel !== \"undefined\"\n" +
		"  ? new BroadcastChannel(SYNC_CHANNEL_NAME)\n" +
		"  : null;\n\n" +
		"function setRightTab(tab) {"
	delRep := "function setRightTab(tab) {"

	cases := []struct {
		name       string
		lang       string
		src        string
		find       string
		replace    string
		wantMethod MatchMethod
		wantScore  int
	}{
		{
			name: "partial deletion with retained context is not already applied",
			lang: "javascript",
			src: "const syncChannel = typeof BroadcastChannel !== \"undefined\"\n" +
				"  ? new BroadcastChannel(SYNC_CHANNEL_NAME)\n" +
				"  : null;\n\n" +
				"function setRightTab(tab) {\n  return tab;\n}\n",
			find:       delFind,
			replace:    delRep,
			wantMethod: MethodExact,
			wantScore:  exactMatchScore,
		},
		{
			name:       "partial deletion already removed reports already applied",
			lang:       "javascript",
			src:        "const APP_VERSION = 1;\n\nfunction setRightTab(tab) {\n  return tab;\n}\n",
			find:       delFind,
			replace:    delRep,
			wantMethod: MethodAlreadyApplied,
			wantScore:  exactMatchScore,
		},
		{
			name: "partial deletion with minor difference falls back to fuzzy",
			lang: "javascript",
			src: "const syncChannel = typeof BroadcastChannel !== \"undefined\"\n" +
				"  ? new BroadcastChannel(OTHER_CHANNEL)\n" +
				"  : null;\n\n" +
				"function setRightTab(tab) {\n  return tab;\n}\n",
			find:       delFind,
			replace:    delRep,
			wantMethod: MethodFuzzy,
		},
		{
			name:       "wrapping replacement already on disk reports already applied",
			lang:       "go",
			src:        "val := bar(foo(a, b))\n",
			find:       "foo(a, b)",
			replace:    "bar(foo(a, b))",
			wantMethod: MethodAlreadyApplied,
			wantScore:  exactMatchScore,
		},
		{
			name:       "js quote change on disk is not already applied",
			lang:       "javascript",
			src:        "const label = 'alpha';\n",
			find:       "const label = 'alpha';",
			replace:    `const label = "alpha";`,
			wantMethod: MethodExact,
			wantScore:  exactMatchScore,
		},
		{
			name:       "js quote change already on disk reports already applied",
			lang:       "javascript",
			src:        "const label = \"alpha\";\n",
			find:       "const label = 'alpha';",
			replace:    `const label = "alpha";`,
			wantMethod: MethodAlreadyApplied,
			wantScore:  exactMatchScore,
		},
		{
			name:       "adding inline comment is not already applied",
			lang:       "go",
			src:        "timeout := 30\n",
			find:       "timeout := 30",
			replace:    "timeout := 30 // seconds",
			wantMethod: MethodExact,
			wantScore:  exactMatchScore,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			op := ParsedOp{Language: tc.lang, Kind: OpReplace, Find: tc.find, Replace: tc.replace}
			cands, score, method, reason := LocateMatches(tc.src, op)
			if method != tc.wantMethod || len(cands) == 0 {
				t.Fatalf("LocateMatches() = (len=%d, %d, %s, %q), want method=%s", len(cands), score, method, reason, tc.wantMethod)
			}
			if tc.wantScore > 0 && score != tc.wantScore {
				t.Fatalf("score = %d, want %d", score, tc.wantScore)
			}
		})
	}
}

func TestBuildUnifiedDiffSmallAndLargeHirschberg(t *testing.T) {
	small := BuildUnifiedDiff("a\nb\nc", "a\nx\nc\nd", 10)
	if len(small) != 5 {
		t.Fatalf("small diff len = %d, want 5 (%+v)", len(small), small)
	}
	if small[0].Type != DiffEqual || small[0].OldLine != 10 {
		t.Fatalf("first diff line = %+v", small[0])
	}
	if small[1].Type != DiffDelete || small[2].Type != DiffAdd || small[4].Type != DiffAdd {
		t.Fatalf("unexpected small diff types: %+v", small)
	}

	var oldB, newB strings.Builder
	for i := 0; i < 520; i++ {
		if i > 0 {
			oldB.WriteByte('\n')
			newB.WriteByte('\n')
		}
		fmt.Fprintf(&oldB, "old-line-%d", i)
		if i == 250 {
			fmt.Fprintf(&newB, "shared-anchor")
		} else {
			fmt.Fprintf(&newB, "new-line-%d", i)
		}
	}
	large := BuildUnifiedDiff(oldB.String(), newB.String(), 1)
	if len(large) < 520 {
		t.Fatalf("expected Hirschberg diff output, got %d lines", len(large))
	}
}

func TestLocateMatchesWhenBothFindAndReplaceExistElsewhere(t *testing.T) {
	src := "package main\n\n" +
		"func first() int {\n\tx := computeOld(1)\n\treturn x + 1\n}\n\n" +
		"func second() int {\n\tx := computeNew(2)\n\treturn x + 2\n}\n"

	exactMeta := locateMatchesWithMeta(src, ParsedOp{
		Language: "go",
		Kind:     OpReplace,
		Find:     "x := computeOld(1)\nreturn x + 1",
		Replace:  "x := computeNew(2)\nreturn x + 2",
	}, true)
	if exactMeta.method != MethodIndent || exactMeta.score != exactMatchScore || !exactMeta.hasElsewhereReplace {
		t.Fatalf("expected exact/indent find with hasElsewhereReplace=true, got %+v", exactMeta)
	}

	fuzzyMeta := locateMatchesWithMeta(src, ParsedOp{
		Language: "go",
		Kind:     OpReplace,
		Find:     "x := computeOld(1)\ny := extraCall()\nreturn x + 1",
		Replace:  "x := computeNew(2)\nreturn x + 2",
	}, true)
	if fuzzyMeta.method != MethodFuzzy || !fuzzyMeta.hasElsewhereReplace {
		t.Fatalf("expected fuzzy find instead of already_applied when replace exists elsewhere, got %+v", fuzzyMeta)
	}
}

func TestLargeAlreadyAppliedBatchAndBigramMatcherEdgeCases(t *testing.T) {
	bm := newBigramMatcher("ab\x00cd\x00ab")
	if got := bm.similarity("ab\x00cd\x00ab"); got != 1.0 {
		t.Fatalf("exact bigram similarity = %v, want 1.0", got)
	}
	if got := bm.similarity("x"); got != 0 {
		t.Fatalf("short bigram similarity = %v, want 0", got)
	}

	const blockCount = 100
	var srcB strings.Builder
	srcB.WriteString("package big\n\n")
	ops := make([]ParsedOp, 0, blockCount)
	for i := 0; i < blockCount; i++ {
		fmt.Fprintf(&srcB, "func fn%d() int {\n\tval := compute(%d)\n\treturn val + 2\n}\n\n", i, i)
		ops = append(ops, ParsedOp{
			Index:    i + 1,
			FilePath: "big.go",
			Language: "go",
			Kind:     OpReplace,
			Find:     fmt.Sprintf("func fn%d() int {\n\tval := compute(%d)\n\treturn val + 1\n}", i, i),
			Replace:  fmt.Sprintf("func fn%d() int {\n\tval := compute(%d)\n\treturn val + 2\n}", i, i),
		})
	}

	res, err := AnalyzeWorkspaceForScope(setupApplyWorkspace(t, map[string]string{"big.go": srcB.String()}), ops, ScopeWeb)
	if err != nil {
		t.Fatalf("AnalyzeWorkspaceForScope: %v", err)
	}
	if res.Summary.Blue != blockCount {
		t.Fatalf("summary = %+v, want %d blue already_applied", res.Summary, blockCount)
	}
}
