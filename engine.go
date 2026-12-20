package apply

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

const (
	// ScopeWeb isolates Web UI undo.
	ScopeWeb = "web"
	// ScopeHUD isolates HUD undo.
	ScopeHUD = "hud"
	// ScopeGlobal tracks CLI undo history.
	ScopeGlobal = "global"

	undoSubDir             = "undo"
	undoStepsDir           = "steps"
	undoBeforeDir          = "before"
	undoAfterDir           = "after"
	undoStateFile          = "state.json"
	undoMetaFile           = "meta.json"
	maxUndoSteps           = 20
	tokenByteLength        = 16
	stepTokenBytes         = 4
	minShrinkWarnBytes     = 500
	largeDeleteWarnLines   = 10
	maxWorkspaceScanFiles  = 5000
	maxBasenameSuggestions = 3
	maxPathlessProbeBytes  = 512 * 1024
	minPathlessTokens      = 5
	defaultFilePerm        = 0o644
	defaultDirPerm         = 0o755
)

// ApplyRequest configures scoped edit application.
type ApplyRequest struct {
	Root        string
	RawOps      []ParsedOp
	SelectedIDs map[string]int
	Scope       string
	Deps        Deps
}

type matchOutcomeSpec struct {
	op                ParsedOp
	candidates        []MatchCandidate
	bestScore         int
	method            MatchMethod
	reason            string
	shouldForceYellow bool
}

type patchAnalysisInput struct {
	op       ParsedOp
	target   resolvedTarget
	analyzed *AnalyzedOp
}

type stepRecordInput struct {
	scope      string
	root       string
	stepID     string
	appliedIDs []string
	snapshots  []*undoFileSnapshot
	deps       Deps
}

type restoreStepInput struct {
	stepDir    string
	targetRoot string
	files      []undoFileRecord
	isUndo     bool
}

var indexSkipDirs = map[string]bool{
	".git": true, "node_modules": true, "vendor": true, ".venv": true,
	"venv": true, "dist": true, "build": true, "target": true,
	"exports": true, "__pycache__": true,
}

var protectedPaths = map[string]bool{
	".env":      true,
	".retasign": true,
	"go.sum":    true,
	".git":      true,
}

type undoScopeIndex struct {
	Undo []string `json:"undo"`
	Redo []string `json:"redo"`
}

type undoFileRecord struct {
	RelPosix    string      `json:"rel_posix"`
	BeforeExist bool        `json:"before_exist"`
	AfterExist  bool        `json:"after_exist"`
	BeforeMode  os.FileMode `json:"before_mode,omitempty"`
	AfterMode   os.FileMode `json:"after_mode,omitempty"`
}

type undoStepMeta struct {
	ID         string           `json:"id"`
	Root       string           `json:"root"`
	AppliedIDs []string         `json:"applied_ids"`
	Files      []undoFileRecord `json:"files"`
}

type undoFileSnapshot struct {
	AbsPath     string
	RelPosix    string
	BeforeExist bool
	BeforeBytes []byte
	BeforeMode  os.FileMode
	AfterExist  bool
	AfterBytes  []byte
	AfterMode   os.FileMode
}

type fileMutation struct {
	absPath      string
	shouldDelete bool
	content      []byte
	mode         os.FileMode
	opIDs        []string
}

// GenerateSessionToken creates session token.
func GenerateSessionToken() (string, error) {
	b := make([]byte, tokenByteLength)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("generating session token: %w", err)
	}
	return hex.EncodeToString(b), nil
}

func generateStepID() (string, error) {
	b := make([]byte, stepTokenBytes)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("generating undo step id: %w", err)
	}
	return fmt.Sprintf("%d-%s", time.Now().UnixNano(), hex.EncodeToString(b)), nil
}

func normalizeScope(scope string) string {
	switch scope {
	case ScopeHUD, ScopeGlobal:
		return scope
	default:
		return ScopeWeb
	}
}

func hasGitPathSegment(relPosix string) bool {
	start := 0
	for i := 0; i <= len(relPosix); i++ {
		if i == len(relPosix) || relPosix[i] == '/' {
			if i-start == 4 && strings.EqualFold(relPosix[start:i], ".git") {
				return true
			}
			start = i + 1
		}
	}
	return false
}

func isProtectedTarget(base, relPosix string) bool {
	if base != "" && (base[0] == '.' || strings.EqualFold(base, "go.sum")) {
		lowerBase := strings.ToLower(base)
		if protectedPaths[lowerBase] || isEnvSecretFile(lowerBase) {
			return true
		}
	}
	return hasGitPathSegment(relPosix)
}

func resolveSafeProjectPath(root, rawPath string) (abs string, rel string, err error) {
	clean := strings.TrimSpace(rawPath)
	clean = strings.Trim(clean, "`\"'")
	clean = filepath.FromSlash(clean)
	if clean == "" {
		return "", "", fmt.Errorf("target file path is empty")
	}
	_, resolvedTarget, relPosix, err := resolvePathWithinRoot(pathCheckRequest{
		root:             root,
		rawPath:          clean,
		shouldAllowAbs:   false,
		shouldAllowEqual: false,
	})
	if err != nil {
		return "", "", err
	}
	base := filepath.Base(resolvedTarget)
	if isProtectedTarget(base, relPosix) {
		return "", "", fmt.Errorf("modifying protected file '%s' is disallowed", relPosix)
	}
	return resolvedTarget, relPosix, nil
}

func scopeDirPath(scope string, deps Deps) (string, error) {
	cacheDir, err := deps.cacheDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(cacheDir, undoSubDir, normalizeScope(scope)), nil
}

func loadScopeIndex(scopeDir string) (undoScopeIndex, error) {
	var idx undoScopeIndex
	_, err := readJSONFile(filepath.Join(scopeDir, undoStateFile), &idx)
	return idx, err
}

func saveScopeIndex(scopeDir string, idx undoScopeIndex) error {
	return writePrivateJSON(filepath.Join(scopeDir, undoStateFile), idx)
}

// ClearScopeHistory deletes scope history.
func ClearScopeHistory(scope string) error {
	return ClearScopeHistoryWithDeps(scope, Deps{})
}

// ClearScopeHistoryWithDeps deletes scope history using deps.
func ClearScopeHistoryWithDeps(scope string, deps Deps) error {
	scopeDir, err := scopeDirPath(scope, deps)
	if err != nil {
		return err
	}
	if rmErr := os.RemoveAll(scopeDir); rmErr != nil {
		return fmt.Errorf("clearing %s undo cache: %w", scope, rmErr)
	}
	return nil
}

func scopeUndoRedoFlags(scope string, deps Deps) (hasUndo, hasRedo bool) {
	scopeDir, err := scopeDirPath(scope, deps)
	if err != nil {
		return false, false
	}
	idx, loadErr := loadScopeIndex(scopeDir)
	if loadErr != nil {
		return false, false
	}
	return len(idx.Undo) > 0, len(idx.Redo) > 0
}

// AnalyzeWorkspace inspects edits globally.
func AnalyzeWorkspace(root string, rawOps []ParsedOp) (AnalyzeResult, error) {
	return AnalyzeWorkspaceForScope(root, rawOps, ScopeGlobal)
}

type diskFileState struct {
	Text     string
	Exists   bool
	IsBinary bool
}

type workspaceIndex struct {
	byBasename  map[string][]string
	allRelPaths []string
}

type resolvedTarget struct {
	absPath            string
	relPath            string
	diskState          diskFileState
	resolvedByBasename bool
	inferredPathless   bool
	ambiguousMatches   []string
	warnings           []string
}

type workspaceTracker struct {
	root            string
	index           *workspaceIndex
	diskFiles       map[string]diskFileState
	virtualFiles    map[string]diskFileState
	virtualModified map[string]bool
	virtualReplaced map[string]bool
	virtualAuthors  map[string][]string
}

func newWorkspaceTracker(root string) *workspaceTracker {
	return &workspaceTracker{
		root:            root,
		diskFiles:       make(map[string]diskFileState),
		virtualFiles:    make(map[string]diskFileState),
		virtualModified: make(map[string]bool),
		virtualReplaced: make(map[string]bool),
		virtualAuthors:  make(map[string][]string),
	}
}

func (wt *workspaceTracker) ensureIndex() (*workspaceIndex, error) {
	if wt.index == nil {
		idx, err := buildWorkspaceIndex(wt.root)
		if err != nil {
			return nil, err
		}
		wt.index = idx
	}
	return wt.index, nil
}

