package db

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
)

func (s *Store) NormalizeRelativeLibraryPaths(ctx context.Context) (int, error) {
	libs, err := s.Core.GetAllLibraries(ctx)
	if err != nil {
		return 0, err
	}
	rewritten := 0
	for _, l := range libs {
		root := filepath.Clean(l.Path)
		if filepath.IsAbs(root) {
			continue
		}
		newRoot, err := filepath.Abs(root)
		if err != nil {
			return rewritten, fmt.Errorf("abs %q: %w", root, err)
		}
		if newRoot == root {
			continue
		}
		if err := s.rewriteLibraryRoot(ctx, l.ID, root, newRoot); err != nil {
			return rewritten, fmt.Errorf("library %d %q: %w", l.ID, l.Path, err)
		}
		rewritten++
	}
	return rewritten, nil
}

func (s *Store) rewriteLibraryRoot(ctx context.Context, libID int, oldRoot, newRoot string) error {
	parentOld, parentNew := filepath.Dir(oldRoot), filepath.Dir(newRoot)
	remap := func(p string) string {
		switch {
		case p == oldRoot:
			return newRoot
		case strings.HasPrefix(p, oldRoot+string(filepath.Separator)):
			return newRoot + p[len(oldRoot):]
		case p == parentOld:
			return parentNew
		default:
			return p
		}
	}
	return s.ExecTx(ctx, func(ts *Store) error {
		if err := ts.Core.SetLibraryPath(ctx, libID, newRoot); err != nil {
			return err
		}
		folders, err := ts.Core.ListFolderRefs(ctx, libID)
		if err != nil {
			return err
		}
		for _, f := range folders {
			nid, npar := remap(f.ID), remap(f.ParentID)
			if nid != f.ID || npar != f.ParentID {
				if err := ts.Core.RenameFolder(ctx, f.ID, nid, npar); err != nil {
					return err
				}
			}
		}
		media, err := ts.Scanner.ListMediaFiles(ctx)
		if err != nil {
			return err
		}
		for path, ref := range media {
			npath := remap(path)
			if npath != path {
				if err := ts.Scanner.RenameMediaPath(ctx, ref.ID, npath, remap(filepath.Dir(path))); err != nil {
					return err
				}
			}
		}
		files, err := ts.Scanner.ListScanFiles(ctx)
		if err != nil {
			return err
		}
		for _, f := range files {
			npath := remap(f.Path)
			if npath != f.Path {
				if err := ts.Scanner.RenameScanFilePath(ctx, f.Path, npath); err != nil {
					return err
				}
			}
		}
		return nil
	})
}
