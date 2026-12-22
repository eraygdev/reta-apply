package apply

import (
	"fmt"
	"regexp"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	exactMatchScore        = 100
	blankDiffMatchScore    = 98
	tokenFormatScore       = 96
	codeTokenFormatScore   = 94
	minYellowScore         = 90
	semanticMismatchCap    = 89
	minFuzzyScore          = 65
	maxFuzzyScore          = 95
	scopeLookbackLines     = 40
	scopeHeaderForwardLook = 3
	minTokenMatchCount     = 3
	minSafeAnchorTokens    = 3
	fuzzyWindowDelta       = 4
	maxFuzzyCandidates     = 3
	fuzzyCandidateSpread   = 8
	fuzzyRunnerUpDelta     = 5
	maxBacktickScanBytes   = 2048
	lineSimWeight          = 0.55
	charSimWeight          = 0.45
	fuzzyBaseBlendWeight   = 0.65
	fuzzyTokenBlendWeight  = 0.35
	minTokenRatioForFloor  = 0.55
	minBaseScoreForFloor   = 75
	semanticCritPenalty    = 8
	semanticCritMaxPenalty = 20
	semanticIDPenalty      = 4
	semanticIDMaxPenalty   = 15
	maxIdentDiffRatio      = 0.25
	scorePercentScale      = 100.0
	roundHalfOffset        = 0.5
	minBigramLen           = 2
	diffContextLines       = 2
	maxIndentSampleLines   = 200
	maxLCSMatrixCells      = 250000
	minBigramTableSize     = 64
	maxBigramTableSize     = 131072
	knuthHashMul32         = 2654435761
	bigramShiftBits        = 16
)

type matchedCandidatesInput struct {
	req        *matchRequest
	scopeHint  string
	candidates []MatchCandidate
	score      int
	method     MatchMethod
	reason     string
}

type reindentUnitSpec struct {
	text      string
	oldPrefix string
	newPrefix string
	oldUnit   string
	newUnit   string
}

type fuzzyWindowQuery struct {
	normFile  []string
	normFind  []string
	spans     []lineSpan
	scopeHint string
	minWin    int
	maxWin    int
}

type lineSpan struct {
	Text      string
	StartByte int
	EndByte   int
}

type lexKind int

const (
	lexWord lexKind = iota
	lexNumber
	lexString
	lexPunct
	lexComment
)

type lexToken struct {
	Kind      lexKind
	Norm      string
	StartByte int
	EndByte   int
}

type matchRequest struct {
	fileText       string
	findText       string
	repText        string
	kind           OpKind
	lang           string
	spans          []lineSpan
	fileTokens     []lexToken
	hasFileTokens  bool
	fileCodeTokens []lexToken
	hasCodeTokens  bool
	fileIndentUnit string
	hasIndentUnit  bool
	normFileLines  []string
}

func (r *matchRequest) getFileTokens() []lexToken {
	if !r.hasFileTokens {
		r.fileTokens = tokenizeForLang(r.fileText, r.lang)
		r.hasFileTokens = true
	}
	return r.fileTokens
}

func (r *matchRequest) getFileCodeTokens() []lexToken {
	if !r.hasCodeTokens {
		r.fileCodeTokens = filterCodeTokens(r.getFileTokens())
		r.hasCodeTokens = true
	}
	return r.fileCodeTokens
}

func (r *matchRequest) getFileIndentUnit() string {
	if !r.hasIndentUnit {
		r.fileIndentUnit = inferSpanIndentUnit(r.spans)
		r.hasIndentUnit = true
	}
	return r.fileIndentUnit
}

func (r *matchRequest) getNormFileLines() []string {
	if r.normFileLines == nil && len(r.spans) > 0 {
		r.normFileLines = normalizeSpansForFuzzy(r.spans)
	}
	return r.normFileLines
}

type candidateInput struct {
	startByte int
	endByte   int
	startLine int
	endLine   int
	score     int
	method    MatchMethod
	matched   string
	repRaw    string
	kind      OpKind
	spans     []lineSpan
}

var scopeHeaderRE = regexp.MustCompile(`^(?:export\s+)?(?:async\s+)?(?:func(?:\s*\([^)]*\))?|def|class|fn|struct|interface|type|impl|pub\s+fn|function)\s+([A-Za-z_][A-Za-z0-9_]*)`)

var quoteSensitiveLangs = map[string]bool{
	"go": true, "c": true, "cpp": true, "rust": true,
	"java": true, "csharp": true, "kotlin": true, "swift": true,
	"sql": true, "bash": true, "powershell": true, "objectivec": true,
}

var criticalBoolLiterals = map[string]bool{
	"true": true, "false": true, "True": true, "False": true,
	"nil": true, "null": true, "NULL": true, "none": true, "None": true,
	"undefined": true,
}

var criticalOperatorPunct = map[string]bool{
	"=": true, "!": true, "<": true, ">": true,
	"&": true, "|": true, "+": true, "-": true,
	"*": true, "/": true, "%": true, "^": true,
}

func stripScopePrefix(scope string) string {
	trimmed := strings.TrimSpace(scope)
	if dotIdx := strings.LastIndexByte(trimmed, '.'); dotIdx >= 0 && dotIdx+1 < len(trimmed) {
		return trimmed[dotIdx+1:]
	}
	return trimmed
}

func scopeNamesEqual(a, b string) bool {
	na := stripScopePrefix(a)
	nb := stripScopePrefix(b)
	if na == "" || nb == "" {
		return false
	}
	return strings.EqualFold(na, nb)
}

func hasMatchingScopeInFile(fileText, scopeHint string) bool {
	if strings.TrimSpace(scopeHint) == "" {
		return false
	}
	for _, sp := range splitLineSpans(normalizeText(fileText)) {
		trimmed := strings.TrimSpace(sp.Text)
		if match := scopeHeaderRE.FindStringSubmatch(trimmed); len(match) == 2 {
			if scopeNamesEqual(match[1], scopeHint) {
				return true
			}
		}
	}
	return false
}

func isTrivialSearchAnchor(findText, lang string) bool {
	trimmed := strings.TrimSpace(normalizeText(findText))
	if trimmed == "" || strings.Contains(trimmed, "\n") {
		return false
	}
	codeTokens := filterCodeTokens(tokenizeForLang(trimmed, lang))
	return len(codeTokens) < minSafeAnchorTokens
}

func prioritizeByScope(candidates []MatchCandidate, scopeHint string) []MatchCandidate {
	target := stripScopePrefix(scopeHint)
	if len(candidates) <= 1 || target == "" {
		return candidates
	}
	var preferred, rest []MatchCandidate
	for _, cand := range candidates {
		if cand.ScopeName != "" && strings.EqualFold(cand.ScopeName, target) {
			preferred = append(preferred, cand)
		} else {
			rest = append(rest, cand)
		}
	}
	if len(preferred) == 0 {
		return candidates
	}
	return append(preferred, rest...)
}

func findDirectMatches(req *matchRequest) ([]MatchCandidate, int, MatchMethod, string) {
	if candidates := findExactMatches(req); len(candidates) > 0 {
		return candidates, exactMatchScore, MethodExact, "Exact match."
	}
	if candidates := findIndentMatches(req); len(candidates) > 0 {
		return candidates, exactMatchScore, MethodIndent, "Exact code match (indentation adjusted)."
	}
	if candidates := findBlankTolerantIndentMatches(req); len(candidates) > 0 {
		return candidates, blankDiffMatchScore, MethodIndent, "Exact code match (indentation or blank lines adjusted)."
	}
	if candidates := findTokenFormatMatches(req); len(candidates) > 0 {
		return candidates, tokenFormatScore, MethodTokenFormat, "Autoformat difference (quotes, wrapping, or trailing commas)."
	}
	if candidates := findCodeTokenMatches(req); len(candidates) > 0 {
		return candidates, codeTokenFormatScore, MethodCodeTokens, "Code tokens match (comments differ)."
	}
	return nil, 0, MethodNone, ""
}

// LocateMatches finds scored candidate spans.
func LocateMatches(fileText string, op ParsedOp) ([]MatchCandidate, int, MatchMethod, string) {
	res := locateMatchesWithMeta(fileText, op, true)
	return res.candidates, res.score, res.method, res.reason
}

func locateDirectOrAppliedMatches(fileText string, op ParsedOp) ([]MatchCandidate, int, MatchMethod, string) {
	res := locateMatchesWithMeta(fileText, op, false)
	return res.candidates, res.score, res.method, res.reason
}

type matchCandidateInfo struct {
	score  int
	method MatchMethod
}

type matchResultMeta struct {
	candidates          []MatchCandidate
	score               int
	method              MatchMethod
	reason              string
	hasElsewhereReplace bool
}

func locateMatchesWithMeta(fileText string, op ParsedOp, allowFuzzy bool) matchResultMeta {
	fileNorm := normalizeText(fileText)
	findNorm := normalizeText(op.Find)
	repNorm := normalizeText(op.Replace)

	if strings.TrimSpace(findNorm) == "" {
		return matchResultMeta{method: MethodNone, reason: "Search block is empty."}
	}

	req := matchRequest{
		fileText: fileNorm,
		findText: findNorm,
		repText:  repNorm,
		kind:     op.Kind,
		lang:     op.Language,
		spans:    splitLineSpans(fileNorm),
	}

	if candidates, score, method, reason := findDirectMatches(&req); len(candidates) > 0 {
		return resolveMatchedCandidates(matchedCandidatesInput{
			req: &req, scopeHint: op.ScopeHint, candidates: candidates, score: score, method: method, reason: reason,
		})
	}

	appliedCands, appliedScore, hasApplied := findAlreadyAppliedMatches(&req)
	if allowFuzzy {
		fuzzyCands, fuzzyReason := findFuzzyMatches(&req, op.ScopeHint)
		if len(fuzzyCands) > 0 {
			if hasApplied {
				isSubslice := isContiguousSubsliceReplace(&req)
				var uncovered []MatchCandidate
				for _, fc := range fuzzyCands {
					if isFuzzyCandidateUncovered(req.fileText, fc, appliedCands, isSubslice) {
						uncovered = append(uncovered, fc)
					}
				}
				if len(uncovered) > 0 {
					hasElsewhere := isNonTrivialReplaceText(req.repText) && hasNonOverlappingCandidate(appliedCands, uncovered)
					reason := fuzzyReason
					if hasElsewhere {
						reason = "Fuzzy match found, and replacement code also exists elsewhere in this file."
					}
					return matchResultMeta{
						candidates:          uncovered,
						score:               uncovered[0].Score,
						method:              MethodFuzzy,
						reason:              reason,
						hasElsewhereReplace: hasElsewhere,
					}
				}
			} else {
				return matchResultMeta{
					candidates: fuzzyCands,
					score:      fuzzyCands[0].Score,
					method:     MethodFuzzy,
					reason:     fuzzyReason,
				}
			}
		}
	}
	if hasApplied {
		return matchResultMeta{
			candidates: prioritizeByScope(appliedCands, op.ScopeHint),
			score:      appliedScore,
			method:     MethodAlreadyApplied,
			reason:     "Already applied in target file.",
		}
	}
	return matchResultMeta{method: MethodNone, reason: "No matching code found in target file."}
}

