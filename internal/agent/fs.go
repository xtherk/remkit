package agent

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"remkit/internal/glob"
	"remkit/internal/protocol"
)

const (
	defaultReadMaxLines = 800
	defaultReadMaxBytes = 128 * 1024 // 128 KiB
	defaultLsMaxEntries = 500
	defaultGlobMax      = 500
	defaultGrepMax      = 200
	maxGrepFileSize     = 4 * 1024 * 1024 // 4 MiB per file
)

var utf8BOM = []byte{0xEF, 0xBB, 0xBF}

var defaultIgnoredDirs = map[string]bool{
	".git":         true,
	"node_modules": true,
	"__pycache__":  true,
	".venv":        true,
	"target":       false,
}

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func detectLineEnding(text string) string {
	crlf := strings.Count(text, "\r\n")
	lf := strings.Count(text, "\n") - crlf
	switch {
	case crlf > 0 && lf > 0:
		return "mixed"
	case crlf > 0:
		return "crlf"
	case lf > 0:
		return "lf"
	default:
		return "none"
	}
}

func toFileEntry(absPath, relPath string, info os.FileInfo) protocol.FileEntry {
	return protocol.FileEntry{
		Name:    info.Name(),
		Path:    absPath,
		RelPath: filepath.ToSlash(relPath),
		IsDir:   info.IsDir(),
		Size:    info.Size(),
		Mode:    info.Mode().String(),
		ModTime: info.ModTime(),
	}
}

