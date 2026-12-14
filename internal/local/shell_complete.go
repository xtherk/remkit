package local

import (
	"context"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"

	"remkit/internal/protocol"
)

const (
	completeRPCTimeout = 2 * time.Second
	completeCacheTTL   = 5 * time.Second
	completeMaxEntries = 1000
)

type lsFunc func(ctx context.Context, p protocol.LsParams) (*protocol.LsResult, error)

type builtinSpec struct {
	name          string
	appendSpace   bool
	argMode       completeArgMode
}

type completeArgMode int

const (
	argModePaths completeArgMode = iota
	argModeDirsOnly
	argModeNone
)

var shellBuiltins = []builtinSpec{
	{name: ":clear", appendSpace: false, argMode: argModeNone},
	{name: ":exit", appendSpace: false, argMode: argModeNone},
	{name: ":glob", appendSpace: true, argMode: argModeNone},
	{name: ":grep", appendSpace: true, argMode: argModeNone},
	{name: ":help", appendSpace: false, argMode: argModeNone},
	{name: ":info", appendSpace: false, argMode: argModeNone},
	{name: ":ls", appendSpace: false, argMode: argModePaths},
	{name: ":projects", appendSpace: false, argMode: argModeNone},
	{name: ":pwd", appendSpace: false, argMode: argModeNone},
	{name: ":quit", appendSpace: false, argMode: argModeNone},
	{name: ":read", appendSpace: true, argMode: argModePaths},
	{name: "cd", appendSpace: true, argMode: argModeDirsOnly},
	{name: "clear", appendSpace: false, argMode: argModeNone},
	{name: "cls", appendSpace: false, argMode: argModeNone},
	{name: "exit", appendSpace: false, argMode: argModeNone},
	{name: "quit", appendSpace: false, argMode: argModeNone},
}

var builtinArgModes = func() map[string]completeArgMode {
	m := make(map[string]completeArgMode, len(shellBuiltins))
	for _, b := range shellBuiltins {
		m[b.name] = b.argMode
	}
	return m
}()

type lsCacheEntry struct {
	entries   []protocol.FileEntry
	fetchedAt time.Time
}

// shellCompleter implements readline.AutoCompleter for remkit's interactive shell.
// It completes built-in commands at the start of a line and remote files/directories
// via the agent's fs.ls RPC for path arguments.
type shellCompleter struct {
	ctx      context.Context
	scope    protocol.ScopeParams
	remoteOS string
	ls       lsFunc

	mu    sync.Mutex
	cwd   string
	cache map[string]lsCacheEntry
}

func newShellCompleter(ctx context.Context, scope protocol.ScopeParams, remoteOS, cwd string, ls lsFunc) *shellCompleter {
	return &shellCompleter{
		ctx:      ctx,
		scope:    scope,
		remoteOS: strings.ToLower(strings.TrimSpace(remoteOS)),
		ls:       ls,
		cwd:      cwd,
		cache:    make(map[string]lsCacheEntry),
	}
}

func (sc *shellCompleter) SetCwd(cwd string) {
	sc.mu.Lock()
	sc.cwd = cwd
	sc.cache = make(map[string]lsCacheEntry)
	sc.mu.Unlock()
}

func (sc *shellCompleter) Invalidate() {
	sc.mu.Lock()
	sc.cache = make(map[string]lsCacheEntry)
	sc.mu.Unlock()
}