func resolveMatchedCandidates(in matchedCandidatesInput) matchResultMeta {
	candidates := in.candidates
	if (in.req.kind == OpReplace || in.req.kind == OpReplaceAll) && in.req.findText == in.req.repText {
		return matchResultMeta{
			candidates: prioritizeByScope(markCandidatesAlreadyApplied(candidates, exactMatchScore), in.scopeHint),
			score:      exactMatchScore,
			method:     MethodAlreadyApplied,
			reason:     "Already applied in target file.",
		}
	}
	hasElsewhere := false
	reason := in.reason
	if in.req.kind == OpReplace || in.req.kind == OpReplaceAll {
		remaining, appliedCands, repCands, repScore := filterAppliedOverlap(in.req, candidates, matchCandidateInfo{
			score:  in.score,
			method: in.method,
		})
		if len(remaining) == 0 && len(appliedCands) > 0 {
			return matchResultMeta{
				candidates: prioritizeByScope(markCandidatesAlreadyApplied(appliedCands, repScore), in.scopeHint),
				score:      repScore,
				method:     MethodAlreadyApplied,
				reason:     "Already applied in target file.",
			}
		}
		if len(remaining) > 0 {
			candidates = remaining
		}
		if isNonTrivialReplaceText(in.req.repText) && hasNonOverlappingCandidate(repCands, candidates) {
			hasElsewhere = true
			reason = "Match found, but replacement code also exists elsewhere in this file."
		}
	}
	if isInsertAlreadyApplied(in.req, candidates) {
		return matchResultMeta{
			candidates: prioritizeByScope(markCandidatesAlreadyApplied(candidates, exactMatchScore), in.scopeHint),
			score:      exactMatchScore,
			method:     MethodAlreadyApplied,
			reason:     "Already applied in target file.",
		}
	}
	return matchResultMeta{
		candidates:          prioritizeByScope(candidates, in.scopeHint),
		score:               in.score,
		method:              in.method,
		reason:              reason,
		hasElsewhereReplace: hasElsewhere,
	}
}

func markCandidatesAlreadyApplied(candidates []MatchCandidate, score int) []MatchCandidate {
	for i := range candidates {
		candidates[i].Score = score
		candidates[i].Method = MethodAlreadyApplied
		if candidates[i].MatchedText == "" {
			// Retain anchor lines for diff.
			var eqLines []DiffLine
			for _, d := range candidates[i].Diff {
				if d.Type == DiffEqual {
					eqLines = append(eqLines, d)
				}
			}
			candidates[i].ReplaceText = ""
			candidates[i].Diff = eqLines
			continue
		}
		candidates[i].ReplaceText = candidates[i].MatchedText
		candidates[i].Diff = BuildUnifiedDiff(candidates[i].MatchedText, candidates[i].MatchedText, candidates[i].StartLine)
	}
	return candidates
}

func matchReplaceCandidates(req *matchRequest) ([]MatchCandidate, int, MatchMethod) {
	if strings.TrimSpace(req.repText) == "" {
		return nil, 0, MethodNone
	}
	repReq := matchRequest{
		fileText:       req.fileText,
		findText:       req.repText,
		repText:        req.repText,
		kind:           OpReplace,
		lang:           req.lang,
		spans:          req.spans,
		fileTokens:     req.fileTokens,
		hasFileTokens:  req.hasFileTokens,
		fileCodeTokens: req.fileCodeTokens,
		hasCodeTokens:  req.hasCodeTokens,
		fileIndentUnit: req.fileIndentUnit,
		hasIndentUnit:  req.hasIndentUnit,
		normFileLines:  req.normFileLines,
	}
	cands, score, method, _ := findDirectMatches(&repReq)
	req.fileTokens = repReq.fileTokens
	req.hasFileTokens = repReq.hasFileTokens
	req.fileCodeTokens = repReq.fileCodeTokens
	req.hasCodeTokens = repReq.hasCodeTokens
	req.fileIndentUnit = repReq.fileIndentUnit
	req.hasIndentUnit = repReq.hasIndentUnit
	req.normFileLines = repReq.normFileLines
	return cands, score, method
}

func candidatesOverlap(a, b MatchCandidate) bool {
	return a.StartByte < b.EndByte && b.StartByte < a.EndByte
}

func hasNonSpaceOutsideSpan(text string, outerStart, outerEnd, innerStart, innerEnd int) bool {
	if outerStart < innerStart && strings.TrimSpace(text[outerStart:innerStart]) != "" {
		return true
	}
	if outerEnd > innerEnd && strings.TrimSpace(text[innerEnd:outerEnd]) != "" {
		return true
	}
	return false
}

func isStrongerDirectMatch(repInfo, findInfo matchCandidateInfo) bool {
	if repInfo.score != findInfo.score {
		return repInfo.score > findInfo.score
	}
	return repInfo.method == MethodExact && findInfo.method != MethodExact
}

func doesReplaceCoverFind(req *matchRequest, fc MatchCandidate, findInfo matchCandidateInfo, rc MatchCandidate, repInfo matchCandidateInfo) bool {
	if !candidatesOverlap(fc, rc) {
		return false
	}
	if hasNonSpaceOutsideSpan(req.fileText, fc.StartByte, fc.EndByte, rc.StartByte, rc.EndByte) {
		return false
	}
	if hasNonSpaceOutsideSpan(req.fileText, rc.StartByte, rc.EndByte, fc.StartByte, fc.EndByte) {
		return true
	}
	return isStrongerDirectMatch(repInfo, findInfo)
}

func filterAppliedOverlap(req *matchRequest, findCands []MatchCandidate, findInfo matchCandidateInfo) (remaining []MatchCandidate, appliedCands []MatchCandidate, repCands []MatchCandidate, appliedScore int) {
	if (req.kind != OpReplace && req.kind != OpReplaceAll) || len(findCands) == 0 {
		return findCands, nil, nil, 0
	}
	repCands, repScore, repMethod := matchReplaceCandidates(req)
	if len(repCands) == 0 {
		return findCands, nil, nil, 0
	}
	repInfo := matchCandidateInfo{score: repScore, method: repMethod}

	usedRep := make([]bool, len(repCands))
	for _, fc := range findCands {
		isCovered := false
		for i, rc := range repCands {
			if doesReplaceCoverFind(req, fc, findInfo, rc, repInfo) {
				isCovered = true
				if !usedRep[i] {
					usedRep[i] = true
					appliedCands = append(appliedCands, rc)
				}
			}
		}
		if !isCovered {
			remaining = append(remaining, fc)
		}
	}
	return remaining, appliedCands, repCands, repScore
}

func isNonTrivialReplaceText(repText string) bool {
	trimmed := strings.TrimSpace(repText)
	if trimmed == "" {
		return false
	}
	return strings.Contains(trimmed, "\n") || len(tokenize(repText)) >= minTokenMatchCount
}

func hasNonOverlappingCandidate(repCands, findCands []MatchCandidate) bool {
	for _, rc := range repCands {
		overlapsAny := false
		for _, fc := range findCands {
			if candidatesOverlap(rc, fc) {
				overlapsAny = true
				break
			}
		}
		if !overlapsAny {
			return true
		}
	}
	return false
}

func isFuzzyCandidateUncovered(fileText string, fc MatchCandidate, appliedCands []MatchCandidate, isSubslice bool) bool {
	for _, ac := range appliedCands {
		if candidatesOverlap(fc, ac) {
			if isSubslice && hasNonSpaceOutsideSpan(fileText, fc.StartByte, fc.EndByte, ac.StartByte, ac.EndByte) {
				continue
			}
			return false
		}
	}
	return true
}

func isContiguousSubsliceReplace(req *matchRequest) bool {
	if req.kind != OpReplace && req.kind != OpReplaceAll {
		return false
	}
	findTokens := tokenizeForLang(req.findText, req.lang)
	repTokens := tokenizeForLang(req.repText, req.lang)
	if len(repTokens) == 0 || len(findTokens) <= len(repTokens) {
		return false
	}
	limit := len(findTokens) - len(repTokens)
	for i := 0; i <= limit; i++ {
		if tokensMatch(findTokens[i:i+len(repTokens)], repTokens) {
			return true
		}
	}
	return false
}

func findAlreadyAppliedMatches(req *matchRequest) ([]MatchCandidate, int, bool) {
	if req.kind != OpReplace && req.kind != OpReplaceAll {
		return nil, 0, false
	}
	if !isNonTrivialReplaceText(req.repText) {
		return nil, 0, false
	}
	cands, score, _ := matchReplaceCandidates(req)
	if len(cands) == 0 {
		return nil, 0, false
	}
	return markCandidatesAlreadyApplied(cands, score), score, true
}

func isInsertAlreadyApplied(req *matchRequest, candidates []MatchCandidate) bool {
	if (req.kind != OpInsertBefore && req.kind != OpInsertAfter) || len(candidates) == 0 {
		return false
	}
	repLines := trimOuterBlankLines(strings.Split(req.repText, "\n"))
	if len(repLines) == 0 {
		return false
	}
	dedentedRep, _ := dedentLines(repLines)

	for _, cand := range candidates {
		if req.kind == OpInsertBefore {
			if !hasInsertedLinesBefore(req, cand, dedentedRep) {
				return false
			}
			continue
		}
		if !hasInsertedLinesAfter(req, cand, dedentedRep) {
			return false
		}
	}
	return true
}

