package media

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"path"
	"strings"

	"github.com/jackc/pgx/v5"
)

// Usage is what a site has stored
type Usage struct {
	Images     int64 `json:"images"`
	ImageBytes int64 `json:"imageBytes"`
	Files      int64 `json:"files"`
	FileBytes  int64 `json:"fileBytes"`
}

// Bytes is images and files together
func (u Usage) Bytes() int64 { return u.ImageBytes + u.FileBytes }

// Usage totals a site's images (originals and crops) and files, from their rows
func (s *Service) Usage(ctx context.Context, siteUlid string) (Usage, error) {
	var u Usage
	err := s.db.QueryRow(ctx, `SELECT count(*), coalesce(sum(size), 0) FROM image WHERE site_ulid = $1`, siteUlid).Scan(&u.Images, &u.ImageBytes)
	if err != nil {
		return u, err
	}
	err = s.db.QueryRow(ctx, `SELECT count(*), coalesce(sum(size), 0) FROM file WHERE site_ulid = $1`, siteUlid).Scan(&u.Files, &u.FileBytes)
	return u, err
}

// Reconcile brings images saved by an older media, or before the app's Kind changed, up to date:
// an image of the wrong kind (five sizes in an App, single in a Website) is processed again, which
// also removes its old crops, and an image with no size is measured from storage without being
// processed again. Every site's, so call it from the app (at startup, say), not a request. Each
// image is done once, so it's cheap to call again.
func (s *Service) Reconcile(ctx context.Context) error {
	wantSingle := s.cfg.Kind == App
	rows, err := s.db.Query(ctx, imageSelect+` WHERE is_single <> $1 OR size = 0`, wantSingle)
	if err != nil {
		return err
	}
	images, err := pgx.CollectRows(rows, scanImage)
	if err != nil {
		return err
	}
	var errs []error
	for _, img := range images {
		if err := s.reconcileImage(ctx, img, wantSingle); err != nil {
			errs = append(errs, err)
			s.log.Warn("media: reconciling image", "image", img.ImageUlid, "err", err)
		}
	}
	return errors.Join(errs...)
}

func (s *Service) reconcileImage(ctx context.Context, img *Image, wantSingle bool) error {
	if img.IsSingle != wantSingle {
		if _, err := s.db.Exec(ctx, `UPDATE image SET is_single = $3 WHERE site_ulid = $1 AND image_ulid = $2`,
			img.SiteUlid, img.ImageUlid, wantSingle); err != nil {
			return err
		}
		return s.ProcessImage(ctx, img.SiteUlid, img.ImageUlid)
	}
	key, ok := s.imageKey(img.Image)
	if !ok {
		return errors.New(img.Image + " isn't in the image storage")
	}
	base := strings.TrimSuffix(key, path.Ext(key))
	keys := []string{key}
	for _, sz := range img.sizes() {
		keys = append(keys, cropKey(base, sz))
	}
	var size int64
	for _, k := range keys {
		n, err := s.measure(ctx, k)
		if err != nil {
			return err
		}
		size += n
	}
	_, err := s.db.Exec(ctx, `UPDATE image SET size = $3 WHERE site_ulid = $1 AND image_ulid = $2`, img.SiteUlid, img.ImageUlid, size)
	return err
}

// measure is key's length in storage, 0 when it isn't there (a crop not made yet)
func (s *Service) measure(ctx context.Context, key string) (int64, error) {
	rc, err := s.images.Open(ctx, key)
	if errors.Is(err, fs.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	defer rc.Close()
	return io.Copy(io.Discard, rc)
}