// Do implements readline.AutoCompleter.
func (sc *shellCompleter) Do(line []rune, pos int) ([][]rune, int) {
	if pos < 0 {
		pos = 0
	}
	if pos > len(line) {
		pos = len(line)
	}
	before := string(line[:pos])
	ctxTok := parseCompletionContext(before)

	if ctxTok.isFirstToken {
		// If the first token looks like a path (e.g. ./script.sh or bin/foo), complete remote paths.
		if strings.ContainsAny(ctxTok.token, `/\`) {
			return sc.completePath(ctxTok.token, ctxTok.quote, false)
		}
		return sc.completeBuiltin(ctxTok.token)
	}

	mode := argModePaths
	if m, ok := builtinArgModes[ctxTok.command]; ok {
		mode = m
	}
	if mode == argModeNone {
		return nil, 0
	}
	return sc.completePath(ctxTok.token, ctxTok.quote, mode == argModeDirsOnly)
}

func (sc *shellCompleter) completeBuiltin(prefix string) ([][]rune, int) {
	prefixRunes := []rune(prefix)
	type match struct {
		suffix      string
		appendSpace bool
	}
	var matches []match
	for _, b := range shellBuiltins {
		if strings.HasPrefix(b.name, prefix) {
			nameRunes := []rune(b.name)
			matches = append(matches, match{
				suffix:      string(nameRunes[len(prefixRunes):]),
				appendSpace: b.appendSpace,
			})
		}
	}
	if len(matches) == 0 {
		return nil, 0
	}
	out := make([][]rune, len(matches))
	for i, m := range matches {
		s := m.suffix
		if len(matches) == 1 && m.appendSpace {
			s += " "
		}
		out[i] = []rune(s)
	}
	return out, len(prefixRunes)
}

func (sc *shellCompleter) completePath(token string, quote rune, dirsOnly bool) ([][]rune, int) {
	if sc.ls == nil {
		return nil, 0
	}

	dir, base, sep := splitPathPrefix(token)
	baseRunes := []rune(base)

	// Conveniently complete "." -> "./" or ".." -> "../" when no hidden entries override it.
	if base == ".." {
		return [][]rune{[]rune(string(sep))}, len(baseRunes)
	}

	entries, err := sc.listDir(dir)
	if err != nil {
		return nil, 0
	}

	showHidden := strings.HasPrefix(base, ".")
	caseInsensitive := sc.remoteOS == "windows"

	type candidate struct {
		name  string
		isDir bool
	}
	var exactMatches []candidate
	var foldMatches []candidate

	for _, e := range entries {
		if dirsOnly && !e.IsDir {
			continue
		}
		if !showHidden && strings.HasPrefix(e.Name, ".") {
			continue
		}
		nameRunes := []rune(e.Name)
		if len(nameRunes) < len(baseRunes) {
			continue
		}
		head := string(nameRunes[:len(baseRunes)])
		if head == base {
			exactMatches = append(exactMatches, candidate{name: e.Name, isDir: e.IsDir})
		} else if caseInsensitive && strings.EqualFold(head, base) {
			foldMatches = append(foldMatches, candidate{name: e.Name, isDir: e.IsDir})
		}
	}

	chosen := exactMatches
	if len(chosen) == 0 && caseInsensitive {
		chosen = foldMatches
	}
	if len(chosen) == 0 {
		if base == "." {
			return [][]rune{[]rune(string(sep))}, len(baseRunes)
		}
		return nil, 0
	}

	sort.Slice(chosen, func(i, j int) bool {
		return chosen[i].name < chosen[j].name
	})

	out := make([][]rune, len(chosen))
	for i, c := range chosen {
		nameRunes := []rune(c.name)
		suffix := string(nameRunes[len(baseRunes):])
		if c.isDir {
			suffix += string(sep)
		} else if len(chosen) == 1 && quote != 0 {
			suffix += string(quote)
		}
		out[i] = []rune(suffix)
	}
	return out, len(baseRunes)
}

func (sc *shellCompleter) listDir(dir string) ([]protocol.FileEntry, error) {
	sc.mu.Lock()
	cwd := sc.cwd
	key := cwd + "\x00" + dir
	if cached, ok := sc.cache[key]; ok && time.Since(cached.fetchedAt) < completeCacheTTL {
		entries := cached.entries
		sc.mu.Unlock()
		return entries, nil
	}
	sc.mu.Unlock()

	callCtx, cancel := context.WithTimeout(sc.ctx, completeRPCTimeout)
	defer cancel()

	res, err := sc.ls(callCtx, protocol.LsParams{
		ScopeParams: sc.scope,
		Path:        dir,
		ShowHidden:  true,
		MaxEntries:  completeMaxEntries,
	})
	if err != nil {
		return nil, err
	}

	sc.mu.Lock()
	// Only cache if cwd did not change during the RPC.
	if sc.cwd == cwd {
		sc.cache[key] = lsCacheEntry{
			entries:   res.Entries,
			fetchedAt: time.Now(),
		}
	}
	sc.mu.Unlock()

	return res.Entries, nil
}

type completionContext struct {
	isFirstToken bool
	command      string
	token        string
	quote        rune
}

// parseCompletionContext inspects the text before the cursor and returns the
// active command (if any), whether the cursor is on the first token of a command,
// the unquoted current token text, and any open quote character (' or ").
func parseCompletionContext(before string) completionContext {
	var (
		tokens       []string
		cur          strings.Builder
		inToken      bool
		openQuote    rune
		segmentStart = true
	)

	for _, r := range before {
		if openQuote != 0 {
			if r == openQuote {
				openQuote = 0
			} else {
				cur.WriteRune(r)
			}
			continue
		}

		switch {
		case r == '"' || r == '\'':
			openQuote = r
			inToken = true
		case unicode.IsSpace(r):
			if inToken {
				tokens = append(tokens, cur.String())
				cur.Reset()
				inToken = false
				segmentStart = false
			}
		case r == ';' || r == '|' || r == '&':
			// Start a new shell command segment after ;, |, &&, ||.
			tokens = nil
			cur.Reset()
			inToken = false
			segmentStart = true
		case r == '>' || r == '<':
			// Redirection target is always a path argument.
			if inToken {
				tokens = append(tokens, cur.String())
				cur.Reset()
				inToken = false
			}
			if len(tokens) == 0 {
				tokens = append(tokens, string(r))
			}
			segmentStart = false
		default:
			cur.WriteRune(r)
			inToken = true
		}
	}

	if len(tokens) == 0 && (segmentStart || inToken) {
		return completionContext{
			isFirstToken: true,
			token:        cur.String(),
			quote:        openQuote,
		}
	}
	cmd := ""
	if len(tokens) > 0 {
		cmd = tokens[0]
	}
	return completionContext{
		isFirstToken: false,
		command:      cmd,
		token:        cur.String(),
		quote:        openQuote,
	}
}

// splitPathPrefix splits a partial path token into (directory to list, basename prefix, preferred separator).
func splitPathPrefix(token string) (dir string, base string, sep byte) {
	sep = '/'
	lastSlash := strings.LastIndexByte(token, '/')
	lastBack := strings.LastIndexByte(token, '\\')
	idx := lastSlash
	if lastBack > idx {
		idx = lastBack
		sep = '\\'
	}
	if idx < 0 {
		return "", token, sep
	}
	base = token[idx+1:]
	if idx == 0 {
		// Root path like "/" or "\"
		return token[:1], base, sep
	}
	if idx == 2 && len(token) >= 3 && token[1] == ':' {
		// Windows drive root like "C:/" or "C:\"
		return token[:3], base, sep
	}
	return token[:idx], base, sep
}

// unquotePathArg removes matching surrounding single or double quotes from a built-in path argument.
func unquotePathArg(s string) string {
	s = strings.TrimSpace(s)
	if len(s) >= 2 {
		if (s[0] == '"' && s[len(s)-1] == '"') || (s[0] == '\'' && s[len(s)-1] == '\'') {
			return s[1 : len(s)-1]
		}
	}
	return s
}