func (wt *workspaceTracker) loadDisk(absPath string) (diskFileState, error) {
	if fileState, ok := wt.diskFiles[absPath]; ok {
		return fileState, nil
	}
	rawBytes, err := os.ReadFile(absPath)
	if err != nil {
		if os.IsNotExist(err) {
			fileState := diskFileState{Exists: false}
			wt.diskFiles[absPath] = fileState
			if _, exists := wt.virtualFiles[absPath]; !exists {
				wt.virtualFiles[absPath] = fileState
			}
			return fileState, nil
		}
		return diskFileState{}, fmt.Errorf("reading %s: %w", absPath, err)
	}
	var fileState diskFileState
	if isBinaryBytes(rawBytes) {
		fileState = diskFileState{Exists: true, IsBinary: true}
	} else {
		fileState = diskFileState{Text: normalizeText(string(rawBytes)), Exists: true}
	}
	wt.diskFiles[absPath] = fileState
	if _, exists := wt.virtualFiles[absPath]; !exists {
		wt.virtualFiles[absPath] = fileState
	}
	return fileState, nil
}

func (wt *workspaceTracker) currentVirtual(absPath string) (diskFileState, error) {
	if fileState, ok := wt.virtualFiles[absPath]; ok {
		return fileState, nil
	}
	return wt.loadDisk(absPath)
}

func findCaseInsensitiveMatches(idx *workspaceIndex, relPath string) []string {
	hasSlash := strings.Contains(relPath, "/")
	targetBase := filepath.Base(filepath.FromSlash(relPath))
	var matches []string
	for _, cand := range idx.allRelPaths {
		if hasSlash {
			if strings.EqualFold(cand, relPath) {
				matches = append(matches, cand)
			}
			continue
		}
		if strings.EqualFold(filepath.Base(filepath.FromSlash(cand)), targetBase) {
			matches = append(matches, cand)
		}
	}
	return matches
}

func (wt *workspaceTracker) resolveSinglePath(rawPath string, shouldAllowBasename bool) (resolvedTarget, error) {
	absPath, relPath, err := resolveSafeProjectPath(wt.root, rawPath)
	if err != nil {
		return resolvedTarget{}, err
	}
	diskState, readErr := wt.loadDisk(absPath)
	if readErr != nil {
		return resolvedTarget{}, readErr
	}
	target := resolvedTarget{
		absPath:   absPath,
		relPath:   relPath,
		diskState: diskState,
	}
	if !diskState.Exists && shouldAllowBasename {
		idx, idxErr := wt.ensureIndex()
		if idxErr != nil {
			return resolvedTarget{}, idxErr
		}
		var matches []string
		if !strings.Contains(relPath, "/") {
			matches = idx.byBasename[filepath.Base(relPath)]
		}
		if len(matches) == 0 {
			matches = findCaseInsensitiveMatches(idx, relPath)
		}
		if len(matches) == 1 {
			candAbs, candRel, candErr := resolveSafeProjectPath(wt.root, matches[0])
			if candErr == nil {
				if candState, candReadErr := wt.loadDisk(candAbs); candReadErr == nil && candState.Exists {
					target.absPath = candAbs
					target.relPath = candRel
					target.diskState = candState
					target.resolvedByBasename = true
					target.warnings = append(target.warnings, fmt.Sprintf("Resolved filename '%s' to '%s'.", rawPath, candRel))
				}
			}
		} else if len(matches) > 1 {
			target.ambiguousMatches = matches
		}
	}
	return target, nil
}

func (wt *workspaceTracker) probeTargetMatches(target resolvedTarget, op ParsedOp) (int, MatchMethod) {
	if wt.virtualReplaced[target.absPath] {
		if vState, err := wt.currentVirtual(target.absPath); err == nil && vState.Exists {
			cands, score, method, _ := LocateMatches(vState.Text, op)
			if method == MethodAlreadyApplied || len(cands) > 0 {
				return score, method
			}
		}
		return 0, MethodNone
	}
	if target.diskState.Exists {
		cands, score, method, _ := LocateMatches(target.diskState.Text, op)
		if method == MethodAlreadyApplied || len(cands) > 0 {
			return score, method
		}
	}
	if wt.virtualModified[target.absPath] {
		if vState, err := wt.currentVirtual(target.absPath); err == nil && vState.Exists {
			cands, score, method, _ := LocateMatches(vState.Text, op)
			if method == MethodAlreadyApplied || len(cands) > 0 {
				return score, method
			}
		}
	}
	return 0, MethodNone
}

func (wt *workspaceTracker) resolveMultiCandidateTarget(op ParsedOp, primary resolvedTarget) resolvedTarget {
	if len(op.CandidateFiles) <= 1 || op.Kind == OpWriteFile || op.Kind == OpDeleteFile {
		return primary
	}

	type scoredCandidate struct {
		target resolvedTarget
		score  int
		method MatchMethod
		idx    int
	}

	var strong []scoredCandidate
	var bestFuzzy *scoredCandidate

	for i, rawCand := range op.CandidateFiles {
		var candTarget resolvedTarget
		if i == 0 && rawCand == op.FilePath {
			candTarget = primary
		} else {
			t, err := wt.resolveSinglePath(rawCand, true)
			if err != nil {
				continue
			}
			candTarget = t
		}
		vState, vErr := wt.currentVirtual(candTarget.absPath)
		if vErr != nil || (!candTarget.diskState.Exists && !vState.Exists) {
			continue
		}
		score, method := wt.probeTargetMatches(candTarget, op)
		if method == MethodAlreadyApplied || score >= minYellowScore {
			strong = append(strong, scoredCandidate{target: candTarget, score: score, method: method, idx: i})
			continue
		}
		if score >= minFuzzyScore && (bestFuzzy == nil || score > bestFuzzy.score) {
			sc := scoredCandidate{target: candTarget, score: score, method: method, idx: i}
			bestFuzzy = &sc
		}
	}

	if len(strong) == 1 {
		chosen := strong[0].target
		if strong[0].idx > 0 {
			chosen.warnings = append(chosen.warnings, fmt.Sprintf("Resolved from multi-file header to '%s'.", chosen.relPath))
		}
		return chosen
	}
	if len(strong) > 1 {
		best := strong[0]
		rels := make([]string, 0, len(strong))
		for _, s := range strong {
			rels = append(rels, s.target.relPath)
			if s.score > best.score {
				best = s
			}
		}
		chosen := best.target
		chosen.warnings = append(chosen.warnings,
			fmt.Sprintf("Matched in multiple header files (%s); verify target '%s'.", strings.Join(rels, ", "), chosen.relPath))
		return chosen
	}
	if bestFuzzy != nil {
		chosen := bestFuzzy.target
		if bestFuzzy.idx > 0 {
			chosen.warnings = append(chosen.warnings, fmt.Sprintf("Resolved from multi-file header to '%s'.", chosen.relPath))
		}
		return chosen
	}
	return primary
}

func (wt *workspaceTracker) resolvePathlessTarget(op ParsedOp) (resolvedTarget, bool) {
	if op.Kind == OpWriteFile || op.Kind == OpDeleteFile {
		return resolvedTarget{}, false
	}
	normFind := strings.TrimSpace(normalizeText(op.Find))
	if normFind == "" || (!strings.Contains(normFind, "\n") && len(tokenize(normFind)) < minPathlessTokens) {
		return resolvedTarget{}, false
	}

	idx, idxErr := wt.ensureIndex()
	if idxErr != nil {
		return resolvedTarget{}, false
	}
	var preferred, fallback []string
	lang := strings.ToLower(strings.TrimSpace(op.Language))
	hasLangFilter := lang != "" && lang != langPlaintext
	for _, rel := range idx.allRelPaths {
		if hasLangFilter && DetectLanguage(rel, "") == lang {
			preferred = append(preferred, rel)
		} else {
			fallback = append(fallback, rel)
		}
	}

	probeGroup := func(rels []string) []resolvedTarget {
		var matched []resolvedTarget
		for _, relPosix := range rels {
			absPath, cleanRel, pathErr := resolveSafeProjectPath(wt.root, relPosix)
			if pathErr != nil {
				continue
			}
			var probeText string
			var diskState diskFileState
			var hasDisk bool
			if wt.virtualModified[absPath] {
				if vState, err := wt.currentVirtual(absPath); err == nil && vState.Exists {
					probeText = vState.Text
					diskState, _ = wt.loadDisk(absPath)
					hasDisk = true
				}
			} else if dState, ok := wt.diskFiles[absPath]; ok {
				if !dState.Exists {
					continue
				}
				probeText = dState.Text
				diskState = dState
				hasDisk = true
			}
			if !hasDisk {
				info, statErr := os.Stat(absPath)
				if statErr != nil || !info.Mode().IsRegular() || info.Size() > maxPathlessProbeBytes {
					continue
				}
				raw, readErr := os.ReadFile(absPath)
				if readErr != nil || isBinaryBytes(raw) {
					continue
				}
				probeText = normalizeText(string(raw))
				diskState = diskFileState{Text: probeText, Exists: true}
			}
			// Fuzzy matches top out at 95 (< tokenFormatScore 96).
			cands, score, method, _ := locateDirectOrAppliedMatches(probeText, op)
			if method == MethodAlreadyApplied || (len(cands) > 0 && score >= tokenFormatScore) {
				if !hasDisk {
					wt.diskFiles[absPath] = diskState
					if _, exists := wt.virtualFiles[absPath]; !exists {
						wt.virtualFiles[absPath] = diskState
					}
				}
				matched = append(matched, resolvedTarget{
					absPath:          absPath,
					relPath:          cleanRel,
					diskState:        diskState,
					inferredPathless: true,
				})
			}
		}
		return matched
	}

	matched := probeGroup(preferred)
	if len(matched) == 0 && len(fallback) > 0 {
		matched = probeGroup(fallback)
	}
	if len(matched) == 1 {
		res := matched[0]
		res.warnings = append(res.warnings, fmt.Sprintf("No file header found; inferred target '%s' from matching code.", res.relPath))
		return res, true
	}
	if len(matched) > 1 {
		rels := make([]string, 0, len(matched))
		for _, m := range matched {
			rels = append(rels, m.relPath)
		}
		return resolvedTarget{ambiguousMatches: rels}, false
	}
	return resolvedTarget{}, false
}