func hasInsertedLinesBefore(req *matchRequest, cand MatchCandidate, dedentedRep []string) bool {
	endSpan := cand.StartLine - 1
	if endSpan < len(dedentedRep) || endSpan >= len(req.spans) {
		return false
	}
	if strings.TrimSpace(req.fileText[req.spans[endSpan].StartByte:cand.StartByte]) != "" {
		return false
	}
	startSpan := endSpan - len(dedentedRep)
	dedentedPrev, _ := dedentWindow(req.spans[startSpan:endSpan])
	if linesEqual(dedentedPrev, dedentedRep) {
		return true
	}
	if endSpan-1 >= len(dedentedRep) && strings.TrimSpace(req.spans[endSpan-1].Text) == "" && strings.HasSuffix(req.repText, "\n") {
		altPrev, _ := dedentWindow(req.spans[endSpan-1-len(dedentedRep) : endSpan-1])
		return linesEqual(altPrev, dedentedRep)
	}
	return false
}

func hasInsertedLinesAfter(req *matchRequest, cand MatchCandidate, dedentedRep []string) bool {
	startSpan := cand.EndLine
	if startSpan < 1 || startSpan-1 >= len(req.spans) || startSpan+len(dedentedRep) > len(req.spans) {
		return false
	}
	lineEnd := req.spans[startSpan-1].EndByte
	if cand.EndByte < lineEnd && strings.TrimSpace(req.fileText[cand.EndByte:lineEnd]) != "" {
		return false
	}
	dedentedNext, _ := dedentWindow(req.spans[startSpan : startSpan+len(dedentedRep)])
	if linesEqual(dedentedNext, dedentedRep) {
		return true
	}
	if startSpan < len(req.spans) && strings.TrimSpace(req.spans[startSpan].Text) == "" && strings.HasPrefix(req.repText, "\n") && startSpan+1+len(dedentedRep) <= len(req.spans) {
		altNext, _ := dedentWindow(req.spans[startSpan+1 : startSpan+1+len(dedentedRep)])
		return linesEqual(altNext, dedentedRep)
	}
	return false
}

// BuildUnifiedDiff computes line-level diff.
func BuildUnifiedDiff(oldText, newText string, startLine int) []DiffLine {
	oldLines := splitDiffLines(oldText)
	newLines := splitDiffLines(newText)

	prefixLen := 0
	for prefixLen < len(oldLines) && prefixLen < len(newLines) && oldLines[prefixLen] == newLines[prefixLen] {
		prefixLen++
	}
	suffixLen := 0
	for suffixLen < len(oldLines)-prefixLen && suffixLen < len(newLines)-prefixLen &&
		oldLines[len(oldLines)-1-suffixLen] == newLines[len(newLines)-1-suffixLen] {
		suffixLen++
	}

	diff := make([]DiffLine, 0, len(oldLines)+len(newLines))
	for i := 0; i < prefixLen; i++ {
		ln := startLine + i
		diff = append(diff, DiffLine{Type: DiffEqual, OldLine: ln, NewLine: ln, Text: oldLines[i]})
	}

	midOld := oldLines[prefixLen : len(oldLines)-suffixLen]
	midNew := newLines[prefixLen : len(newLines)-suffixLen]
	midOldStart := startLine + prefixLen
	midNewStart := startLine + prefixLen
	if len(midOld)*len(midNew) <= maxLCSMatrixCells {
		diff = appendMatrixDiff(diff, midOld, midNew, midOldStart, midNewStart)
	} else {
		diff = appendHirschbergDiff(diff, midOld, midNew, midOldStart, midNewStart)
	}

	oldSuffixStart := startLine + len(oldLines) - suffixLen
	newSuffixStart := startLine + len(newLines) - suffixLen
	for i := 0; i < suffixLen; i++ {
		diff = append(diff, DiffLine{
			Type:    DiffEqual,
			OldLine: oldSuffixStart + i,
			NewLine: newSuffixStart + i,
			Text:    oldLines[len(oldLines)-suffixLen+i],
		})
	}
	return diff
}

func appendMatrixDiff(diff []DiffLine, oldLines, newLines []string, oldStart, newStart int) []DiffLine {
	dp := computeLCSMatrix(oldLines, newLines)
	i, j := 0, 0
	oldLineNo, newLineNo := oldStart, newStart
	for i < len(oldLines) && j < len(newLines) {
		if oldLines[i] == newLines[j] {
			diff = append(diff, DiffLine{Type: DiffEqual, OldLine: oldLineNo, NewLine: newLineNo, Text: oldLines[i]})
			i++
			j++
			oldLineNo++
			newLineNo++
		} else if dp[i+1][j] >= dp[i][j+1] {
			diff = append(diff, DiffLine{Type: DiffDelete, OldLine: oldLineNo, Text: oldLines[i]})
			i++
			oldLineNo++
		} else {
			diff = append(diff, DiffLine{Type: DiffAdd, NewLine: newLineNo, Text: newLines[j]})
			j++
			newLineNo++
		}
	}
	for i < len(oldLines) {
		diff = append(diff, DiffLine{Type: DiffDelete, OldLine: oldLineNo, Text: oldLines[i]})
		i++
		oldLineNo++
	}
	for j < len(newLines) {
		diff = append(diff, DiffLine{Type: DiffAdd, NewLine: newLineNo, Text: newLines[j]})
		j++
		newLineNo++
	}
	return diff
}

func lcsScoreForward(a, b []string) []int {
	prev := make([]int, len(b)+1)
	cur := make([]int, len(b)+1)
	for _, lineA := range a {
		cur[0] = 0
		for j := 1; j <= len(b); j++ {
			if lineA == b[j-1] {
				cur[j] = prev[j-1] + 1
			} else {
				cur[j] = maxInt(prev[j], cur[j-1])
			}
		}
		prev, cur = cur, prev
	}
	return prev
}

func lcsScoreBackward(a, b []string) []int {
	prev := make([]int, len(b)+1)
	cur := make([]int, len(b)+1)
	for i := len(a) - 1; i >= 0; i-- {
		for j := len(b) - 1; j >= 0; j-- {
			if a[i] == b[j] {
				cur[j] = prev[j+1] + 1
			} else {
				cur[j] = maxInt(prev[j], cur[j+1])
			}
		}
		prev, cur = cur, prev
	}
	return prev
}

func appendHirschbergDiff(diff []DiffLine, a, b []string, oldStart, newStart int) []DiffLine {
	if len(a) == 0 {
		for j, line := range b {
			diff = append(diff, DiffLine{Type: DiffAdd, NewLine: newStart + j, Text: line})
		}
		return diff
	}
	if len(b) == 0 {
		for i, line := range a {
			diff = append(diff, DiffLine{Type: DiffDelete, OldLine: oldStart + i, Text: line})
		}
		return diff
	}
	if len(a)*len(b) <= maxLCSMatrixCells {
		return appendMatrixDiff(diff, a, b, oldStart, newStart)
	}
	if len(a) == 1 {
		matchIdx := -1
		for j, line := range b {
			if line == a[0] {
				matchIdx = j
				break
			}
		}
		if matchIdx < 0 {
			diff = append(diff, DiffLine{Type: DiffDelete, OldLine: oldStart, Text: a[0]})
			for j, line := range b {
				diff = append(diff, DiffLine{Type: DiffAdd, NewLine: newStart + j, Text: line})
			}
			return diff
		}
		for j := 0; j < matchIdx; j++ {
			diff = append(diff, DiffLine{Type: DiffAdd, NewLine: newStart + j, Text: b[j]})
		}
		diff = append(diff, DiffLine{Type: DiffEqual, OldLine: oldStart, NewLine: newStart + matchIdx, Text: a[0]})
		for j := matchIdx + 1; j < len(b); j++ {
			diff = append(diff, DiffLine{Type: DiffAdd, NewLine: newStart + j, Text: b[j]})
		}
		return diff
	}

	mid := len(a) / 2
	top := lcsScoreForward(a[:mid], b)
	bot := lcsScoreBackward(a[mid:], b)
	splitJ := 0
	bestSum := -1
	for j := 0; j <= len(b); j++ {
		if sum := top[j] + bot[j]; sum > bestSum {
			bestSum = sum
			splitJ = j
		}
	}

	diff = appendHirschbergDiff(diff, a[:mid], b[:splitJ], oldStart, newStart)
	return appendHirschbergDiff(diff, a[mid:], b[splitJ:], oldStart+mid, newStart+splitJ)
}

func splitDiffLines(text string) []string {
	if text == "" {
		return nil
	}
	return strings.Split(normalizeText(text), "\n")
}

func computeLCSMatrix(oldLines, newLines []string) [][]int {
	rowCount, colCount := len(oldLines), len(newLines)
	dp := make([][]int, rowCount+1)
	for i := range dp {
		dp[i] = make([]int, colCount+1)
	}
	for i := rowCount - 1; i >= 0; i-- {
		for j := colCount - 1; j >= 0; j-- {
			if oldLines[i] == newLines[j] {
				dp[i][j] = dp[i+1][j+1] + 1
			} else if dp[i+1][j] >= dp[i][j+1] {
				dp[i][j] = dp[i+1][j]
			} else {
				dp[i][j] = dp[i][j+1]
			}
		}
	}
	return dp
}

func splitLineSpans(text string) []lineSpan {
	if text == "" {
		return nil
	}
	spans := make([]lineSpan, 0, strings.Count(text, "\n")+1)
	start := 0
	for i := 0; i < len(text); i++ {
		if text[i] == '\n' {
			spans = append(spans, lineSpan{Text: text[start:i], StartByte: start, EndByte: i})
			start = i + 1
		}
	}
	spans = append(spans, lineSpan{Text: text[start:], StartByte: start, EndByte: len(text)})
	return spans
}

func byteOffsetToLine(spans []lineSpan, offset int) int {
	if len(spans) == 0 {
		return 1
	}
	idx := sort.Search(len(spans), func(i int) bool {
		return offset <= spans[i].EndByte
	})
	if idx < len(spans) {
		return idx + 1
	}
	return len(spans)
}

