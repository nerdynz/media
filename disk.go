package media

import (
	"context"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"
)

// Disk is Storage on the local filesystem, under Root
type Disk struct {
	Root string
}

func (d *Disk) path(key string) (string, error) { return within(d.Root, key) }

// Put writes via a temp file in the same folder, so a half written upload never shows up under key
func (d *Disk) Put(_ context.Context, key string, r io.Reader, _ string) error {
	dest, err := d.path(key)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(dest), ".upload-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name()) // no-op once renamed

	_, err = io.Copy(tmp, r)
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	return os.Rename(tmp.Name(), dest)
}

// Open gives an *os.File, so downloads can answer range requests. A folder isn't a key.
func (d *Disk) Open(_ context.Context, key string) (io.ReadCloser, error) {
	p, err := d.path(key)
	if err != nil {
		return nil, err
	}
	f, err := os.Open(p)
	if err != nil {
		return nil, err
	}
	if st, err := f.Stat(); err != nil || st.IsDir() {
		f.Close()
		return nil, &fs.PathError{Op: "open", Path: key, Err: fs.ErrNotExist}
	}
	return f, nil
}

// Delete also removes a key's folder once it's empty (a file's own folder), but never Root
func (d *Disk) Delete(_ context.Context, keys ...string) error {
	root := filepath.Clean(d.Root)
	for _, key := range keys {
		p, err := d.path(key)
		if err != nil {
			return err
		}
		if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
			return err
		}
		if dir := filepath.Dir(p); dir != root {
			os.Remove(dir) // fails, harmlessly, while anything's left in it
		}
	}
	return nil
}

// Server serves Root as public static files, with paths relative to it. It never lists folders.
func (d *Disk) Server() http.Handler {
	files := http.FileServer(noDirs{http.Dir(d.Root)})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		files.ServeHTTP(w, r)
	})
}

// noDirs stops http.FileServer listing folders
type noDirs struct{ fs http.FileSystem }

func (n noDirs) Open(name string) (http.File, error) {
	f, err := n.fs.Open(name)
	if err != nil {
		return nil, err
	}
	if st, err := f.Stat(); err == nil && st.IsDir() {
		f.Close()
		// fs.ErrNotExist, not errNotFound: http.FileServer only answers 404 for the standard one
		return nil, fs.ErrNotExist
	}
	return f, nil
}

// within joins rel onto root, refusing anything that would land outside it
func within(root, rel string) (string, error) {
	root = filepath.Clean(root)
	p := filepath.Join(root, filepath.FromSlash(path.Clean("/"+rel)))
	if p != root && !strings.HasPrefix(p, root+string(filepath.Separator)) {
		return "", errEscapes
	}
	return p, nil
}