func (wt *workspaceTracker) advanceVirtual(absPath string, analyzed AnalyzedOp) {
	if analyzed.Blocked || absPath == "" {
		return
	}
	switch analyzed.Kind {
	case OpDeleteFile:
		if !analyzed.CanApply {
			return
		}
		wt.virtualFiles[absPath] = diskFileState{Exists: false}
		wt.virtualModified[absPath] = true
		wt.virtualReplaced[absPath] = true
		wt.virtualAuthors[absPath] = append(wt.virtualAuthors[absPath], analyzed.ID)
	case OpWriteFile:
		if !analyzed.CanApply {
			return
		}
		wt.virtualFiles[absPath] = diskFileState{Text: normalizeText(analyzed.Replace), Exists: true}
		wt.virtualModified[absPath] = true
		wt.virtualReplaced[absPath] = true
		wt.virtualAuthors[absPath] = append(wt.virtualAuthors[absPath], analyzed.ID)
	default:
		if !analyzed.CanApply || len(analyzed.Candidates) == 0 {
			return
		}
		vState, err := wt.currentVirtual(absPath)
		if err != nil || !vState.Exists {
			return
		}
		opToApply := analyzed
		if len(analyzed.DependsOn) == 0 && wt.virtualModified[absPath] {
			cands, score, method, _ := LocateMatches(vState.Text, parsedOpFromAnalyzed(analyzed))
			if method == MethodAlreadyApplied || len(cands) == 0 || score < minYellowScore {
				return
			}
			opToApply.Candidates = cands
			opToApply.SelectedIdx = 0
		}
		nextText := patchTextWithOp(vState.Text, opToApply)
		wt.virtualFiles[absPath] = diskFileState{Text: nextText, Exists: true}
		wt.virtualModified[absPath] = true
		wt.virtualAuthors[absPath] = append(wt.virtualAuthors[absPath], analyzed.ID)
	}
}

func parsedOpFromAnalyzed(op AnalyzedOp) ParsedOp {
	return ParsedOp{
		Index:      op.Index,
		FilePath:   op.FilePath,
		Language:   op.Language,
		Kind:       op.Kind,
		Find:       op.Find,
		Replace:    op.Replace,
		ScopeHint:  op.ScopeHint,
		HasElision: op.HasElision,
	}
}

type textReplacement struct {
	start int
	end   int
	order int
	text  string
}

func collectOpReplacements(op AnalyzedOp) []textReplacement {
	if len(op.Candidates) == 0 {
		return nil
	}
	if op.Kind == OpReplaceAll {
		reps := make([]textReplacement, 0, len(op.Candidates))
		for _, cand := range op.Candidates {
			reps = append(reps, textReplacement{start: cand.StartByte, end: cand.EndByte, text: cand.ReplaceText})
		}
		return reps
	}
	selIdx := op.SelectedIdx
	if selIdx < 0 || selIdx >= len(op.Candidates) {
		selIdx = 0
	}
	cand := op.Candidates[selIdx]
	return []textReplacement{{start: cand.StartByte, end: cand.EndByte, text: cand.ReplaceText}}
}

func applyTextReplacements(content string, reps []textReplacement) (string, error) {
	if len(reps) == 0 {
		return content, nil
	}
	for i := range reps {
		reps[i].order = i
	}
	sort.SliceStable(reps, func(i, j int) bool {
		if reps[i].start != reps[j].start {
			return reps[i].start > reps[j].start
		}
		if reps[i].end != reps[j].end {
			return reps[i].end > reps[j].end
		}
		// Apply later inserts first so earlier text stays first.
		return reps[i].order > reps[j].order
	})
	for i := 1; i < len(reps); i++ {
		bothZeroWidth := reps[i].start == reps[i].end && reps[i-1].start == reps[i-1].end
		if reps[i].end > reps[i-1].start || (reps[i].start == reps[i-1].start && !bothZeroWidth) {
			return "", fmt.Errorf("overlapping edits detected")
		}
	}
	totalDelta := 0
	for _, r := range reps {
		if r.start < 0 || r.end > len(content) || r.start > r.end {
			continue
		}
		totalDelta += len(r.text) - (r.end - r.start)
	}
	var out strings.Builder
	out.Grow(maxInt(0, len(content)+totalDelta))
	cursor := 0
	// Walk descending slice in reverse for O(N) assembly.
	for i := len(reps) - 1; i >= 0; i-- {
		r := reps[i]
		if r.start < cursor || r.end > len(content) || r.start > r.end {
			continue
		}
		out.WriteString(content[cursor:r.start])
		out.WriteString(r.text)
		cursor = r.end
	}
	out.WriteString(content[cursor:])
	return out.String(), nil
}

func patchTextWithOp(text string, op AnalyzedOp) string {
	out, err := applyTextReplacements(text, collectOpReplacements(op))
	if err != nil {
		return text
	}
	return out
}

func applyMatchResults(analyzed *AnalyzedOp, spec matchOutcomeSpec) {
	analyzed.Score = spec.bestScore
	analyzed.Method = spec.method
	analyzed.Reason = spec.reason
	analyzed.Candidates = spec.candidates

	switch {
	case spec.method == MethodAlreadyApplied:
		analyzed.Tier = TierBlue
		analyzed.CanApply = false
	case len(spec.candidates) == 0:
		analyzed.Tier = TierRed
		analyzed.Blocked = true
	case len(spec.candidates) == 1:
		if spec.bestScore >= exactMatchScore && !spec.shouldForceYellow {
			analyzed.Tier = TierGreen
		} else if spec.bestScore >= minYellowScore {
			analyzed.Tier = TierYellow
		} else {
			analyzed.Tier = TierRed
		}
		analyzed.CanApply = true
	default:
		if spec.bestScore < minYellowScore {
			analyzed.Tier = TierRed
		} else {
			analyzed.Tier = TierYellow
		}
		analyzed.CanApply = true
		if spec.op.Kind == OpReplaceAll {
			analyzed.Reason = fmt.Sprintf("%d occurrences will be replaced.", len(spec.candidates))
		} else if spec.method == MethodFuzzy {
			analyzed.Reason = fmt.Sprintf("%d fuzzy matches found — pick target line.", len(spec.candidates))
		} else {
			analyzed.Reason = fmt.Sprintf("%d occurrences found — pick target line.", len(spec.candidates))
		}
	}
}