func detectEnclosingScope(spans []lineSpan, startLine, endLine int) string {
	if startLine >= 1 && startLine <= len(spans) {
		fwdLimit := minInt(len(spans), minInt(endLine, startLine+scopeHeaderForwardLook))
		for idx := startLine - 1; idx < fwdLimit; idx++ {
			trimmed := strings.TrimSpace(spans[idx].Text)
			if trimmed == "" || strings.HasPrefix(trimmed, "//") || strings.HasPrefix(trimmed, "#") || strings.HasPrefix(trimmed, "/*") || strings.HasPrefix(trimmed, "*") {
				continue
			}
			if match := scopeHeaderRE.FindStringSubmatch(trimmed); len(match) == 2 {
				return match[1]
			}
			break
		}
	}
	lowerBound := maxInt(0, startLine-scopeLookbackLines)
	for idx := startLine - 1; idx >= lowerBound; idx-- {
		if idx >= len(spans) {
			continue
		}
		trimmed := strings.TrimSpace(spans[idx].Text)
		if match := scopeHeaderRE.FindStringSubmatch(trimmed); len(match) == 2 {
			return match[1]
		}
	}
	return ""
}

func buildCandidateText(matchedText, replaceText string, kind OpKind) string {
	switch kind {
	case OpDelete:
		return ""
	case OpInsertBefore:
		if replaceText == "" {
			return matchedText
		}
		if strings.HasSuffix(replaceText, "\n") || strings.HasPrefix(matchedText, "\n") {
			return replaceText + matchedText
		}
		return replaceText + "\n" + matchedText
	case OpInsertAfter:
		if replaceText == "" {
			return matchedText
		}
		if strings.HasPrefix(replaceText, "\n") || strings.HasSuffix(matchedText, "\n") {
			return matchedText + replaceText
		}
		return matchedText + "\n" + replaceText
	default:
		return replaceText
	}
}

func buildContextLines(spans []lineSpan, fromIdx, toIdx int) []DiffLine {
	if fromIdx >= toIdx || fromIdx < 0 || toIdx > len(spans) {
		return nil
	}
	lines := make([]DiffLine, 0, toIdx-fromIdx)
	for idx := fromIdx; idx < toIdx; idx++ {
		lineNo := idx + 1
		lines = append(lines, DiffLine{
			Type:    DiffContext,
			OldLine: lineNo,
			NewLine: lineNo,
			Text:    spans[idx].Text,
		})
	}
	return lines
}

func isWholeLineAnchor(req *matchRequest, startByte, endByte int) (startLn, endLn, lineStart, lineEnd int, ok bool) {
	if len(req.spans) == 0 {
		return 0, 0, 0, 0, false
	}
	startLn = byteOffsetToLine(req.spans, startByte)
	endLn = byteOffsetToLine(req.spans, maxInt(startByte, endByte-1))
	lineStart = req.spans[startLn-1].StartByte
	lineEnd = req.spans[endLn-1].EndByte
	if strings.TrimSpace(req.fileText[lineStart:startByte]) != "" {
		return 0, 0, 0, 0, false
	}
	if endByte < lineEnd && strings.TrimSpace(req.fileText[endByte:lineEnd]) != "" {
		return 0, 0, 0, 0, false
	}
	if endByte > lineEnd && (endByte != lineEnd+1 || lineEnd >= len(req.fileText) || req.fileText[lineEnd] != '\n') {
		return 0, 0, 0, 0, false
	}
	return startLn, endLn, lineStart, lineEnd, true
}

func newMatchCandidate(in candidateInput) MatchCandidate {
	finalReplace := buildCandidateText(in.matched, in.repRaw, in.kind)
	diff := BuildUnifiedDiff(in.matched, finalReplace, in.startLine)
	var ctxBefore, ctxAfter []DiffLine
	startIdx := in.startLine - 1
	endIdx := in.endLine - 1
	if len(in.spans) > 0 && in.startLine >= 1 && in.endLine >= in.startLine && endIdx < len(in.spans) {
		ctxBefore = buildContextLines(in.spans, maxInt(0, startIdx-diffContextLines), startIdx)
		ctxAfter = buildContextLines(in.spans, endIdx+1, minInt(len(in.spans), endIdx+1+diffContextLines))
	}

	cand := MatchCandidate{
		StartByte:     in.startByte,
		EndByte:       in.endByte,
		StartLine:     in.startLine,
		EndLine:       in.endLine,
		Score:         in.score,
		Method:        in.method,
		MatchedText:   in.matched,
		ReplaceText:   finalReplace,
		ScopeName:     detectEnclosingScope(in.spans, in.startLine, in.endLine),
		Diff:          diff,
		ContextBefore: ctxBefore,
		ContextAfter:  ctxAfter,
	}
	// Zero-width span prevents collisions.
	switch in.kind {
	case OpInsertBefore:
		cand.EndByte = in.startByte
		cand.MatchedText = ""
		if in.repRaw == "" {
			cand.ReplaceText = ""
		} else {
			cand.ReplaceText = strings.TrimSuffix(in.repRaw, "\n") + "\n"
		}
	case OpInsertAfter:
		cand.StartByte = in.endByte
		cand.MatchedText = ""
		if in.repRaw == "" {
			cand.ReplaceText = ""
		} else {
			cand.ReplaceText = "\n" + strings.TrimPrefix(in.repRaw, "\n")
		}
	}
	return cand
}

func findExactMatches(req *matchRequest) []MatchCandidate {
	var candidates []MatchCandidate
	step := maxInt(1, len(req.findText))
	isInsert := req.kind == OpInsertBefore || req.kind == OpInsertAfter
	findIndent := ""
	if isInsert {
		findIndent = commonIndentPrefix(trimOuterBlankLines(strings.Split(req.findText, "\n")))
	}

	for pos := 0; pos <= len(req.fileText); {
		idx := strings.Index(req.fileText[pos:], req.findText)
		if idx < 0 {
			break
		}
		startByte := pos + idx
		endByte := startByte + len(req.findText)
		startLn := byteOffsetToLine(req.spans, startByte)
		endLn := byteOffsetToLine(req.spans, maxInt(startByte, endByte-1))
		repRaw := req.repText

		if isInsert {
			ln1, ln2, lineStart, lineEnd, ok := isWholeLineAnchor(req, startByte, endByte)
			if !ok {
				pos = startByte + step
				continue
			}
			startLn, endLn = ln1, ln2
			startByte, endByte = lineStart, lineEnd
			winIndent := commonIndentPrefix(strings.Split(req.fileText[startByte:endByte], "\n"))
			repRaw = reindentText(req.repText, findIndent, winIndent)
		}

		candidates = append(candidates, newMatchCandidate(candidateInput{
			startByte: startByte,
			endByte:   endByte,
			startLine: startLn,
			endLine:   endLn,
			score:     exactMatchScore,
			method:    MethodExact,
			matched:   req.fileText[startByte:endByte],
			repRaw:    repRaw,
			kind:      req.kind,
			spans:     req.spans,
		}))
		pos = startByte + step
	}
	return candidates
}

func trimOuterBlankLines(lines []string) []string {
	start := 0
	for start < len(lines) && strings.TrimSpace(lines[start]) == "" {
		start++
	}
	end := len(lines)
	for end > start && strings.TrimSpace(lines[end-1]) == "" {
		end--
	}
	return lines[start:end]
}

func leadingIndent(line string) string {
	idx := 0
	for idx < len(line) && (line[idx] == ' ' || line[idx] == '\t') {
		idx++
	}
	return line[:idx]
}

func commonIndentPrefix(lines []string) string {
	prefix := ""
	isFirst := true
	for _, line := range lines {
		if strings.TrimSpace(line) == "" {
			continue
		}
		curIndent := leadingIndent(line)
		if isFirst {
			prefix = curIndent
			isFirst = false
			continue
		}
		prefix = commonStringPrefix(prefix, curIndent)
	}
	return prefix
}

func commonStringPrefix(first, second string) string {
	limit := minInt(len(first), len(second))
	idx := 0
	for idx < limit && first[idx] == second[idx] {
		idx++
	}
	return first[:idx]
}

func dedentLines(lines []string) ([]string, string) {
	prefix := commonIndentPrefix(lines)
	dedented := make([]string, len(lines))
	for i, line := range lines {
		if strings.TrimSpace(line) == "" {
			dedented[i] = ""
			continue
		}
		stripped := strings.TrimPrefix(line, prefix)
		dedented[i] = strings.TrimRight(stripped, " \t")
	}
	return dedented, prefix
}

func inferIndentUnit(lines []string) string {
	hasTab := false
	minSpaces := 0
	for _, line := range lines {
		if strings.TrimSpace(line) == "" {
			continue
		}
		ind := leadingIndent(line)
		if ind == "" {
			continue
		}
		if strings.ContainsRune(ind, '\t') {
			hasTab = true
			continue
		}
		if minSpaces == 0 || len(ind) < minSpaces {
			minSpaces = len(ind)
		}
	}
	if hasTab {
		return "\t"
	}
	if minSpaces > 0 {
		return strings.Repeat(" ", minSpaces)
	}
	return ""
}

func inferSpanIndentUnit(spans []lineSpan) string {
	limit := minInt(len(spans), maxIndentSampleLines)
	lines := make([]string, 0, limit)
	for i := 0; i < limit; i++ {
		lines = append(lines, spans[i].Text)
	}
	return inferIndentUnit(lines)
}

func normalizeLinesByIndentUnit(lines []string, unit string) ([]int, []string, bool) {
	depths := make([]int, len(lines))
	contents := make([]string, len(lines))
	for i, line := range lines {
		if strings.TrimSpace(line) == "" {
			depths[i] = 0
			contents[i] = ""
			continue
		}
		ind := leadingIndent(line)
		rest := strings.TrimRight(line[len(ind):], " \t")
		if ind == "" {
			depths[i] = 0
			contents[i] = rest
			continue
		}
		if unit == "" || len(ind)%len(unit) != 0 {
			return nil, nil, false
		}
		count := len(ind) / len(unit)
		if strings.Repeat(unit, count) != ind {
			return nil, nil, false
		}
		depths[i] = count
		contents[i] = rest
	}
	return depths, contents, true
}

func intsEqual(first, second []int) bool {
	if len(first) != len(second) {
		return false
	}
	for i := range first {
		if first[i] != second[i] {
			return false
		}
	}
	return true
}

func reindentText(text, oldPrefix, newPrefix string) string {
	if oldPrefix == newPrefix {
		return text
	}
	lines := strings.Split(text, "\n")
	for i, line := range lines {
		if strings.TrimSpace(line) == "" {
			lines[i] = ""
			continue
		}
		stripped := line
		if oldPrefix != "" {
			stripped = strings.TrimPrefix(line, oldPrefix)
		}
		lines[i] = newPrefix + stripped
	}
	return strings.Join(lines, "\n")
}

