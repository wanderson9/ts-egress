// Package statefile replaces private gateway state files atomically.
package statefile

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

var (
	ErrNotSaved   = errors.New("state file was not replaced")
	ErrDurability = errors.New("state file was replaced but durability is uncertain")
)

// Applied reports whether a save crossed the rename boundary.
func Applied(err error) bool { return err == nil || errors.Is(err, ErrDurability) }

// Writer belongs to one state file and is protected by its owner's lock.
type Writer struct {
	// Sync defaults to File.Sync. Tests can inject file and directory failures.
	Sync      func(*os.File) error
	uncertain bool
}

func (w *Writer) Uncertain() bool { return w.uncertain }

// Replace uses rename as the commit point. On ErrDurability the caller must
// apply the new state just as on success, including any access revocations.
// A later failure before rename must not clear an existing warning.
func (w *Writer) Replace(path string, data []byte) error {
	sync := w.Sync
	if sync == nil {
		sync = (*os.File).Sync
	}
	dir, err := os.Open(filepath.Dir(path))
	if err != nil {
		return fmt.Errorf("%w: %w", ErrNotSaved, err)
	}
	if err := replace(path, data, sync); err != nil {
		_ = dir.Close()
		return fmt.Errorf("%w: %w", ErrNotSaved, err)
	}
	err = errors.Join(sync(dir), dir.Close())
	w.uncertain = err != nil
	if err != nil {
		return fmt.Errorf("%w: %w", ErrDurability, err)
	}
	return nil
}

func replace(path string, data []byte, sync func(*os.File) error) error {
	f, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+"-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err = f.Write(data); err == nil {
		err = sync(f)
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}
