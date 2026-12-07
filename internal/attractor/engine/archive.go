package engine

import (
	"archive/tar"
	"compress/gzip"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
)

type tarFilter func(relPath string, entry fs.DirEntry) bool

func normalizeArchiveRelPath(relPath string) string {
	rel := filepath.ToSlash(relPath)
	for strings.HasPrefix(rel, "./") {
		rel = strings.TrimPrefix(rel, "./")
	}
	return rel
}

func isPriorVisitPath(relPath string) bool {
	rel := normalizeArchiveRelPath(relPath)
	if rel == "" || rel == "." {
		return false
	}
	first := rel
	if idx := strings.IndexByte(rel, '/'); idx >= 0 {
		first = rel[:idx]
	}
	if !strings.HasPrefix(first, "visit_") {
		return false
	}
	suffix := strings.TrimPrefix(first, "visit_")
	if suffix == "" {
		return false
	}
	for i := 0; i < len(suffix); i++ {
		if suffix[i] < '0' || suffix[i] > '9' {
			return false
		}
	}
	return true
}

func isStageArchiveFile(relPath string) bool {
	rel := normalizeArchiveRelPath(relPath)
	if rel == "" || rel == "." {
		return false
	}
	base := path.Base(rel)
	return base == "stage.tgz" || base == "stage.tgz.tmp"
}

func isRunArchiveFile(relPath string) bool {
	rel := normalizeArchiveRelPath(relPath)
	if rel == "" || rel == "." {
		return false
	}
	base := path.Base(rel)
	return base == "run.tgz" || base == "run.tgz.tmp"
}

func isSensitiveCodexStatePath(relPath string) bool {
	rel := normalizeArchiveRelPath(relPath)
	if rel == "" || rel == "." {
		return false
	}
	parts := strings.Split(rel, "/")
	for _, part := range parts {
		if part == "codex-home" || strings.HasPrefix(part, "codex-home-retry") {
			return true
		}
	}
	// Defense-in-depth in case sensitive codex files are copied outside codex-home.
	for i := 0; i+1 < len(parts); i++ {
		if parts[i] != ".codex" {
			continue
		}
		if parts[i+1] == "auth.json" || parts[i+1] == "config.toml" {
			return true
		}
	}
	return false
}

func includeInStageArchive(rel string, _ fs.DirEntry) bool {
	if isStageArchiveFile(rel) {
		return false
	}
	if isPriorVisitPath(rel) {
		return false
	}
	if isSensitiveCodexStatePath(rel) {
		return false
	}
	return true
}

func includeInRunArchive(rel string, _ fs.DirEntry) bool {
	norm := normalizeArchiveRelPath(rel)
	if isRunArchiveFile(norm) || isStageArchiveFile(norm) {
		return false
	}
	if norm == "worktree" || strings.HasPrefix(norm, "worktree/") {
		return false
	}
	if isSensitiveCodexStatePath(norm) {
		return false
	}
	return true
}

func writeTarGz(dstPath string, srcDir string, include tarFilter) error {
	srcDir = filepath.Clean(srcDir)
	if srcDir == "." || srcDir == string(filepath.Separator) {
		return fmt.Errorf("refusing to tar root dir: %s", srcDir)
	}
	if include == nil {
		include = func(string, fs.DirEntry) bool { return true }
	}

	var files []string
	err := filepath.WalkDir(srcDir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if path == srcDir {
			return nil
		}
		rel, err := filepath.Rel(srcDir, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if rel == "." || rel == "" {
			return nil
		}
		if !include(rel, d) {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		files = append(files, path)
		return nil
	})
	if err != nil {
		return err
	}
	sort.SliceStable(files, func(i, j int) bool { return files[i] < files[j] })

	if err := os.MkdirAll(filepath.Dir(dstPath), 0o755); err != nil {
		return err
	}
	tmp := dstPath + ".tmp"
	f, err := os.Create(tmp)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()

	gz := gzip.NewWriter(f)
	defer func() { _ = gz.Close() }()
	tw := tar.NewWriter(gz)
	defer func() { _ = tw.Close() }()

	for _, path := range files {
		rel, err := filepath.Rel(srcDir, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		rel = strings.TrimPrefix(rel, "./")
		if rel == "" || rel == "." {
			continue
		}
		info, err := os.Lstat(path)
		if err != nil {
			return err
		}
		link := ""
		if info.Mode()&os.ModeSymlink != 0 {
			link, _ = os.Readlink(path)
		}
		hdr, err := tar.FileInfoHeader(info, link)
		if err != nil {
			return err
		}
		hdr.Name = rel
		if err := tw.WriteHeader(hdr); err != nil {
			return err
		}
		if info.Mode().IsRegular() {
			r, err := os.Open(path)
			if err != nil {
				return err
			}
			_, copyErr := io.Copy(tw, r)
			_ = r.Close()
			if copyErr != nil {
				return copyErr
			}
		}
	}

	if err := tw.Close(); err != nil {
		return err
	}
	if err := gz.Close(); err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, dstPath)
}
