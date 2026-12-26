package setup

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
)

// LockState holds an advisory lock on the directory itself across startup,
// recovery and shutdown. A lock file replaced during restore would not suffice.
func LockState(dir string) (*os.File, error) {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	info, err := os.Lstat(filepath.Clean(dir))
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, errors.New("state path must be a dedicated directory, not a symlink")
	}
	for _, protected := range []string{"/", ".", os.TempDir(), os.Getenv("HOME")} {
		if existing, err := os.Stat(protected); err == nil && os.SameFile(info, existing) {
			return nil, errors.New("choose a dedicated state subdirectory")
		}
	}
	f, err := os.Open(dir)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		return nil, fmt.Errorf("cannot lock state directory (stop any other instance): %w", err)
	}
	if err := checkState(dir); err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

const tokenFile = "setup-token"

func checkState(dir string) error {
	_, err := os.Lstat(filepath.Join(dir, "settings.json"))
	fresh := errors.Is(err, fs.ErrNotExist)
	if err != nil && !fresh {
		return err
	}
	for _, name := range []string{"settings.json", "routes.json", "blocked-ips.json", "geo-quota.json", tokenFile, "certs", "tailscale"} {
		path := filepath.Join(dir, name)
		info, err := os.Lstat(path)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		if fresh && name != tokenFile {
			return errors.New("existing gateway data without settings.json: restore the complete backup before starting")
		}
		if info.IsDir() != (name == "certs" || name == "tailscale") {
			return fmt.Errorf("unexpected file type for %s", name)
		}
		if err := filepath.WalkDir(path, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				return os.Chmod(p, 0700)
			}
			if !d.Type().IsRegular() {
				return fmt.Errorf("refusing link or special file in gateway state: %s", p)
			}
			i, err := d.Info()
			if err != nil {
				return err
			}
			if stat, ok := i.Sys().(*syscall.Stat_t); ok && stat.Nlink > 1 {
				return fmt.Errorf("refusing hard-linked state file: %s", p)
			}
			return os.Chmod(p, 0600)
		}); err != nil {
			return err
		}
	}
	return nil
}

// PrepareToken replaces any unclaimed token after a restart. Only the
// authenticated claim path consumes it. No token is written for claimed state.
func (s *Server) PrepareToken() error {
	path := filepath.Join(filepath.Dir(s.store.path), tokenFile)
	if err := s.removeToken(); err != nil {
		return err
	}
	if s.store.Get().PasswordHash != "" {
		return nil
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	if _, err := f.WriteString(s.setupToken + "\n"); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

func (s *Server) removeToken() error {
	err := os.Remove(filepath.Join(filepath.Dir(s.store.path), tokenFile))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}
