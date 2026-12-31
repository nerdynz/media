package media

import (
	"context"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"
)

// Disk is Storage on the local filesystem, under Root. Set URLPath to serve it as PublicStorage:
// Server serves Root at URLPath, which is how images are served unless they're on a CDN.
type Disk struct {
	Root    string
	URLPath string // e.g. "/uploads/images", no trailing slash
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

// Open gives an *os.File, so downloads can answer range requests
func (d *Disk) Open(_ context.Context, key string) (io.ReadCloser, error) {
	p, err := d.path(key)
	if err != nil {
		return nil, err
	}
	return os.Open(p)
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

func (d *Disk) URL(key string) string { return d.URLPath + "/" + key }

// Key also resolves records saved before media (e.g. scribe's "/static/foo.jpg") as long as URLPath matches
func (d *Disk) Key(url string) (string, bool) {
	return strings.CutPrefix(url, d.URLPath+"/")
}

// Server serves Root; mount it at URLPath + "/". It never lists folders.
func (d *Disk) Server() http.Handler {
	fs := http.StripPrefix(d.URLPath+"/", http.FileServer(noDirs{http.Dir(d.Root)}))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		fs.ServeHTTP(w, r)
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
		return nil, errNotFound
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
