package sync

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

func classifyFileApply(destPath string, incoming []byte, overwrite bool) (string, error) {
	existing, err := os.ReadFile(destPath)
	if err != nil {
		if os.IsNotExist(err) {
			return "add", nil
		}
		return "", fmt.Errorf("sync: read existing %s: %w", destPath, err)
	}
	if sha256Hex(existing) == sha256Hex(incoming) {
		return "unchanged", nil
	}
	if overwrite {
		return "update", nil
	}
	return "skip", nil
}

func readBoundedRegularFile(rootDir, fullPath string) ([]byte, time.Time, bool, error) {
	fi, err := os.Lstat(fullPath)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, time.Time{}, false, nil
		}
		return nil, time.Time{}, false, err
	}
	if fi.Mode()&os.ModeSymlink != 0 {
		if err := verifyPathInsideRoot(rootDir, fullPath); err != nil {
			return nil, time.Time{}, false, err
		}
		fi, err = os.Stat(fullPath)
		if err != nil {
			return nil, time.Time{}, false, err
		}
	}
	if !fi.Mode().IsRegular() {
		return nil, time.Time{}, false, nil
	}
	if fi.Size() > MaxBundleFileBytes {
		return nil, time.Time{}, false, fmt.Errorf("%w: file %s exceeds %d bytes", ErrInvalidBundle, fullPath, MaxBundleFileBytes)
	}
	data, err := os.ReadFile(fullPath)
	if err != nil {
		return nil, time.Time{}, false, err
	}
	return data, fi.ModTime(), true, nil
}

func safeTargetPath(rootDir, relOSPath string) (string, error) {
	absRoot, err := filepath.Abs(rootDir)
	if err != nil {
		return "", fmt.Errorf("%w: resolve root: %v", ErrInvalidBundle, err)
	}
	joined := filepath.Join(absRoot, relOSPath)
	rel, err := filepath.Rel(absRoot, joined)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return "", fmt.Errorf("%w: target path %q escapes root", ErrInvalidBundle, relOSPath)
	}
	// If any existing ancestor or the target itself is a symlink, verify it stays inside absRoot.
	resolvedRoot := absRoot
	if rr, err := filepath.EvalSymlinks(absRoot); err == nil {
		resolvedRoot = rr
	}
	check := joined
	for {
		if fi, err := os.Lstat(check); err == nil {
			if fi.Mode()&os.ModeSymlink != 0 {
				if err := verifyPathInsideRoot(resolvedRoot, check); err != nil {
					return "", err
				}
			}
			if rr, err := filepath.EvalSymlinks(check); err == nil {
				if !isWithinRoot(resolvedRoot, rr) {
					return "", fmt.Errorf("%w: target path %q escapes root via symlink", ErrInvalidBundle, relOSPath)
				}
			}
			break
		}
		parent := filepath.Dir(check)
		if parent == check {
			break
		}
		check = parent
	}
	return joined, nil
}

func verifyPathInsideRoot(rootDir, target string) error {
	absRoot, err := filepath.Abs(rootDir)
	if err != nil {
		return fmt.Errorf("%w: resolve root: %v", ErrInvalidBundle, err)
	}
	if rr, err := filepath.EvalSymlinks(absRoot); err == nil {
		absRoot = rr
	}
	resolved, err := filepath.EvalSymlinks(target)
	if err != nil {
		return fmt.Errorf("%w: resolve symlink %s: %v", ErrInvalidBundle, target, err)
	}
	if !isWithinRoot(absRoot, resolved) {
		return fmt.Errorf("%w: symlink %s escapes workspace root", ErrInvalidBundle, target)
	}
	return nil
}

func isWithinRoot(root, candidate string) bool {
	rel, err := filepath.Rel(root, candidate)
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))
}

func writeFileAtomic(dest string, data []byte, perm os.FileMode) error {
	f, err := os.CreateTemp(filepath.Dir(dest), filepath.Base(dest)+".*.tmp")
	if err != nil {
		return err
	}
	tmpName := f.Name()
	defer func() { _ = os.Remove(tmpName) }() //nolint:errcheck // no-op after rename
	_, err = f.Write(data)
	if err = errors.Join(err, f.Chmod(perm), f.Sync(), f.Close()); err != nil {
		return err
	}
	return os.Rename(tmpName, dest)
}

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}
