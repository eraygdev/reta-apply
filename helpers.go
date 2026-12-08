package apply

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

const (
	utf8BOM          = "\xef\xbb\xbf"
	binaryProbeLimit = 4096
	privateFilePerm  = 0o600
)

var envTemplateFiles = map[string]bool{
	".env.example":  true,
	".env.sample":   true,
	".env.template": true,
}

var extLanguageMap = map[string]string{
	".py": "python", ".pyi": "python",
	".js": "javascript", ".jsx": "jsx", ".mjs": "javascript", ".cjs": "javascript",
	".ts": "typescript", ".tsx": "tsx",
	".vue": "vue", ".svelte": "svelte", ".astro": "astro",
	".go": "go", ".rs": "rust", ".java": "java",
	".kt": "kotlin", ".kts": "kotlin", ".scala": "scala", ".groovy": "groovy",
	".rb": "ruby", ".php": "php", ".cs": "csharp", ".fs": "fsharp", ".vb": "vbnet",
	".swift": "swift", ".m": "objectivec", ".mm": "objectivec",
	".c": "c", ".h": "c", ".cpp": "cpp", ".hpp": "cpp", ".cc": "cpp", ".cxx": "cpp", ".hxx": "cpp", ".hh": "cpp",
	".lua": "lua", ".pl": "perl", ".r": "r", ".R": "r", ".jl": "julia", ".dart": "dart",
	".ex": "elixir", ".exs": "elixir", ".erl": "erlang",
	".sh": "bash", ".bash": "bash", ".zsh": "bash", ".fish": "fish", ".ps1": "powershell", ".psm1": "powershell",
	".html": "html", ".htm": "html", ".xhtml": "html",
	".css": "css", ".scss": "scss", ".sass": "sass", ".less": "less",
	".json": "json", ".jsonc": "jsonc", ".json5": "json5",
	".yml": "yaml", ".yaml": "yaml", ".toml": "toml",
	".ini": "ini", ".cfg": "ini", ".conf": "nginx", ".config": "xml", ".properties": "properties",
	".xml": "xml", ".plist": "xml",
	".mk": "makefile", ".mak": "makefile", ".cmake": "cmake", ".gradle": "groovy",
	".md": "markdown", ".markdown": "markdown", ".mdx": "mdx",
	".rst": "rst", ".adoc": "asciidoc", ".asciidoc": "asciidoc",
	".sql": "sql", ".graphql": "graphql", ".gql": "graphql", ".proto": "protobuf", ".prisma": "prisma",
	".service": "ini", ".socket": "ini", ".timer": "ini", ".target": "ini", ".mount": "ini",
}

var specialFileLanguageMap = map[string]string{
	"Dockerfile":          "dockerfile",
	"Containerfile":       "dockerfile",
	"Makefile":            "makefile",
	"makefile":            "makefile",
	"GNUmakefile":         "makefile",
	"Justfile":            "makefile",
	"justfile":            "makefile",
	"docker-compose.yml":  "yaml",
	"docker-compose.yaml": "yaml",
	"compose.yml":         "yaml",
	"compose.yaml":        "yaml",
	".env.example":        "bash",
	".env.sample":         "bash",
	".env.template":       "bash",
	".gitignore":          "bash",
	".exportignore":       "bash",
	".dockerignore":       "bash",
	".editorconfig":       "bash",
	".nvmrc":              "bash",
	".python-version":     "bash",
	".ruby-version":       "bash",
	".node-version":       "bash",
	".tool-versions":      "bash",
}

func detectLanguageByPath(filePath, fallbackLang, defaultLang string) string {
	base := filepath.Base(filePath)
	if lang, ok := specialFileLanguageMap[base]; ok {
		return lang
	}
	ext := filepath.Ext(base)
	if lang, ok := extLanguageMap[ext]; ok {
		return lang
	}
	if lang, ok := extLanguageMap[strings.ToLower(ext)]; ok {
		return lang
	}
	clean := strings.ToLower(strings.TrimSpace(fallbackLang))
	if clean != "" {
		return clean
	}
	return defaultLang
}

func isEnvSecretFile(name string) bool {
	if name == ".env" {
		return true
	}
	return strings.HasPrefix(name, ".env.") && !envTemplateFiles[name]
}

func isBinaryBytes(rawBytes []byte) bool {
	limit := len(rawBytes)
	if limit > binaryProbeLimit {
		limit = binaryProbeLimit
	}
	return bytes.IndexByte(rawBytes[:limit], 0) >= 0
}

func normalizeText(raw string) string {
	cleaned := strings.TrimPrefix(raw, utf8BOM)
	return strings.ReplaceAll(cleaned, "\r\n", "\n")
}

func writeFileWithDir(path string, content []byte, perm os.FileMode) error {
	if dir := filepath.Dir(path); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, defaultDirPerm); err != nil {
			return fmt.Errorf("creating directory for %s: %w", path, err)
		}
	}
	if err := os.WriteFile(path, content, perm); err != nil {
		return fmt.Errorf("writing %s: %w", path, err)
	}
	return nil
}

func writePrivateFile(path string, content []byte) error {
	if err := writeFileWithDir(path, content, privateFilePerm); err != nil {
		return err
	}
	if err := os.Chmod(path, privateFilePerm); err != nil {
		return fmt.Errorf("setting permissions on %s: %w", path, err)
	}
	return nil
}

func homeDir() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("resolving home directory: %w", err)
	}
	return home, nil
}

func resolveAbs(rawPath string) string {
	abs, err := filepath.Abs(rawPath)
	if err != nil {
		abs = filepath.Clean(rawPath)
	}
	if resolved, err := filepath.EvalSymlinks(abs); err == nil {
		return resolved
	}
	return abs
}

func isWithinDir(parent, child string, shouldAllowEqual bool) bool {
	if parent == "" || child == "" {
		return false
	}
	cleanParent := filepath.Clean(parent)
	cleanChild := filepath.Clean(child)
	rel, err := filepath.Rel(cleanParent, cleanChild)
	if err != nil {
		return false
	}
	if rel == "." {
		return shouldAllowEqual
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func resolveExistingAncestor(absPath string) (string, error) {
	cur := absPath
	var tail []string
	for {
		resolved, err := filepath.EvalSymlinks(cur)
		if err == nil {
			for i := len(tail) - 1; i >= 0; i-- {
				resolved = filepath.Join(resolved, tail[i])
			}
			return resolved, nil
		}
		if !os.IsNotExist(err) {
			return "", err
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return absPath, nil
		}
		tail = append(tail, filepath.Base(cur))
		cur = parent
	}
}

func displayPath(rawPath string) string {
	home, err := homeDir()
	if err != nil {
		return rawPath
	}
	cleanPath := filepath.Clean(rawPath)
	candidates := []string{filepath.Clean(home)}
	if resolvedHome := resolveAbs(home); resolvedHome != candidates[0] {
		candidates = append(candidates, resolvedHome)
	}
	for _, candidate := range candidates {
		if cleanPath == candidate {
			return "~"
		}
		prefix := candidate + string(filepath.Separator)
		if strings.HasPrefix(cleanPath, prefix) {
			return "~/" + filepath.ToSlash(strings.TrimPrefix(cleanPath, prefix))
		}
	}
	return cleanPath
}
