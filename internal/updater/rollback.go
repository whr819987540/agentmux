package updater

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"
)

// PrevSuffix names the copy of the previous binary a self-update keeps next to
// the executable (R3-M-19).
const PrevSuffix = ".prev"

// PreviousPath is where KeepPrevious stores the binary it replaces.
func PreviousPath(exePath string) string { return exePath + PrevSuffix }

// KeepPrevious stores the current exePath as exePath.prev, replacing an older
// copy. It hard-links when it can (same directory, no extra space) and copies
// otherwise. The previous copy is replaced only once the new one is complete.
func KeepPrevious(exePath string) error {
	if _, err := os.Stat(exePath); err != nil {
		return err
	}
	dir := filepath.Dir(exePath)
	tmp := filepath.Join(dir, fmt.Sprintf(".%s.prev-%d.tmp", filepath.Base(exePath), time.Now().UnixNano()))
	if err := os.Link(exePath, tmp); err != nil {
		if err := copyFile(exePath, tmp); err != nil {
			_ = os.Remove(tmp)
			return err
		}
	}
	if err := os.Rename(tmp, PreviousPath(exePath)); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

// RollbackResult says what Rollback did.
type RollbackResult struct {
	Executable string
	// Restored is the file that was exePath.prev and is now exePath.
	Restored string
	// Kept is where the version that was rolled back now lives (exePath.prev), so
	// running Rollback again rolls forward.
	Kept string
	// RestoredModTime is the modification time of the restored binary.
	RestoredModTime time.Time
}

// ErrNoPrevious means there is no exePath.prev to roll back to.
var ErrNoPrevious = errors.New("no previous version to roll back to")

// Rollback swaps exePath and exePath.prev. At every step exePath is a complete
// binary: the current one is hard-linked (or copied) aside first, then the
// previous one is renamed over exePath atomically, then the aside copy becomes
// the new exePath.prev. The running service is not touched; restart it to run
// the restored version (a crash-looping service picks it up on its next start).
func Rollback(exePath string) (RollbackResult, error) {
	res := RollbackResult{Executable: exePath, Kept: PreviousPath(exePath)}
	prev := PreviousPath(exePath)
	info, err := os.Stat(prev)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return res, fmt.Errorf("%w (%s does not exist)", ErrNoPrevious, prev)
		}
		return res, err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0o111 == 0 {
		return res, fmt.Errorf("%s is not an executable file", prev)
	}
	res.Restored = prev
	res.RestoredModTime = info.ModTime()

	dir := filepath.Dir(exePath)
	aside := filepath.Join(dir, fmt.Sprintf(".%s.rollback-%d.tmp", filepath.Base(exePath), time.Now().UnixNano()))
	haveCurrent := true
	if err := os.Link(exePath, aside); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			haveCurrent = false
		} else if err := copyFile(exePath, aside); err != nil {
			_ = os.Remove(aside)
			return res, fmt.Errorf("keep the current binary: %w", err)
		}
	}
	if err := os.Rename(prev, exePath); err != nil {
		_ = os.Remove(aside)
		return res, fmt.Errorf("restore %s: %w", prev, err)
	}
	if !haveCurrent {
		res.Kept = ""
		return res, nil
	}
	if err := os.Rename(aside, prev); err != nil {
		_ = os.Remove(aside)
		res.Kept = ""
		return res, fmt.Errorf("rolled back, but keeping the replaced version as %s failed: %w", prev, err)
	}
	return res, nil
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	info, err := in.Stat()
	if err != nil {
		return err
	}
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, info.Mode().Perm())
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	if err := out.Sync(); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}
