package apply

import (
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

const (
	minFenceLength          = 3
	maxCommentProbeLines    = 3
	minPathExtLength        = 2
	maxPathExtLength        = 12
	maxDirectiveLineLen     = 140
	maxHeaderTrailWords     = 3
	maxMarkdownHeadingLevel = 6
	sectionResetLevel       = 2
	minHorizontalRuleChars  = 3

	segKindText          = "text"
	segKindFence         = "fence"
	segKindSearchReplace = "search_replace"

	labelFind         = "find"
	labelReplace      = "replace"
	labelReplaceAll   = "replace_all"
	labelDelete       = "delete"
	labelInsertBefore = "insert_before"
	labelInsertAfter  = "insert_after"
	labelWriteFile    = "write_file"

	langDiff          = "diff"
	langPlaintext     = "plaintext"
	diffOldFilePrefix = "--- "
	diffNewFilePrefix = "+++ "
	diffStripPrefix   = "b/"
	diffDevNull       = "/dev/null"
	diffHunkPrefix    = "@@"
	diffNoNewlineMeta = `\ No newline at end of file`
)

var (
	pathTokenPattern  = `((?:[A-Za-z0-9_.\-/\\]*\.[A-Za-z0-9_]+|(?:[A-Za-z0-9_.\-/\\]*[/\\])?(?:Makefile|GNUmakefile|makefile|Dockerfile|Containerfile|Justfile|justfile|Jenkinsfile|Procfile|Gemfile|Rakefile|Brewfile|Vagrantfile|VERSION|LICENSE|LICENCE|README|CHANGELOG|NOTICE|COPYING|AUTHORS|Taskfile\.ya?ml)))`
	explicitLabelRE   = regexp.MustCompile(`(?i)^(?:\d+[.)]\s+|[-*•]\s+)?(?:\*\*|__)?(?:new\s+file|create\s+file|full\s+file|complete\s+file|file\s*path|files|file|path|targets|target|yeni\s+dosya|tam\s+dosya|dosya\s+yolu|dosyalar|dosya|hedef|neue\s+datei|datei\s*pfad|dateien|datei|nouveau\s+fichier|fichiers|fichier|chemin|nuevo\s+archivo|archivos|archivo|ruta|novo\s+arquivo|arquivos|arquivo|caminho|новый\s+файл|файлы|файл|путь)(?:\*\*|__)?\s*[:：]\s*(?:\*\*|__)?(.*)$`)
	actionVerbLineRE  = regexp.MustCompile(`(?i)^(?:\d+[.)]\s+|[-*•]\s+)?(?:\*\*|__)?(?:update|modify|edit|change|fix|create|overwrite|g[üu]ncelle|d[üu]zenle|de[ğg]i[şs]tir|olu[şs]tur|aktualisieren|bearbeiten|[äa]ndern|modifier|mettre\s+[àa]\s+jour|actualizar|editar|modificar|atualizar|обновить|изменить|редактировать)(?:\*\*|__)?(?:\s*[:：]\s*|\s+)(.*)$`)
	markdownLinkRE    = regexp.MustCompile(`\[[^\]]+\]\(([^)\s]+)\)`)
	backtickTokenRE   = regexp.MustCompile("`([^`]+)`")
	bareFileColonRE   = regexp.MustCompile(`^(?:\*\*|__)?` + pathTokenPattern + `(?:\*\*|__)?(?:\s*\([^)]*\))?\s*[:：]\s*$`)
	writeFileIntentRE = regexp.MustCompile(`(?i)(?:(?:new\s+file|create\s+file|full\s+file|complete\s+file|yeni\s+dosya|tam\s+dosya|dosyan[ıi]n\s+tamam[ıi]|t[üu]m\s+dosya|neue\s+datei|ganze\s+datei|nouveau\s+fichier|fichier\s+complet|nuevo\s+archivo|archivo\s+completo|novo\s+arquivo|arquivo\s+completo|новый\s+файл|полный\s+файл)|^(?:#{1,6}\s+)?(?:\d+[.)]\s+|[-*•]\s+)?(?:\*\*|__)?(?:create|olu[şs]tur|erstellen|cr[ée]er|crear|criar|создать)(?:\*\*|__)?(?:\s*[:：]|\s+)|\(\s*(?:new|create|full|yeni|tam)\s*\))`)
	deleteFileRE      = regexp.MustCompile(`(?i)^(?:#{1,6}\s+)?(?:\d+[.)]\s+|[-*•]\s+)?(?:\*\*|__)?(?:delete|remove|rm|sil|dosya(?:y[ıi])?\s+sil|l[öo]schen|entfernen|supprimer|eliminar|excluir|remover|удалить)(?:\s+file|\s+dosya|\s+datei|\s+fichier|\s+archivo|\s+arquivo|\s+файл)?(?:\*\*|__)?(?:\s*[:：]\s*|\s+)(?:\*\*|__)?` + "`?" + pathTokenPattern + "`?" + `(?:\*\*|__)?\s*$`)
	scopeMentionRE    = regexp.MustCompile("`([A-Za-z_][A-Za-z0-9_]*(?:\\.[A-Za-z_][A-Za-z0-9_]*)?)`")

	searchMarkerRE       = regexp.MustCompile(`^<{5,9}\s*SEARCH\s*$`)
	divideMarkerRE       = regexp.MustCompile(`^={5,9}\s*$`)
	replaceEndRE         = regexp.MustCompile(`^>{5,9}\s*REPLACE\s*$`)
	commentFilePrefixRE  = regexp.MustCompile(`(?i)^(?:filepath|file|path|target|dosya\s+yolu|dosya|datei|fichier|archivo|arquivo|файл)\s*:\s*`)
	numberedStepPrefixRE = regexp.MustCompile(`(?i)^(?:step|ad[ıi]m|schritt|[ée]tape|paso|passo|шаг)\s+\d+\s*[:.)-]+\s*`)
	diffHunkCountsRE     = regexp.MustCompile(`^@@\s+-(\d+)(?:,(\d+))?\s+\+(\d+)(?:,(\d+))?\s+@@`)

	elisionPatterns = []*regexp.Regexp{
		regexp.MustCompile(`(?m)^\s*(?://|#|--|/\*|\*)\s*\.{3}\s*(?:existing|rest|unchanged|remaining|more|omit|skipped|previous|other)\b`),
		regexp.MustCompile(`(?m)^\s*(?://|#|--)\s*\.\.\.\s*$`),
		regexp.MustCompile(`(?m)^\s*\.\.\.\s*(?:existing|rest|unchanged|mevcut|devamı)\b`),
	}
)

type srPair struct {
	Find    string
	Replace string
}

type fencedBlock struct {
	Lang     string
	FileHint string
	Body     string
	Raw      string
	Unclosed bool
}

type rawSegment struct {
	Kind       string
	Text       string
	Fence      fencedBlock
	SRPairs    []srPair
	Raw        string
	ParseError string
}

var fenceLangAliases = map[string]string{
	"py": "python", "js": "javascript", "ts": "typescript",
	"sh": "bash", "zsh": "bash", "shell": "bash",
	"yml": "yaml", "md": "markdown", "txt": "text", "plaintext": "text",
	"c++": "cpp", "c#": "csharp", "rs": "rust", "rb": "ruby",
	"kt": "kotlin", "ps1": "powershell", "docker": "dockerfile", "mk": "makefile",
}

var nonCodeFenceLangs = map[string]bool{
	"bash": true, "powershell": true, "console": true, "terminal": true,
	"cmd": true, "bat": true, "dos": true, "text": true,
	"output": true, "log": true, "markdown": true, "mermaid": true,
}

var knownExtensionlessFiles = map[string]bool{
	"Makefile": true, "GNUmakefile": true, "makefile": true,
	"Dockerfile": true, "Containerfile": true, "Justfile": true, "justfile": true,
	"Jenkinsfile": true, "Procfile": true, "Gemfile": true, "Rakefile": true,
	"Brewfile": true, "Vagrantfile": true,
	"VERSION": true, "LICENSE": true, "LICENCE": true, "README": true,
	"CHANGELOG": true, "NOTICE": true, "COPYING": true, "AUTHORS": true,
}

var fenceLanguageTokens = map[string]bool{
	"makefile":      true,
	"justfile":      true,
	"dockerfile":    true,
	"containerfile": true,
	"vb.net":        true,
	"asp.net":       true,
}

var knownDotfiles = map[string]bool{
	".env": true, ".gitignore": true, ".dockerignore": true, ".exportignore": true,
	".editorconfig": true, ".prettierrc": true, ".eslintrc": true, ".npmrc": true,
	".nvmrc": true, ".yarnrc": true, ".stylelintrc": true, ".htaccess": true,
	".gitkeep": true, ".keep": true, ".gitattributes": true, ".gitmodules": true,
	".python-version": true, ".ruby-version": true, ".node-version": true,
	".tool-versions": true, ".terraform-version": true, ".retasign": true,
}

var extraKnownExts = map[string]bool{
	".mod": true, ".sum": true, ".env": true, ".example": true, ".sample": true,
	".template": true, ".gitignore": true, ".dockerignore": true, ".exportignore": true,
	".editorconfig": true, ".prettierrc": true, ".eslintrc": true,
	".lock": true, ".txt": true, ".bat": true, ".cmd": true,
}

type pendingFindSpec struct {
	fence      fencedBlock
	filePath   string
	candFiles  []string
	kind       OpKind
	isExplicit bool
	labelRaw   string
}

type fenceStart struct {
	openChar  byte
	openCount int
	info      string
}

type diffParseInput struct {
	body           string
	fallbackFile   string
	candidateFiles []string
	startIdx       int
}

type markdownParser struct {
	ops                     []ParsedOp
	currentFile             string
	currentFiles            []string
	currentFileRaw          string
	currentFileHeadingLevel int
	activeHeadingLevel      int
	pendingLabel            string
	pendingLabelRaw         string
	pendingScope            string
	pendingKind             OpKind
	pendingFind             string
	pendingFindRaw          string
	pendingFile             string
	pendingFiles            []string
	pendingFileRaw          string
	pendingLang             string
	hasPendingFind          bool
	isPendingExplicit       bool
	hasProseAfterFind       bool
	hasProseAfterEmitted    bool
	emittedFiles            map[string]bool
}

// DetectLanguage infers syntax highlighting language.
func DetectLanguage(filePath, fenceLang string) string {
	return detectLanguageByPath(filePath, fenceLang, langPlaintext)
}

// HasElision detects AI truncation placeholders.
func HasElision(code string) bool {
	for _, pattern := range elisionPatterns {
		if pattern.MatchString(code) {
			return true
		}
	}
	return false
}

// ParseMarkdown extracts edits from markdown.
func ParseMarkdown(markdown string) []ParsedOp {
	segments := tokenizeSegments(markdown)
	parser := &markdownParser{}
	for _, seg := range segments {
		parser.processSegment(seg)
	}
	parser.flushPendingFind()
	return parser.ops
}

func (p *markdownParser) processSegment(seg rawSegment) {
	switch seg.Kind {
	case segKindText:
		p.processText(seg.Text)
	case segKindSearchReplace:
		p.processSearchReplace(seg)
	case segKindFence:
		p.processFence(seg.Fence)
	}
}

func (p *markdownParser) recordOp(op ParsedOp) {
	p.ops = append(p.ops, op)
	if p.emittedFiles == nil {
		p.emittedFiles = make(map[string]bool)
	}
	if op.FilePath != "" {
		p.emittedFiles[op.FilePath] = true
	}
	p.hasProseAfterEmitted = false
}

func (p *markdownParser) resetSectionContext() {
	p.flushPendingFind()
	p.currentFile = ""
	p.currentFiles = nil
	p.currentFileRaw = ""
	p.currentFileHeadingLevel = 0
	p.pendingLabel = ""
	p.pendingLabelRaw = ""
	p.pendingScope = ""
	p.hasProseAfterFind = false
	p.hasProseAfterEmitted = false
}

func (p *markdownParser) processText(text string) {
	for _, rawLine := range strings.Split(text, "\n") {
		trimmed := strings.TrimSpace(rawLine)
		if trimmed == "" {
			continue
		}
		if match := deleteFileRE.FindStringSubmatch(trimmed); len(match) == 2 {
			p.flushPendingFind()
			fp := cleanCandidatePath(match[1])
			p.recordOp(ParsedOp{
				Index:       len(p.ops) + 1,
				FilePath:    fp,
				Language:    DetectLanguage(fp, ""),
				Kind:        OpDeleteFile,
				RawMarkdown: trimmed,
			})
			continue
		}
		if filePaths, isWriteHint := extractFilePathsFromLine(rawLine); len(filePaths) > 0 {
			primary := filePaths[0]
			lvl := headingLevel(trimmed)
			if lvl > 0 {
				p.activeHeadingLevel = lvl
			}
			isFileChanged := primary != p.currentFile || !stringSlicesEqual(filePaths, p.currentFiles)
			if isFileChanged {
				p.flushPendingFind()
				p.currentFile = primary
				p.currentFiles = append([]string(nil), filePaths...)
				if p.pendingLabel != labelWriteFile {
					p.pendingLabel = ""
					p.pendingLabelRaw = ""
				}
				p.pendingScope = ""
			}
			p.currentFileRaw = trimmed
			if lvl > 0 {
				p.currentFileHeadingLevel = lvl
			} else if isFileChanged {
				p.currentFileHeadingLevel = p.activeHeadingLevel
			}
			if isWriteHint {
				p.pendingLabel = labelWriteFile
				p.pendingLabelRaw = trimmed
			}
			if scope := extractScopeMention(rawLine, filePaths); scope != "" {
				p.pendingScope = scope
			}
			p.hasProseAfterFind = false
			p.hasProseAfterEmitted = false
			continue
		}
		if label := classifyLabel(rawLine); label != "" {
			p.pendingLabel = label
			p.pendingLabelRaw = trimmed
			p.hasProseAfterFind = false
			p.hasProseAfterEmitted = false
			continue
		}
		lvl := headingLevel(trimmed)
		shouldReset := isSectionResetLine(trimmed, p.currentFileHeadingLevel)
		if lvl > 0 {
			p.activeHeadingLevel = lvl
		}
		if shouldReset {
			p.resetSectionContext()
			continue
		}
		if isHorizontalRule(trimmed) {
			p.flushPendingFind()
			p.pendingLabel = ""
			p.pendingLabelRaw = ""
			p.pendingScope = ""
			p.hasProseAfterFind = false
			if p.currentFile != "" && p.emittedFiles[p.currentFile] {
				p.hasProseAfterEmitted = true
			}
			continue
		}
		if scope := extractScopeMention(rawLine, p.currentFiles); scope != "" {
			p.pendingScope = scope
		}
		if p.hasPendingFind {
			p.hasProseAfterFind = true
		}
		if p.currentFile != "" && p.emittedFiles[p.currentFile] {
			p.hasProseAfterEmitted = true
		}
	}
}

func extractScopeMention(line string, filePaths []string) string {
	fileSet := make(map[string]bool, len(filePaths)*2)
	for _, fp := range filePaths {
		fileSet[fp] = true
		fileSet[filepath.Base(filepath.FromSlash(fp))] = true
	}
	for _, match := range scopeMentionRE.FindAllStringSubmatch(line, -1) {
		if len(match) != 2 {
			continue
		}
		tok := match[1]
		if fileSet[tok] || isStrongFilePath(tok) {
			continue
		}
		return tok
	}
	return ""
}

func (p *markdownParser) processSearchReplace(seg rawSegment) {
	p.flushPendingFind()
	for _, pair := range seg.SRPairs {
		filePath := seg.Fence.FileHint
		var candFiles []string
		fileRaw := p.currentFileRaw
		if filePath != "" {
			fileRaw = ""
		} else if commentPath := extractFileFromCommentLine(pair.Find); commentPath != "" {
			filePath = resolveShortHintAgainstCandidates(commentPath, p.currentFiles)
			fileRaw = ""
		} else {
			filePath = p.currentFile
			candFiles = cloneMultiCandidates(p.currentFiles)
		}
		p.recordOp(ParsedOp{
			Index:          len(p.ops) + 1,
			FilePath:       filePath,
			CandidateFiles: candFiles,
			Language:       DetectLanguage(filePath, seg.Fence.Lang),
			Kind:           OpReplace,
			Find:           pair.Find,
			Replace:        pair.Replace,
			RawMarkdown:    withFileHeaderRaw(fileRaw, seg.Raw),
			ScopeHint:      p.pendingScope,
			HasElision:     HasElision(pair.Find) || HasElision(pair.Replace),
			ParseError:     seg.ParseError,
		})
	}
	p.pendingLabel = ""
	p.pendingLabelRaw = ""
	p.pendingScope = ""
}

func (p *markdownParser) processFence(fence fencedBlock) {
	filePath, candFiles, hasExplicitTarget := p.resolveFenceFilePath(fence)
	if fence.Unclosed {
		p.flushPendingFind()
		p.pendingLabel = ""
		p.pendingLabelRaw = ""
		p.pendingScope = ""
		if !hasExplicitTarget {
			if filePath == "" && len(p.ops) > 0 {
				return
			}
			if filePath != "" && len(candFiles) == 0 && isNonTargetFenceForFile(filePath, fence.Lang) {
				return
			}
		}
		p.recordOp(ParsedOp{
			Index:          len(p.ops) + 1,
			FilePath:       filePath,
			CandidateFiles: candFiles,
			Language:       DetectLanguage(filePath, fence.Lang),
			Kind:           OpWriteFile,
			Replace:        fence.Body,
			RawMarkdown:    withFileHeaderRaw(p.currentFileRaw, fence.Raw),
			ParseError:     "Code block fence is unclosed (missing closing fence).",
		})
		return
	}
	if strings.EqualFold(fence.Lang, langDiff) {
		p.flushPendingFind()
		diffOps := parseUnifiedDiff(diffParseInput{
			body: fence.Body, fallbackFile: filePath, candidateFiles: candFiles, startIdx: len(p.ops) + 1,
		})
		for _, op := range diffOps {
			if fence.FileHint == "" && !strings.Contains(op.RawMarkdown, diffOldFilePrefix) {
				op.RawMarkdown = withFileHeaderRaw(p.currentFileRaw, op.RawMarkdown)
			}
			p.recordOp(op)
		}
		p.pendingLabel = ""
		p.pendingLabelRaw = ""
		p.pendingScope = ""
		return
	}

	switch p.pendingLabel {
	case labelFind, labelReplaceAll, labelInsertBefore, labelInsertAfter:
		p.setPendingFind(pendingFindSpec{
			fence: fence, filePath: filePath, candFiles: candFiles,
			kind: kindForLabel(p.pendingLabel), isExplicit: true, labelRaw: p.pendingLabelRaw,
		})
		p.pendingLabel = ""
		p.pendingLabelRaw = ""
	case labelReplace:
		p.applyReplaceLabel(fence, filePath, candFiles, p.pendingLabelRaw)
	case labelDelete:
		p.flushPendingFind()
		p.recordOp(ParsedOp{
			Index:          len(p.ops) + 1,
			FilePath:       filePath,
			CandidateFiles: candFiles,
			Language:       DetectLanguage(filePath, fence.Lang),
			Kind:           OpDelete,
			Find:           fence.Body,
			RawMarkdown:    withFileHeaderRaw(p.currentFileRaw, joinLabeledBlock(p.pendingLabelRaw, fence.Raw)),
			ScopeHint:      p.pendingScope,
		})
		p.pendingLabel = ""
		p.pendingLabelRaw = ""
		p.pendingScope = ""
	case labelWriteFile:
		p.flushPendingFind()
		p.recordOp(ParsedOp{
			Index:          len(p.ops) + 1,
			FilePath:       filePath,
			CandidateFiles: candFiles,
			Language:       DetectLanguage(filePath, fence.Lang),
			Kind:           OpWriteFile,
			Replace:        fence.Body,
			RawMarkdown:    withFileHeaderRaw(p.currentFileRaw, joinLabeledBlock(p.pendingLabelRaw, fence.Raw)),
			HasElision:     HasElision(fence.Body),
		})
		p.pendingLabel = ""
		p.pendingLabelRaw = ""
		p.pendingScope = ""
	default:
		if !hasExplicitTarget {
			if filePath == "" && (len(p.ops) > 0 || p.hasPendingFind) {
				normLang := normalizeFenceLang(fence.Lang)
				if fence.Lang == "" || nonCodeFenceLangs[normLang] {
					return
				}
			}
			if filePath != "" && len(candFiles) == 0 && isNonTargetFenceForFile(filePath, fence.Lang) {
				return
			}
			if !p.hasPendingFind && filePath != "" && fence.Lang == "" && p.emittedFiles[filePath] && p.hasProseAfterEmitted {
				return
			}
		}
		p.handleUnlabeledFence(fence, filePath, candFiles)
	}
}

func (p *markdownParser) resolveFenceFilePath(fence fencedBlock) (string, []string, bool) {
	filePath := fence.FileHint
	if filePath == "" {
		filePath = extractFileFromCommentLine(fence.Body)
	}
	if filePath != "" {
		filePath = resolveShortHintAgainstCandidates(filePath, p.currentFiles)
	}
	if filePath == "" {
		return p.currentFile, cloneMultiCandidates(p.currentFiles), false
	}
	if !strings.Contains(filePath, "/") {
		if len(p.currentFiles) > 1 {
			for _, cand := range p.currentFiles {
				if strings.EqualFold(filepath.Base(filepath.FromSlash(cand)), filePath) {
					return p.currentFile, cloneMultiCandidates(p.currentFiles), true
				}
			}
		} else if p.currentFile != "" && strings.EqualFold(filepath.Base(filepath.FromSlash(p.currentFile)), filePath) {
			return p.currentFile, nil, true
		}
	}
	if filePath != p.currentFile || len(p.currentFiles) > 1 {
		isReplacingPending := p.pendingLabel == labelReplace && p.hasPendingFind
		if isReplacingPending && (p.pendingFile == "" || containsPath(p.pendingFiles, filePath)) {
			p.pendingFile = filePath
			p.pendingFiles = nil
		} else {
			p.flushPendingFind()
		}
		p.currentFile = filePath
		p.currentFiles = []string{filePath}
		p.currentFileRaw = ""
		p.currentFileHeadingLevel = 0
		p.hasProseAfterEmitted = false
	}
	return filePath, nil, true
}

func containsPath(paths []string, target string) bool {
	for _, cand := range paths {
		if cand == target {
			return true
		}
	}
	return false
}

func (p *markdownParser) setPendingFind(spec pendingFindSpec) {
	p.flushPendingFind()
	p.hasPendingFind = true
	p.isPendingExplicit = spec.isExplicit
	p.hasProseAfterFind = false
	p.pendingKind = spec.kind
	p.pendingFind = spec.fence.Body
	p.pendingFindRaw = joinLabeledBlock(spec.labelRaw, spec.fence.Raw)
	p.pendingFile = spec.filePath
	p.pendingFiles = cloneMultiCandidates(spec.candFiles)
	p.pendingFileRaw = p.currentFileRaw
	p.pendingLang = spec.fence.Lang
}

func (p *markdownParser) applyReplaceLabel(fence fencedBlock, filePath string, candFiles []string, replaceLabelRaw string) {
	replaceRaw := joinLabeledBlock(replaceLabelRaw, fence.Raw)
	if !p.hasPendingFind {
		p.recordOp(ParsedOp{
			Index:          len(p.ops) + 1,
			FilePath:       filePath,
			CandidateFiles: cloneMultiCandidates(candFiles),
			Language:       DetectLanguage(filePath, fence.Lang),
			Kind:           OpWriteFile,
			Replace:        fence.Body,
			RawMarkdown:    withFileHeaderRaw(p.currentFileRaw, replaceRaw),
			HasElision:     HasElision(fence.Body),
			Warnings:       []string{"Replace block had no preceding Find block; treated as full-file write."},
		})
		p.pendingLabel = ""
		p.pendingLabelRaw = ""
		return
	}
	kind := p.pendingKind
	if kind == "" {
		kind = OpReplace
	}
	if strings.TrimSpace(fence.Body) == "" && kind == OpReplace {
		kind = OpDelete
	}
	p.recordOp(ParsedOp{
		Index:          len(p.ops) + 1,
		FilePath:       p.pendingFile,
		CandidateFiles: cloneMultiCandidates(p.pendingFiles),
		Language:       DetectLanguage(p.pendingFile, p.pendingLang),
		Kind:           kind,
		Find:           p.pendingFind,
		Replace:        fence.Body,
		RawMarkdown:    withFileHeaderRaw(p.pendingFileRaw, joinRawSections(p.pendingFindRaw, replaceRaw)),
		ScopeHint:      p.pendingScope,
		HasElision:     HasElision(p.pendingFind) || HasElision(fence.Body),
	})
	p.clearPendingFind()
	p.pendingLabel = ""
	p.pendingLabelRaw = ""
	p.pendingScope = ""
}

func (p *markdownParser) handleUnlabeledFence(fence fencedBlock, filePath string, candFiles []string) {
	if !p.hasPendingFind {
		p.setPendingFind(pendingFindSpec{fence: fence, filePath: filePath, candFiles: candFiles, kind: OpReplace})
		return
	}
	if filePath != p.pendingFile {
		p.setPendingFind(pendingFindSpec{fence: fence, filePath: filePath, candFiles: candFiles, kind: OpReplace})
		return
	}
	if !p.isPendingExplicit && shouldRejectUnlabeledPair(p.pendingLang, fence.Lang, p.hasProseAfterFind) {
		p.flushPendingFind()
		return
	}
	p.recordOp(ParsedOp{
		Index:          len(p.ops) + 1,
		FilePath:       p.pendingFile,
		CandidateFiles: cloneMultiCandidates(p.pendingFiles),
		Language:       DetectLanguage(p.pendingFile, p.pendingLang),
		Kind:           OpReplace,
		Find:           p.pendingFind,
		Replace:        fence.Body,
		RawMarkdown:    withFileHeaderRaw(p.pendingFileRaw, joinRawSections(p.pendingFindRaw, fence.Raw)),
		ScopeHint:      p.pendingScope,
		HasElision:     HasElision(p.pendingFind) || HasElision(fence.Body),
		IsInferred:     true,
		Warnings:       []string{"Unlabeled consecutive code blocks inferred as Find -> Replace pair."},
	})
	p.clearPendingFind()
	p.pendingScope = ""
}

func (p *markdownParser) flushPendingFind() {
	if !p.hasPendingFind {
		return
	}
	rawWithHeader := withFileHeaderRaw(p.pendingFileRaw, p.pendingFindRaw)
	if p.isPendingExplicit {
		p.recordOp(ParsedOp{
			Index:          len(p.ops) + 1,
			FilePath:       p.pendingFile,
			CandidateFiles: cloneMultiCandidates(p.pendingFiles),
			Language:       DetectLanguage(p.pendingFile, p.pendingLang),
			Kind:           p.pendingKind,
			Find:           p.pendingFind,
			RawMarkdown:    rawWithHeader,
			ScopeHint:      p.pendingScope,
			HasElision:     HasElision(p.pendingFind),
			ParseError:     "Find block had no matching Replace block.",
		})
		p.clearPendingFind()
		return
	}
	if p.pendingFile == "" && len(p.ops) > 0 {
		p.clearPendingFind()
		return
	}
	p.recordOp(ParsedOp{
		Index:          len(p.ops) + 1,
		FilePath:       p.pendingFile,
		CandidateFiles: cloneMultiCandidates(p.pendingFiles),
		Language:       DetectLanguage(p.pendingFile, p.pendingLang),
		Kind:           OpWriteFile,
		Replace:        p.pendingFind,
		RawMarkdown:    rawWithHeader,
		ScopeHint:      p.pendingScope,
		HasElision:     HasElision(p.pendingFind),
	})
	p.clearPendingFind()
}

func (p *markdownParser) clearPendingFind() {
	p.hasPendingFind = false
	p.pendingFind = ""
	p.pendingFindRaw = ""
	p.pendingFileRaw = ""
	p.pendingFiles = nil
	p.pendingKind = ""
	p.isPendingExplicit = false
	p.hasProseAfterFind = false
}

func withFileHeaderRaw(fileHeaderRaw, bodyRaw string) string {
	header := strings.TrimSpace(fileHeaderRaw)
	if header == "" {
		return bodyRaw
	}
	trimmedBody := strings.TrimSpace(bodyRaw)
	if trimmedBody == "" {
		return header
	}
	if strings.HasPrefix(trimmedBody, header) {
		return bodyRaw
	}
	return header + "\n\n" + bodyRaw
}

func joinLabeledBlock(label, block string) string {
	if strings.TrimSpace(label) == "" {
		return block
	}
	if strings.TrimSpace(block) == "" {
		return label
	}
	return label + "\n" + block
}

func joinRawSections(first, second string) string {
	if strings.TrimSpace(first) == "" {
		return second
	}
	if strings.TrimSpace(second) == "" {
		return first
	}
	return first + "\n\n" + second
}

func kindForLabel(label string) OpKind {
	switch label {
	case labelReplaceAll:
		return OpReplaceAll
	case labelInsertBefore:
		return OpInsertBefore
	case labelInsertAfter:
		return OpInsertAfter
	default:
		return OpReplace
	}
}

func isFenceOpen(trimmed string) (char byte, count int, info string, isOpen bool) {
	if len(trimmed) < minFenceLength {
		return 0, 0, "", false
	}
	ch := trimmed[0]
	if ch != '`' && ch != '~' {
		return 0, 0, "", false
	}
	n := 0
	for n < len(trimmed) && trimmed[n] == ch {
		n++
	}
	if n < minFenceLength {
		return 0, 0, "", false
	}
	rest := strings.TrimSpace(trimmed[n:])
	if ch == '`' && strings.ContainsRune(rest, '`') {
		return 0, 0, "", false
	}
	return ch, n, rest, true
}

func isFenceClose(trimmed string, openChar byte, openCount int) bool {
	if len(trimmed) < openCount || trimmed[0] != openChar {
		return false
	}
	n := 0
	for n < len(trimmed) && trimmed[n] == openChar {
		n++
	}
	if n < openCount {
		return false
	}
	return strings.TrimSpace(trimmed[n:]) == ""
}

func isNumericExtension(tok string) bool {
	cleaned := cleanCandidatePath(tok)
	if strings.Contains(cleaned, "/") {
		return false
	}
	ext := strings.TrimPrefix(filepath.Ext(cleaned), ".")
	return ext != "" && isAllDigits(ext)
}

func parseFenceInfo(info string) (lang, fileHint string) {
	fields := strings.Fields(info)
	if len(fields) == 0 {
		return "", ""
	}
	first := fields[0]
	if strings.Contains(first, ":") {
		parts := strings.SplitN(first, ":", 2)
		cand := cleanCandidatePath(parts[1])
		if looksLikePath(cand) && !isNumericExtension(cand) {
			return strings.TrimSpace(parts[0]), cand
		}
		return strings.TrimSpace(parts[0]), ""
	}
	lowerFirst := strings.ToLower(first)
	if !fenceLanguageTokens[first] &&
		fenceLangAliases[lowerFirst] == "" &&
		!nonCodeFenceLangs[lowerFirst] &&
		isStrongFilePath(first) {
		return "", cleanCandidatePath(first)
	}
	lang = first
	for _, tok := range fields[1:] {
		if strings.HasPrefix(tok, "file=") || strings.HasPrefix(tok, "path=") {
			_, val, _ := strings.Cut(tok, "=")
			return lang, cleanCandidatePath(val)
		}
		if looksLikePath(tok) && !isNumericExtension(tok) {
			return lang, cleanCandidatePath(tok)
		}
	}
	return lang, ""
}

func cleanCandidatePath(raw string) string {
	cleaned := strings.TrimSpace(raw)
	cleaned = strings.Trim(cleaned, "`\"'()[]<>*,:")
	cleaned = strings.ReplaceAll(cleaned, `\`, "/")
	return strings.TrimPrefix(cleaned, "./")
}

func isKnownFileExt(ext string) bool {
	if ext == "" {
		return false
	}
	if detectLanguageByPath("file"+ext, "", "") != "" {
		return true
	}
	return extraKnownExts[strings.ToLower(ext)]
}

func looksLikePath(tok string) bool {
	cleaned := cleanCandidatePath(tok)
	if cleaned == "" || strings.ContainsAny(cleaned, " \t") || strings.Contains(cleaned, "://") {
		return false
	}
	if strings.ContainsAny(cleaned, "();=") || strings.Contains(cleaned, "...") {
		return false
	}
	if strings.Contains(cleaned, "/") {
		base := filepath.Base(cleaned)
		return !strings.HasSuffix(cleaned, "/") && base != "." && base != ".."
	}
	base := filepath.Base(cleaned)
	if knownExtensionlessFiles[base] {
		return true
	}
	// Reject bare file extensions.
	if strings.HasPrefix(base, ".") && strings.Count(base, ".") == 1 {
		return knownDotfiles[base]
	}
	if isNumericExtension(cleaned) {
		return false
	}
	ext := filepath.Ext(cleaned)
	return len(ext) >= minPathExtLength && len(ext) <= maxPathExtLength
}

func isStrongFilePath(tok string) bool {
	cleaned := cleanCandidatePath(tok)
	if !looksLikePath(cleaned) {
		return false
	}
	base := filepath.Base(cleaned)
	if knownExtensionlessFiles[base] || knownDotfiles[base] {
		return true
	}
	ext := filepath.Ext(base)
	if strings.Contains(cleaned, "/") {
		return len(ext) >= minPathExtLength && len(ext) <= maxPathExtLength && !isAllDigits(strings.TrimPrefix(ext, "."))
	}
	return isKnownFileExt(ext)
}

func extractFileFromCommentLine(body string) string {
	lines := strings.SplitN(body, "\n", maxCommentProbeLines)
	first := strings.TrimSpace(lines[0])
	if strings.HasPrefix(first, "#!") {
		return ""
	}
	for _, prefix := range []string{"//", "#", "--", "/*", "<!--"} {
		if !strings.HasPrefix(first, prefix) {
			continue
		}
		rest := strings.TrimSpace(strings.TrimPrefix(first, prefix))
		rest = strings.TrimSuffix(rest, "*/")
		rest = strings.TrimSuffix(rest, "-->")
		rest = strings.TrimSpace(rest)
		rest = strings.TrimSpace(commentFilePrefixRE.ReplaceAllString(rest, ""))
		if strings.HasPrefix(rest, "!") || strings.Contains(rest, "://") || strings.ContainsAny(rest, "=;()") {
			return ""
		}
		if looksLikePath(rest) {
			return cleanCandidatePath(rest)
		}
	}
	return ""
}

func normalizeFenceLang(raw string) string {
	low := strings.ToLower(strings.TrimSpace(raw))
	if mapped, ok := fenceLangAliases[low]; ok {
		return mapped
	}
	return low
}

func langsCompatible(first, second string) bool {
	na := normalizeFenceLang(first)
	nb := normalizeFenceLang(second)
	if na == nb {
		return true
	}
	if (na == "javascript" && nb == "jsx") || (na == "jsx" && nb == "javascript") {
		return true
	}
	if (na == "typescript" && nb == "tsx") || (na == "tsx" && nb == "typescript") {
		return true
	}
	return false
}

func isNonTargetFenceForFile(filePath, fenceLang string) bool {
	normFence := normalizeFenceLang(fenceLang)
	if normFence == "" || !nonCodeFenceLangs[normFence] {
		return false
	}
	expected := DetectLanguage(filePath, "")
	if expected == langPlaintext {
		return false
	}
	return !langsCompatible(expected, normFence)
}

func shouldRejectUnlabeledPair(pendingLang, curLang string, hasProseBetween bool) bool {
	if pendingLang != "" && curLang == "" {
		return true
	}
	if pendingLang != "" && curLang != "" && !langsCompatible(pendingLang, curLang) {
		return true
	}
	return hasProseBetween && curLang == ""
}

func headingLevel(trimmed string) int {
	level := 0
	for level < len(trimmed) && trimmed[level] == '#' {
		level++
	}
	if level >= 1 && level <= maxMarkdownHeadingLevel && level < len(trimmed) && (trimmed[level] == ' ' || trimmed[level] == '\t') {
		return level
	}
	return 0
}

func isSectionResetLine(trimmed string, currentHeadingLevel int) bool {
	if level := headingLevel(trimmed); level > 0 {
		if level <= sectionResetLevel {
			return true
		}
		return currentHeadingLevel > 0 && level <= currentHeadingLevel
	}
	return false
}

func isHorizontalRule(trimmed string) bool {
	if len(trimmed) < minHorizontalRuleChars {
		return false
	}
	ruleChars := 0
	var marker byte
	for i := 0; i < len(trimmed); i++ {
		ch := trimmed[i]
		if ch == ' ' || ch == '\t' {
			continue
		}
		if ch != '-' && ch != '*' && ch != '_' {
			return false
		}
		if marker == 0 {
			marker = ch
		} else if ch != marker {
			return false
		}
		ruleChars++
	}
	return ruleChars >= minHorizontalRuleChars
}

func normalizeLabelText(s string) string {
	lower := strings.ToLower(s)
	// Strip Turkish uppercase combining dot.
	lower = strings.ReplaceAll(lower, "\u0307", "")
	lower = strings.ReplaceAll(lower, "ı", "i")
	return strings.Join(strings.Fields(lower), " ")
}

func stripNumberedPrefix(s string) string {
	if loc := numberedStepPrefixRE.FindStringIndex(s); loc != nil && loc[1] < len(s) {
		return strings.TrimSpace(s[loc[1]:])
	}
	if dotIdx := strings.IndexAny(s, ".)"); dotIdx > 0 && dotIdx+1 < len(s) {
		if isAllDigits(s[:dotIdx]) && (s[dotIdx+1] == ' ' || s[dotIdx+1] == '\t') {
			return strings.TrimSpace(s[dotIdx+1:])
		}
	}
	return s
}

func isAllDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func classifyLabel(line string) string {
	cleaned := strings.TrimSpace(line)
	if cleaned == "" {
		return ""
	}
	cleaned = strings.TrimLeft(cleaned, "#*-•> \t")
	cleaned = strings.ReplaceAll(cleaned, "**", "")
	cleaned = strings.ReplaceAll(cleaned, "__", "")
	cleaned = strings.ReplaceAll(cleaned, "`", "")
	cleaned = strings.TrimSpace(cleaned)
	cleaned = stripNumberedPrefix(cleaned)

	if idx := strings.IndexByte(cleaned, '('); idx > 0 {
		if end := strings.LastIndexByte(cleaned, ')'); end > idx {
			cleaned = strings.TrimSpace(cleaned[:idx]) + " " + strings.TrimSpace(cleaned[end+1:])
		}
	}
	cleaned = strings.TrimRight(strings.TrimSpace(cleaned), ":：-—–> \t")
	normalized := normalizeLabelText(cleaned)

	switch normalized {
	case "find", "search", "search for", "original", "original code", "before",
		"old", "old code", "current", "current code", "existing", "existing code",
		"previous", "previous code", "from", "target code",
		"bul", "ara", "aranan", "aranan kod", "bulunacak", "bulunacak kod",
		"eski", "eski kod", "eski hali", "mevcut", "mevcut kod", "mevcut hali",
		"önceki", "onceki", "önceki kod", "onceki kod", "orijinal", "orijinal kod",
		"suchen", "suche", "finden", "alter code", "aktueller code", "vorher",
		"rechercher", "chercher", "trouver", "ancien code", "code actuel", "avant",
		"buscar", "encontrar", "codigo anterior", "código anterior", "codigo actual", "código actual", "antes",
		"procurar", "codigo antigo", "código antigo", "codigo atual", "código atual",
		"найти", "поиск", "старый код", "текущий код", "было", "до":
		return labelFind
	case "replace", "replace with", "replace it with", "with", "change to", "update to",
		"updated", "updated code", "modified", "modified code", "proposed", "proposed code",
		"fixed", "fixed code", "after", "new", "new code", "to",
		"değiştir", "degistir", "bununla değiştir", "bununla degistir",
		"şununla değiştir", "sununla degistir", "değiştirilecek", "degistirilecek",
		"yerine", "yerine yaz", "güncel", "guncel", "güncel kod", "guncel kod",
		"güncellenmiş", "guncellenmis", "güncellenmiş kod", "guncellenmis kod",
		"yeni", "yeni kod", "yeni hali", "sonra", "sonrasi", "sonrası",
		"ersetzen", "ersetzen durch", "ersetze durch", "neuer code", "aktualisierter code", "nachher",
		"remplacer", "remplacer par", "nouveau code", "code mis a jour", "code mis à jour", "apres", "après",
		"reemplazar", "reemplazar con", "reemplazar por", "nuevo codigo", "nuevo código", "codigo actualizado", "código actualizado", "despues", "después",
		"substituir", "substituir por", "novo codigo", "novo código", "codigo atualizado", "código atualizado", "depois",
		"заменить", "заменить на", "новый код", "обновленный код", "обновлённый код", "стало", "после":
		return labelReplace
	case "replace all", "find and replace all", "replace every",
		"tümünü değiştir", "tumunu degistir", "hepsini değiştir", "hepsini degistir",
		"alle ersetzen", "tout remplacer", "remplacer tout",
		"reemplazar todo", "reemplazar todos", "substituir tudo", "substituir todos",
		"заменить все", "заменить всё":
		return labelReplaceAll
	case "delete", "remove", "drop",
		"sil", "kaldir", "kaldır", "cikar", "çıkar",
		"löschen", "loschen", "entfernen",
		"supprimer", "effacer", "retirer",
		"eliminar", "borrar", "quitar",
		"excluir", "remover", "apagar",
		"удалить", "убрать":
		return labelDelete
	case "insert before", "add before", "add above", "insert above",
		"öncesine ekle", "oncesine ekle", "üstüne ekle", "ustune ekle", "başina ekle", "basina ekle", "başına ekle",
		"davor einfügen", "davor einfugen", "vorher einfügen",
		"insérer avant", "inserer avant", "ajouter avant",
		"insertar antes", "agregar antes", "añadir antes",
		"inserir antes", "adicionar antes",
		"вставить до", "добавить перед", "вставить перед":
		return labelInsertBefore
	case "insert after", "add after", "add below", "insert below",
		"sonrasina ekle", "sonrasına ekle", "altina ekle", "altına ekle", "sonuna ekle", "arkasina ekle", "arkasına ekle",
		"danach einfügen", "danach einfugen", "nachher einfügen",
		"insérer après", "inserer apres", "ajouter après", "ajouter apres",
		"insertar después", "insertar despues", "agregar después", "añadir después",
		"inserir depois", "adicionar depois",
		"вставить после", "добавить после":
		return labelInsertAfter
	case "full file", "new file", "create file", "overwrite", "complete file", "write file",
		"tam dosya", "yeni dosya", "dosyanin tamami", "dosyanın tamamı", "tüm dosya", "tum dosya",
		"dosya oluştur", "dosya olustur", "üzerine yaz", "uzerine yaz",
		"neue datei", "vollständige datei", "vollstandige datei", "ganze datei", "datei erstellen", "überschreiben", "uberschreiben",
		"nouveau fichier", "fichier complet", "créer le fichier", "creer le fichier", "écraser", "ecraser",
		"nuevo archivo", "archivo completo", "crear archivo", "sobrescribir",
		"novo arquivo", "arquivo completo", "criar arquivo", "sobrescrever",
		"новый файл", "полный файл", "создать файл", "перезаписать":
		return labelWriteFile
	default:
		return ""
	}
}

func cloneMultiCandidates(paths []string) []string {
	if len(paths) <= 1 {
		return nil
	}
	out := make([]string, len(paths))
	copy(out, paths)
	return out
}

func stringSlicesEqual(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func resolveShortHintAgainstCandidates(hint string, candidates []string) string {
	if hint == "" || strings.Contains(hint, "/") || len(candidates) <= 1 {
		return hint
	}
	var matched string
	for _, cand := range candidates {
		if filepath.Base(filepath.FromSlash(cand)) == hint {
			if matched != "" {
				return hint
			}
			matched = cand
		}
	}
	if matched != "" {
		return matched
	}
	return hint
}

func pickPathCandidates(fragment string, shouldAllowWeak bool) []string {
	var strong []string
	var weak []string
	seenStrong := make(map[string]bool)
	seenWeak := make(map[string]bool)

	addStrong := func(raw string) {
		c := cleanCandidatePath(raw)
		if c != "" && !seenStrong[c] {
			seenStrong[c] = true
			strong = append(strong, c)
		}
	}
	addWeak := func(raw string) {
		c := cleanCandidatePath(raw)
		if c != "" && !seenWeak[c] {
			seenWeak[c] = true
			weak = append(weak, c)
		}
	}

	for _, m := range markdownLinkRE.FindAllStringSubmatch(fragment, -1) {
		if len(m) == 2 && isStrongFilePath(m[1]) {
			addStrong(m[1])
		}
	}
	for _, m := range backtickTokenRE.FindAllStringSubmatch(fragment, -1) {
		if len(m) != 2 {
			continue
		}
		if isStrongFilePath(m[1]) {
			addStrong(m[1])
		} else if shouldAllowWeak && looksLikePath(m[1]) {
			addWeak(m[1])
		}
	}

	plain := backtickTokenRE.ReplaceAllString(fragment, " ")
	for _, tok := range strings.Fields(plain) {
		for _, sub := range strings.Split(tok, ",") {
			for _, part := range strings.Split(sub, "&") {
				cleaned := cleanCandidatePath(strings.Trim(part, "*_"))
				if isStrongFilePath(cleaned) {
					addStrong(cleaned)
				} else if shouldAllowWeak && looksLikePath(cleaned) {
					addWeak(cleaned)
				}
			}
		}
	}

	if len(strong) > 0 {
		return strong
	}
	if shouldAllowWeak {
		return weak
	}
	return nil
}

func stripListAndEmphasis(trimmed string) string {
	s := strings.TrimSpace(trimmed)
	for _, prefix := range []string{"- ", "* ", "• "} {
		if strings.HasPrefix(s, prefix) {
			s = strings.TrimSpace(s[len(prefix):])
			break
		}
	}
	s = stripNumberedPrefix(s)
	s = strings.ReplaceAll(s, "**", "")
	s = strings.ReplaceAll(s, "__", "")
	return strings.TrimSpace(s)
}

func extractBareStrongPath(trimmed string) string {
	cleaned := stripListAndEmphasis(trimmed)
	cleaned = strings.TrimRight(cleaned, ":： \t")
	if idx := strings.LastIndexByte(cleaned, '('); idx > 0 && strings.HasSuffix(cleaned, ")") {
		cleaned = strings.TrimSpace(cleaned[:idx])
	}
	if strings.ContainsAny(cleaned, " \t") {
		return ""
	}
	cand := cleanCandidatePath(cleaned)
	if isStrongFilePath(cand) {
		return cand
	}
	return ""
}

func isPathOnlyConnectorLine(trimmed string) bool {
	stripped := backtickTokenRE.ReplaceAllString(trimmed, " ")
	stripped = strings.ReplaceAll(stripped, "**", " ")
	stripped = strings.ReplaceAll(stripped, "__", " ")
	stripped = strings.TrimSpace(stripped)
	if strings.HasPrefix(stripped, "-") || strings.HasPrefix(stripped, "*") || strings.HasPrefix(stripped, "•") {
		stripped = strings.TrimSpace(stripped[1:])
	}
	stripped = stripNumberedPrefix(stripped)
	for _, tok := range strings.Fields(stripped) {
		clean := strings.Trim(tok, ",:;：()[]&+/")
		if clean == "" || isAllDigits(clean) {
			continue
		}
		switch strings.ToLower(clean) {
		case "and", "ve", "und", "et", "y", "e", "и", "or", "veya", "with", "ile":
			continue
		default:
			return false
		}
	}
	return true
}

func hasShortBacktickPrefix(line, candidate string) bool {
	cleaned := stripListAndEmphasis(line)
	prefix := "`" + candidate + "`"
	if !strings.HasPrefix(cleaned, prefix) {
		return false
	}
	rest := strings.TrimSpace(cleaned[len(prefix):])
	if rest == "" {
		return true
	}
	for _, sep := range []string{":", "：", "—", "–", "- "} {
		if strings.HasPrefix(rest, sep) {
			return true
		}
	}
	return len(strings.Fields(rest)) <= maxHeaderTrailWords
}

func hasLocationDirectivePrefix(norm string) bool {
	for _, prefix := range []string{"in ", "for ", "inside ", "on "} {
		if strings.HasPrefix(norm, prefix) {
			return true
		}
	}
	return strings.Contains(norm, "dosyasinda") || strings.Contains(norm, "icinde")
}

func extractHeadingFilePaths(trimmed string) []string {
	lvl := headingLevel(trimmed)
	if lvl == 0 {
		return nil
	}
	body := strings.TrimSpace(trimmed[lvl:])
	if classifyLabel(body) != "" {
		return nil
	}
	if m := explicitLabelRE.FindStringSubmatch(body); len(m) == 2 {
		if paths := pickPathCandidates(m[1], true); len(paths) > 0 {
			return paths
		}
	}
	if m := actionVerbLineRE.FindStringSubmatch(body); len(m) == 2 {
		if paths := pickPathCandidates(m[1], false); len(paths) > 0 {
			return paths
		}
	}
	return pickPathCandidates(body, false)
}

func extractFilePathsFromLine(line string) ([]string, bool) {
	trimmed := strings.TrimSpace(line)
	if trimmed == "" {
		return nil, false
	}
	if paths := extractHeadingFilePaths(trimmed); len(paths) > 0 {
		return paths, writeFileIntentRE.MatchString(trimmed)
	}
	if classifyLabel(trimmed) != "" {
		return nil, false
	}
	if m := explicitLabelRE.FindStringSubmatch(trimmed); len(m) == 2 {
		if paths := pickPathCandidates(m[1], true); len(paths) > 0 {
			return paths, writeFileIntentRE.MatchString(trimmed)
		}
	}
	if m := actionVerbLineRE.FindStringSubmatch(trimmed); len(m) == 2 {
		if paths := pickPathCandidates(m[1], false); len(paths) > 0 {
			return paths, writeFileIntentRE.MatchString(trimmed)
		}
	}
	if m := bareFileColonRE.FindStringSubmatch(trimmed); len(m) == 2 && looksLikePath(m[1]) {
		return []string{cleanCandidatePath(m[1])}, writeFileIntentRE.MatchString(trimmed)
	}
	if bare := extractBareStrongPath(trimmed); bare != "" {
		return []string{bare}, writeFileIntentRE.MatchString(trimmed)
	}
	if len(trimmed) <= maxDirectiveLineLen {
		stripped := strings.TrimRight(strings.TrimSpace(trimmed), "*_ ")
		if m := markdownLinkRE.FindStringSubmatch(stripped); len(m) == 2 && isStrongFilePath(m[1]) {
			if strings.HasSuffix(stripped, ":") || strings.HasSuffix(stripped, "：") || stripped == m[0] {
				return []string{cleanCandidatePath(m[1])}, writeFileIntentRE.MatchString(trimmed)
			}
		}
		var btStrong []string
		seenBT := make(map[string]bool)
		for _, m := range backtickTokenRE.FindAllStringSubmatch(trimmed, -1) {
			if len(m) == 2 && isStrongFilePath(m[1]) {
				c := cleanCandidatePath(m[1])
				if !seenBT[c] {
					seenBT[c] = true
					btStrong = append(btStrong, c)
				}
			}
		}
		if len(btStrong) == 1 {
			norm := normalizeLabelText(stripListAndEmphasis(trimmed))
			if strings.HasSuffix(trimmed, ":") || strings.HasSuffix(trimmed, "：") ||
				hasShortBacktickPrefix(trimmed, btStrong[0]) ||
				hasLocationDirectivePrefix(norm) {
				return btStrong, writeFileIntentRE.MatchString(trimmed)
			}
		} else if len(btStrong) > 1 {
			if strings.HasSuffix(trimmed, ":") || strings.HasSuffix(trimmed, "：") || isPathOnlyConnectorLine(trimmed) {
				return btStrong, writeFileIntentRE.MatchString(trimmed)
			}
		}
	}
	return nil, false
}

func tokenizeSegments(markdown string) []rawSegment {
	normalized := normalizeText(markdown)
	lines := strings.Split(normalized, "\n")
	var segments []rawSegment
	var textBuffer []string

	flushText := func() {
		if len(textBuffer) == 0 {
			return
		}
		segments = append(segments, rawSegment{Kind: segKindText, Text: strings.Join(textBuffer, "\n")})
		textBuffer = nil
	}

	totalLines := len(lines)
	for i := 0; i < totalLines; {
		trimmed := strings.TrimSpace(lines[i])
		if openChar, openCount, info, isOpen := isFenceOpen(trimmed); isOpen {
			flushText()
			seg, nextIdx := collectFenceSegment(lines, i, fenceStart{openChar: openChar, openCount: openCount, info: info})
			segments = append(segments, seg)
			i = nextIdx
			continue
		}
		if searchMarkerRE.MatchString(trimmed) {
			flushText()
			seg, nextIdx := collectSearchReplaceSegment(lines, i)
			segments = append(segments, seg)
			i = nextIdx
			continue
		}
		textBuffer = append(textBuffer, lines[i])
		i++
	}
	flushText()
	return segments
}

func collectFenceSegment(lines []string, startIdx int, hdr fenceStart) (rawSegment, int) {
	lang, fileHint := parseFenceInfo(hdr.info)
	var bodyLines []string
	isClosed := false
	idx := startIdx + 1
	for idx < len(lines) {
		if isFenceClose(strings.TrimSpace(lines[idx]), hdr.openChar, hdr.openCount) {
			isClosed = true
			idx++
			break
		}
		bodyLines = append(bodyLines, lines[idx])
		idx++
	}
	body := strings.Join(bodyLines, "\n")
	rawBlock := strings.Join(lines[startIdx:idx], "\n")
	if isClosed {
		if srPairs, srFileHint, isSR := parseSearchReplaceBlocks(body); isSR {
			if fileHint == "" {
				fileHint = srFileHint
			}
			return rawSegment{
				Kind:    segKindSearchReplace,
				SRPairs: srPairs,
				Raw:     rawBlock,
				Fence:   fencedBlock{Lang: lang, FileHint: fileHint, Raw: rawBlock},
			}, idx
		}
	}
	return rawSegment{
		Kind: segKindFence,
		Raw:  rawBlock,
		Fence: fencedBlock{
			Lang:     lang,
			FileHint: fileHint,
			Body:     body,
			Raw:      rawBlock,
			Unclosed: !isClosed,
		},
	}, idx
}

func collectSearchReplaceSegment(lines []string, startIdx int) (rawSegment, int) {
	var findLines, replaceLines []string
	isInReplace := false
	isClosed := false
	idx := startIdx + 1
	for idx < len(lines) {
		curTrimmed := strings.TrimSpace(lines[idx])
		if !isInReplace && divideMarkerRE.MatchString(curTrimmed) {
			isInReplace = true
			idx++
			continue
		}
		if isInReplace && replaceEndRE.MatchString(curTrimmed) {
			isClosed = true
			idx++
			break
		}
		if isInReplace {
			replaceLines = append(replaceLines, lines[idx])
		} else {
			findLines = append(findLines, lines[idx])
		}
		idx++
	}
	rawBlock := strings.Join(lines[startIdx:idx], "\n")
	parseErr := ""
	if !isInReplace {
		parseErr = "SEARCH/REPLACE block is missing divider (=======)."
	} else if !isClosed {
		parseErr = "SEARCH/REPLACE block is unclosed (missing >>>>>>> REPLACE)."
	}
	return rawSegment{
		Kind:       segKindSearchReplace,
		SRPairs:    []srPair{{Find: strings.Join(findLines, "\n"), Replace: strings.Join(replaceLines, "\n")}},
		Raw:        rawBlock,
		Fence:      fencedBlock{Raw: rawBlock},
		ParseError: parseErr,
	}, idx
}

func parseSearchReplaceBlocks(body string) (pairs []srPair, commentFileHint string, isMatch bool) {
	lines := strings.Split(body, "\n")
	var findLines, replaceLines []string
	const (
		stateBefore  = 0
		stateSearch  = 1
		stateReplace = 2
	)
	state := stateBefore
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		switch state {
		case stateBefore:
			if searchMarkerRE.MatchString(trimmed) {
				state = stateSearch
				findLines = nil
				replaceLines = nil
				continue
			}
			if trimmed == "" {
				continue
			}
			if len(pairs) == 0 && commentFileHint == "" {
				if hint := extractFileFromCommentLine(line); hint != "" {
					commentFileHint = hint
					continue
				}
			}
			return nil, "", false
		case stateSearch:
			if divideMarkerRE.MatchString(trimmed) {
				state = stateReplace
			} else {
				findLines = append(findLines, line)
			}
		case stateReplace:
			if replaceEndRE.MatchString(trimmed) {
				pairs = append(pairs, srPair{
					Find:    strings.Join(findLines, "\n"),
					Replace: strings.Join(replaceLines, "\n"),
				})
				state = stateBefore
			} else {
				replaceLines = append(replaceLines, line)
			}
		}
	}
	if state != stateBefore || len(pairs) == 0 {
		return nil, "", false
	}
	return pairs, commentFileHint, true
}

func parseDiffHeaderPath(raw, expectedPrefix string) string {
	trimmed := strings.TrimSpace(raw)
	if tabIdx := strings.IndexByte(trimmed, '\t'); tabIdx >= 0 {
		trimmed = trimmed[:tabIdx]
	}
	trimmed = strings.TrimSpace(trimmed)
	if trimmed == diffDevNull {
		return diffDevNull
	}
	if expectedPrefix != "" {
		trimmed = strings.TrimPrefix(trimmed, expectedPrefix)
	}
	return cleanCandidatePath(trimmed)
}

func parseUnifiedDiff(in diffParseInput) []ParsedOp {
	var ops []ParsedOp
	lines := strings.Split(in.body, "\n")
	currentFile := in.fallbackFile
	activeCandidates := cloneMultiCandidates(in.candidateFiles)
	oldPath := ""
	newPath := ""
	oldHeaderLine := ""
	newHeaderLine := ""
	opIndex := in.startIdx

	for i := 0; i < len(lines); {
		line := lines[i]
		if strings.HasPrefix(line, "diff --git ") {
			oldPath = ""
			newPath = ""
			oldHeaderLine = ""
			newHeaderLine = ""
			i++
			continue
		}
		if strings.HasPrefix(line, diffOldFilePrefix) {
			oldPath = parseDiffHeaderPath(strings.TrimPrefix(line, diffOldFilePrefix), "a/")
			newPath = ""
			oldHeaderLine = line
			newHeaderLine = ""
			i++
			continue
		}
		if strings.HasPrefix(line, diffNewFilePrefix) {
			if newHeaderLine != "" {
				oldPath = ""
				oldHeaderLine = ""
			}
			newPath = parseDiffHeaderPath(strings.TrimPrefix(line, diffNewFilePrefix), diffStripPrefix)
			newHeaderLine = line
			if newPath == diffDevNull && oldPath != "" && oldPath != diffDevNull {
				ops = append(ops, ParsedOp{
					Index:       opIndex,
					FilePath:    oldPath,
					Language:    DetectLanguage(oldPath, ""),
					Kind:        OpDeleteFile,
					RawMarkdown: joinLabeledBlock(oldHeaderLine, newHeaderLine),
				})
				opIndex++
			} else if newPath != "" && newPath != diffDevNull {
				currentFile = newPath
				activeCandidates = nil
			}
			i++
			continue
		}
		if !strings.HasPrefix(line, diffHunkPrefix) {
			i++
			continue
		}
		hunkStart := i
		oldRem, newRem, hasCounts := parseDiffHunkCounts(line)
		findBlock, replaceBlock, nextIdx := collectDiffHunk(lines, i+1, oldRem, newRem, hasCounts)
		i = nextIdx
		if newPath == diffDevNull {
			continue
		}
		if findBlock == "" && replaceBlock == "" {
			continue
		}
		headerRaw := joinLabeledBlock(oldHeaderLine, newHeaderLine)
		hunkRaw := joinLabeledBlock(headerRaw, strings.Join(lines[hunkStart:nextIdx], "\n"))
		if oldPath == diffDevNull && currentFile != "" {
			ops = append(ops, ParsedOp{
				Index:       opIndex,
				FilePath:    currentFile,
				Language:    DetectLanguage(currentFile, ""),
				Kind:        OpWriteFile,
				Replace:     replaceBlock,
				RawMarkdown: hunkRaw,
				HasElision:  HasElision(replaceBlock),
			})
			opIndex++
			continue
		}
		ops = append(ops, ParsedOp{
			Index:          opIndex,
			FilePath:       currentFile,
			CandidateFiles: cloneMultiCandidates(activeCandidates),
			Language:       DetectLanguage(currentFile, ""),
			Kind:           OpReplace,
			Find:           findBlock,
			Replace:        replaceBlock,
			RawMarkdown:    hunkRaw,
			HasElision:     HasElision(findBlock) || HasElision(replaceBlock),
		})
		opIndex++
	}
	return ops
}

func parseDiffHunkCounts(header string) (oldRem, newRem int, ok bool) {
	m := diffHunkCountsRE.FindStringSubmatch(header)
	if len(m) != 5 {
		return 0, 0, false
	}
	oldRem = 1
	if m[2] != "" {
		v, err := strconv.Atoi(m[2])
		if err != nil {
			return 0, 0, false
		}
		oldRem = v
	}
	newRem = 1
	if m[4] != "" {
		v, err := strconv.Atoi(m[4])
		if err != nil {
			return 0, 0, false
		}
		newRem = v
	}
	return oldRem, newRem, true
}

func collectDiffHunk(lines []string, startIdx, oldRem, newRem int, hasCounts bool) (findBlock, replaceBlock string, nextIdx int) {
	var findLines, replaceLines []string
	idx := startIdx
	for idx < len(lines) {
		line := lines[idx]
		if strings.HasPrefix(line, diffHunkPrefix) ||
			strings.HasPrefix(line, "diff --git ") ||
			strings.HasPrefix(line, "index ") {
			break
		}
		if (!hasCounts || (oldRem <= 0 && newRem <= 0)) &&
			(strings.HasPrefix(line, diffOldFilePrefix) || strings.HasPrefix(line, diffNewFilePrefix)) {
			break
		}
		if hasCounts && oldRem <= 0 && newRem <= 0 &&
			!strings.HasPrefix(line, "-") &&
			!strings.HasPrefix(line, "+") &&
			!strings.HasPrefix(line, " ") &&
			line != diffNoNewlineMeta {
			if line != "" || !hasPendingDiffChangesInHunk(lines, idx+1) {
				break
			}
		}
		switch {
		case strings.HasPrefix(line, "-"):
			findLines = append(findLines, line[1:])
			if hasCounts {
				oldRem--
			}
		case strings.HasPrefix(line, "+"):
			replaceLines = append(replaceLines, line[1:])
			if hasCounts {
				newRem--
			}
		case strings.HasPrefix(line, " "):
			findLines = append(findLines, line[1:])
			replaceLines = append(replaceLines, line[1:])
			if hasCounts {
				oldRem--
				newRem--
			}
		case line == diffNoNewlineMeta:
			// Ignore git no-newline marker.
		default:
			findLines = append(findLines, line)
			replaceLines = append(replaceLines, line)
			if hasCounts {
				oldRem--
				newRem--
			}
		}
		idx++
	}
	return strings.Join(findLines, "\n"), strings.Join(replaceLines, "\n"), idx
}

func hasPendingDiffChangesInHunk(lines []string, startIdx int) bool {
	for i := startIdx; i < len(lines); i++ {
		ln := lines[i]
		if strings.HasPrefix(ln, diffHunkPrefix) ||
			strings.HasPrefix(ln, "diff --git ") ||
			strings.HasPrefix(ln, "index ") ||
			strings.HasPrefix(ln, diffOldFilePrefix) ||
			strings.HasPrefix(ln, diffNewFilePrefix) {
			return false
		}
		if strings.HasPrefix(ln, "+") || strings.HasPrefix(ln, "-") {
			return true
		}
		if ln != "" && !strings.HasPrefix(ln, " ") && ln != diffNoNewlineMeta {
			return false
		}
	}
	return false
}