func applyPatchSafeguards(analyzed *AnalyzedOp, op ParsedOp, targetText string, cands []MatchCandidate, method MatchMethod, baseYellow, hasElsewhereReplace bool) bool {
	shouldForceYellow := baseYellow
	if method == MethodAlreadyApplied || len(cands) == 0 {
		return shouldForceYellow
	}
	if hasElsewhereReplace {
		shouldForceYellow = true
		analyzed.Warnings = appendUniqueWarning(analyzed.Warnings, "Replacement code also exists elsewhere in this file; verify before applying.")
	}
	if op.Kind != OpWriteFile && op.Kind != OpDeleteFile && isTrivialSearchAnchor(op.Find, op.Language) {
		shouldForceYellow = true
		analyzed.Warnings = appendUniqueWarning(analyzed.Warnings, "Short/generic search anchor; verify target line.")
	}
	if len(cands) == 1 && op.ScopeHint != "" && cands[0].ScopeName != "" &&
		!scopeNamesEqual(op.ScopeHint, cands[0].ScopeName) && hasMatchingScopeInFile(targetText, op.ScopeHint) {
		shouldForceYellow = true
		analyzed.Warnings = appendUniqueWarning(analyzed.Warnings,
			fmt.Sprintf("Matched inside '%s', but prompt mentioned '%s'.", cands[0].ScopeName, op.ScopeHint))
	}
	if op.Kind == OpDelete && len(cands) == 1 {
		delLines := cands[0].EndLine - cands[0].StartLine + 1
		if delLines >= largeDeleteWarnLines {
			shouldForceYellow = true
			analyzed.Warnings = appendUniqueWarning(analyzed.Warnings,
				fmt.Sprintf("Deletes %d lines; verify before applying.", delLines))
		}
	}
	return shouldForceYellow
}

func dependencyWarning(authors []string) string {
	if len(authors) == 0 {
		return ""
	}
	return fmt.Sprintf("Depends on earlier edit (%s) in this file; apply together or apply %s first.", strings.Join(authors, ", "), authors[0])
}

func analyzePatchOp(tracker *workspaceTracker, in patchAnalysisInput) {
	hasVirtual := tracker.virtualModified[in.target.absPath]
	isVirtualReplaced := tracker.virtualReplaced[in.target.absPath]
	vState, vErr := tracker.currentVirtual(in.target.absPath)
	isVirtualValid := vErr == nil && vState.Exists

	if in.target.diskState.IsBinary && (!hasVirtual || !isVirtualValid) {
		in.analyzed.Tier = TierRed
		in.analyzed.Blocked = true
		in.analyzed.Reason = fmt.Sprintf("File '%s' appears to be binary; patching is blocked.", in.target.relPath)
		return
	}

	if hasVirtual && !isVirtualValid {
		authors := tracker.virtualAuthors[in.target.absPath]
		in.analyzed.Tier = TierRed
		in.analyzed.Blocked = true
		in.analyzed.Reason = fmt.Sprintf("File '%s' was deleted by an earlier edit (%s).", in.target.relPath, strings.Join(authors, ", "))
		return
	}

	if !in.target.diskState.Exists && (!hasVirtual || !isVirtualValid) {
		in.analyzed.Tier = TierRed
		in.analyzed.Blocked = true
		in.analyzed.Reason = missingFileReason(in.target.relPath, in.target.ambiguousMatches)
		return
	}

	if isVirtualReplaced && isVirtualValid {
		authors := tracker.virtualAuthors[in.target.absPath]
		in.analyzed.DependsOn = append([]string(nil), authors...)
		vRes := locateMatchesWithMeta(vState.Text, in.op, true)
		if vRes.method == MethodAlreadyApplied {
			applyMatchResults(in.analyzed, matchOutcomeSpec{
				op:                in.op,
				candidates:        vRes.candidates,
				bestScore:         vRes.score,
				method:            vRes.method,
				reason:            "Already applied after earlier edit in this message.",
				shouldForceYellow: true,
			})
			return
		}
		if len(vRes.candidates) > 0 {
			in.analyzed.Warnings = appendUniqueWarning(in.analyzed.Warnings, dependencyWarning(authors))
		}
		shouldForceYellow := applyPatchSafeguards(in.analyzed, in.op, vState.Text, vRes.candidates, vRes.method, true, vRes.hasElsewhereReplace)
		applyMatchResults(in.analyzed, matchOutcomeSpec{
			op:                in.op,
			candidates:        vRes.candidates,
			bestScore:         vRes.score,
			method:            vRes.method,
			reason:            vRes.reason,
			shouldForceYellow: shouldForceYellow,
		})
		return
	}

	var diskRes matchResultMeta
	if in.target.diskState.Exists {
		diskRes = locateMatchesWithMeta(in.target.diskState.Text, in.op, true)
	}

	needsVirtualFallback := hasVirtual && isVirtualValid && (!in.target.diskState.Exists ||
		(diskRes.method != MethodAlreadyApplied && (len(diskRes.candidates) == 0 || diskRes.score < minYellowScore)))

	if needsVirtualFallback {
		vRes := locateMatchesWithMeta(vState.Text, in.op, true)
		if vRes.method == MethodAlreadyApplied || (len(vRes.candidates) > 0 && vRes.score >= minYellowScore) || (!in.target.diskState.Exists && len(vRes.candidates) > 0) {
			authors := tracker.virtualAuthors[in.target.absPath]
			in.analyzed.DependsOn = append([]string(nil), authors...)
			if vRes.method == MethodAlreadyApplied {
				applyMatchResults(in.analyzed, matchOutcomeSpec{
					op:                in.op,
					candidates:        vRes.candidates,
					bestScore:         vRes.score,
					method:            vRes.method,
					reason:            "Already applied after earlier edit in this message.",
					shouldForceYellow: true,
				})
				return
			}
			in.analyzed.Warnings = appendUniqueWarning(in.analyzed.Warnings, dependencyWarning(authors))
			shouldForceYellow := applyPatchSafeguards(in.analyzed, in.op, vState.Text, vRes.candidates, vRes.method, true, vRes.hasElsewhereReplace)
			applyMatchResults(in.analyzed, matchOutcomeSpec{
				op:                in.op,
				candidates:        vRes.candidates,
				bestScore:         vRes.score,
				method:            vRes.method,
				reason:            vRes.reason,
				shouldForceYellow: shouldForceYellow,
			})
			return
		}
	}

	if !in.target.diskState.Exists {
		in.analyzed.Tier = TierRed
		in.analyzed.Blocked = true
		in.analyzed.Reason = missingFileReason(in.target.relPath, in.target.ambiguousMatches)
		return
	}

	diskCands, diskScore, diskMethod, diskReason := diskRes.candidates, diskRes.score, diskRes.method, diskRes.reason
	shouldForceYellow := applyPatchSafeguards(in.analyzed, in.op, in.target.diskState.Text, diskCands, diskMethod,
		in.target.resolvedByBasename || in.target.inferredPathless, diskRes.hasElsewhereReplace)
	applyMatchResults(in.analyzed, matchOutcomeSpec{
		op:                in.op,
		candidates:        diskCands,
		bestScore:         diskScore,
		method:            diskMethod,
		reason:            diskReason,
		shouldForceYellow: shouldForceYellow,
	})

	if hasVirtual && isVirtualValid && in.analyzed.CanApply {
		_, vScore, vMethod, _ := LocateMatches(vState.Text, in.op)
		if vMethod == MethodAlreadyApplied {
			in.analyzed.Warnings = appendUniqueWarning(in.analyzed.Warnings, "Note: this change already appears in an earlier edit to this file.")
		} else if vScore < diskScore && vScore < minYellowScore {
			in.analyzed.Warnings = appendUniqueWarning(in.analyzed.Warnings, "Note: target code is changed or removed by an earlier edit in this file.")
		}
	}
}

func analyzeDeleteFileOp(tracker *workspaceTracker, target resolvedTarget, analyzed *AnalyzedOp) {
	analyzed.Method = MethodDeleteFile
	fileExists := target.diskState.Exists
	if tracker != nil && tracker.virtualModified[target.absPath] {
		authors := tracker.virtualAuthors[target.absPath]
		vState, vErr := tracker.currentVirtual(target.absPath)
		if vErr == nil && !vState.Exists {
			analyzed.Tier = TierRed
			analyzed.Blocked = true
			analyzed.Reason = fmt.Sprintf("File '%s' was already deleted by an earlier edit (%s).", target.relPath, strings.Join(authors, ", "))
			return
		}
		if vErr == nil {
			fileExists = vState.Exists
			if len(authors) > 0 {
				analyzed.DependsOn = append([]string(nil), authors...)
				analyzed.Warnings = appendUniqueWarning(analyzed.Warnings, dependencyWarning(authors))
			}
		}
	}
	if !fileExists {
		analyzed.Tier = TierRed
		analyzed.Blocked = true
		analyzed.Reason = missingFileReason(target.relPath, target.ambiguousMatches)
		return
	}
	analyzed.Tier = TierYellow
	analyzed.Score = exactMatchScore
	analyzed.CanApply = true
	analyzed.Reason = "File will be deleted."
}