func reindentTextWithUnit(spec reindentUnitSpec) string {
	if spec.oldUnit == "" || spec.newUnit == "" || spec.oldUnit == spec.newUnit {
		return reindentText(spec.text, spec.oldPrefix, spec.newPrefix)
	}
	lines := strings.Split(spec.text, "\n")
	for i, line := range lines {
		if strings.TrimSpace(line) == "" {
			lines[i] = ""
			continue
		}
		stripped := line
		if spec.oldPrefix != "" {
			stripped = strings.TrimPrefix(line, spec.oldPrefix)
		}
		ind := leadingIndent(stripped)
		rest := stripped[len(ind):]
		depth := 0
		for strings.HasPrefix(ind, spec.oldUnit) {
			depth++
			ind = ind[len(spec.oldUnit):]
		}
		lines[i] = spec.newPrefix + strings.Repeat(spec.newUnit, depth) + ind + rest
	}
	return strings.Join(lines, "\n")
}

func firstNonEmptyLineIdx(lines []string) int {
	for i, line := range lines {
		if line != "" {
			return i
		}
	}
	return -1
}

func isIndentOnly(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] != ' ' && s[i] != '\t' {
			return false
		}
	}
	return true
}

func windowMatchesDedented(window []lineSpan, dedentedFind []string, anchorIdx int) (string, bool) {
	if anchorIdx < 0 {
		for _, sp := range window {
			if strings.TrimSpace(sp.Text) != "" {
				return "", false
			}
		}
		return "", true
	}
	anchorTrimmed := strings.TrimRight(window[anchorIdx].Text, " \t")
	anchorTarget := dedentedFind[anchorIdx]
	if !strings.HasSuffix(anchorTrimmed, anchorTarget) {
		return "", false
	}
	winIndent := anchorTrimmed[:len(anchorTrimmed)-len(anchorTarget)]
	if !isIndentOnly(winIndent) {
		return "", false
	}
	for k, sp := range window {
		target := dedentedFind[k]
		if target == "" {
			if strings.TrimSpace(sp.Text) != "" {
				return "", false
			}
			continue
		}
		trimmed := strings.TrimRight(sp.Text, " \t")
		if len(trimmed) != len(winIndent)+len(target) ||
			!strings.HasPrefix(trimmed, winIndent) ||
			trimmed[len(winIndent):] != target {
			return "", false
		}
	}
	return winIndent, true
}

func findIndentMatches(req *matchRequest) []MatchCandidate {
	rawFind := trimOuterBlankLines(strings.Split(req.findText, "\n"))
	if len(rawFind) == 0 || len(req.spans) < len(rawFind) {
		return nil
	}
	dedentedFind, findIndent := dedentLines(rawFind)
	anchorIdx := firstNonEmptyLineIdx(dedentedFind)

	var candidates []MatchCandidate
	winLen := len(dedentedFind)
	for i := 0; i <= len(req.spans)-winLen; i++ {
		winIndent, ok := windowMatchesDedented(req.spans[i:i+winLen], dedentedFind, anchorIdx)
		if !ok {
			continue
		}
		startByte := req.spans[i].StartByte
		endByte := req.spans[i+winLen-1].EndByte
		candidates = append(candidates, newMatchCandidate(candidateInput{
			startByte: startByte,
			endByte:   endByte,
			startLine: i + 1,
			endLine:   i + winLen,
			score:     exactMatchScore,
			method:    MethodIndent,
			matched:   req.fileText[startByte:endByte],
			repRaw:    reindentText(req.repText, findIndent, winIndent),
			kind:      req.kind,
			spans:     req.spans,
		}))
		i += winLen - 1
	}
	if len(candidates) > 0 {
		return candidates
	}

	findUnit := inferIndentUnit(dedentedFind)
	if findUnit == "" || anchorIdx < 0 {
		return nil
	}
	findDepths, findContents, ok := normalizeLinesByIndentUnit(dedentedFind, findUnit)
	if !ok {
		return nil
	}

	for i := 0; i <= len(req.spans)-winLen; i++ {
		if strings.Trim(req.spans[i+anchorIdx].Text, " \t") != findContents[anchorIdx] {
			continue
		}
		isContentMatch := true
		for k := 0; k < winLen; k++ {
			if k == anchorIdx {
				continue
			}
			if strings.Trim(req.spans[i+k].Text, " \t") != findContents[k] {
				isContentMatch = false
				break
			}
		}
		if !isContentMatch {
			continue
		}
		dedentedWin, winIndent := dedentWindow(req.spans[i : i+winLen])
		winUnit := inferIndentUnit(dedentedWin)
		if winUnit == "" {
			continue
		}
		winDepths, winContents, winOK := normalizeLinesByIndentUnit(dedentedWin, winUnit)
		if !winOK || !intsEqual(winDepths, findDepths) || !linesEqual(winContents, findContents) {
			continue
		}
		startByte := req.spans[i].StartByte
		endByte := req.spans[i+winLen-1].EndByte
		candidates = append(candidates, newMatchCandidate(candidateInput{
			startByte: startByte,
			endByte:   endByte,
			startLine: i + 1,
			endLine:   i + winLen,
			score:     exactMatchScore,
			method:    MethodIndent,
			matched:   req.fileText[startByte:endByte],
			repRaw:    reindentTextWithUnit(reindentUnitSpec{text: req.repText, oldPrefix: findIndent, newPrefix: winIndent, oldUnit: findUnit, newUnit: winUnit}),
			kind:      req.kind,
			spans:     req.spans,
		}))
		i += winLen - 1
	}
	return candidates
}

func findBlankTolerantIndentMatches(req *matchRequest) []MatchCandidate {
	rawFind := trimOuterBlankLines(strings.Split(req.findText, "\n"))
	nonEmptyFind := filterNonEmptyLines(rawFind)
	hasFindBlanks := len(rawFind) != len(nonEmptyFind)
	if len(nonEmptyFind) < 2 || len(req.spans) < len(nonEmptyFind) || (!hasFindBlanks && len(req.spans) == len(nonEmptyFind)) {
		return nil
	}
	dedentedFind, findIndent := dedentLines(nonEmptyFind)
	findUnit := inferIndentUnit(dedentedFind)
	findDepths, findContents, hasUnit := normalizeLinesByIndentUnit(dedentedFind, findUnit)
	firstFindTrimmed := strings.Trim(dedentedFind[0], " \t")

	var candidates []MatchCandidate
	maxSpan := len(nonEmptyFind) + fuzzyWindowDelta*2
	for i := 0; i < len(req.spans); i++ {
		if strings.TrimSpace(req.spans[i].Text) == "" {
			continue
		}
		if strings.Trim(req.spans[i].Text, " \t") != firstFindTrimmed {
			continue
		}
		collected := make([]lineSpan, 0, len(nonEmptyFind))
		endIdx := i
		limit := minInt(len(req.spans), i+maxSpan)
		for j := i; j < limit && len(collected) < len(nonEmptyFind); j++ {
			if strings.TrimSpace(req.spans[j].Text) == "" {
				continue
			}
			collected = append(collected, req.spans[j])
			endIdx = j
		}
		if len(collected) != len(nonEmptyFind) || (!hasFindBlanks && endIdx-i+1 == len(nonEmptyFind)) {
			continue
		}
		dedentedWin, winIndent := dedentWindow(collected)
		var repRaw string
		if linesEqual(dedentedWin, dedentedFind) {
			repRaw = reindentText(req.repText, findIndent, winIndent)
		} else {
			if !hasUnit || findUnit == "" {
				continue
			}
			winUnit := inferIndentUnit(dedentedWin)
			if winUnit == "" {
				continue
			}
			winDepths, winContents, winOK := normalizeLinesByIndentUnit(dedentedWin, winUnit)
			if !winOK || !intsEqual(winDepths, findDepths) || !linesEqual(winContents, findContents) {
				continue
			}
			repRaw = reindentTextWithUnit(reindentUnitSpec{
				text: req.repText, oldPrefix: findIndent, newPrefix: winIndent, oldUnit: findUnit, newUnit: winUnit,
			})
		}

		startByte := req.spans[i].StartByte
		endByte := req.spans[endIdx].EndByte
		candidates = append(candidates, newMatchCandidate(candidateInput{
			startByte: startByte,
			endByte:   endByte,
			startLine: i + 1,
			endLine:   endIdx + 1,
			score:     blankDiffMatchScore,
			method:    MethodIndent,
			matched:   req.fileText[startByte:endByte],
			repRaw:    repRaw,
			kind:      req.kind,
			spans:     req.spans,
		}))
		i = endIdx
	}
	return candidates
}

func dedentWindow(window []lineSpan) ([]string, string) {
	lines := make([]string, len(window))
	for i, sp := range window {
		lines[i] = sp.Text
	}
	return dedentLines(lines)
}

func linesEqual(first, second []string) bool {
	if len(first) != len(second) {
		return false
	}
	for i := range first {
		if first[i] != second[i] {
			return false
		}
	}
	return true
}

func tokenize(src string) []lexToken {
	return tokenizeForLang(src, "")
}

func tokenizeForLang(src, lang string) []lexToken {
	var raw []lexToken
	length := len(src)
	normLang := strings.ToLower(strings.TrimSpace(lang))
	isQuoteSensitive := quoteSensitiveLangs[normLang]

	for i := 0; i < length; {
		ch := src[i]
		if ch == ' ' || ch == '\t' || ch == '\n' || ch == '\r' {
			i++
			continue
		}
		if ch == '#' || (ch == '/' && i+1 < length && src[i+1] == '/') {
			tok, nextIdx := scanCommentToken(src, i)
			raw = append(raw, tok)
			i = nextIdx
			continue
		}
		if ch == '/' && i+1 < length && src[i+1] == '*' {
			tok, nextIdx := scanBlockCommentToken(src, i)
			raw = append(raw, tok)
			i = nextIdx
			continue
		}
		if isTripleQuoteAt(src, i, ch) {
			tok, nextIdx := scanTripleStringToken(src, i, ch, isQuoteSensitive)
			raw = append(raw, tok)
			i = nextIdx
			continue
		}
		if ch == '\'' && isLikelyRustLifetime(src, i, normLang) {
			raw = append(raw, lexToken{Kind: lexPunct, Norm: "'", StartByte: i, EndByte: i + 1})
			i++
			continue
		}
		if ch == '\'' || ch == '"' || ch == '`' {
			tok, nextIdx := scanStringToken(src, i, isQuoteSensitive)
			raw = append(raw, tok)
			i = nextIdx
			continue
		}
		if ch >= '0' && ch <= '9' {
			tok, nextIdx := scanNumberToken(src, i)
			raw = append(raw, tok)
			i = nextIdx
			continue
		}
		r, _ := utf8.DecodeRuneInString(src[i:])
		if unicode.IsLetter(r) || r == '_' {
			tok, nextIdx := scanWordToken(src, i)
			raw = append(raw, tok)
			i = nextIdx
			continue
		}
		raw = append(raw, lexToken{Kind: lexPunct, Norm: string(ch), StartByte: i, EndByte: i + 1})
		i++
	}
	return stripTrailingCommas(raw)
}

