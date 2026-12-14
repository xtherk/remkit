package local

import (
	"context"
	"os"
	"runtime"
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
	name        string
	appendSpace bool
	argMode     completeArgMode
}

type completeArgMode int

const (
	argModePaths completeArgMode = iota
	argModeDirsOnly
	argModeNone
	argModeDownload
	argModeUpload
	argModeScreen
	argModeScreenshot
	argModeProc
	argModeCUA
)

var shellBuiltins = []builtinSpec{
	{name: ":clear", appendSpace: false, argMode: argModeNone},
	{name: ":cua", appendSpace: true, argMode: argModeCUA},
	{name: ":download", appendSpace: true, argMode: argModeDownload},
	{name: ":exit", appendSpace: false, argMode: argModeNone},
	{name: ":glob", appendSpace: true, argMode: argModeNone},
	{name: ":grep", appendSpace: true, argMode: argModeNone},
	{name: ":help", appendSpace: false, argMode: argModeNone},
	{name: ":info", appendSpace: false, argMode: argModeNone},
	{name: ":ls", appendSpace: false, argMode: argModePaths},
	{name: ":ocu", appendSpace: true, argMode: argModeCUA},
	{name: ":proc", appendSpace: true, argMode: argModeProc},
	{name: ":projects", appendSpace: false, argMode: argModeNone},
	{name: ":pull", appendSpace: true, argMode: argModeDownload},
	{name: ":push", appendSpace: true, argMode: argModeUpload},
	{name: ":pwd", appendSpace: false, argMode: argModeNone},
	{name: ":quit", appendSpace: false, argMode: argModeNone},
	{name: ":read", appendSpace: true, argMode: argModePaths},
	{name: ":screen", appendSpace: true, argMode: argModeScreen},
	{name: ":screenshot", appendSpace: true, argMode: argModeScreenshot},
	{name: ":shot", appendSpace: true, argMode: argModeScreenshot},
	{name: ":upload", appendSpace: true, argMode: argModeUpload},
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
	switch mode {
	case argModeNone:
		return nil, 0
	case argModeDirsOnly:
		return sc.completePath(ctxTok.token, ctxTok.quote, true)
	case argModeDownload:
		// :download <remote> [local]
		if len(ctxTok.tokens) <= 1 {
			return sc.completePath(ctxTok.token, ctxTok.quote, false)
		}
		return sc.completeLocalPath(ctxTok.token, ctxTok.quote, false)
	case argModeUpload:
		// :upload <local> [remote]
		if len(ctxTok.tokens) <= 1 {
			return sc.completeLocalPath(ctxTok.token, ctxTok.quote, false)
		}
		return sc.completePath(ctxTok.token, ctxTok.quote, false)
	case argModeScreen:
		if len(ctxTok.tokens) <= 1 {
			return completeWords(ctxTok.token, []string{"capture", "displays", "windows"}, true)
		}
		if ctxTok.tokens[1] == "capture" || ctxTok.tokens[1] == "cap" || ctxTok.tokens[1] == "shot" {
			return sc.completeScreenshotArg(ctxTok)
		}
		return nil, 0
	case argModeScreenshot:
		return sc.completeScreenshotArg(ctxTok)
	case argModeProc:
		if len(ctxTok.tokens) <= 1 {
			return completeWords(ctxTok.token, []string{"kill", "list", "start", "status"}, true)
		}
		if ctxTok.tokens[1] == "start" {
			prev := ctxTok.tokens[len(ctxTok.tokens)-1]
			if prev == "--cwd" {
				return sc.completePath(ctxTok.token, ctxTok.quote, true)
			}
			return sc.completePath(ctxTok.token, ctxTok.quote, false)
		}
		return nil, 0
	case argModeCUA:
		if len(ctxTok.tokens) <= 1 {
			return completeWords(ctxTok.token, []string{"call", "doctor", "status", "tools"}, true)
		}
		if ctxTok.tokens[1] == "call" || ctxTok.tokens[1] == "run" {
			prev := ctxTok.tokens[len(ctxTok.tokens)-1]
			if prev == "--save-image" {
				return sc.completeLocalPath(ctxTok.token, ctxTok.quote, false)
			}
			if strings.HasPrefix(ctxTok.token, "-") {
				return completeWords(ctxTok.token, []string{"--args", "--save-image", "--timeout"}, false)
			}
		}
		return nil, 0
	default:
		return sc.completePath(ctxTok.token, ctxTok.quote, false)
	}
}

func completeWords(prefix string, words []string, appendSpace bool) ([][]rune, int) {
	prefixRunes := []rune(prefix)
	var matches []string
	for _, w := range words {
		if strings.HasPrefix(w, prefix) {
			wRunes := []rune(w)
			matches = append(matches, string(wRunes[len(prefixRunes):]))
		}
	}
	if len(matches) == 0 {
		return nil, 0
	}
	out := make([][]rune, len(matches))
	for i, s := range matches {
		if len(matches) == 1 && appendSpace {
			s += " "
		}
		out[i] = []rune(s)
	}
	return out, len(prefixRunes)
}

func (sc *shellCompleter) completeScreenshotArg(ctxTok completionContext) ([][]rune, int) {
	if len(ctxTok.tokens) > 0 && ctxTok.tokens[len(ctxTok.tokens)-1] == "--remote-out" {
		return sc.completePath(ctxTok.token, ctxTok.quote, false)
	}
	if strings.HasPrefix(ctxTok.token, "-") {
		flags := []string{
			"--active", "--all-displays", "--display", "--display-id",
			"--format", "--max-height", "--max-width", "--output",
			"--pick", "--pid", "--process", "--quality", "--regex",
			"--region", "--remote-out", "--restore", "--screen-dc",
			"--title", "--window",
		}
		return completeWords(ctxTok.token, flags, false)
	}
	return sc.completeLocalPath(ctxTok.token, ctxTok.quote, false)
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
	return completeEntriesFromProvider(token, quote, dirsOnly, sc.remoteOS == "windows", sc.listDir)
}

func (sc *shellCompleter) completeLocalPath(token string, quote rune, dirsOnly bool) ([][]rune, int) {
	return completeEntriesFromProvider(token, quote, dirsOnly, runtime.GOOS == "windows", listLocalDir)
}

func listLocalDir(dir string) ([]protocol.FileEntry, error) {
	target := dir
	if target == "" {
		target = "."
	}
	dirEntries, err := os.ReadDir(target)
	if err != nil {
		return nil, err
	}
	entries := make([]protocol.FileEntry, 0, len(dirEntries))
	for _, de := range dirEntries {
		entries = append(entries, protocol.FileEntry{
			Name:  de.Name(),
			IsDir: de.IsDir(),
		})
	}
	return entries, nil
}

func completeEntriesFromProvider(token string, quote rune, dirsOnly bool, caseInsensitive bool, listFn func(dir string) ([]protocol.FileEntry, error)) ([][]rune, int) {
	dir, base, sep := splitPathPrefix(token)
	baseRunes := []rune(base)

	// Conveniently complete ".." -> "../" directly.
	if base == ".." {
		return [][]rune{[]rune(string(sep))}, len(baseRunes)
	}

	entries, err := listFn(dir)
	if err != nil {
		return nil, 0
	}

	showHidden := strings.HasPrefix(base, ".")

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
	tokens       []string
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
		tokens:       tokens,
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