func analyzeWriteFileOp(tracker *workspaceTracker, target resolvedTarget, op ParsedOp, analyzed *AnalyzedOp) {
	if target.diskState.IsBinary && (tracker == nil || !tracker.virtualModified[target.absPath]) {
		analyzed.Tier = TierRed
		analyzed.Blocked = true
		analyzed.Reason = fmt.Sprintf("File '%s' appears to be binary; overwriting is blocked.", target.relPath)
		return
	}

	fileExists := target.diskState.Exists
	fileText := target.diskState.Text
	var depAuthors []string
	if tracker != nil && tracker.virtualModified[target.absPath] {
		if vState, vErr := tracker.currentVirtual(target.absPath); vErr == nil {
			fileExists = vState.Exists
			fileText = vState.Text
			depAuthors = tracker.virtualAuthors[target.absPath]
			if len(depAuthors) > 0 {
				analyzed.DependsOn = append([]string(nil), depAuthors...)
			}
		}
	}

	normReplace := normalizeText(op.Replace)
	diffReplace := op.Replace
	switch {
	case !fileExists:
		analyzed.Method = MethodNewFile
		analyzed.Tier = TierGreen
		if len(depAuthors) > 0 {
			analyzed.Tier = TierYellow
			analyzed.Warnings = appendUniqueWarning(analyzed.Warnings, dependencyWarning(depAuthors))
		}
		analyzed.Score = exactMatchScore
		analyzed.CanApply = true
		analyzed.Reason = "Create new file."
	case textMatchesIgnoringSingleEOFNewline(fileText, normReplace):
		analyzed.Method = MethodAlreadyApplied
		analyzed.Tier = TierBlue
		analyzed.Score = exactMatchScore
		analyzed.CanApply = false
		if len(depAuthors) > 0 {
			analyzed.Reason = "File already matches target content after earlier edit in this message."
		} else {
			analyzed.Reason = "File already matches target content."
		}
		diffReplace = fileText
	default:
		analyzed.Method = MethodFullFile
		analyzed.Tier = TierYellow
		analyzed.Score = exactMatchScore
		analyzed.CanApply = true
		analyzed.Reason = "Overwrite entire existing file."
		if len(depAuthors) > 0 {
			analyzed.Warnings = appendUniqueWarning(analyzed.Warnings, dependencyWarning(depAuthors))
		}
		if len(fileText) >= minShrinkWarnBytes && len(normReplace) < len(fileText)/2 {
			analyzed.Warnings = append(analyzed.Warnings,
				fmt.Sprintf("Full-file overwrite reduces file from %d to %d bytes; verify no code was truncated.", len(fileText), len(normReplace)))
		}
	}
	analyzed.Candidates = []MatchCandidate{{
		StartByte:   0,
		EndByte:     len(fileText),
		StartLine:   1,
		EndLine:     maxInt(1, strings.Count(fileText, "\n")+1),
		Score:       exactMatchScore,
		Method:      analyzed.Method,
		MatchedText: fileText,
		ReplaceText: diffReplace,
		Diff:        BuildUnifiedDiff(fileText, diffReplace, 1),
	}}
}

func analyzeSingleOp(tracker *workspaceTracker, index int, op ParsedOp) (AnalyzedOp, string) {
	analyzed := AnalyzedOp{
		ID:          fmt.Sprintf("op-%d", index+1),
		Index:       index + 1,
		Language:    op.Language,
		Kind:        op.Kind,
		Find:        op.Find,
		Replace:     op.Replace,
		RawMarkdown: op.RawMarkdown,
		ScopeHint:   op.ScopeHint,
		HasElision:  op.HasElision,
		Warnings:    append([]string(nil), op.Warnings...),
	}
	if op.ParseError != "" {
		analyzed.FilePath = op.FilePath
		analyzed.Tier = TierRed
		analyzed.Blocked = true
		analyzed.Reason = op.ParseError
		return analyzed, ""
	}
	if op.HasElision {
		analyzed.FilePath = op.FilePath
		analyzed.Tier = TierRed
		analyzed.Blocked = true
		analyzed.Reason = "AI code contains truncation placeholder (... existing code ...)."
		return analyzed, ""
	}

	var target resolvedTarget
	if strings.TrimSpace(op.FilePath) == "" {
		inferred, ok := tracker.resolvePathlessTarget(op)
		if !ok {
			analyzed.FilePath = op.FilePath
			analyzed.Tier = TierRed
			analyzed.Blocked = true
			if len(inferred.ambiguousMatches) > 1 {
				limit := minInt(len(inferred.ambiguousMatches), maxBasenameSuggestions)
				analyzed.Reason = fmt.Sprintf("No file header found; snippet matches %d files: %s.",
					len(inferred.ambiguousMatches), strings.Join(inferred.ambiguousMatches[:limit], ", "))
			} else {
				analyzed.Reason = "target file path is empty"
			}
			return analyzed, ""
		}
		target = inferred
	} else {
		var err error
		target, err = tracker.resolveSinglePath(op.FilePath, op.Kind != OpWriteFile)
		if err != nil {
			analyzed.FilePath = op.FilePath
			analyzed.Tier = TierRed
			analyzed.Blocked = true
			analyzed.Reason = err.Error()
			return analyzed, ""
		}
		target = tracker.resolveMultiCandidateTarget(op, target)
	}

	analyzed.FilePath = target.relPath
	analyzed.AbsPath = target.absPath
	analyzed.FileExists = target.diskState.Exists
	for _, w := range target.warnings {
		analyzed.Warnings = appendUniqueWarning(analyzed.Warnings, w)
	}

	switch op.Kind {
	case OpDeleteFile:
		analyzeDeleteFileOp(tracker, target, &analyzed)
	case OpWriteFile:
		analyzeWriteFileOp(tracker, target, op, &analyzed)
	default:
		analyzePatchOp(tracker, patchAnalysisInput{op: op, target: target, analyzed: &analyzed})
	}
	return analyzed, target.absPath
}

// AnalyzeWorkspaceForScope inspects scoped edits.
func AnalyzeWorkspaceForScope(root string, rawOps []ParsedOp, scope string) (AnalyzeResult, error) {
	return AnalyzeWorkspaceWithDeps(root, rawOps, scope, Deps{})
}

// AnalyzeWorkspaceWithDeps inspects scoped edits with deps.
func AnalyzeWorkspaceWithDeps(root string, rawOps []ParsedOp, scope string, deps Deps) (AnalyzeResult, error) {
	hasUndo, hasRedo := scopeUndoRedoFlags(scope, deps)
	result := AnalyzeResult{
		Root:    root,
		Editor:  deps.editorName(),
		HasUndo: hasUndo,
		HasRedo: hasRedo,
	}

	tracker := newWorkspaceTracker(root)
	for i, op := range rawOps {
		analyzed, absPath := analyzeSingleOp(tracker, i, op)
		if absPath != "" {
			tracker.advanceVirtual(absPath, analyzed)
		}
		result.Operations = append(result.Operations, analyzed)
	}

	detectBatchOverlaps(result.Operations)
	for _, op := range result.Operations {
		result.Summary.Total++
		switch op.Tier {
		case TierGreen:
			result.Summary.Green++
		case TierYellow:
			result.Summary.Yellow++
		case TierBlue:
			result.Summary.Blue++
		case TierRed:
			result.Summary.Red++
		}
	}
	return result, nil
}

// ApplySelected applies confirmed web edits.
func ApplySelected(root string, rawOps []ParsedOp, selectedIDs map[string]int) (appliedIDs []string, err error) {
	return ApplySelectedWithScope(ApplyRequest{
		Root:        root,
		RawOps:      rawOps,
		SelectedIDs: selectedIDs,
		Scope:       ScopeWeb,
	})
}

// ApplySelectedWithScope applies scoped edits.
func ApplySelectedWithScope(req ApplyRequest) (appliedIDs []string, err error) {
	normScope := normalizeScope(req.Scope)
	analysis, err := AnalyzeWorkspaceWithDeps(req.Root, req.RawOps, normScope, req.Deps)
	if err != nil {
		return nil, fmt.Errorf("analyzing workspace: %w", err)
	}

	toApply, affectedPaths := selectApplicableOperations(analysis.Operations, req.SelectedIDs)
	if len(toApply) == 0 {
		return nil, nil
	}
	if depErr := validateSelectedDependencies(toApply); depErr != nil {
		return nil, depErr
	}

	mutations, prepErr := prepareGroupedMutations(toApply)
	if prepErr != nil {
		return nil, prepErr
	}

	snapshots, err := captureBeforeSnapshots(req.Root, affectedPaths)
	if err != nil {
		return nil, fmt.Errorf("capturing undo snapshot: %w", err)
	}
	if writeErr := commitFileMutations(mutations); writeErr != nil {
		if rbErr := rollbackBeforeSnapshots(snapshots); rbErr != nil {
			return nil, errors.Join(writeErr, fmt.Errorf("rollback failed: %w", rbErr))
		}
		return nil, writeErr
	}
	for _, mut := range mutations {
		appliedIDs = append(appliedIDs, mut.opIDs...)
	}

	if capErr := captureAfterSnapshots(snapshots); capErr != nil {
		return appliedIDs, fmt.Errorf("capturing redo snapshot: %w", capErr)
	}
	if recErr := recordAppliedUndoSteps(normScope, req.Root, appliedIDs, snapshots, req.Deps); recErr != nil {
		return appliedIDs, recErr
	}
	return appliedIDs, nil
}