func scanCommentToken(src string, start int) (lexToken, int) {
	idx := start
	for idx < len(src) && src[idx] != '\n' {
		idx++
	}
	return lexToken{
		Kind:      lexComment,
		Norm:      strings.TrimSpace(src[start:idx]),
		StartByte: start,
		EndByte:   idx,
	}, idx
}

func scanBlockCommentToken(src string, start int) (lexToken, int) {
	endIdx := strings.Index(src[start+2:], "*/")
	idx := len(src)
	if endIdx >= 0 {
		idx = start + 2 + endIdx + 2
	}
	return lexToken{
		Kind:      lexComment,
		Norm:      strings.Join(strings.Fields(src[start:idx]), " "),
		StartByte: start,
		EndByte:   idx,
	}, idx
}

func isTripleQuoteAt(src string, start int, quote byte) bool {
	return (quote == '"' || quote == '\'') &&
		start+2 < len(src) &&
		src[start+1] == quote &&
		src[start+2] == quote
}

func scanTripleStringToken(src string, start int, quote byte, keepQuote bool) (lexToken, int) {
	triple := string([]byte{quote, quote, quote})
	idx := start + 3
	limit := len(src)
	if start+maxBacktickScanBytes < limit {
		limit = start + maxBacktickScanBytes
	}
	endRel := strings.Index(src[idx:limit], triple)
	endByte := limit
	content := src[idx:limit]
	if endRel >= 0 {
		content = src[idx : idx+endRel]
		endByte = idx + endRel + 3
	}
	norm := content
	if keepQuote {
		norm = triple + ":" + content
	}
	return lexToken{
		Kind:      lexString,
		Norm:      norm,
		StartByte: start,
		EndByte:   endByte,
	}, endByte
}

func isLikelyRustLifetime(src string, start int, lang string) bool {
	if start+1 >= len(src) || src[start+1] == '\\' {
		return false
	}
	r, sz := utf8.DecodeRuneInString(src[start+1:])
	if !unicode.IsLetter(r) && r != '_' {
		return false
	}
	if start+1+sz < len(src) && src[start+1+sz] == '\'' {
		return false
	}
	hasClosingQuote := false
	for i := start + 1; i < len(src) && src[i] != '\n'; i++ {
		if src[i] == '\\' {
			i++
			continue
		}
		if src[i] == '\'' {
			hasClosingQuote = true
			break
		}
	}
	if !hasClosingQuote {
		return true
	}
	prevIdx := start - 1
	for prevIdx >= 0 && (src[prevIdx] == ' ' || src[prevIdx] == '\t') {
		prevIdx--
	}
	isLifetimePrefix := prevIdx >= 0 && (src[prevIdx] == '&' || src[prevIdx] == '<' || (lang == "rust" && src[prevIdx] == ','))
	if isLifetimePrefix {
		j := start + 1 + sz
		for j < len(src) {
			rj, szj := utf8.DecodeRuneInString(src[j:])
			if !unicode.IsLetter(rj) && !unicode.IsDigit(rj) && rj != '_' {
				break
			}
			j += szj
		}
		if j < len(src) && src[j] != '\'' {
			return true
		}
	}
	return false
}

func scanStringToken(src string, start int, keepQuote bool) (lexToken, int) {
	quote := src[start]
	idx := start + 1
	limit := len(src)
	if quote == '`' && start+maxBacktickScanBytes < limit {
		limit = start + maxBacktickScanBytes
	}
	if quote == '`' && strings.IndexByte(src[idx:limit], '`') < 0 {
		return lexToken{Kind: lexPunct, Norm: "`", StartByte: start, EndByte: start + 1}, start + 1
	}
	var content strings.Builder
	for idx < limit {
		ch := src[idx]
		if quote != '`' && ch == '\\' && idx+1 < limit {
			next := src[idx+1]
			if next == quote || next == '\\' {
				content.WriteByte(next)
			} else {
				content.WriteByte(ch)
				content.WriteByte(next)
			}
			idx += 2
			continue
		}
		if ch == quote {
			idx++
			break
		}
		if quote != '`' && ch == '\n' {
			break
		}
		content.WriteByte(ch)
		idx++
	}
	norm := content.String()
	if keepQuote {
		norm = string(quote) + ":" + norm
	}
	return lexToken{
		Kind:      lexString,
		Norm:      norm,
		StartByte: start,
		EndByte:   idx,
	}, idx
}

func scanNumberToken(src string, start int) (lexToken, int) {
	idx := start
	for idx < len(src) && isNumericLexByte(src[idx]) {
		idx++
	}
	return lexToken{
		Kind:      lexNumber,
		Norm:      strings.ReplaceAll(src[start:idx], "_", ""),
		StartByte: start,
		EndByte:   idx,
	}, idx
}

func isNumericLexByte(b byte) bool {
	return (b >= '0' && b <= '9') ||
		b == '.' || b == '_' || b == 'x' || b == 'X' ||
		(b >= 'a' && b <= 'f') || (b >= 'A' && b <= 'F')
}

func scanWordToken(src string, start int) (lexToken, int) {
	idx := start
	for idx < len(src) {
		r, sz := utf8.DecodeRuneInString(src[idx:])
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '_' {
			break
		}
		idx += sz
	}
	return lexToken{
		Kind:      lexWord,
		Norm:      src[start:idx],
		StartByte: start,
		EndByte:   idx,
	}, idx
}

// Ignore trailing commas before delimiters.
func stripTrailingCommas(tokens []lexToken) []lexToken {
	filtered := make([]lexToken, 0, len(tokens))
	for i, tok := range tokens {
		if tok.Kind == lexPunct && tok.Norm == "," && i+1 < len(tokens) {
			nxt := tokens[i+1]
			if nxt.Kind == lexPunct && (nxt.Norm == ")" || nxt.Norm == "]" || nxt.Norm == "}") {
				continue
			}
		}
		filtered = append(filtered, tok)
	}
	return filtered
}

func expandToLineBounds(fileText string, startByte, endByte int) (int, int) {
	for startByte > 0 && fileText[startByte-1] != '\n' {
		if fileText[startByte-1] != ' ' && fileText[startByte-1] != '\t' {
			break
		}
		startByte--
	}
	for endByte < len(fileText) && fileText[endByte] != '\n' {
		if fileText[endByte] != ' ' && fileText[endByte] != '\t' {
			break
		}
		endByte++
	}
	return startByte, endByte
}

func filterCodeTokens(tokens []lexToken) []lexToken {
	out := make([]lexToken, 0, len(tokens))
	for _, tok := range tokens {
		if tok.Kind == lexComment {
			continue
		}
		out = append(out, tok)
	}
	return out
}

func matchTokenSequence(req *matchRequest, needle, haystack []lexToken, score int, method MatchMethod) []MatchCandidate {
	if len(needle) < minTokenMatchCount || len(haystack) < len(needle) {
		return nil
	}

	rawFind := trimOuterBlankLines(strings.Split(req.findText, "\n"))
	dedentedFind, findIndent := dedentLines(rawFind)
	findUnit := inferIndentUnit(dedentedFind)
	fileUnit := req.getFileIndentUnit()

	var candidates []MatchCandidate
	needleLen := len(needle)
	isInsert := req.kind == OpInsertBefore || req.kind == OpInsertAfter
	for i := 0; i <= len(haystack)-needleLen; i++ {
		if !tokensMatch(haystack[i:i+needleLen], needle) {
			continue
		}
		startByte, endByte := expandToLineBounds(req.fileText, haystack[i].StartByte, haystack[i+needleLen-1].EndByte)
		startLn := byteOffsetToLine(req.spans, startByte)
		endLn := byteOffsetToLine(req.spans, maxInt(startByte, endByte-1))
		if isInsert {
			ln1, ln2, lineStart, lineEnd, ok := isWholeLineAnchor(req, startByte, endByte)
			if !ok {
				continue
			}
			startLn, endLn = ln1, ln2
			startByte, endByte = lineStart, lineEnd
		}
		matched := req.fileText[startByte:endByte]
		winLines := strings.Split(matched, "\n")
		winIndent := commonIndentPrefix(winLines)
		winUnit := inferIndentUnit(winLines)
		if winUnit == "" {
			winUnit = fileUnit
		}
		repRaw := reindentTextWithUnit(reindentUnitSpec{text: req.repText, oldPrefix: findIndent, newPrefix: winIndent, oldUnit: findUnit, newUnit: winUnit})
		candidates = append(candidates, newMatchCandidate(candidateInput{
			startByte: startByte,
			endByte:   endByte,
			startLine: startLn,
			endLine:   endLn,
			score:     score,
			method:    method,
			matched:   matched,
			repRaw:    repRaw,
			kind:      req.kind,
			spans:     req.spans,
		}))
		i += needleLen - 1
	}
	return candidates
}

func findTokenFormatMatches(req *matchRequest) []MatchCandidate {
	needle := tokenizeForLang(req.findText, req.lang)
	haystack := req.getFileTokens()
	return matchTokenSequence(req, needle, haystack, tokenFormatScore, MethodTokenFormat)
}

func findCodeTokenMatches(req *matchRequest) []MatchCandidate {
	needle := filterCodeTokens(tokenizeForLang(req.findText, req.lang))
	haystack := req.getFileCodeTokens()
	return matchTokenSequence(req, needle, haystack, codeTokenFormatScore, MethodCodeTokens)
}

func tokensMatch(slice, needle []lexToken) bool {
	for i := range needle {
		if slice[i].Kind != needle[i].Kind || slice[i].Norm != needle[i].Norm {
			return false
		}
	}
	return true
}

