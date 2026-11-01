package media

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
	"unicode"
)

// writeAtomic streams r into dest via a temp file in the same folder, so a half written upload
// never shows up under the real name. Returns the byte count and sha256.
func writeAtomic(dest string, r io.Reader) (int64, string, error) {
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return 0, "", err
	}
	tmp, err := os.CreateTemp(filepath.Dir(dest), ".upload-*")
	if err != nil {
		return 0, "", err
	}
	defer os.Remove(tmp.Name()) // no-op once renamed

	h := sha256.New()
	n, err := io.Copy(tmp, io.TeeReader(r, h))
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return 0, "", err
	}
	if err := os.Rename(tmp.Name(), dest); err != nil {
		return 0, "", err
	}
	return n, hex.EncodeToString(h.Sum(nil)), nil
}

// within joins rel onto root, refusing anything that would land outside it
func within(root, rel string) (string, error) {
	root = filepath.Clean(root)
	p := filepath.Join(root, filepath.FromSlash(path.Clean("/"+rel)))
	if p != root && !strings.HasPrefix(p, root+string(filepath.Separator)) {
		return "", errors.New("path escapes its root")
	}
	return p, nil
}

// imageDiskPath maps an image's public URL (Image.Image) back onto ImageRoot. Older records saved
// before media (e.g. scribe's "/static/foo.jpg") resolve the same way as long as ImagePath matches.
func (s *Service) imageDiskPath(publicPath string) (string, error) {
	rel, ok := strings.CutPrefix(publicPath, s.cfg.ImagePath+"/")
	if !ok {
		return "", errors.New("image isn't under " + s.cfg.ImagePath)
	}
	return within(s.cfg.ImageRoot, rel)
}

// safeFilename keeps a download name readable while making it safe as a single path segment
func safeFilename(name string) string {
	name = filepath.Base(strings.ReplaceAll(name, "\\", "/"))
	var b strings.Builder
	for _, r := range name {
		switch {
		case unicode.IsLetter(r), unicode.IsDigit(r), r == '.', r == '-', r == '_':
			b.WriteRune(r)
		case unicode.IsSpace(r):
			b.WriteRune('-')
		}
	}
	out := strings.Trim(b.String(), ".-")
	if len(out) > 120 {
		ext := filepath.Ext(out)
		if len(ext) > 20 {
			ext = ""
		}
		out = out[:120-len(ext)] + ext
	}
	if out == "" {
		out = "file"
	}
	return out
}

// removeQuietly deletes files that may already be gone; the row is the source of truth, so a
// leftover file is only wasted disk
func removeQuietly(paths ...string) {
	for _, p := range paths {
		os.Remove(p)
	}
}