func selectApplicableOperations(ops []AnalyzedOp, selectedIDs map[string]int) ([]AnalyzedOp, map[string]bool) {
	var toApply []AnalyzedOp
	affectedPaths := make(map[string]bool)
	for _, op := range ops {
		candIdx, isSelected := selectedIDs[op.ID]
		if !isSelected || op.Blocked || !op.CanApply {
			continue
		}
		if candIdx >= 0 && candIdx < len(op.Candidates) {
			op.SelectedIdx = candIdx
		}
		toApply = append(toApply, op)
		affectedPaths[op.AbsPath] = true
	}
	return toApply, affectedPaths
}

func validateSelectedDependencies(toApply []AnalyzedOp) error {
	selectedSet := make(map[string]bool, len(toApply))
	for _, op := range toApply {
		selectedSet[op.ID] = true
	}
	for _, op := range toApply {
		for _, depID := range op.DependsOn {
			if !selectedSet[depID] {
				return fmt.Errorf("cannot apply %s (%s) without earlier edit %s; apply them together or apply %s first",
					op.ID, op.FilePath, depID, depID)
			}
		}
	}
	return nil
}

func prepareGroupedMutations(toApply []AnalyzedOp) ([]fileMutation, error) {
	fileGroups := make(map[string][]AnalyzedOp)
	var groupOrder []string
	for _, op := range toApply {
		if _, seen := fileGroups[op.AbsPath]; !seen {
			groupOrder = append(groupOrder, op.AbsPath)
		}
		fileGroups[op.AbsPath] = append(fileGroups[op.AbsPath], op)
	}

	mutations := make([]fileMutation, 0, len(groupOrder))
	for _, absPath := range groupOrder {
		mut, prepErr := prepareFileMutation(absPath, fileGroups[absPath])
		if prepErr != nil {
			return nil, fmt.Errorf("patching %s: %w", absPath, prepErr)
		}
		mutations = append(mutations, mut)
	}
	return mutations, nil
}

func recordAppliedUndoSteps(normScope, root string, appliedIDs []string, snapshots []*undoFileSnapshot, deps Deps) error {
	stepID, stepErr := generateStepID()
	if stepErr != nil {
		return stepErr
	}
	if normScope != ScopeGlobal {
		if err := recordStepInScope(stepRecordInput{
			scope: normScope, root: root, stepID: stepID, appliedIDs: appliedIDs, snapshots: snapshots, deps: deps,
		}); err != nil {
			return fmt.Errorf("saving %s undo history: %w", normScope, err)
		}
	}
	if err := recordStepInScope(stepRecordInput{
		scope: ScopeGlobal, root: root, stepID: stepID, appliedIDs: appliedIDs, snapshots: snapshots, deps: deps,
	}); err != nil {
		return fmt.Errorf("saving global undo history: %w", err)
	}
	return nil
}

