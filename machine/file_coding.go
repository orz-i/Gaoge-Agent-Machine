package machine

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"unicode/utf8"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
)

const (
	MaxSearchFileBytes = 1 << 20
	MaxPatchFileBytes  = 4 << 20
	MaxSearchLineBytes = 512
	MaxSearchResults   = 200
)

var (
	ErrConflict           = errors.New("file patch conflict")
	ErrInvalidFileRequest = errors.New("invalid file request")
	ErrFileTooLarge       = errors.New("file exceeds coding size limit")
)

type (
	SearchFilesRequest  = v1.SearchFilesRequest
	SearchFileMatch     = v1.SearchFileMatch
	SearchFilesResponse = v1.SearchFilesResponse
	PatchFileRequest    = v1.PatchFileRequest
	PatchFileResponse   = v1.PatchFileResponse
)

type codingFileError struct {
	kind    error
	message string
}

func (e *codingFileError) Error() string { return e.message }
func (e *codingFileError) Unwrap() error { return e.kind }

// FileErrorCode preserves coding-file errors across the guest CLI boundary.
func FileErrorCode(err error) string {
	switch {
	case errors.Is(err, ErrInvalidPath):
		return "invalid_path"
	case errors.Is(err, ErrInvalidFileRequest):
		return "invalid_request"
	case errors.Is(err, ErrConflict):
		return "conflict"
	case errors.Is(err, ErrFileTooLarge), errors.Is(err, ErrUploadLimit):
		return "too_large"
	case errors.Is(err, os.ErrNotExist):
		return "not_found"
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	default:
		return "operation_failed"
	}
}

func normalizeSearch(req SearchFilesRequest) (SearchFilesRequest, func([]byte) bool, error) {
	if !utf8.ValidString(req.Query) || utf8.RuneCountInString(req.Query) < 1 || utf8.RuneCountInString(req.Query) > 256 {
		return req, nil, &codingFileError{ErrInvalidFileRequest, "query must contain 1..256 characters"}
	}
	if req.Path == "" {
		req.Path = "."
	}
	var err error
	if req.Path, err = localPath(req.Path); err != nil {
		return req, nil, err
	}
	if strings.ContainsRune(req.Path, 0) {
		return req, nil, ErrInvalidPath
	}
	if _, err := path.Match(req.Glob, ""); err != nil {
		return req, nil, &codingFileError{ErrInvalidFileRequest, "invalid glob"}
	}
	if req.MaxResults < 0 {
		return req, nil, &codingFileError{ErrInvalidFileRequest, "max_results must be nonnegative"}
	}
	if req.MaxResults == 0 {
		req.MaxResults = 50
	}
	if req.MaxResults > MaxSearchResults {
		req.MaxResults = MaxSearchResults
	}
	if req.ContextLines < 0 || req.ContextLines > 5 {
		return req, nil, &codingFileError{ErrInvalidFileRequest, "context_lines must be between 0 and 5"}
	}
	matches, err := searchMatcher(req)
	return req, matches, err
}

func searchMatcher(req SearchFilesRequest) (func([]byte) bool, error) {
	query := req.Query
	if req.Regex || req.WholeWord {
		if !req.Regex {
			query = regexp.QuoteMeta(query)
		}
		if req.WholeWord {
			query = `\b(?:` + query + `)\b`
		}
		if req.IgnoreCase {
			query = "(?i)" + query
		}
		pattern, err := regexp.Compile(query)
		if err != nil {
			return nil, &codingFileError{ErrInvalidFileRequest, "invalid regex: " + err.Error()}
		}
		return pattern.Match, nil
	}
	needle := []byte(query)
	if req.IgnoreCase {
		needle = bytes.ToLower(needle)
		// WalkDir is serial. Reuse scratch for typical ASCII source lines,
		// leaving long lines and Unicode (including invalid UTF-8) to ToLower.
		var lower [MaxSearchLineBytes]byte
		return func(text []byte) bool {
			if len(text) > len(lower) {
				return bytes.Contains(bytes.ToLower(text), needle)
			}
			for i, c := range text {
				if c >= utf8.RuneSelf {
					return bytes.Contains(bytes.ToLower(text), needle)
				}
				if 'A' <= c && c <= 'Z' {
					c += 'a' - 'A'
				}
				lower[i] = c
			}
			return bytes.Contains(lower[:len(text)], needle)
		}, nil
	}
	return func(text []byte) bool { return bytes.Contains(text, needle) }, nil
}

