package media

import (
	"errors"
	"os"
	"path/filepath"

	"github.com/google/uuid"
	"golang.org/x/sys/unix"
)

type Files struct{ root *os.Root }

func NewFiles(dir string) (*Files, error) {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	r, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	return &Files{r}, nil
}
func (f *Files) Close() error { return f.root.Close() }
func key(id string) (string, error) {
	u, err := uuid.Parse(id)
	if err != nil || u.Version() != 4 || u.Variant() != uuid.RFC4122 || u.String() != id {
		return "", ErrNotFound
	}
	return filepath.Join(id[:2], id), nil
}
func (f *Files) syncDir(path string) error {
	d, err := f.root.Open(path)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}
func (f *Files) Create(id string) (*os.File, error) {
	k, err := key(id)
	if err != nil {
		return nil, err
	}
	if err = f.root.Mkdir(id[:2], 0700); err != nil && !errors.Is(err, os.ErrExist) {
		return nil, err
	}
	if err = f.syncDir("."); err != nil {
		return nil, err
	}
	return f.root.OpenFile(k+".part", os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
}
func (f *Files) Commit(id string) error {
	k, err := key(id)
	if err != nil {
		return err
	}
	// A hard link atomically publishes without replacing an existing object; both paths are siblings.
	if err = f.root.Link(k+".part", k); err != nil {
		return err
	}
	if err = f.root.Remove(k + ".part"); err != nil {
		return err
	}
	return f.syncDir(id[:2])
}
func (f *Files) Open(id string) (*os.File, error) {
	k, err := key(id)
	if err != nil {
		return nil, err
	}
	return f.root.Open(k)
}
func (f *Files) Remove(id string) error {
	k, err := key(id)
	if err != nil {
		return err
	}
	for _, p := range []string{k + ".part", k} {
		if err = f.root.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	if err = f.syncDir(id[:2]); errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}
func (f *Files) Available() (uint64, error) {
	d, err := f.root.Open(".")
	if err != nil {
		return 0, err
	}
	defer d.Close()
	var st unix.Statfs_t
	if err = unix.Fstatfs(int(d.Fd()), &st); err != nil {
		return 0, err
	}
	return st.Bavail * uint64(st.Bsize), nil
}
