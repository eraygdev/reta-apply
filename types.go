package apply

// OpKind defines edit operation type.
type OpKind string

const (
	OpReplace      OpKind = "replace"
	OpReplaceAll   OpKind = "replace_all"
	OpDelete       OpKind = "delete"
	OpInsertBefore OpKind = "insert_before"
	OpInsertAfter  OpKind = "insert_after"
	OpWriteFile    OpKind = "write_file"
	OpDeleteFile   OpKind = "delete_file"
)

// Tier groups match confidence levels.
type Tier string

const (
	TierGreen  Tier = "green"
	TierYellow Tier = "yellow"
	TierBlue   Tier = "blue"
	TierRed    Tier = "red"
)

// MatchMethod identifies snippet match strategy.
type MatchMethod string

const (
	MethodExact          MatchMethod = "exact"
	MethodIndent         MatchMethod = "indent"
	MethodTokenFormat    MatchMethod = "token_format"
	MethodCodeTokens     MatchMethod = "code_tokens"
	MethodFuzzy          MatchMethod = "fuzzy"
	MethodAlreadyApplied MatchMethod = "already_applied"
	MethodNone           MatchMethod = "none"
	MethodNewFile        MatchMethod = "new_file"
	MethodFullFile       MatchMethod = "full_file"
	MethodDeleteFile     MatchMethod = "delete_file"
)

const (
	DiffEqual   = "equal"
	DiffDelete  = "del"
	DiffAdd     = "add"
	DiffContext = "context"
)

// ParsedOp holds parsed markdown edit.
type ParsedOp struct {
	Index          int      `json:"index"`
	FilePath       string   `json:"file_path"`
	CandidateFiles []string `json:"candidate_files,omitempty"`
	Language       string   `json:"language"`
	Kind           OpKind   `json:"kind"`
	Find           string   `json:"find"`
	Replace        string   `json:"replace"`
	RawMarkdown    string   `json:"raw_markdown,omitempty"`
	ScopeHint      string   `json:"scope_hint,omitempty"`
	HasElision     bool     `json:"has_elision"`
	IsInferred     bool     `json:"is_inferred"`
	ParseError     string   `json:"parse_error,omitempty"`
	Warnings       []string `json:"warnings,omitempty"`
}

// MatchCandidate represents one candidate location.
type MatchCandidate struct {
	StartByte     int         `json:"start_byte"`
	EndByte       int         `json:"end_byte"`
	StartLine     int         `json:"start_line"`
	EndLine       int         `json:"end_line"`
	Score         int         `json:"score"`
	Method        MatchMethod `json:"method"`
	MatchedText   string      `json:"matched_text"`
	ReplaceText   string      `json:"replace_text"`
	ScopeName     string      `json:"scope_name,omitempty"`
	Diff          []DiffLine  `json:"diff"`
	ContextBefore []DiffLine  `json:"context_before,omitempty"`
	ContextAfter  []DiffLine  `json:"context_after,omitempty"`
}

// DiffLine represents one diff line.
type DiffLine struct {
	Type    string `json:"type"`
	OldLine int    `json:"old_line,omitempty"`
	NewLine int    `json:"new_line,omitempty"`
	Text    string `json:"text"`
}

// AnalyzedOp holds workspace-resolved edit analysis.
type AnalyzedOp struct {
	ID          string           `json:"id"`
	Index       int              `json:"index"`
	FilePath    string           `json:"file_path"`
	AbsPath     string           `json:"abs_path"`
	FileExists  bool             `json:"file_exists"`
	Language    string           `json:"language"`
	Kind        OpKind           `json:"kind"`
	Tier        Tier             `json:"tier"`
	Score       int              `json:"score"`
	Method      MatchMethod      `json:"method"`
	Reason      string           `json:"reason"`
	Find        string           `json:"find"`
	Replace     string           `json:"replace"`
	RawMarkdown string           `json:"raw_markdown,omitempty"`
	ScopeHint   string           `json:"scope_hint,omitempty"`
	HasElision  bool             `json:"has_elision"`
	Blocked     bool             `json:"blocked"`
	CanApply    bool             `json:"can_apply"`
	SelectedIdx int              `json:"selected_idx"`
	DependsOn   []string         `json:"depends_on,omitempty"`
	Candidates  []MatchCandidate `json:"candidates"`
	Warnings    []string         `json:"warnings,omitempty"`
}

// AnalyzeSummary counts edits per tier.
type AnalyzeSummary struct {
	Total  int `json:"total"`
	Green  int `json:"green"`
	Yellow int `json:"yellow"`
	Blue   int `json:"blue"`
	Red    int `json:"red"`
}

// AnalyzeResult holds full workspace analysis.
type AnalyzeResult struct {
	Root       string         `json:"root"`
	Editor     string         `json:"editor"`
	HasUndo    bool           `json:"has_undo"`
	HasRedo    bool           `json:"has_redo"`
	Operations []AnalyzedOp   `json:"operations"`
	Summary    AnalyzeSummary `json:"summary"`
}
