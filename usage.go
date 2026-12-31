package media

import (
	"context"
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
