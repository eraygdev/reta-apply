package apply

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
)

const (
	utf8BOM          = "\xef\xbb\xbf"
	binaryProbeLimit = 4096
	privateFilePerm  = 0o600
	loopbackHost     = "127.0.0.1"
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

type pathCheckRequest struct {
	root             string
	rawPath          string
	shouldAllowAbs   bool
	shouldAllowEqual bool
}

func warnf(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "Warning: "+format+"\n", args...)
}

func infof(format string, args ...any) {
	fmt.Printf(format+"\n", args...)
}

func readJSONFile(path string, dst any) (bool, error) {
	rawBytes, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return false, nil
		}
		return false, fmt.Errorf("reading %s: %w", path, err)
	}
	if len(bytes.TrimSpace(rawBytes)) == 0 {
		return false, nil
	}
	if err := json.Unmarshal(rawBytes, dst); err != nil {
		return true, fmt.Errorf("parsing %s: %w", path, err)
	}
	return true, nil
}

func writePrivateJSON(path string, value any) error {
	encoded, err := json.Marshal(value)
	if err != nil {
		return fmt.Errorf("encoding %s: %w", filepath.Base(path), err)
	}
	return writePrivateFile(path, encoded)
}

func writeFileWithDir(path string, content []byte, perm os.FileMode) error {
	if perm == 0 {
		perm = defaultFilePerm
	}
	dir := filepath.Dir(path)
	if dir != "" && dir != "." {
		if err := os.MkdirAll(dir, defaultDirPerm); err != nil {
			return fmt.Errorf("creating directory for %s: %w", path, err)
		}
	}
	tmp, err := os.CreateTemp(dir, ".reta-apply-*")
	if err != nil {
		return fmt.Errorf("creating temp file for %s: %w", path, err)
	}
	tmpName := tmp.Name()
	cleanup := func() {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
	}
	if _, err := tmp.Write(content); err != nil {
		cleanup()
		return fmt.Errorf("writing %s: %w", path, err)
	}
	if err := tmp.Chmod(perm); err != nil {
		cleanup()
		return fmt.Errorf("setting permissions on %s: %w", path, err)
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return fmt.Errorf("closing %s: %w", path, err)
	}
	if err := os.Rename(tmpName, path); err != nil {
		_ = os.Remove(tmpName)
		return fmt.Errorf("replacing %s: %w", path, err)
	}
	return nil
}

func writeFileWithMode(path string, content []byte, mode os.FileMode) error {
	if mode == 0 {
		mode = defaultFilePerm
	}
	if err := writeFileWithDir(path, content, mode); err != nil {
		return err
	}
	if err := os.Chmod(path, mode); err != nil {
		return fmt.Errorf("setting permissions on %s: %w", path, err)
	}
	return nil
}

func writePrivateFile(path string, content []byte) error {
	return writeFileWithMode(path, content, privateFilePerm)
}

func resolvePathWithinRoot(req pathCheckRequest) (resolvedRoot, absPath, relPosix string, err error) {
	resolvedRoot = resolveAbs(req.root)
	candidate := filepath.Clean(req.rawPath)
	if !req.shouldAllowAbs && (filepath.IsAbs(candidate) || strings.HasPrefix(candidate, string(filepath.Separator))) {
		return "", "", "", fmt.Errorf("path '%s' escapes project root", req.rawPath)
	}
	if !req.shouldAllowAbs || !filepath.IsAbs(candidate) {
		candidate = filepath.Clean(filepath.Join(resolvedRoot, candidate))
	}
	resolvedTarget, symErr := resolveExistingAncestor(candidate)
	if symErr != nil {
		return "", "", "", fmt.Errorf("resolving path '%s': %w", req.rawPath, symErr)
	}
	if !isWithinDir(resolvedRoot, resolvedTarget, req.shouldAllowEqual) {
		return "", "", "", fmt.Errorf("path '%s' escapes project root", req.rawPath)
	}
	relPath, relErr := filepath.Rel(resolvedRoot, resolvedTarget)
	if relErr != nil {
		return "", "", "", fmt.Errorf("computing relative path for %s: %w", resolvedTarget, relErr)
	}
	return resolvedRoot, resolvedTarget, filepath.ToSlash(relPath), nil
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

const maxSymlinkHops = 40

func resolveExistingAncestor(absPath string) (string, error) {
	cur := absPath
	var tail []string
	hops := 0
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
		// Resolve dangling symlink targets before root check.
		if info, lErr := os.Lstat(cur); lErr == nil && info.Mode()&os.ModeSymlink != 0 {
			hops++
			if hops > maxSymlinkHops {
				return "", fmt.Errorf("too many levels of symbolic links")
			}
			target, readErr := os.Readlink(cur)
			if readErr != nil {
				return "", readErr
			}
			if !filepath.IsAbs(target) {
				target = filepath.Join(filepath.Dir(cur), target)
			}
			cur = filepath.Clean(target)
			continue
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			for i := len(tail) - 1; i >= 0; i-- {
				cur = filepath.Join(cur, tail[i])
			}
			return cur, nil
		}
		tail = append(tail, filepath.Base(cur))
		cur = parent
	}
}

func buildLocalURL(port int, routePath, token string) string {
	if !strings.HasPrefix(routePath, "/") {
		routePath = "/" + routePath
	}
	return fmt.Sprintf("http://%s:%d%s?token=%s", loopbackHost, port, routePath, url.QueryEscape(token))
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