func (a *Agent) Ls(p protocol.LsParams) (*protocol.LsResult, error) {
	sc, rpcErr := a.resolveScope(p.ScopeParams)
	if rpcErr != nil {
		return nil, rpcErr
	}
	target, err := sc.paths.Resolve(p.Path)
	if err != nil {
		return nil, forbiddenErr(err)
	}
	info, err := os.Stat(target)
	if err != nil {
		return nil, mapOSErr(err)
	}
	maxEntries := p.MaxEntries
	if maxEntries <= 0 {
		maxEntries = defaultLsMaxEntries
	}

	res := &protocol.LsResult{
		Path:    target,
		Entries: make([]protocol.FileEntry, 0),
	}

	if !info.IsDir() {
		res.Entries = append(res.Entries, toFileEntry(target, info.Name(), info))
		return res, nil
	}

	if !p.Recursive {
		dirEntries, err := os.ReadDir(target)
		if err != nil {
			return nil, mapOSErr(err)
		}
		for _, de := range dirEntries {
			name := de.Name()
			if !p.ShowHidden && strings.HasPrefix(name, ".") {
				continue
			}
			if len(res.Entries) >= maxEntries {
				res.Truncated = true
				break
			}
			fi, err := de.Info()
			if err != nil {
				continue
			}
			full := filepath.Join(target, name)
			res.Entries = append(res.Entries, toFileEntry(full, name, fi))
		}
		sortEntries(res.Entries)
		return res, nil
	}

	maxDepth := p.MaxDepth
	errStop := errors.New("limit reached")
	err = filepath.WalkDir(target, func(cur string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return nil
		}
		if cur == target {
			return nil
		}
		rel, err := filepath.Rel(target, cur)
		if err != nil {
			return nil
		}
		name := d.Name()
		if !p.ShowHidden && strings.HasPrefix(name, ".") {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.IsDir() && defaultIgnoredDirs[name] && !p.ShowHidden {
			return filepath.SkipDir
		}
		depth := strings.Count(filepath.ToSlash(rel), "/") + 1
		if maxDepth > 0 && depth > maxDepth {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if len(res.Entries) >= maxEntries {
			res.Truncated = true
			return errStop
		}
		fi, err := d.Info()
		if err != nil {
			return nil
		}
		res.Entries = append(res.Entries, toFileEntry(cur, rel, fi))
		return nil
	})
	if err != nil && !errors.Is(err, errStop) {
		return nil, mapOSErr(err)
	}
	sortEntries(res.Entries)
	return res, nil
}

func sortEntries(entries []protocol.FileEntry) {
	sort.Slice(entries, func(i, j int) bool {
		if entries[i].RelPath != entries[j].RelPath {
			return entries[i].RelPath < entries[j].RelPath
		}
		return entries[i].Name < entries[j].Name
	})
}

func (a *Agent) Read(p protocol.ReadParams) (*protocol.ReadResult, error) {
	if strings.TrimSpace(p.Path) == "" {
		return nil, invalidParamsErr("path is required")
	}
	sc, rpcErr := a.resolveScope(p.ScopeParams)
	if rpcErr != nil {
		return nil, rpcErr
	}
	target, err := sc.paths.Resolve(p.Path)
	if err != nil {
		return nil, forbiddenErr(err)
	}
	info, err := os.Stat(target)
	if err != nil {
		return nil, mapOSErr(err)
	}
	if info.IsDir() {
		return nil, invalidParamsErr("path is a directory; use fs.ls instead")
	}

	raw, err := os.ReadFile(target)
	if err != nil {
		return nil, mapOSErr(err)
	}
	hash := sha256Hex(raw)

	if isBinaryContent(raw) {
		return &protocol.ReadResult{
			Path:     target,
			IsBinary: true,
			Encoding: "binary",
			SHA256:   hash,
			Size:     info.Size(),
		}, nil
	}

	hasBOM := bytes.HasPrefix(raw, utf8BOM)
	body := raw
	if hasBOM {
		body = raw[len(utf8BOM):]
	}

	encoding := "utf-8"
	if len(body) > 0 && !utf8.Valid(body) {
		encoding = "non-utf8"
	}

	rawText := string(body)
	lineEnding := detectLineEnding(rawText)

	maxBytes := p.MaxBytes
	if maxBytes <= 0 {
		maxBytes = defaultReadMaxBytes
	}

	text := strings.ReplaceAll(rawText, "\r\n", "\n")
	var lines []string
	if len(body) > 0 {
		lines = strings.Split(text, "\n")
		if len(lines) > 0 && lines[len(lines)-1] == "" {
			lines = lines[:len(lines)-1]
		}
	}
	totalLines := len(lines)

	start := p.StartLine
	if start <= 0 {
		start = 1
	}
	end := p.EndLine
	if end <= 0 {
		end = start + defaultReadMaxLines - 1
	}
	if end > totalLines {
		end = totalLines
	}

	var buf strings.Builder
	truncated := false
	actualEnd := start - 1

	if start <= totalLines && totalLines > 0 {
		for lineNum := start; lineNum <= end; lineNum++ {
			line := lines[lineNum-1]
			added := len(line)
			if buf.Len() > 0 {
				added++
			}
			if buf.Len()+added > maxBytes {
				if buf.Len() == 0 && maxBytes > 0 {
					// Single line exceeds maxBytes: truncate cleanly on UTF-8 boundary.
					buf.WriteString(truncateUTF8(line, maxBytes))
					actualEnd = lineNum
				}
				truncated = true
				break
			}
			if buf.Len() > 0 {
				buf.WriteByte('\n')
			}
			buf.WriteString(line)
			actualEnd = lineNum
		}
		if actualEnd < totalLines && (p.EndLine <= 0 || actualEnd < end) {
			truncated = true
		}
	} else {
		start = 0
		actualEnd = 0
	}

	return &protocol.ReadResult{
		Path:       target,
		Content:    buf.String(),
		StartLine:  start,
		EndLine:    actualEnd,
		TotalLines: totalLines,
		Truncated:  truncated,
		IsBinary:   false,
		Encoding:   encoding,
		LineEnding: lineEnding,
		HasBOM:     hasBOM,
		SHA256:     hash,
		Size:       info.Size(),
	}, nil
}

func truncateUTF8(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	for maxBytes > 0 && !utf8.RuneStart(s[maxBytes]) {
		maxBytes--
	}
	return s[:maxBytes]
}

// isBinaryContent checks whether data is binary (NUL bytes or excessive non-text control chars).
func isBinaryContent(data []byte) bool {
	if len(data) == 0 {
		return false
	}
	sample := data
	if len(sample) > 8192 {
		sample = sample[:8192]
	}
	if bytes.IndexByte(sample, 0) >= 0 {
		return true
	}
	ctrl := 0
	for _, b := range sample {
		if b < 0x07 || (b > 0x0D && b < 0x1B) || (b > 0x1B && b < 0x20) {
			ctrl++
		}
	}
	return ctrl*10 > len(sample)
}

// resolveWriteTarget preserves symlinks by resolving through them (while keeping sandbox safe)
// and returns the existing file permissions if the file already exists.
func resolveWriteTarget(paths *PathResolver, target string) (writePath string, perm os.FileMode, existed bool, err error) {
	perm = 0o644
	writePath = target

	linfo, lerr := os.Lstat(target)
	if lerr != nil {
		if os.IsNotExist(lerr) {
			return writePath, perm, false, nil
		}
		return "", 0, false, lerr
	}

	if linfo.Mode()&os.ModeSymlink != 0 {
		resolved, rerr := filepath.EvalSymlinks(target)
		if rerr == nil {
			if paths.Sandbox && !isWithin(paths.Project, resolved) {
				return "", 0, false, fmt.Errorf("symlink target %q escapes sandbox project directory %q", resolved, paths.Project)
			}
			writePath = resolved
		}
	}

	info, serr := os.Stat(writePath)
	if serr != nil {
		if os.IsNotExist(serr) {
			return writePath, perm, false, nil
		}
		return "", 0, false, serr
	}
	if info.IsDir() {
		return "", 0, true, errors.New("target path is a directory")
	}
	return writePath, info.Mode().Perm(), true, nil
}

func (a *Agent) Write(p protocol.WriteParams) (*protocol.WriteResult, error) {
	if strings.TrimSpace(p.Path) == "" {
		return nil, invalidParamsErr("path is required")
	}
	sc, rpcErr := a.resolveScope(p.ScopeParams)
	if rpcErr != nil {
		return nil, rpcErr
	}
	target, err := sc.paths.Resolve(p.Path)
	if err != nil {
		return nil, forbiddenErr(err)
	}

	writePath, perm, existed, err := resolveWriteTarget(sc.paths, target)
	if err != nil {
		return nil, mapOSErr(err)
	}

	if p.CreateOnly && existed {
		return nil, conflictErr(fmt.Sprintf("file already exists: %s (create_only=true)", target))
	}

	if p.ExpectedSHA256 != "" {
		if !existed {
			return nil, conflictErr(fmt.Sprintf("expected_sha256 provided, but file does not exist: %s", target))
		}
		cur, err := os.ReadFile(writePath)
		if err != nil {
			return nil, mapOSErr(err)
		}
		got := sha256Hex(cur)
		if !strings.EqualFold(got, strings.TrimSpace(p.ExpectedSHA256)) {
			return nil, conflictErr(fmt.Sprintf("file changed on disk (expected sha256 %s, got %s)", p.ExpectedSHA256, got))
		}
	}

	createDirs := true
	if p.CreateDirs != nil {
		createDirs = *p.CreateDirs
	}
	if createDirs {
		if err := os.MkdirAll(filepath.Dir(writePath), 0o755); err != nil {
			return nil, mapOSErr(err)
		}
	}

	data := []byte(p.Content)
	if p.Append {
		f, err := os.OpenFile(writePath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, perm)
		if err != nil {
			return nil, mapOSErr(err)
		}
		n, werr := f.Write(data)
		serr := f.Sync()
		cerr := f.Close()
		if werr != nil {
			return nil, mapOSErr(werr)
		}
		if serr != nil {
			return nil, mapOSErr(serr)
		}
		if cerr != nil {
			return nil, mapOSErr(cerr)
		}
		finalBytes, _ := os.ReadFile(writePath)
		return &protocol.WriteResult{
			Path:         target,
			BytesWritten: n,
			SHA256:       sha256Hex(finalBytes),
			Created:      !existed,
		}, nil
	}

	if err := atomicWriteFile(writePath, data, perm); err != nil {
		return nil, mapOSErr(err)
	}
	return &protocol.WriteResult{
		Path:         target,
		BytesWritten: len(data),
		SHA256:       sha256Hex(data),
		Created:      !existed,
	}, nil
}

func atomicWriteFile(target string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(target)
	tmp, err := os.CreateTemp(dir, ".remkit-tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()

	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	_ = os.Chmod(tmpName, perm)

	if err := os.Rename(tmpName, target); err != nil {
		// On Windows, Rename can fail if destination is held by AV/indexer or read-only.
		// Fallback to in-place write while keeping perm intact.
		f, oerr := os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, perm)
		if oerr != nil {
			return err
		}
		_, werr := f.Write(data)
		serr := f.Sync()
		cerr := f.Close()
		if werr != nil {
			return werr
		}
		if serr != nil {
			return serr
		}
		return cerr
	}
	cleanup = false
	return nil
}

type textReplacement struct {
	start   int
	end     int
	newText string
	editIdx int
}

func (a *Agent) Edit(p protocol.EditParams) (*protocol.EditResult, error) {
	if strings.TrimSpace(p.Path) == "" {
		return nil, invalidParamsErr("path is required")
	}
	sc, rpcErr := a.resolveScope(p.ScopeParams)
	if rpcErr != nil {
		return nil, rpcErr
	}
	target, err := sc.paths.Resolve(p.Path)
	if err != nil {
		return nil, forbiddenErr(err)
	}

	writePath, perm, existed, err := resolveWriteTarget(sc.paths, target)
	if err != nil {
		return nil, mapOSErr(err)
	}
	if !existed {
		return nil, notFoundErr(fmt.Sprintf("file not found: %s", target))
	}

	edits := p.Edits
	if len(edits) == 0 && (p.OldText != "" || p.NewText != "") {
		edits = []protocol.EditItem{{OldText: p.OldText, NewText: p.NewText}}
	}
	if len(edits) == 0 {
		return nil, invalidParamsErr("old_text or edits is required")
	}

	raw, err := os.ReadFile(writePath)
	if err != nil {
		return nil, mapOSErr(err)
	}
	if isBinaryContent(raw) {
		return nil, invalidParamsErr("cannot edit a binary file")
	}

	shaBefore := sha256Hex(raw)
	if p.ExpectedSHA256 != "" && !strings.EqualFold(shaBefore, strings.TrimSpace(p.ExpectedSHA256)) {
		return nil, conflictErr(fmt.Sprintf("file changed on disk (expected sha256 %s, got %s)", p.ExpectedSHA256, shaBefore))
	}

	hasBOM := bytes.HasPrefix(raw, utf8BOM)
	bodyBytes := raw
	if hasBOM {
		bodyBytes = raw[len(utf8BOM):]
	}

	original := string(bodyBytes)
	lineStyle := detectLineEnding(original)
	normalized := strings.ReplaceAll(original, "\r\n", "\n")
	linesBefore := countLines(normalized)

	// Phase 1: Locate every replacement span against the pre-edit snapshot.
	var reps []textReplacement
	for i, e := range edits {
		if e.OldText == "" {
			return nil, invalidParamsErr(fmt.Sprintf("edit[%d]: old_text cannot be empty", i))
		}
		oldNorm := strings.ReplaceAll(e.OldText, "\r\n", "\n")
		newNorm := strings.ReplaceAll(e.NewText, "\r\n", "\n")
		if oldNorm == newNorm {
			return nil, invalidParamsErr(fmt.Sprintf("edit[%d]: old_text and new_text are identical", i))
		}

		offsets := findAllOccurrences(normalized, oldNorm)
		if len(offsets) == 0 {
			hint := buildMismatchHint(normalized, oldNorm)
			return nil, conflictErr(fmt.Sprintf("edit[%d]: target text not found in %s%s", i, target, hint))
		}
		if len(offsets) > 1 && !p.ReplaceAll {
			lineNums := make([]string, len(offsets))
			for k, off := range offsets {
				lineNums[k] = strconv.Itoa(lineNumberAtOffset(normalized, off))
			}
			return nil, conflictErr(fmt.Sprintf(
				"edit[%d]: target text matched %d times in %s (at lines %s); provide more surrounding context or set replace_all=true",
				i, len(offsets), target, strings.Join(lineNums, ", "),
			))
		}
		for _, off := range offsets {
			reps = append(reps, textReplacement{
				start:   off,
				end:     off + len(oldNorm),
				newText: newNorm,
				editIdx: i,
			})
		}
	}

	// Phase 2: Sort by start offset and verify zero overlaps across batch edits.
	sort.Slice(reps, func(i, j int) bool {
		if reps[i].start != reps[j].start {
			return reps[i].start < reps[j].start
		}
		return reps[i].end < reps[j].end
	})
	for i := 1; i < len(reps); i++ {
		if reps[i].start < reps[i-1].end {
			return nil, conflictErr(fmt.Sprintf(
				"edit[%d] overlaps with edit[%d] around line %d; combine neighboring changes into one edit",
				reps[i].editIdx, reps[i-1].editIdx, lineNumberAtOffset(normalized, reps[i].start),
			))
		}
	}

	// Phase 3: Splice all non-overlapping replacements in a single pass.
	var outBuf strings.Builder
	cursor := 0
	for _, r := range reps {
		outBuf.WriteString(normalized[cursor:r.start])
		outBuf.WriteString(r.newText)
		cursor = r.end
	}
	outBuf.WriteString(normalized[cursor:])
	updated := outBuf.String()

	linesAfter := countLines(updated)
	diff := buildUnifiedDiff(filepath.Base(target), normalized, updated, 3)

	// Restore original line endings and UTF-8 BOM.
	finalStr := updated
	if lineStyle == "crlf" {
		finalStr = strings.ReplaceAll(updated, "\n", "\r\n")
	}
	var finalBytes []byte
	if hasBOM {
		finalBytes = make([]byte, 0, len(utf8BOM)+len(finalStr))
		finalBytes = append(finalBytes, utf8BOM...)
		finalBytes = append(finalBytes, finalStr...)
	} else {
		finalBytes = []byte(finalStr)
	}
	shaAfter := sha256Hex(finalBytes)

	if !p.DryRun {
		if err := atomicWriteFile(writePath, finalBytes, perm); err != nil {
			return nil, mapOSErr(err)
		}
	}

	return &protocol.EditResult{
		Path:         target,
		Replacements: len(reps),
		LinesBefore:  linesBefore,
		LinesAfter:   linesAfter,
		DryRun:       p.DryRun,
		SHA256Before: shaBefore,
		SHA256After:  shaAfter,
		Diff:         diff,
	}, nil
}

func findAllOccurrences(haystack, needle string) []int {
	var offsets []int
	searchFrom := 0
	for {
		idx := strings.Index(haystack[searchFrom:], needle)
		if idx < 0 {
			break
		}
		abs := searchFrom + idx
		offsets = append(offsets, abs)
		searchFrom = abs + len(needle)
	}
	return offsets
}

func lineNumberAtOffset(s string, offset int) int {
	if offset > len(s) {
		offset = len(s)
	}
	return strings.Count(s[:offset], "\n") + 1
}

// buildMismatchHint provides actionable diagnostics when old_text isn't found verbatim
// (e.g., whitespace/indentation or case mismatch on the first line).
func buildMismatchHint(content, oldText string) string {
	firstLine := oldText
	if idx := strings.IndexByte(firstLine, '\n'); idx >= 0 {
		firstLine = firstLine[:idx]
	}
	trimmed := strings.TrimSpace(firstLine)
	if trimmed == "" {
		return ""
	}
	lines := strings.Split(content, "\n")
	for i, l := range lines {
		if strings.TrimSpace(l) == trimmed {
			return fmt.Sprintf(" (hint: similar text with different whitespace/indentation exists at line %d)", i+1)
		}
	}
	lowerTrimmed := strings.ToLower(trimmed)
	for i, l := range lines {
		if strings.Contains(strings.ToLower(l), lowerTrimmed) {
			return fmt.Sprintf(" (hint: case/substring match exists at line %d)", i+1)
		}
	}
	return ""
}

func countLines(s string) int {
	if s == "" {
		return 0
	}
	n := strings.Count(s, "\n") + 1
	if strings.HasSuffix(s, "\n") {
		n--
	}
	return n
}

func (a *Agent) Glob(p protocol.GlobParams) (*protocol.GlobResult, error) {
	if strings.TrimSpace(p.Pattern) == "" {
		return nil, invalidParamsErr("pattern is required")
	}
	sc, rpcErr := a.resolveScope(p.ScopeParams)
	if rpcErr != nil {
		return nil, rpcErr
	}
	base, err := sc.paths.Resolve(p.Path)
	if err != nil {
		return nil, forbiddenErr(err)
	}
	if _, err := os.Stat(base); err != nil {
		return nil, mapOSErr(err)
	}

	if _, err := glob.Match(p.Pattern, "test"); err != nil {
		return nil, invalidParamsErr(fmt.Sprintf("invalid glob pattern: %v", err))
	}

	maxResults := p.MaxResults
	if maxResults <= 0 {
		maxResults = defaultGlobMax
	}

	res := &protocol.GlobResult{
		Base:    base,
		Matches: make([]string, 0),
	}

	errStop := errors.New("limit reached")
	err = filepath.WalkDir(base, func(cur string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return nil
		}
		if cur == base {
			return nil
		}
		name := d.Name()
		if !p.ShowHidden && strings.HasPrefix(name, ".") {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.IsDir() && defaultIgnoredDirs[name] && !p.ShowHidden {
			return filepath.SkipDir
		}

		rel, err := filepath.Rel(base, cur)
		if err != nil {
			return nil
		}
		relSlash := filepath.ToSlash(rel)

		matched, err := glob.Match(p.Pattern, relSlash)
		if err != nil {
			return err
		}
		if matched {
			if len(res.Matches) >= maxResults {
				res.Truncated = true
				return errStop
			}
			res.Matches = append(res.Matches, relSlash)
		}
		return nil
	})
	if err != nil && !errors.Is(err, errStop) {
		return nil, mapOSErr(err)
	}
	sort.Strings(res.Matches)
	return res, nil
}

func (a *Agent) Grep(p protocol.GrepParams) (*protocol.GrepResult, error) {
	if p.Pattern == "" {
		return nil, invalidParamsErr("pattern is required")
	}
	sc, rpcErr := a.resolveScope(p.ScopeParams)
	if rpcErr != nil {
		return nil, rpcErr
	}
	base, err := sc.paths.Resolve(p.Path)
	if err != nil {
		return nil, forbiddenErr(err)
	}
	info, err := os.Stat(base)
	if err != nil {
		return nil, mapOSErr(err)
	}

	expr := p.Pattern
	if p.FixedString {
		expr = regexp.QuoteMeta(expr)
	}
	if p.IgnoreCase {
		expr = "(?i)" + expr
	}
	re, err := regexp.Compile(expr)
	if err != nil {
		return nil, invalidParamsErr(fmt.Sprintf("invalid regex pattern: %v", err))
	}

	if p.Include != "" {
		if _, err := glob.Match(p.Include, "test"); err != nil {
			return nil, invalidParamsErr(fmt.Sprintf("invalid include glob: %v", err))
		}
	}

	maxMatches := p.MaxMatches
	if maxMatches <= 0 {
		maxMatches = defaultGrepMax
	}
	ctxLines := p.ContextLines
	if ctxLines < 0 {
		ctxLines = 0
	}
	if ctxLines > 10 {
		ctxLines = 10
	}

	res := &protocol.GrepResult{
		Base:    base,
		Matches: make([]protocol.GrepMatch, 0),
	}

	searchFile := func(filePath, displayName string) error {
		fi, err := os.Stat(filePath)
		if err != nil || fi.IsDir() || fi.Size() > maxGrepFileSize {
			return nil
		}
		f, err := os.Open(filePath)
		if err != nil {
			return nil
		}
		defer f.Close()

		head := make([]byte, 1024)
		n, err := f.Read(head)
		if err != nil && !errors.Is(err, io.EOF) {
			return nil
		}
		if bytes.IndexByte(head[:n], 0) >= 0 {
			return nil
		}
		if _, err := f.Seek(0, io.SeekStart); err != nil {
			return nil
		}

		res.FilesSearched++

		var allLines []string
		scanner := bufio.NewScanner(f)
		scanner.Buffer(make([]byte, 64*1024), 2*1024*1024)
		for scanner.Scan() {
			allLines = append(allLines, scanner.Text())
		}

		for idx, line := range allLines {
			if !re.MatchString(line) {
				continue
			}
			if len(res.Matches) >= maxMatches {
				res.Truncated = true
				return errors.New("limit reached")
			}
			m := protocol.GrepMatch{
				File: displayName,
				Line: idx + 1,
				Text: line,
			}
			if ctxLines > 0 {
				startBefore := idx - ctxLines
				if startBefore < 0 {
					startBefore = 0
				}
				if startBefore < idx {
					m.Before = append([]string(nil), allLines[startBefore:idx]...)
				}
				endAfter := idx + 1 + ctxLines
				if endAfter > len(allLines) {
					endAfter = len(allLines)
				}
				if idx+1 < endAfter {
					m.After = append([]string(nil), allLines[idx+1:endAfter]...)
				}
			}
			res.Matches = append(res.Matches, m)
		}
		return nil
	}

	if !info.IsDir() {
		_ = searchFile(base, filepath.Base(base))
		return res, nil
	}

	err = filepath.WalkDir(base, func(cur string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return nil
		}
		if cur == base {
			return nil
		}
		name := d.Name()
		if !p.ShowHidden && strings.HasPrefix(name, ".") {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			if defaultIgnoredDirs[name] && !p.ShowHidden {
				return filepath.SkipDir
			}
			return nil
		}
		rel, err := filepath.Rel(base, cur)
		if err != nil {
			return nil
		}
		relSlash := filepath.ToSlash(rel)
		if p.Include != "" {
			ok, _ := glob.Match(p.Include, relSlash)
			if !ok && !strings.Contains(p.Include, "/") {
				ok, _ = glob.Match(p.Include, name)
			}
			if !ok {
				return nil
			}
		}
		return searchFile(cur, relSlash)
	})
	if err != nil && !res.Truncated {
		return nil, mapOSErr(err)
	}
	return res, nil
}