// codingPath rejects symbolic path components. os.Root also confines every
// actual open/rename, including when another process changes a path mid-call.
func codingPath(root *os.Root, name string) error {
	current := "."
	for _, part := range strings.Split(filepath.ToSlash(name), "/") {
		current = filepath.Join(current, part)
		info, err := root.Lstat(current)
		if err != nil {
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return ErrInvalidPath
		}
	}
	return nil
}

type codingReader struct {
	ctx context.Context
	m   *Local
	r   io.Reader
}

func (r codingReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return machineReader{m: r.m, r: r.r}.Read(p)
}

type fileSearch struct {
	req     SearchFilesRequest
	matches func([]byte) bool
	out     *SearchFilesResponse
	buf     bytes.Buffer // reused only within this walk
}

// SearchFiles walks in lexical order, skips symbolic links and large/binary
// files, and reports whether an additional matching line exceeded the limit.
func (m *Local) SearchFiles(ctx context.Context, req SearchFilesRequest) (out SearchFilesResponse, err error) {
	out.Matches = []SearchFileMatch{}
	req, matches, err := normalizeSearch(req)
	if err != nil {
		return out, err
	}
	if err = ctx.Err(); err != nil {
		return out, err
	}
	root, err := m.streamRoot()
	if err != nil {
		return out, err
	}
	defer func() { err = errors.Join(err, root.Close()) }()
	if err = codingPath(root, req.Path); err != nil {
		return out, err
	}
	info, err := root.Stat(req.Path)
	if err != nil {
		return out, err
	}
	if !info.IsDir() {
		return out, &codingFileError{ErrInvalidFileRequest, "path must be a directory"}
	}
	for _, part := range strings.Split(filepath.ToSlash(req.Path), "/") {
		if part == ".git" || part == "node_modules" {
			return out, nil
		}
	}
	search := fileSearch{req: req, matches: matches, out: &out}
	err = fs.WalkDir(root.FS(), filepath.ToSlash(req.Path), func(name string, entry fs.DirEntry, walkErr error) error {
		return m.searchEntry(ctx, root, &search, name, entry, walkErr)
	})
	if errors.Is(err, fs.SkipAll) {
		err = nil
	}
	return out, err
}

func (m *Local) searchEntry(ctx context.Context, root *os.Root, search *fileSearch, name string, entry fs.DirEntry, walkErr error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if m.ctx.Err() != nil {
		return ErrClosed
	}
	if walkErr != nil {
		return walkErr
	}
	if entry.Name() == ".git" || entry.Name() == "node_modules" {
		if entry.IsDir() {
			return fs.SkipDir
		}
		return nil
	}
	if entry.IsDir() {
		return nil
	}
	if !entry.Type().IsRegular() {
		return nil
	}
	matched, err := matchSearchFile(search.req.Glob, name)
	if err != nil || !matched {
		return err
	}
	return m.searchFile(ctx, root, name, search)
}

func matchSearchFile(glob, name string) (bool, error) {
	if glob != "" {
		target := name
		if !strings.Contains(glob, "/") {
			target = path.Base(name)
		}
		return path.Match(glob, target)
	}
	return true, nil
}

func (m *Local) searchFile(ctx context.Context, root *os.Root, name string, search *fileSearch) (err error) {
	info, err := root.Stat(name)
	if err != nil || !info.Mode().IsRegular() || info.Size() > MaxSearchFileBytes {
		return err
	}
	f, err := root.Open(name)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, f.Close()) }()
	info, err = f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() > MaxSearchFileBytes {
		return err
	}
	// Leave room for ReadFrom's final EOF probe. The file can still grow
	// after Stat, so the reader must enforce the size limit independently.
	search.buf.Reset()
	search.buf.Grow(int(info.Size()) + bytes.MinRead)
	_, err = search.buf.ReadFrom(io.LimitReader(codingReader{ctx, m, f}, MaxSearchFileBytes+1))
	if err != nil {
		return err
	}
	data := search.buf.Bytes()
	if len(data) > MaxSearchFileBytes || bytes.ContainsRune(data[:min(len(data), 8192)], 0) {
		return nil
	}
	return search.scanSearchMatches(ctx, data, name)
}

// A line can appear in several overlapping matches. Keep its buffer view until
// first use, then share only the detached, bounded string between results.
type searchLine struct {
	raw  []byte
	text string
}

func (line *searchLine) bounded() string {
	if line.raw == nil {
		return line.text
	}
	text := line.raw
	if !utf8.Valid(text) {
		text = bytes.ToValidUTF8(text, []byte("\ufffd"))
	}
	if len(text) > MaxSearchLineBytes {
		text = text[:MaxSearchLineBytes]
		for !utf8.Valid(text) {
			text = text[:len(text)-1]
		}
	}
	line.text = string(text)
	line.raw = nil
	return line.text
}

