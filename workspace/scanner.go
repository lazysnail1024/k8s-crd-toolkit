package workspace

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

type (
	ScanOptions struct {
		Extensions, ExcludeDirs []string
		MaxDirectories          int
	}
	ScanIssue struct {
		Path string
		Err  error
	}
	Batch struct {
		Files            []string
		Visited, Pending int
		Done, Complete   bool
		Issues           []ScanIssue
	}
	directoryWork struct {
		path                         string
		priority, discovered, queued bool
		links                        listLink[directoryWork]
	}
	directoryCursor struct {
		work    *directoryWork
		file    *os.File
		entries []fs.DirEntry
		err     error
	}
	Scanner struct {
		roots                []string
		extensions, excluded map[string]bool
		maximum              int
		seen                 map[string]*directoryWork
		pending              intrusiveList[directoryWork, *directoryWork]
		active, paused       *directoryCursor
		incomplete, closed   bool
	}
)

func (w *directoryWork) link() *listLink[directoryWork] { return &w.links }

func joinChild(dir, name string) string {
	if len(dir) > 0 && dir[len(dir)-1] == filepath.Separator {
		return dir + name
	}
	return dir + string(filepath.Separator) + name
}

func NewScanner(roots []string, options ScanOptions) (*Scanner, error) {
	if options.MaxDirectories <= 0 {
		return nil, fmt.Errorf("workspace: directory limit must be positive")
	}
	s := &Scanner{maximum: options.MaxDirectories, seen: map[string]*directoryWork{}, extensions: map[string]bool{}, excluded: map[string]bool{}}
	for _, ext := range options.Extensions {
		if len(ext) < 2 || ext[0] != '.' || strings.ContainsAny(ext, `/\`) {
			return nil, fmt.Errorf("workspace: invalid extension %q", ext)
		}
		s.extensions[strings.ToLower(ext)] = true
	}
	for _, name := range options.ExcludeDirs {
		if name == "" || name == "." || name == ".." || strings.ContainsAny(name, `/\`) {
			return nil, fmt.Errorf("workspace: invalid exclusion %q", name)
		}
		s.excluded[strings.Clone(name)] = true
	}
	for _, root := range roots {
		if root == "" {
			return nil, fmt.Errorf("workspace: empty directory")
		}
		path, err := filepath.Abs(root)
		if err != nil {
			return nil, err
		}
		if _, exists := s.seen[path]; !exists {
			s.roots = append(s.roots, path)
			if err := s.enqueue(path, false, false); err != nil {
				return nil, err
			}
		}
	}
	return s, nil
}
func (s *Scanner) enqueue(path string, priority, discovered bool) error {
	if el, exists := s.seen[path]; exists {
		if priority && el != nil {
			el.priority = true
			if el.queued {
				s.pending.MoveToFront(el)
			}
		}
		return nil
	}
	if len(s.seen) >= s.maximum {
		return ErrLimit
	}
	work := &directoryWork{path: path, priority: priority, discovered: discovered, queued: true}
	if priority {
		s.pending.PushFront(work)
	} else {
		s.pending.PushBack(work)
	}
	s.seen[path] = work
	return nil
}
func (s *Scanner) relativeRoot(path string) (string, string, bool) {
	best, rel := "", ""
	for _, root := range s.roots {
		if r, err := filepath.Rel(root, path); err == nil && r != ".." && !strings.HasPrefix(r, ".."+string(filepath.Separator)) && len(root) > len(best) {
			best, rel = root, r
		}
	}
	return best, rel, best != ""
}
func (s *Scanner) Prioritize(directory string) error {
	if s.closed {
		return fs.ErrClosed
	}
	if directory == "" {
		return fmt.Errorf("workspace: empty directory")
	}
	path, err := filepath.Abs(directory)
	if err != nil {
		return err
	}
	_, rel, inside := s.relativeRoot(path)
	if !inside {
		return fmt.Errorf("workspace: priority directory %q outside roots", path)
	}
	for _, part := range strings.Split(rel, string(filepath.Separator)) {
		if s.excluded[part] {
			return fmt.Errorf("workspace: priority directory %q excluded", path)
		}
	}
	return s.enqueue(path, true, false)
}
func (s *Scanner) urgent() bool {
	return s.pending.Front() != nil && s.pending.Front().priority
}
func (s *Scanner) issue(batch *Batch, path string, err error) {
	s.incomplete, batch.Issues = true, append(batch.Issues, ScanIssue{path, err})
}
func (s *Scanner) Next(ctx context.Context, maxWork int) (batch Batch, err error) {
	if s.closed {
		return batch, fs.ErrClosed
	}
	if ctx == nil || maxWork <= 0 || maxWork > 4096 {
		return batch, fmt.Errorf("workspace: context and work budget (1..4096) required")
	}
	defer func() {
		batch.Pending = s.pending.Len()
		if s.active != nil {
			batch.Pending++
		}
		if s.paused != nil {
			batch.Pending++
		}
		batch.Done = batch.Pending == 0
		batch.Complete = batch.Done && !s.incomplete && !s.closed
		batch.Complete = batch.Complete && err == nil
	}()
	for batch.Visited < maxWork {
		if err := ctx.Err(); err != nil {
			return batch, err
		}
		if s.active != nil && !s.active.work.priority && s.urgent() {
			s.paused, s.active = s.active, nil
		}
		if s.active == nil {
			if s.paused != nil && !s.urgent() {
				s.active, s.paused = s.paused, nil
				continue
			}
			work := s.pending.Front()
			if work == nil {
				break
			}
			file, oerr := s.openDirectory(ctx, work)
			batch.Visited++
			if oerr != nil && ctx.Err() != nil {
				return batch, ctx.Err()
			}
			s.pending.Remove(work)
			work.queued = false
			if oerr != nil {
				s.seen[work.path] = nil
				s.issue(&batch, work.path, oerr)
			} else {
				s.active = &directoryCursor{work: work, file: file}
			}
			continue
		}
		if len(s.active.entries) != 0 {
			entry := s.active.entries[0]
			s.active.entries, batch.Visited = s.active.entries[1:], batch.Visited+1
			typ := entry.Type()
			if typ&os.ModeSymlink != 0 {
				continue
			}
			if typ.IsDir() {
				if !s.excluded[entry.Name()] {
					if p := joinChild(s.active.work.path, entry.Name()); s.enqueue(p, s.active.work.priority, true) != nil {
						s.issue(&batch, p, ErrLimit)
					}
				}
				continue
			}
			if len(s.extensions) != 0 && !s.extensions[strings.ToLower(filepath.Ext(entry.Name()))] {
				continue
			}
			if typ.IsRegular() {
				batch.Files = append(batch.Files, joinChild(s.active.work.path, entry.Name()))
			}
			continue
		}
		if s.active.err != nil {
			cur := s.active
			if !errors.Is(cur.err, io.EOF) {
				s.issue(&batch, cur.work.path, cur.err)
			}
			if cerr := cur.file.Close(); cerr != nil {
				s.issue(&batch, cur.work.path, cerr)
			}
			s.seen[cur.work.path], s.active = nil, nil
			continue
		}
		if s.active.entries, s.active.err = s.active.file.ReadDir(min(256, maxWork-batch.Visited)); len(s.active.entries) == 0 {
			batch.Visited++
		}
	}
	return batch, nil
}
func (s *Scanner) openDirectory(ctx context.Context, work *directoryWork) (*os.File, error) {
	lstat := func(p string) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if info, err := os.Lstat(p); err != nil {
			return err
		} else if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return fmt.Errorf("workspace: expected directory without symlinks: %s", p)
		}
		return nil
	}
	if work.discovered {
		if err := lstat(work.path); err != nil {
			return nil, err
		}
		return os.Open(work.path)
	}
	cur, rel, inside := s.relativeRoot(work.path)
	if !inside {
		return nil, fmt.Errorf("workspace: directory outside roots")
	}
	if err := lstat(cur); err != nil {
		return nil, err
	}
	if rel != "." {
		for _, part := range strings.Split(rel, string(filepath.Separator)) {
			cur = joinChild(cur, part)
			if err := lstat(cur); err != nil {
				return nil, err
			}
		}
	}
	return os.Open(work.path)
}
func (s *Scanner) Close() error {
	s.closed = true
	var res error
	for _, c := range []*directoryCursor{s.active, s.paused} {
		if c != nil {
			res = errors.Join(res, c.file.Close())
		}
	}
	s.active, s.paused, s.seen = nil, nil, nil
	s.pending = intrusiveList[directoryWork, *directoryWork]{}
	return res
}