func (a *Agent) Stat(p protocol.StatParams) (*protocol.StatResult, error) {
	if strings.TrimSpace(p.Path) == "" {
		return nil, invalidParamsErr("path is required")
	}
	sc, rpcErr := a.resolveScope(p.ScopeParams)
	if rpcErr != nil {
		return nil, rpcErr
	}
	target, err := sc.paths.Resolve(p.Path)
	if err != nil {
		return nil, forbiddenErr(err)
	}
	info, err := os.Stat(target)
	if err != nil {
		if os.IsNotExist(err) {
			return &protocol.StatResult{Exists: false}, nil
		}
		return nil, mapOSErr(err)
	}
	rel, _ := filepath.Rel(sc.paths.Project, target)
	entry := toFileEntry(target, rel, info)
	return &protocol.StatResult{
		Exists: true,
		Entry:  &entry,
	}, nil
}

func (a *Agent) Mkdir(p protocol.MkdirParams) (*protocol.MkdirResult, error) {
	if strings.TrimSpace(p.Path) == "" {
		return nil, invalidParamsErr("path is required")
	}
	sc, rpcErr := a.resolveScope(p.ScopeParams)
	if rpcErr != nil {
		return nil, rpcErr
	}
	target, err := sc.paths.Resolve(p.Path)
	if err != nil {
		return nil, forbiddenErr(err)
	}
	all := true
	if p.All != nil {
		all = *p.All
	}
	if all {
		err = os.MkdirAll(target, 0o755)
	} else {
		err = os.Mkdir(target, 0o755)
	}
	if err != nil {
		return nil, mapOSErr(err)
	}
	return &protocol.MkdirResult{Path: target}, nil
}