func searchBefore(window []searchLine, seen int) []string {
	if seen == 0 {
		return nil
	}
	start := max(0, seen-len(window))
	before := make([]string, seen-start)
	for i := range before {
		before[i] = window[(start+i)%len(window)].bounded()
	}
	return before
}

func (s *fileSearch) scanSearchMatches(ctx context.Context, data []byte, name string) error {
	req, out := s.req, s.out
	window := make([]searchLine, req.ContextLines)
	pending := 0 // number of trailing matches still awaiting following lines
	for i := 0; len(data) > 0; i++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		// The whole file is available, so ScanLines always advances, including
		// on a final line without a newline. Only returned lines need strings.
		n, text, err := bufio.ScanLines(data, true)
		if err != nil {
			return err
		}
		data = data[n:]
		line := searchLine{raw: text}
		if pending > 0 {
			pending = appendSearchAfter(out.Matches, pending, line.bounded(), req.ContextLines)
		}
		if !out.Truncated && s.matches(text) {
			if len(out.Matches) == req.MaxResults {
				out.Truncated = true
			} else {
				match := SearchFileMatch{Path: name, Line: i + 1, Text: line.bounded()}
				if req.ContextLines > 0 {
					match.Before = searchBefore(window, i)
					pending++
				}
				out.Matches = append(out.Matches, match)
			}
		}
		// Retained matches must receive their full context even when a nearby
		// extra match has already proved the result set is truncated.
		if out.Truncated && pending == 0 {
			return fs.SkipAll
		}
		if len(window) > 0 {
			window[i%len(window)] = line
		}
	}
	if out.Truncated {
		return fs.SkipAll
	}
	return nil
}

func appendSearchAfter(matches []SearchFileMatch, pending int, text string, count int) int {
	waiting := matches[len(matches)-pending:]
	for i := range waiting {
		match := &waiting[i]
		if match.After == nil {
			match.After = make([]string, 0, count)
		}
		match.After = append(match.After, text)
	}
	// At most one match starts (and therefore finishes) per line.
	if len(waiting[0].After) == count {
		pending--
	}
	return pending
}

func normalizeSHA256Hex(raw string) (string, error) {
	if raw == "" {
		return "", nil
	}
	if len(raw) == sha256.Size*2 {
		if _, err := hex.DecodeString(raw); err == nil {
			return strings.ToLower(raw), nil
		}
	}
	return "", &codingFileError{ErrInvalidFileRequest, "if_match_sha256 must contain exactly 64 hex characters"}
}

func checkSHA256Match(digest []byte, ifMatch string) error {
	if ifMatch != "" && !strings.EqualFold(hex.EncodeToString(digest), ifMatch) {
		return &codingFileError{ErrConflict, "file modified since last read (sha256 mismatch)"}
	}
	return nil
}

func validatePatch(req PatchFileRequest) (string, error) {
	if _, err := normalizeSHA256Hex(req.IfMatchSHA256); err != nil {
		return "", err
	}
	name, err := localPath(req.Path)
	if err != nil || name == "." || strings.ContainsRune(name, 0) {
		return "", ErrInvalidPath
	}
	if req.OldText == "" {
		return "", &codingFileError{ErrInvalidFileRequest, "old_text must not be empty"}
	}
	if strings.ContainsRune(req.OldText, 0) || strings.ContainsRune(req.NewText, 0) {
		return "", &codingFileError{ErrInvalidFileRequest, "patch text must not contain NUL bytes"}
	}
	return name, nil
}

// PatchFile publishes an exact replacement by syncing and renaming a sibling
// temporary file. A failed or cancelled patch leaves the original untouched.
func (m *Local) PatchFile(ctx context.Context, req PatchFileRequest) (out PatchFileResponse, err error) {
	name, err := validatePatch(req)
	if err != nil {
		return out, err
	}
	m.patchMu.Lock()
	defer m.patchMu.Unlock()
	if err = ctx.Err(); err != nil {
		return out, err
	}
	root, err := m.streamRoot()
	if err != nil {
		return out, err
	}
	defer func() { err = errors.Join(err, root.Close()) }()
	if err = codingPath(root, name); err != nil {
		return out, err
	}
	parent, err := root.OpenRoot(filepath.Dir(name))
	if err != nil {
		return out, err
	}
	defer func() { err = errors.Join(err, parent.Close()) }()
	base := filepath.Base(name)
	data, info, err := m.readPatchSource(ctx, parent, base)
	if err != nil {
		return out, err
	}
	data, count, err := replacePatchText(data, req)
	if err != nil {
		return out, err
	}
	var token [16]byte
	rand.Read(token[:])
	tmp := ".gam-patch-" + hex.EncodeToString(token[:])
	f, err := parent.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return out, err
	}
	defer func() {
		if cleanupErr := parent.Remove(tmp); !errors.Is(cleanupErr, os.ErrNotExist) {
			err = errors.Join(err, cleanupErr)
		}
	}()
	if err = m.writePatchContents(ctx, f, data, info.Mode().Perm()); err != nil {
		return out, err
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.info.State != Running {
		return out, ErrClosed
	}
	if err = ctx.Err(); err != nil {
		return out, err
	}
	if err = parent.Rename(tmp, base); err != nil {
		return out, err
	}
	digest := sha256.Sum256(data)
	return PatchFileResponse{Path: filepath.ToSlash(name), Replacements: count, Bytes: int64(len(data)), SHA256: hex.EncodeToString(digest[:])}, nil
}

