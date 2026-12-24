package ingest

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// Paths are the input locations. Zero values are filled by DefaultPaths.
type Paths struct {
	Home      string // used to show paths as ~/...
	ClaudeDir string // $CLAUDE_CONFIG_DIR or ~/.claude
	CodexDir  string // $CODEX_HOME or ~/.codex

	ExtraClaude []string // more folders like ClaudeDir, from sources.json
	ExtraCodex  []string // more folders like CodexDir, from sources.json
	Err         error    // sources.json exists but cannot be used
}

// SourcesPath is ~/.local/share/nanaoki/sources.json (NANAOKI_SOURCES sets another path). It lists more
// folders to read, for tools that run agents with their own config folders. Example:
//
//	{"claude": ["~/.claude", "~/.meh/accounts/claude*"], "codex": ["~/.codex", "~/.meh/accounts/codex*"]}
func SourcesPath(home string) string {
	if v := os.Getenv("NANAOKI_SOURCES"); v != "" {
		return v
	}
	return filepath.Join(home, ".local", "share", "nanaoki", "sources.json")
}

func (p *Paths) loadSources(path string) error {
	b, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	var src struct{ Claude, Codex []string }
	if err := json.Unmarshal(b, &src); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	expand := func(patterns []string) ([]string, error) {
		var out []string
		for _, pat := range patterns {
			if rest, ok := strings.CutPrefix(pat, "~/"); ok {
				pat = filepath.Join(p.Home, rest)
			}
			if !filepath.IsAbs(pat) {
				return nil, fmt.Errorf("%s: %q must start with ~/ or /", path, pat)
			}
			m, err := filepath.Glob(pat)
			if err != nil {
				return nil, fmt.Errorf("%s: %q: %w", path, pat, err)
			}
			out = append(out, m...)
		}
		return out, nil
	}
	if p.ExtraClaude, err = expand(src.Claude); err != nil {
		return err
	}
	p.ExtraCodex, err = expand(src.Codex)
	return err
}

func uniqueDirs(first string, more []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, d := range append([]string{first}, more...) {
		real, err := filepath.EvalSymlinks(d)
		if err != nil {
			real = filepath.Clean(d)
		}
		if !seen[real] {
			seen[real] = true
			out = append(out, d)
		}
	}
	return out
}

func (p Paths) claudeDirs() []string { return uniqueDirs(p.ClaudeDir, p.ExtraClaude) }
func (p Paths) codexDirs() []string  { return uniqueDirs(p.CodexDir, p.ExtraCodex) }

// DefaultPaths respects CLAUDE_CONFIG_DIR, CODEX_HOME and sources.json.
func DefaultPaths() Paths {
	home, _ := os.UserHomeDir()
	p := Paths{Home: home, ClaudeDir: filepath.Join(home, ".claude"), CodexDir: filepath.Join(home, ".codex")}
	if v := os.Getenv("CLAUDE_CONFIG_DIR"); v != "" {
		p.ClaudeDir = v
	}
	if v := os.Getenv("CODEX_HOME"); v != "" {
		p.CodexDir = v
	}
	p.Err = p.loadSources(SourcesPath(home))
	return p
}

// Rel shows a path with the home folder as ~.
func (p Paths) Rel(path string) string {
	if p.Home != "" && strings.HasPrefix(path, p.Home) {
		return "~" + path[len(p.Home):]
	}
	return path
}

type SrcFile struct {
	Path  string
	Kind  string // "claude" or "codex"
	Size  int64
	Mtime int64 // ns
}

func hidden(name string) bool { return strings.HasPrefix(name, ".") }

// Discover lists the files the Python reference globs:
// codex sessions/**/*.jsonl[.zst], archived_sessions/*.jsonl*, claude projects/*/*.jsonl and projects/*/*/subagents/*.jsonl.
// Hidden files and folders are skipped, like Python glob.
func Discover(p Paths) []SrcFile {
	var out []SrcFile
	add := func(path, kind string) {
		st, err := os.Stat(path)
		if err != nil || !st.Mode().IsRegular() {
			return
		}
		out = append(out, SrcFile{Path: path, Kind: kind, Size: st.Size(), Mtime: st.ModTime().UnixNano()})
	}
	for _, dir := range p.codexDirs() {
		sess := filepath.Join(dir, "sessions")
		_ = filepath.WalkDir(sess, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			if path != sess && hidden(d.Name()) {
				if d.IsDir() {
					return filepath.SkipDir
				}
				return nil
			}
			if !d.IsDir() && (strings.HasSuffix(d.Name(), ".jsonl") || strings.HasSuffix(d.Name(), ".jsonl.zst")) {
				add(path, "codex")
			}
			return nil
		})
		if ents, err := os.ReadDir(filepath.Join(dir, "archived_sessions")); err == nil {
			for _, e := range ents {
				if !hidden(e.Name()) && strings.Contains(e.Name(), ".jsonl") {
					add(filepath.Join(dir, "archived_sessions", e.Name()), "codex")
				}
			}
		}
	}
	for _, dir := range p.claudeDirs() {
		proj := filepath.Join(dir, "projects")
		for _, pat := range []string{"*/*.jsonl", "*/*/subagents/*.jsonl"} {
			m, _ := filepath.Glob(filepath.Join(proj, pat))
			for _, f := range m {
				rel, _ := filepath.Rel(proj, f)
				skip := false
				for _, part := range strings.Split(rel, string(filepath.Separator)) {
					if hidden(part) {
						skip = true
					}
				}
				if !skip {
					add(f, "claude")
				}
			}
		}
	}
	// Big files first (better balance), then path for a stable order.
	sort.Slice(out, func(i, j int) bool {
		if out[i].Size != out[j].Size {
			return out[i].Size > out[j].Size
		}
		return out[i].Path < out[j].Path
	})
	return out
}