func (a *Agent) Rm(p protocol.RmParams) (*protocol.RmResult, error) {
	if strings.TrimSpace(p.Path) == "" {
		return nil, invalidParamsErr("path is required")
	}
	sc, rpcErr := a.resolveScope(p.ScopeParams)
	if rpcErr != nil {
		return nil, rpcErr
	}
	target, err := sc.paths.Resolve(p.Path)
	if err != nil {
		return nil, forbiddenErr(err)
	}
	if target == sc.paths.Project {
		return nil, forbiddenErr(errors.New("refusing to remove project directory"))
	}
	if p.Recursive {
		err = os.RemoveAll(target)
	} else {
		err = os.Remove(target)
	}
	if err != nil {
		return nil, mapOSErr(err)
	}
	return &protocol.RmResult{Path: target}, nil
}

func (a *Agent) Mv(p protocol.MvParams) (*protocol.MvResult, error) {
	if strings.TrimSpace(p.Src) == "" || strings.TrimSpace(p.Dst) == "" {
		return nil, invalidParamsErr("src and dst are required")
	}
	sc, rpcErr := a.resolveScope(p.ScopeParams)
	if rpcErr != nil {
		return nil, rpcErr
	}
	src, err := sc.paths.Resolve(p.Src)
	if err != nil {
		return nil, forbiddenErr(err)
	}
	dst, err := sc.paths.Resolve(p.Dst)
	if err != nil {
		return nil, forbiddenErr(err)
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return nil, mapOSErr(err)
	}
	if err := os.Rename(src, dst); err != nil {
		return nil, mapOSErr(err)
	}
	return &protocol.MvResult{Src: src, Dst: dst}, nil
}