func normalizeLineForFuzzy(line string) string {
	return strings.Join(strings.Fields(line), " ")
}

func filterNonEmptyLines(lines []string) []string {
	var out []string
	for _, ln := range lines {
		if ln != "" {
			out = append(out, ln)
		}
	}
	if len(out) == 0 {
		return lines
	}
	return out
}

func lineSequenceSimilarity(first, second []string) int {
	if len(first) == 0 || len(second) == 0 {
		return 0
	}
	a := filterNonEmptyLines(first)
	b := filterNonEmptyLines(second)
	lcsLines := computeStringSliceLCSLength(a, b)
	lineRatio := float64(2*lcsLines) / float64(len(a)+len(b))
	charScore := charBigramSimilarity(strings.Join(a, "\n"), strings.Join(b, "\n"))

	combined := int(((lineRatio*lineSimWeight + charScore*charSimWeight) * scorePercentScale) + roundHalfOffset)
	return minInt(combined, maxFuzzyScore)
}

func computeStringSliceLCSLength(first, second []string) int {
	prev := make([]int, len(second)+1)
	cur := make([]int, len(second)+1)
	for i := 1; i <= len(first); i++ {
		cur[0] = 0
		for j := 1; j <= len(second); j++ {
			if first[i-1] == second[j-1] {
				cur[j] = prev[j-1] + 1
			} else {
				cur[j] = maxInt(prev[j], cur[j-1])
			}
		}
		prev, cur = cur, prev
	}
	return prev[len(second)]
}

func charBigramSimilarity(first, second string) float64 {
	if first == second {
		return 1.0
	}
	if len(first) < minBigramLen || len(second) < minBigramLen {
		return 0
	}
	grams := make(map[string]int, len(first))
	for i := 0; i < len(first)-1; i++ {
		grams[first[i:i+2]]++
	}
	matches := 0
	for i := 0; i < len(second)-1; i++ {
		bg := second[i : i+2]
		if grams[bg] > 0 {
			matches++
			grams[bg]--
		}
	}
	return float64(2*matches) / float64((len(first)-1)+(len(second)-1))
}

type fuzzyWindow struct {
	score          int
	start          int
	end            int
	scopeMatch     bool
	hasSemanticGap bool
}

func tokenSliceLCSLength(first, second []lexToken) int {
	if len(first) == 0 || len(second) == 0 {
		return 0
	}
	if len(first)*len(second) > maxLCSMatrixCells {
		return minInt(len(first), len(second)) / 2
	}
	prev := make([]int, len(second)+1)
	cur := make([]int, len(second)+1)
	for i := 1; i <= len(first); i++ {
		cur[0] = 0
		for j := 1; j <= len(second); j++ {
			if first[i-1].Kind == second[j-1].Kind && first[i-1].Norm == second[j-1].Norm {
				cur[j] = prev[j-1] + 1
			} else {
				cur[j] = maxInt(prev[j], cur[j-1])
			}
		}
		prev, cur = cur, prev
	}
	return prev[len(second)]
}

func tokenBagSymDiff(a, b []string) int {
	counts := make(map[string]int, len(a)+len(b))
	for _, item := range a {
		counts[item]++
	}
	for _, item := range b {
		counts[item]--
	}
	diff := 0
	for _, v := range counts {
		diff += absInt(v)
	}
	return diff
}

func classifyTokensForSemanticCheck(tokens []lexToken) (criticals, idents []string) {
	for _, tok := range tokens {
		switch tok.Kind {
		case lexNumber:
			criticals = append(criticals, "N:"+tok.Norm)
		case lexPunct:
			if criticalOperatorPunct[tok.Norm] {
				criticals = append(criticals, "O:"+tok.Norm)
			}
		case lexWord:
			if criticalBoolLiterals[tok.Norm] {
				criticals = append(criticals, "B:"+tok.Norm)
			} else {
				idents = append(idents, tok.Norm)
			}
		}
	}
	return criticals, idents
}

func adjustFuzzyScoreWithTokens(findTokens []lexToken, winText, lang string, baseScore int) (int, bool) {
	winTokens := filterCodeTokens(tokenizeForLang(winText, lang))
	if len(findTokens) == 0 || len(winTokens) == 0 {
		return baseScore, false
	}

	lcsLen := tokenSliceLCSLength(findTokens, winTokens)
	tokenRatio := float64(2*lcsLen) / float64(len(findTokens)+len(winTokens))
	blended := int(((float64(baseScore)*fuzzyBaseBlendWeight + tokenRatio*scorePercentScale*fuzzyTokenBlendWeight) + roundHalfOffset))
	blended = minInt(blended, maxFuzzyScore)

	findCrits, findIDs := classifyTokensForSemanticCheck(findTokens)
	winCrits, winIDs := classifyTokensForSemanticCheck(winTokens)
	critDiff := tokenBagSymDiff(findCrits, winCrits)
	idDiff := tokenBagSymDiff(findIDs, winIDs)
	idTotal := len(findIDs) + len(winIDs)

	hasSemanticGap := false
	if critDiff > 0 {
		hasSemanticGap = true
		blended -= minInt(semanticCritMaxPenalty, critDiff*semanticCritPenalty)
	} else if idDiff >= 2 && idTotal > 0 && float64(idDiff)/float64(idTotal) > maxIdentDiffRatio {
		hasSemanticGap = true
		blended -= minInt(semanticIDMaxPenalty, idDiff*semanticIDPenalty)
	}

	if hasSemanticGap {
		if blended > semanticMismatchCap {
			blended = semanticMismatchCap
		}
		if baseScore >= minBaseScoreForFloor && tokenRatio >= minTokenRatioForFloor && blended < minFuzzyScore {
			blended = minFuzzyScore
		}
	}
	if blended < 0 {
		blended = 0
	}
	return blended, hasSemanticGap
}

func findFuzzyMatches(req *matchRequest, scopeHint string) ([]MatchCandidate, string) {
	rawFind := trimOuterBlankLines(strings.Split(req.findText, "\n"))
	if len(rawFind) == 0 || len(req.spans) == 0 {
		return nil, ""
	}
	dedentedFind, findIndent := dedentLines(rawFind)
	findUnit := inferIndentUnit(dedentedFind)
	fileUnit := req.getFileIndentUnit()

	normFind := normalizeLinesForFuzzy(rawFind)
	normFile := req.getNormFileLines()

	minWin := maxInt(1, len(normFind)-fuzzyWindowDelta)
	maxWin := minInt(len(req.spans), len(normFind)+fuzzyWindowDelta)

	windows := collectFuzzyWindows(fuzzyWindowQuery{
		normFile: normFile, normFind: normFind, spans: req.spans, scopeHint: scopeHint, minWin: minWin, maxWin: maxWin,
	})
	if len(windows) == 0 {
		return nil, ""
	}

	findCodeTokens := filterCodeTokens(tokenizeForLang(req.findText, req.lang))
	for i := range windows {
		w := &windows[i]
		winText := req.fileText[req.spans[w.start].StartByte:req.spans[w.end].EndByte]
		adjScore, hasGap := adjustFuzzyScoreWithTokens(findCodeTokens, winText, req.lang, w.score)
		w.score = adjScore
		w.hasSemanticGap = hasGap
	}

	var kept []fuzzyWindow
	for _, w := range windows {
		if w.score >= minFuzzyScore {
			kept = append(kept, w)
		}
	}
	if len(kept) == 0 {
		return nil, ""
	}
	sortWindowsDesc(kept, len(normFind))

	bestScore := kept[0].score
	minKeep := maxInt(minFuzzyScore, bestScore-fuzzyCandidateSpread)
	var picked []fuzzyWindow
	for _, cand := range kept {
		if cand.score < minKeep {
			break
		}
		if overlapsPickedWindow(cand, picked) {
			continue
		}
		picked = append(picked, cand)
		if len(picked) >= maxFuzzyCandidates {
			break
		}
	}
	if len(picked) == 0 {
		return nil, ""
	}

	candidates := make([]MatchCandidate, 0, len(picked))
	for _, w := range picked {
		startByte := req.spans[w.start].StartByte
		endByte := req.spans[w.end].EndByte
		matched := req.fileText[startByte:endByte]
		winLines := strings.Split(matched, "\n")
		winIndent := commonIndentPrefix(winLines)
		winUnit := inferIndentUnit(winLines)
		if winUnit == "" {
			winUnit = fileUnit
		}
		candidates = append(candidates, newMatchCandidate(candidateInput{
			startByte: startByte,
			endByte:   endByte,
			startLine: w.start + 1,
			endLine:   w.end + 1,
			score:     w.score,
			method:    MethodFuzzy,
			matched:   matched,
			repRaw:    reindentTextWithUnit(reindentUnitSpec{text: req.repText, oldPrefix: findIndent, newPrefix: winIndent, oldUnit: findUnit, newUnit: winUnit}),
			kind:      req.kind,
			spans:     req.spans,
		}))
	}

	reason := "Near match with small differences."
	if picked[0].hasSemanticGap {
		reason = "Literals, operators, or identifiers differ — verify carefully before applying."
	} else if picked[0].score < minYellowScore {
		reason = "Low similarity match — verify carefully before applying."
	}
	if len(picked) > 1 && picked[0].score-picked[1].score <= fuzzyRunnerUpDelta {
		reason += fmt.Sprintf(" Close runner-up at L%d (%d%%).", candidates[1].StartLine, picked[1].score)
	}
	return candidates, reason
}

func normalizeLinesForFuzzy(lines []string) []string {
	out := make([]string, len(lines))
	for i, line := range lines {
		out[i] = normalizeLineForFuzzy(line)
	}
	return out
}

func normalizeSpansForFuzzy(spans []lineSpan) []string {
	out := make([]string, len(spans))
	for i, sp := range spans {
		out[i] = normalizeLineForFuzzy(sp.Text)
	}
	return out
}

func canMeetFuzzyScoreBound(maxLCS, winNonEmpty, findNonEmpty, winChars, findChars int) bool {
	if maxLCS == 0 || winNonEmpty == 0 || findNonEmpty == 0 || winChars == 0 || findChars == 0 {
		return false
	}
	maxLineRatio := float64(2*minInt(maxLCS, minInt(winNonEmpty, findNonEmpty))) / float64(winNonEmpty+findNonEmpty)
	maxCharRatio := float64(2*minInt(winChars, findChars)) / float64(winChars+findChars)
	bound := int(((maxLineRatio*lineSimWeight + maxCharRatio*charSimWeight) * scorePercentScale) + roundHalfOffset)
	return bound >= minFuzzyScore
}