func (m *Local) readPatchSource(ctx context.Context, parent *os.Root, base string) ([]byte, os.FileInfo, error) {
	info, err := parent.Stat(base)
	if err != nil {
		return nil, nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, nil, &codingFileError{ErrInvalidFileRequest, "patch requires a regular text file"}
	}
	if info.Size() > MaxPatchFileBytes {
		return nil, nil, ErrFileTooLarge
	}
	f, err := parent.Open(base)
	if err != nil {
		return nil, nil, err
	}
	info, statErr := f.Stat()
	if statErr != nil || !info.Mode().IsRegular() {
		return nil, nil, errors.Join(statErr, &codingFileError{ErrInvalidFileRequest, "patch requires a regular text file"}, f.Close())
	}
	// Stat is only a sizing hint. Allow ReadFrom's EOF probe without growing
	// the buffer, and enforce the limit even if the file changes while open.
	var buf bytes.Buffer
	buf.Grow(int(min(max(info.Size(), 0), MaxPatchFileBytes)) + bytes.MinRead)
	_, readErr := buf.ReadFrom(io.LimitReader(codingReader{ctx, m, f}, MaxPatchFileBytes+1))
	if err := errors.Join(readErr, f.Close()); err != nil {
		return nil, nil, err
	}
	data := buf.Bytes()
	if len(data) > MaxPatchFileBytes {
		return nil, nil, ErrFileTooLarge
	}
	if bytes.ContainsRune(data, 0) {
		return nil, nil, &codingFileError{ErrInvalidFileRequest, "patch requires a regular text file"}
	}
	return data, info, nil
}

func replacePatchText(data []byte, req PatchFileRequest) ([]byte, int, error) {
	if req.IfMatchSHA256 != "" {
		sourceDigest := sha256.Sum256(data)
		if err := checkSHA256Match(sourceDigest[:], req.IfMatchSHA256); err != nil {
			return nil, 0, err
		}
	}
	old := []byte(req.OldText)
	before, after, found := bytes.Cut(data, old)
	if !found {
		return nil, 0, &codingFileError{ErrConflict, "old_text not found"}
	}
	count := 1
	if req.ReplaceAll {
		count += bytes.Count(after, old)
	} else if bytes.Contains(after, old) {
		return nil, 0, &codingFileError{ErrConflict, "old_text is ambiguous; provide more context or set replace_all"}
	}
	size := int64(len(data)) + int64(count)*(int64(len(req.NewText))-int64(len(req.OldText)))
	if size > MaxPatchFileBytes {
		return nil, 0, ErrFileTooLarge
	}
	if count == 1 && size <= int64(cap(data)) {
		// The patch owns this buffer. Move the suffix first so a growing
		// replacement cannot overwrite any bytes still needed from it.
		out := data[:size]
		copy(out[len(before)+len(req.NewText):], after)
		copy(out[len(before):], req.NewText)
		return out, 1, nil
	}
	return bytes.ReplaceAll(data, old, []byte(req.NewText)), count, nil
}

func (m *Local) writePatchContents(ctx context.Context, f *os.File, data []byte, mode os.FileMode) (err error) {
	defer func() { err = errors.Join(err, f.Close()) }()
	// Write directly from the patch buffer, keeping io.Copy's cancellation
	// granularity and the final check before changing permissions and syncing.
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		if m.ctx.Err() != nil {
			return ErrClosed
		}
		if len(data) == 0 {
			break
		}
		n := min(len(data), 32<<10)
		if _, err := f.Write(data[:n]); err != nil {
			return err
		}
		data = data[n:]
	}
	if err := f.Chmod(mode); err != nil {
		return err
	}
	return f.Sync()
}
