package media

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"hash"
	"io"
	"path/filepath"
	"strings"
	"unicode"
)

// Storage is where uploads' bytes live: Disk by default, or anything else (S3, Bunny storage) that can
// put, open and delete by key. Keys are relative and slash separated, e.g. "<site>/<ulid>.jpg". media
// builds every key itself, and every database record, size and sha256 stays in media, so a Storage
// only moves bytes.
type Storage interface {
	// Put stores r under key, replacing whatever was there. It shouldn't leave a half written
	// object under key if it fails.
	Put(ctx context.Context, key string, r io.Reader, contentType string) error
	// Open reads key back. A key that isn't there is an error wrapping fs.ErrNotExist.
	Open(ctx context.Context, key string) (io.ReadCloser, error)
	// Delete removes the keys that are there and ignores the ones that aren't
	Delete(ctx context.Context, keys ...string) error
}

// PublicStorage is a Storage that serves what it holds from its own URLs, a CDN. Website images on
// one are linked to there; App images never are, they only go out through ImageServer.
type PublicStorage interface {
	Storage
	// URL is where key is served from, e.g. /uploads/images/<key> or https://cdn.example.com/<key>.
	// It's what's saved in the image table, so pick it once: changing it later strands existing rows.
	URL(key string) string
	// Key is URL backwards. false for a url this storage doesn't serve.
	Key(url string) (string, bool)
}

// hashing counts and hashes what's read through it, for a file's size and sha256
type hashing struct {
	r io.Reader
	h hash.Hash
	n int64
}

func newHashing(r io.Reader) *hashing { return &hashing{r: r, h: sha256.New()} }

func (h *hashing) Read(p []byte) (int, error) {
	n, err := h.r.Read(p)
	h.n += int64(n)
	h.h.Write(p[:n])
	return n, err
}

func (h *hashing) sum() string { return hex.EncodeToString(h.h.Sum(nil)) }

// errEscapes is a key that would land outside a storage's root
var errEscapes = errors.New("path escapes its root")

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