func buildWorkspaceIndex(root string) (*workspaceIndex, error) {
	resolvedRoot := resolveAbs(root)
	idx := &workspaceIndex{
		byBasename: make(map[string][]string),
	}
	count := 0
	walkErr := filepath.WalkDir(resolvedRoot, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		name := d.Name()
		if d.IsDir() {
			if p != resolvedRoot && indexSkipDirs[name] {
				return filepath.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() {
			return nil
		}
		rel, relErr := filepath.Rel(resolvedRoot, p)
		if relErr != nil {
			return nil
		}
		relPosix := filepath.ToSlash(rel)
		if isProtectedTarget(name, relPosix) {
			return nil
		}
		idx.byBasename[name] = append(idx.byBasename[name], relPosix)
		idx.allRelPaths = append(idx.allRelPaths, relPosix)
		count++
		if count >= maxWorkspaceScanFiles {
			return fs.SkipAll
		}
		return nil
	})
	if walkErr != nil {
		return nil, fmt.Errorf("scanning workspace %s: %w", resolvedRoot, walkErr)
	}
	return idx, nil
}

func missingFileReason(relPath string, ambiguous []string) string {
	if len(ambiguous) > 1 {
		limit := minInt(len(ambiguous), maxBasenameSuggestions)
		return fmt.Sprintf("File '%s' not found. Matching files: %s.", relPath, strings.Join(ambiguous[:limit], ", "))
	}
	return fmt.Sprintf("File '%s' not found.", relPath)
}

func textMatchesIgnoringSingleEOFNewline(a, b string) bool {
	if a == b {
		return true
	}
	if a == "" || b == "" {
		return false
	}
	return strings.TrimSuffix(a, "\n") == strings.TrimSuffix(b, "\n")
}

func spansOverlap(a, b MatchCandidate) bool {
	if a.StartByte == a.EndByte && b.StartByte == b.EndByte {
		return false
	}
	if a.StartByte == a.EndByte {
		return a.StartByte >= b.StartByte && a.StartByte <= b.EndByte
	}
	if b.StartByte == b.EndByte {
		return b.StartByte >= a.StartByte && b.StartByte <= a.EndByte
	}
	return a.StartByte < b.EndByte && b.StartByte < a.EndByte
}

func opActiveCandidates(op AnalyzedOp) []MatchCandidate {
	if len(op.Candidates) == 0 {
		return nil
	}
	if op.Kind == OpReplaceAll {
		return op.Candidates
	}
	idx := op.SelectedIdx
	if idx < 0 || idx >= len(op.Candidates) {
		idx = 0
	}
	return op.Candidates[idx : idx+1]
}

func opsOverlap(a, b AnalyzedOp) bool {
	for _, ca := range opActiveCandidates(a) {
		for _, cb := range opActiveCandidates(b) {
			if spansOverlap(ca, cb) {
				return true
			}
		}
	}
	return false
}

func detectBatchOverlaps(ops []AnalyzedOp) {
	byFile := make(map[string][]int)
	for i := range ops {
		if !ops[i].CanApply || ops[i].Blocked || ops[i].AbsPath == "" || len(ops[i].Candidates) == 0 {
			continue
		}
		if ops[i].Kind == OpWriteFile || ops[i].Kind == OpDeleteFile || len(ops[i].DependsOn) > 0 {
			continue
		}
		byFile[ops[i].AbsPath] = append(byFile[ops[i].AbsPath], i)
	}
	for _, indices := range byFile {
		if len(indices) < 2 {
			continue
		}
		for a := 0; a < len(indices); a++ {
			ia := indices[a]
			for b := a + 1; b < len(indices); b++ {
				ib := indices[b]
				if opsOverlap(ops[ia], ops[ib]) {
					msg := "Overlaps with another edit in this file; apply one at a time."
					ops[ia].Warnings = appendUniqueWarning(ops[ia].Warnings, msg)
					ops[ib].Warnings = appendUniqueWarning(ops[ib].Warnings, msg)
					if ops[ib].Tier == TierGreen {
						ops[ib].Tier = TierYellow
					}
				}
			}
		}
	}
}

func appendUniqueWarning(warnings []string, msg string) []string {
	for _, w := range warnings {
		if w == msg {
			return warnings
		}
	}
	return append(warnings, msg)
}

func detectFileFormatting(fileBytes []byte) (hasBOM bool, isCRLF bool) {
	hasBOM = bytes.HasPrefix(fileBytes, []byte(utf8BOM))
	raw := strings.TrimPrefix(string(fileBytes), utf8BOM)
	crlfCount := strings.Count(raw, "\r\n")
	if crlfCount == 0 {
		return hasBOM, false
	}
	lfOnlyCount := strings.Count(strings.ReplaceAll(raw, "\r\n", ""), "\n")
	return hasBOM, crlfCount >= lfOnlyCount
}

func restoreFileFormatting(content string, hasBOM, isCRLF bool) string {
	out := normalizeText(content)
	if isCRLF {
		out = strings.ReplaceAll(out, "\n", "\r\n")
	}
	if hasBOM {
		out = utf8BOM + out
	}
	return out
}

func opIDsForOps(ops []AnalyzedOp) []string {
	ids := make([]string, 0, len(ops))
	for _, op := range ops {
		ids = append(ids, op.ID)
	}
	return ids
}

func prepareSequentialFileMutation(absPath string, ops []AnalyzedOp, fileMode os.FileMode) (fileMutation, error) {
	var hasBOM, isCRLF, exists bool
	var currentText string

	if orig, readErr := os.ReadFile(absPath); readErr == nil {
		hasBOM, isCRLF = detectFileFormatting(orig)
		currentText = normalizeText(string(orig))
		exists = true
	} else if !os.IsNotExist(readErr) {
		return fileMutation{}, readErr
	}

	isMutated := false
	for _, op := range ops {
		switch op.Kind {
		case OpDeleteFile:
			exists = false
			currentText = ""
			isMutated = true
		case OpWriteFile:
			currentText = normalizeText(op.Replace)
			exists = true
			isMutated = true
		default:
			if !exists {
				return fileMutation{}, fmt.Errorf("cannot patch missing file %s", filepath.Base(absPath))
			}
			opToApply := op
			if isMutated || len(op.DependsOn) > 0 {
				cands, score, method, reason := LocateMatches(currentText, parsedOpFromAnalyzed(op))
				if method == MethodAlreadyApplied {
					continue
				}
				if len(cands) == 0 {
					return fileMutation{}, fmt.Errorf("applying %s on updated %s: %s", op.ID, filepath.Base(absPath), reason)
				}
				if score < minYellowScore && op.Tier != TierRed {
					return fileMutation{}, fmt.Errorf("low-confidence match for %s on updated %s (%d%%)", op.ID, filepath.Base(absPath), score)
				}
				prevIdx := opToApply.SelectedIdx
				opToApply.Candidates = cands
				if len(op.Candidates) > 0 && prevIdx >= 0 && prevIdx < len(op.Candidates) {
					opToApply.SelectedIdx = selectSequentialCandidateIdx(cands, op.Candidates[prevIdx])
				} else if opToApply.SelectedIdx < 0 || opToApply.SelectedIdx >= len(cands) {
					opToApply.SelectedIdx = 0
				}
			}
			currentText = patchTextWithOp(currentText, opToApply)
			isMutated = true
		}
	}

	if !exists {
		return fileMutation{
			absPath:      absPath,
			shouldDelete: true,
			opIDs:        opIDsForOps(ops),
		}, nil
	}
	return fileMutation{
		absPath: absPath,
		content: []byte(restoreFileFormatting(currentText, hasBOM, isCRLF)),
		mode:    fileMode,
		opIDs:   opIDsForOps(ops),
	}, nil
}

func selectSequentialCandidateIdx(cands []MatchCandidate, prev MatchCandidate) int {
	if len(cands) <= 1 {
		return 0
	}
	bestIdx := 0
	bestDist := 1<<30 - 1
	bestScopeMatch := false
	for i, c := range cands {
		isScopeMatch := prev.ScopeName != "" && scopeNamesEqual(c.ScopeName, prev.ScopeName)
		dist := absInt(c.StartLine - prev.StartLine)
		if (isScopeMatch && !bestScopeMatch) || (isScopeMatch == bestScopeMatch && dist < bestDist) {
			bestIdx = i
			bestDist = dist
			bestScopeMatch = isScopeMatch
		}
	}
	return bestIdx
}

func prepareFileMutation(absPath string, ops []AnalyzedOp) (fileMutation, error) {
	fileMode := os.FileMode(defaultFilePerm)
	if info, statErr := os.Stat(absPath); statErr == nil {
		fileMode = info.Mode().Perm()
	}

	for _, op := range ops {
		if op.Kind == OpDeleteFile || op.Kind == OpWriteFile || len(op.DependsOn) > 0 {
			return prepareSequentialFileMutation(absPath, ops, fileMode)
		}
	}

	fileBytes, err := os.ReadFile(absPath)
	if err != nil {
		return fileMutation{}, err
	}
	hasBOM, isCRLF := detectFileFormatting(fileBytes)
	content := normalizeText(string(fileBytes))

	var reps []textReplacement
	for _, op := range ops {
		reps = append(reps, collectOpReplacements(op)...)
	}
	patched, patchErr := applyTextReplacements(content, reps)
	if patchErr != nil {
		return fileMutation{}, fmt.Errorf("overlapping edits detected in %s", filepath.Base(absPath))
	}

	return fileMutation{
		absPath: absPath,
		content: []byte(restoreFileFormatting(patched, hasBOM, isCRLF)),
		mode:    fileMode,
		opIDs:   opIDsForOps(ops),
	}, nil
}

func commitFileMutations(mutations []fileMutation) error {
	for _, mut := range mutations {
		if mut.shouldDelete {
			if rmErr := os.Remove(mut.absPath); rmErr != nil && !os.IsNotExist(rmErr) {
				return fmt.Errorf("removing %s: %w", mut.absPath, rmErr)
			}
			continue
		}
		if err := writeFileWithDir(mut.absPath, mut.content, mut.mode); err != nil {
			return fmt.Errorf("writing %s: %w", mut.absPath, err)
		}
	}
	return nil
}

func rollbackBeforeSnapshots(snaps []*undoFileSnapshot) error {
	var errs []error
	for _, snap := range snaps {
		if !snap.BeforeExist {
			if rmErr := os.Remove(snap.AbsPath); rmErr != nil && !os.IsNotExist(rmErr) {
				errs = append(errs, fmt.Errorf("removing %s: %w", snap.RelPosix, rmErr))
			}
			continue
		}
		if wErr := writeFileWithMode(snap.AbsPath, snap.BeforeBytes, snap.BeforeMode); wErr != nil {
			errs = append(errs, wErr)
		}
	}
	return errors.Join(errs...)
}

func captureBeforeSnapshots(root string, affected map[string]bool) ([]*undoFileSnapshot, error) {
	resolvedRoot := resolveAbs(root)
	var snaps []*undoFileSnapshot
	for absPath := range affected {
		relPath, err := filepath.Rel(resolvedRoot, absPath)
		if err != nil {
			return nil, fmt.Errorf("computing relative snapshot path for %s: %w", absPath, err)
		}
		relPosix := filepath.ToSlash(relPath)
		snap := &undoFileSnapshot{
			AbsPath:  absPath,
			RelPosix: relPosix,
		}
		fileBytes, err := os.ReadFile(absPath)
		if err == nil {
			snap.BeforeExist = true
			snap.BeforeBytes = fileBytes
			if info, statErr := os.Stat(absPath); statErr == nil {
				snap.BeforeMode = info.Mode().Perm()
			}
		} else if !os.IsNotExist(err) {
			return nil, fmt.Errorf("reading %s: %w", relPosix, err)
		}
		snaps = append(snaps, snap)
	}
	sort.Slice(snaps, func(i, j int) bool {
		return snaps[i].RelPosix < snaps[j].RelPosix
	})
	return snaps, nil
}

func captureAfterSnapshots(snaps []*undoFileSnapshot) error {
	for _, snap := range snaps {
		fileBytes, err := os.ReadFile(snap.AbsPath)
		if err == nil {
			snap.AfterExist = true
			snap.AfterBytes = fileBytes
			if info, statErr := os.Stat(snap.AbsPath); statErr == nil {
				snap.AfterMode = info.Mode().Perm()
			}
		} else if os.IsNotExist(err) {
			snap.AfterExist = false
			snap.AfterBytes = nil
			snap.AfterMode = 0
		} else {
			return fmt.Errorf("reading %s: %w", snap.RelPosix, err)
		}
	}
	return nil
}

func writeSnapshotFile(baseDir, relPosix string, content []byte) error {
	return writeFileWithDir(filepath.Join(baseDir, filepath.FromSlash(relPosix)), content, defaultFilePerm)
}

func recordStepInScope(in stepRecordInput) error {
	scopeDir, err := scopeDirPath(in.scope, in.deps)
	if err != nil {
		return err
	}
	idx, loadErr := loadScopeIndex(scopeDir)
	if loadErr != nil {
		return loadErr
	}

	// New apply invalidates redo branch.
	for _, redoID := range idx.Redo {
		if rmErr := os.RemoveAll(filepath.Join(scopeDir, undoStepsDir, redoID)); rmErr != nil {
			return fmt.Errorf("pruning redo step %s: %w", redoID, rmErr)
		}
	}
	idx.Redo = nil

	stepDir := filepath.Join(scopeDir, undoStepsDir, in.stepID)
	beforeRoot := filepath.Join(stepDir, undoBeforeDir)
	afterRoot := filepath.Join(stepDir, undoAfterDir)

	records := make([]undoFileRecord, 0, len(in.snapshots))
	for _, snap := range in.snapshots {
		if snap.BeforeExist {
			if err := writeSnapshotFile(beforeRoot, snap.RelPosix, snap.BeforeBytes); err != nil {
				return err
			}
		}
		if snap.AfterExist {
			if err := writeSnapshotFile(afterRoot, snap.RelPosix, snap.AfterBytes); err != nil {
				return err
			}
		}
		records = append(records, undoFileRecord{
			RelPosix:    snap.RelPosix,
			BeforeExist: snap.BeforeExist,
			AfterExist:  snap.AfterExist,
			BeforeMode:  snap.BeforeMode,
			AfterMode:   snap.AfterMode,
		})
	}

	meta := undoStepMeta{
		ID:         in.stepID,
		Root:       resolveAbs(in.root),
		AppliedIDs: append([]string(nil), in.appliedIDs...),
		Files:      records,
	}
	if err := writePrivateJSON(filepath.Join(stepDir, undoMetaFile), meta); err != nil {
		return err
	}

	idx.Undo = append(idx.Undo, in.stepID)
	for len(idx.Undo) > maxUndoSteps {
		oldest := idx.Undo[0]
		idx.Undo = idx.Undo[1:]
		if rmErr := os.RemoveAll(filepath.Join(scopeDir, undoStepsDir, oldest)); rmErr != nil {
			return fmt.Errorf("pruning old undo step %s: %w", oldest, rmErr)
		}
	}

	return saveScopeIndex(scopeDir, idx)
}

func resolveRestoreRoot(metaRoot, fallbackRoot string, deps Deps) string {
	if metaRoot != "" && deps.isProjectSigned(metaRoot) {
		return metaRoot
	}
	return fallbackRoot
}

func restoreStepSnapshots(in restoreStepInput) (int, error) {
	var errs []error
	restoredCount := 0
	for _, rec := range in.files {
		targetAbs, _, pathErr := resolveSafeProjectPath(in.targetRoot, rec.RelPosix)
		if pathErr != nil {
			errs = append(errs, pathErr)
			continue
		}

		shouldExist := rec.AfterExist
		subDir := undoAfterDir
		if in.isUndo {
			shouldExist = rec.BeforeExist
			subDir = undoBeforeDir
		}

		if !shouldExist {
			if rmErr := os.Remove(targetAbs); rmErr != nil && !os.IsNotExist(rmErr) {
				errs = append(errs, fmt.Errorf("removing %s: %w", rec.RelPosix, rmErr))
				continue
			}
			restoredCount++
			continue
		}

		srcPath := filepath.Join(in.stepDir, subDir, filepath.FromSlash(rec.RelPosix))
		snapBytes, readErr := os.ReadFile(srcPath)
		if readErr != nil {
			errs = append(errs, fmt.Errorf("reading snapshot %s: %w", rec.RelPosix, readErr))
			continue
		}
		mode := rec.AfterMode
		if in.isUndo {
			mode = rec.BeforeMode
		}
		if wErr := writeFileWithMode(targetAbs, snapBytes, mode); wErr != nil {
			errs = append(errs, wErr)
			continue
		}
		restoredCount++
	}
	if len(errs) > 0 {
		return restoredCount, errors.Join(errs...)
	}
	return restoredCount, nil
}

func findStepIndex(steps []string, stepID string) int {
	for i := len(steps) - 1; i >= 0; i-- {
		if steps[i] == stepID {
			return i
		}
	}
	return -1
}

func moveTopStepInScope(scope, stepID string, shouldMoveToRedo bool, deps Deps) error {
	scopeDir, err := scopeDirPath(scope, deps)
	if err != nil {
		return err
	}
	idx, loadErr := loadScopeIndex(scopeDir)
	if loadErr != nil {
		return loadErr
	}
	if shouldMoveToRedo {
		pos := findStepIndex(idx.Undo, stepID)
		if pos < 0 {
			return nil
		}
		idx.Undo = append(idx.Undo[:pos], idx.Undo[pos+1:]...)
		idx.Redo = append(idx.Redo, stepID)
		return saveScopeIndex(scopeDir, idx)
	}
	pos := findStepIndex(idx.Redo, stepID)
	if pos < 0 {
		return nil
	}
	idx.Redo = append(idx.Redo[:pos], idx.Redo[pos+1:]...)
	idx.Undo = append(idx.Undo, stepID)
	return saveScopeIndex(scopeDir, idx)
}

func transitionScopeStep(scope, fallbackRoot string, isUndo bool, deps Deps) (count int, stepIDs []string, err error) {
	normScope := normalizeScope(scope)
	scopeDir, err := scopeDirPath(normScope, deps)
	if err != nil {
		return 0, nil, err
	}
	idx, loadErr := loadScopeIndex(scopeDir)
	if loadErr != nil {
		return 0, nil, loadErr
	}

	var targetID string
	if isUndo {
		if len(idx.Undo) == 0 {
			return 0, nil, fmt.Errorf("no undo history found")
		}
		targetID = idx.Undo[len(idx.Undo)-1]
	} else {
		if len(idx.Redo) == 0 {
			return 0, nil, fmt.Errorf("no redo history found")
		}
		targetID = idx.Redo[len(idx.Redo)-1]
	}

	stepDir := filepath.Join(scopeDir, undoStepsDir, targetID)
	var meta undoStepMeta
	ok, err := readJSONFile(filepath.Join(stepDir, undoMetaFile), &meta)
	if err != nil {
		return 0, nil, fmt.Errorf("loading undo metadata: %w", err)
	}
	if !ok {
		return 0, nil, fmt.Errorf("loading undo metadata: %w", os.ErrNotExist)
	}

	targetRoot := resolveRestoreRoot(meta.Root, fallbackRoot, deps)
	count, restoreErr := restoreStepSnapshots(restoreStepInput{
		stepDir:    stepDir,
		targetRoot: targetRoot,
		files:      meta.Files,
		isUndo:     isUndo,
	})
	if restoreErr != nil {
		return count, nil, restoreErr
	}

	if isUndo {
		idx.Undo = idx.Undo[:len(idx.Undo)-1]
		idx.Redo = append(idx.Redo, targetID)
	} else {
		idx.Redo = idx.Redo[:len(idx.Redo)-1]
		idx.Undo = append(idx.Undo, targetID)
	}
	if err := saveScopeIndex(scopeDir, idx); err != nil {
		return count, meta.AppliedIDs, err
	}

	if normScope == ScopeGlobal {
		if err := errors.Join(
			moveTopStepInScope(ScopeWeb, targetID, isUndo, deps),
			moveTopStepInScope(ScopeHUD, targetID, isUndo, deps),
		); err != nil {
			return count, meta.AppliedIDs, err
		}
	} else if err := moveTopStepInScope(ScopeGlobal, targetID, isUndo, deps); err != nil {
		return count, meta.AppliedIDs, err
	}
	return count, meta.AppliedIDs, nil
}

// UndoScope reverts latest scoped step.
func UndoScope(scope, fallbackRoot string) (restoredCount int, undoneIDs []string, err error) {
	return UndoScopeWithDeps(scope, fallbackRoot, Deps{})
}

// UndoScopeWithDeps reverts latest scoped step using deps.
func UndoScopeWithDeps(scope, fallbackRoot string, deps Deps) (restoredCount int, undoneIDs []string, err error) {
	return transitionScopeStep(scope, fallbackRoot, true, deps)
}

// RedoScope reapplies latest scoped step.
func RedoScope(scope, fallbackRoot string) (reappliedCount int, redoneIDs []string, err error) {
	return RedoScopeWithDeps(scope, fallbackRoot, Deps{})
}

// RedoScopeWithDeps reapplies latest scoped step using deps.
func RedoScopeWithDeps(scope, fallbackRoot string, deps Deps) (reappliedCount int, redoneIDs []string, err error) {
	return transitionScopeStep(scope, fallbackRoot, false, deps)
}

// UndoLatest reverts latest global step.
func UndoLatest(root string) (restoredCount int, err error) {
	count, _, err := UndoScopeWithDeps(ScopeGlobal, root, Deps{})
	return count, err
}

// UndoLatestWithDeps reverts latest global step using deps.
func UndoLatestWithDeps(root string, deps Deps) (restoredCount int, err error) {
	count, _, err := UndoScopeWithDeps(ScopeGlobal, root, deps)
	return count, err
}

// RedoLatest reapplies latest global step.
func RedoLatest(root string) (reappliedCount int, err error) {
	count, _, err := RedoScopeWithDeps(ScopeGlobal, root, Deps{})
	return count, err
}

// RedoLatestWithDeps reapplies latest global step using deps.
func RedoLatestWithDeps(root string, deps Deps) (reappliedCount int, err error) {
	count, _, err := RedoScopeWithDeps(ScopeGlobal, root, deps)
	return count, err
}
