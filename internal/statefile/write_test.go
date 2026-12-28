package statefile

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestDurabilityWarningUntilConfirmedReplacement(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "state.json")
	w := Writer{Sync: func(f *os.File) error {
		if f.Name() == dir {
			return os.ErrPermission
		}
		return f.Sync()
	}}
	err := w.Replace(path, []byte("committed"))
	if !errors.Is(err, ErrDurability) || !Applied(err) || !w.Uncertain() {
		t.Fatal("missing post-rename warning", err)
	}

	w.Sync = func(*os.File) error { return os.ErrPermission }
	err = w.Replace(path, []byte("rejected"))
	if !errors.Is(err, ErrNotSaved) || Applied(err) || !w.Uncertain() {
		t.Fatal("failed retry hid the earlier warning", err)
	}
	data, err := os.ReadFile(path)
	if err != nil || string(data) != "committed" {
		t.Fatal("failed retry changed state", err)
	}
	files, err := os.ReadDir(dir)
	if err != nil || len(files) != 1 {
		t.Fatal("temporary file left behind", err)
	}
	fi, err := files[0].Info()
	if err != nil || fi.Mode().Perm()&0077 != 0 {
		t.Fatal("state file permissions must remain private", err)
	}
	w.Sync = nil
	if err := w.Replace(path, data); err != nil || w.Uncertain() {
		t.Fatal("successful retry did not clear warning", err)
	}
}