type bigramMatcher struct {
	findStr    string
	tableKeys  []uint16
	tableIDs   []int32 // 1-based index into findCounts; 0 = empty
	tableMask  uint32
	findCounts []int
	remCounts  []int
}

func newBigramMatcher(findStr string) *bigramMatcher {
	m := &bigramMatcher{findStr: findStr}
	if len(findStr) < minBigramLen {
		return m
	}
	target := minInt(maxBigramTableSize, maxInt(minBigramTableSize, len(findStr)*2))
	size := minBigramTableSize
	for size < target {
		size <<= 1
	}
	m.tableKeys = make([]uint16, size)
	m.tableIDs = make([]int32, size)
	m.tableMask = uint32(size - 1)

	for i := 0; i < len(findStr)-1; i++ {
		bg := uint16(findStr[i])<<8 | uint16(findStr[i+1])
		slot := ((uint32(bg) * knuthHashMul32) >> bigramShiftBits) & m.tableMask
		for {
			id := m.tableIDs[slot]
			if id == 0 {
				m.tableKeys[slot] = bg
				m.tableIDs[slot] = int32(len(m.findCounts) + 1)
				m.findCounts = append(m.findCounts, 1)
				break
			}
			if m.tableKeys[slot] == bg {
				m.findCounts[id-1]++
				break
			}
			slot = (slot + 1) & m.tableMask
		}
	}
	m.remCounts = make([]int, len(m.findCounts))
	return m
}

func (m *bigramMatcher) lookup(bg uint16) int32 {
	slot := ((uint32(bg) * knuthHashMul32) >> bigramShiftBits) & m.tableMask
	for {
		id := m.tableIDs[slot]
		if id == 0 {
			return 0
		}
		if m.tableKeys[slot] == bg {
			return id
		}
		slot = (slot + 1) & m.tableMask
	}
}

func (m *bigramMatcher) similarity(winStr string) float64 {
	if winStr == m.findStr {
		return 1.0
	}
	if len(winStr) < minBigramLen || len(m.findStr) < minBigramLen {
		return 0
	}
	copy(m.remCounts, m.findCounts)
	matches := 0
	for i := 0; i < len(winStr)-1; i++ {
		bg := uint16(winStr[i])<<8 | uint16(winStr[i+1])
		if id := m.lookup(bg); id > 0 && m.remCounts[id-1] > 0 {
			matches++
			m.remCounts[id-1]--
		}
	}
	return float64(2*matches) / float64((len(winStr)-1)+(len(m.findStr)-1))
}

func buildFuzzyLineIndex(normFile, nonEmptyFind []string) (fileLineIDs, targetCounts []int) {
	findLineIDs := make(map[string]int, len(nonEmptyFind))
	targetCounts = make([]int, 0, len(nonEmptyFind))
	for _, ln := range nonEmptyFind {
		if ln == "" {
			continue
		}
		id, ok := findLineIDs[ln]
		if !ok {
			id = len(targetCounts)
			findLineIDs[ln] = id
			targetCounts = append(targetCounts, 1)
		} else {
			targetCounts[id]++
		}
	}
	fileLineIDs = make([]int, len(normFile))
	for i, ln := range normFile {
		if ln == "" {
			fileLineIDs[i] = -1
			continue
		}
		if id, ok := findLineIDs[ln]; ok {
			fileLineIDs[i] = id
		} else {
			fileLineIDs[i] = -1
		}
	}
	return fileLineIDs, targetCounts
}

func computeStringSliceLCSLengthWithBuf(first, second []string, prev, cur []int) int {
	clear(prev)
	for i := 1; i <= len(first); i++ {
		cur[0] = 0
		for j := 1; j <= len(second); j++ {
			if first[i-1] == second[j-1] {
				cur[j] = prev[j-1] + 1
			} else {
				cur[j] = maxInt(prev[j], cur[j-1])
			}
		}
		prev, cur = cur, prev
	}
	return prev[len(second)]
}

func collectFuzzyWindows(q fuzzyWindowQuery) []fuzzyWindow {
	targetScope := stripScopePrefix(q.scopeHint)

	hasLeadingBlank := len(q.normFind) > 0 && q.normFind[0] == ""
	hasTrailingBlank := len(q.normFind) > 0 && q.normFind[len(q.normFind)-1] == ""

	nonEmptyFind := filterNonEmptyLines(q.normFind)
	fileLineIDs, targetCounts := buildFuzzyLineIndex(q.normFile, nonEmptyFind)
	if len(targetCounts) == 0 {
		return nil
	}

	findCount := len(nonEmptyFind)
	findChars := maxInt(0, findCount-1)
	for _, ln := range nonEmptyFind {
		findChars += len(ln)
	}

	prefixNonEmpty := make([]int, len(q.normFile)+1)
	prefixChars := make([]int, len(q.normFile)+1)
	for i, ln := range q.normFile {
		prefixNonEmpty[i+1] = prefixNonEmpty[i]
		prefixChars[i+1] = prefixChars[i]
		if ln != "" {
			prefixNonEmpty[i+1]++
			prefixChars[i+1] += len(ln)
		}
	}

	findStr := strings.Join(nonEmptyFind, "\n")
	bgMatcher := newBigramMatcher(findStr)
	winCounts := make([]int, len(targetCounts))
	lcsPrev := make([]int, findCount+1)
	lcsCur := make([]int, findCount+1)
	winBuf := make([]string, 0, q.maxWin)
	var winStrBuf strings.Builder
	winStrBuf.Grow(findChars)

	var scored []fuzzyWindow
	bestScore := 0
	for winLen := q.minWin; winLen <= q.maxWin; winLen++ {
		clear(winCounts)
		matchedBagLines := 0
		for k := 0; k < winLen && k < len(fileLineIDs); k++ {
			if id := fileLineIDs[k]; id >= 0 {
				if winCounts[id] < targetCounts[id] {
					matchedBagLines++
				}
				winCounts[id]++
			}
		}

		for i := 0; i <= len(q.normFile)-winLen; i++ {
			if i > 0 {
				if outID := fileLineIDs[i-1]; outID >= 0 {
					winCounts[outID]--
					if winCounts[outID] < targetCounts[outID] {
						matchedBagLines--
					}
				}
				if inID := fileLineIDs[i+winLen-1]; inID >= 0 {
					if winCounts[inID] < targetCounts[inID] {
						matchedBagLines++
					}
					winCounts[inID]++
				}
			}
			if matchedBagLines == 0 {
				continue
			}
			if !hasLeadingBlank && q.normFile[i] == "" {
				continue
			}
			if !hasTrailingBlank && q.normFile[i+winLen-1] == "" {
				continue
			}
			winNonEmpty := prefixNonEmpty[i+winLen] - prefixNonEmpty[i]
			winChars := (prefixChars[i+winLen] - prefixChars[i]) + maxInt(0, winNonEmpty-1)
			if !canMeetFuzzyScoreBound(matchedBagLines, winNonEmpty, findCount, winChars, findChars) {
				continue
			}

			winBuf = winBuf[:0]
			winStrBuf.Reset()
			for idx := i; idx < i+winLen; idx++ {
				ln := q.normFile[idx]
				if ln != "" {
					if len(winBuf) > 0 {
						winStrBuf.WriteByte('\n')
					}
					winBuf = append(winBuf, ln)
					winStrBuf.WriteString(ln)
				}
			}
			lcsLines := computeStringSliceLCSLengthWithBuf(winBuf, nonEmptyFind, lcsPrev, lcsCur)
			lineRatio := float64(2*lcsLines) / float64(len(winBuf)+findCount)
			maxCharRatio := float64(2*minInt(winChars, findChars)) / float64(winChars+findChars)
			if int(((lineRatio*lineSimWeight+maxCharRatio*charSimWeight)*scorePercentScale)+roundHalfOffset) < minFuzzyScore {
				continue
			}
			charScore := bgMatcher.similarity(winStrBuf.String())
			combined := int(((lineRatio*lineSimWeight + charScore*charSimWeight) * scorePercentScale) + roundHalfOffset)
			score := minInt(combined, maxFuzzyScore)
			if score < minFuzzyScore {
				continue
			}
			if score > bestScore {
				bestScore = score
			}
			isScopeMatch := targetScope != "" && strings.EqualFold(detectEnclosingScope(q.spans, i+1, i+winLen), targetScope)
			scored = append(scored, fuzzyWindow{
				score:      score,
				start:      i,
				end:        i + winLen - 1,
				scopeMatch: isScopeMatch,
			})
		}
	}
	if len(scored) == 0 {
		return nil
	}

	minKeep := maxInt(minFuzzyScore, bestScore-fuzzyCandidateSpread)
	sortWindowsDesc(scored, len(q.normFind))

	var picked []fuzzyWindow
	for _, cand := range scored {
		if cand.score < minKeep {
			break
		}
		if overlapsPickedWindow(cand, picked) {
			continue
		}
		picked = append(picked, cand)
		if len(picked) >= maxFuzzyCandidates {
			break
		}
	}
	return picked
}

func sortWindowsDesc(windows []fuzzyWindow, targetLen int) {
	for i := 1; i < len(windows); i++ {
		cur := windows[i]
		j := i - 1
		for j >= 0 && windowBetter(cur, windows[j], targetLen) {
			windows[j+1] = windows[j]
			j--
		}
		windows[j+1] = cur
	}
}

func absInt(v int) int {
	if v < 0 {
		return -v
	}
	return v
}

func windowBetter(a, b fuzzyWindow, targetLen int) bool {
	if a.score != b.score {
		return a.score > b.score
	}
	if a.scopeMatch != b.scopeMatch {
		return a.scopeMatch
	}
	diffA := absInt((a.end - a.start + 1) - targetLen)
	diffB := absInt((b.end - b.start + 1) - targetLen)
	if diffA != diffB {
		return diffA < diffB
	}
	return a.start < b.start
}

func overlapsPickedWindow(cand fuzzyWindow, picked []fuzzyWindow) bool {
	for _, p := range picked {
		if cand.start <= p.end && p.start <= cand.end {
			return true
		}
	}
	return false
}

func minInt(first, second int) int {
	if first < second {
		return first
	}
	return second
}

func maxInt(first, second int) int {
	if first > second {
		return first
	}
	return second
}
