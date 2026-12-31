package media

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"io"
	"net/http"
	"path"
	"strconv"
	"strings"
	"time"

	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"

	"github.com/jackc/pgx/v5"
	"github.com/oklog/ulid/v2"
	_ "golang.org/x/image/webp"
)

// Image is a row in the image table. The json names match satchel's ImageMeta and the image proto
// the apps used before media, so existing front ends keep working.
type Image struct {
	ImageUlid string `json:"imageUlid"`
	// Image is the original's URL, e.g. /uploads/images/<site>/<ulid>.jpg
	Image          string    `json:"image"`
	OriginalWidth  float64   `json:"originalWidth"`
	OriginalHeight float64   `json:"originalHeight"`
	Top            float64   `json:"top"`
	Left           float64   `json:"left"`
	Scale          float64   `json:"scale"`
	CropWidth      float64   `json:"cropWidth"`
	CropHeight     float64   `json:"cropHeight"`
	SiteUlid       string    `json:"siteUlid"`
	DateCreated    time.Time `json:"dateCreated"`
	DateModified   time.Time `json:"dateModified"`
	IsProcessed    bool      `json:"isProcessed"`
	// IsSingle images have one compressed webp (no bigger than SingleSize) instead of every size in
	// Sizes: every image saved by an App. Recorded so a change of kind doesn't misread old rows
	IsSingle bool `json:"isSingle"`
	// KeepsOriginal App images (uploaded with keepOriginal, e.g. a logo that's recropped and printed)
	// store the upload as Image, with the webp beside it as its crop. Without it, the webp is all
	// there is, and it's Image.
	KeepsOriginal bool `json:"keepsOriginal"`
	// Size is every byte stored for the image: the original, and its crops once processed
	Size int64 `json:"size"`
	// Sizes maps size name (mobile ... fullhd, or single) to its crop's URL, once processed
	Sizes map[string]string `json:"sizes,omitempty"`
}

// URL is the crop for size (see Sizes), or the original when it hasn't been processed yet. A single
// (App) image is one stored webp, given for every size. The version query keeps browsers from showing
// a stale crop after a recrop.
func (i *Image) URL(size string) string {
	if !i.IsProcessed || size == "" {
		return i.Image
	}
	if i.IsSingle && !i.KeepsOriginal {
		return fmt.Sprintf("%s?v=%d", i.Image, i.DateModified.Unix())
	}
	if i.IsSingle {
		size = SingleSize.Name
	}
	base := strings.TrimSuffix(i.Image, path.Ext(i.Image))
	return fmt.Sprintf("%s_%s.webp?v=%d", base, size, i.DateModified.Unix())
}

// Srcset is ready for <img srcset>, with URL("desktop") as a sensible src
func (i *Image) Srcset() string {
	if !i.IsProcessed || i.IsSingle {
		return ""
	}
	parts := make([]string, 0, len(Sizes))
	for _, sz := range Sizes {
		parts = append(parts, fmt.Sprintf("%s %dw", i.URL(sz.Name), sz.Width))
	}
	return strings.Join(parts, ", ")
}

func (i *Image) withSizes() *Image {
	if i.IsProcessed {
		i.Sizes = map[string]string{}
		for _, sz := range i.sizes() {
			i.Sizes[sz.Name] = i.URL(sz.Name)
		}
	}
	return i
}

// sizes are the crops processing writes for this image
func (i *Image) sizes() []Size {
	if i.IsSingle {
		return []Size{SingleSize}
	}
	return Sizes
}

var imageTypes = map[string]string{
	"image/jpeg": ".jpg",
	"image/png":  ".png",
	"image/gif":  ".gif",
	"image/webp": ".webp",
}

// uploadImage backs <image-upload>. With a file it stores a new image, or replaces the original of
// the image named by the ulid field. Without one it only updates that image's crop. The crop
// fields are optional: leave them out (e.g. a plain form post) and the whole image is used.
// Either way the image is (re)processed.
func (s *Service) uploadImage(w http.ResponseWriter, r *http.Request) {
	siteUlid, ok := s.site(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	r.Body = http.MaxBytesReader(w, r.Body, s.cfg.MaxImageBytes+1<<20)
	if err := r.ParseMultipartForm(8 << 20); err != nil {
		http.Error(w, fmt.Sprintf("upload must be a multipart form under %dMB", s.cfg.MaxImageBytes>>20), http.StatusBadRequest)
		return
	}
	defer r.MultipartForm.RemoveAll()

	var img *Image
	if id := r.FormValue("ulid"); id != "" {
		existing, err := s.LoadImage(ctx, siteUlid, id)
		if errors.Is(err, errNotFound) {
			http.Error(w, "image not found", http.StatusNotFound)
			return
		}
		if err != nil {
			s.serverError(w, "loading image", err)
			return
		}
		img = existing
	}

	var oldOriginal string
	// an App image's upload, which is never stored as it is
	var upload []byte
	file, header, err := r.FormFile("file")
	switch {
	case err == nil:
		defer file.Close()
		if header.Size > s.cfg.MaxImageBytes {
			http.Error(w, fmt.Sprintf("images must be under %dMB", s.cfg.MaxImageBytes>>20), http.StatusRequestEntityTooLarge)
			return
		}
		if img == nil {
			img = &Image{ImageUlid: ulid.Make().String(), SiteUlid: siteUlid, DateCreated: time.Now()}
		} else {
			oldOriginal = img.Image
			// the old crop was for the old file. cropFromForm uses the whole new one unless this request sends a crop
			img.Left, img.Top, img.Scale, img.CropWidth, img.CropHeight = 0, 0, 0, 0, 0
		}

		buf := bufio.NewReader(file)
		head, _ := buf.Peek(512)
		ext, ok := imageTypes[http.DetectContentType(head)]
		if !ok {
			http.Error(w, "only jpeg, png, gif and webp images can be uploaded", http.StatusUnsupportedMediaType)
			return
		}
		cfg, _, err := image.DecodeConfig(buf)
		if err != nil {
			http.Error(w, "that file isn't a readable image", http.StatusUnsupportedMediaType)
			return
		}
		img.OriginalWidth, img.OriginalHeight = float64(cfg.Width), float64(cfg.Height)
		if _, err := file.Seek(0, 0); err != nil {
			s.serverError(w, "reading upload", err)
			return
		}
		if s.cfg.Kind == App {
			if upload, err = io.ReadAll(file); err != nil {
				s.serverError(w, "reading upload", err)
				return
			}
			break
		}

		// a fresh name per upload, so a replaced original never comes back out of a browser cache
		key := siteUlid + "/" + ulid.Make().String() + ext
		body := newHashing(file)
		if err := s.images.Put(ctx, key, body, http.DetectContentType(head)); err != nil {
			s.serverError(w, "saving image", err)
			return
		}
		img.Image = s.imageURL(key)
		// the original's, until processing adds the crops
		img.Size = body.n
	case errors.Is(err, http.ErrMissingFile):
		if img == nil {
			http.Error(w, "send a file, or the ulid of an image to recrop", http.StatusBadRequest)
			return
		}
	default:
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	if err := cropFromForm(r, img); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	img.DateModified = time.Now()
	if s.cfg.Kind == App {
		// left out, an existing image stays as it is
		keep := img.KeepsOriginal
		if v := r.FormValue("keepOriginal"); v != "" {
			keep = v == "true" || v == "1"
		}
		s.saveAppImage(ctx, w, img, upload, oldOriginal, keep)
		return
	}
	img.IsSingle = false
	img.IsProcessed = false

	if err := s.saveImage(ctx, img); err != nil {
		s.serverError(w, "saving image", err)
		return
	}
	if oldOriginal != "" && oldOriginal != img.Image {
		s.removeImageFiles(ctx, oldOriginal)
	}
	s.queueProcessing(ctx, img)

	writeJSON(w, http.StatusOK, img)
}

// saveAppImage crops and compresses an App image before answering, so the caller (rich text) can put
// the url straight into what it saves. To keep as little as possible it stores only that one webp,
// and throws the upload away. With keep (a logo that's recropped and printed) the upload is kept as
// the original too, with the webp beside it as its crop.
//
// upload is a new file, or nil to recrop: from the original when one's kept, otherwise from the stored
// webp, which loses a little each time. old is an image a new upload replaces.
func (s *Service) saveAppImage(ctx context.Context, w http.ResponseWriter, img *Image, upload []byte, old string, keep bool) {
	fromStored := upload == nil
	if fromStored {
		key, ok := s.imageKey(img.Image)
		if !ok {
			s.serverError(w, "loading image", errors.New(img.Image+" isn't in the image storage"))
			return
		}
		rc, err := s.images.Open(ctx, key)
		if err != nil {
			s.serverError(w, "loading image", err)
			return
		}
		upload, err = io.ReadAll(rc)
		rc.Close()
		if err != nil {
			s.serverError(w, "loading image", err)
			return
		}
		// replaced unless it's a kept original, which a recrop keeps
		old = img.Image
	}
	src, _, err := image.Decode(bytes.NewReader(upload))
	if err != nil {
		http.Error(w, "that file isn't a readable image", http.StatusUnsupportedMediaType)
		return
	}
	crop, err := encodeCrop(src, cropRect(img, src.Bounds()), SingleSize.Width, isLosslessImage(upload))
	if err != nil {
		s.serverError(w, "compressing image", err)
		return
	}

	// new keys get a fresh name each time, so a replaced image never comes back out of a browser cache
	var written []string
	put := func(key string, body []byte, contentType string) bool {
		if err := s.images.Put(ctx, key, bytes.NewReader(body), contentType); err != nil {
			s.images.Delete(ctx, written...)
			s.serverError(w, "saving image", err)
			return false
		}
		written = append(written, key)
		return true
	}
	if keep {
		if !fromStored {
			contentType := http.DetectContentType(upload)
			key := img.SiteUlid + "/" + ulid.Make().String() + imageTypes[contentType]
			if !put(key, upload, contentType) {
				return
			}
			img.Image = s.imageURL(key)
		}
		key, _ := s.imageKey(img.Image)
		// the crop goes beside the original, the geometry stays on the original
		if !put(cropKey(strings.TrimSuffix(key, path.Ext(key)), SingleSize), crop.Bytes(), "image/webp") {
			return
		}
		img.Size = int64(len(upload) + crop.Len())
	} else {
		key := img.SiteUlid + "/" + ulid.Make().String() + ".webp"
		if !put(key, crop.Bytes(), "image/webp") {
			return
		}
		img.Image = s.imageURL(key)
		// what's stored is the crop: a recrop is of it, whole unless the cropper says otherwise
		img.OriginalWidth, img.OriginalHeight = float64(crop.bounds.Dx()), float64(crop.bounds.Dy())
		img.Left, img.Top, img.Scale = 0, 0, 1
		img.CropWidth, img.CropHeight = img.OriginalWidth, img.OriginalHeight
		img.Size = int64(crop.Len())
	}
	img.IsSingle, img.IsProcessed, img.KeepsOriginal = true, true, keep
	if err := s.saveImage(ctx, img); err != nil {
		s.images.Delete(ctx, written...)
		s.serverError(w, "saving image", err)
		return
	}
	if old != "" && old != img.Image {
		s.removeImageFiles(ctx, old)
	}
	writeJSON(w, http.StatusOK, img.withSizes())
}

// isLosslessImage is whether an upload is a screenshot, logo or line art (png, gif, lossless webp),
// which lossy compression blurs, rather than a photo
func isLosslessImage(raw []byte) bool {
	switch http.DetectContentType(raw) {
	case "image/png", "image/gif":
		return true
	case "image/webp":
		// a webp's first chunk says which: VP8L is lossless
		return len(raw) >= 16 && string(raw[12:16]) == "VP8L"
	}
	return false
}

// cropFromForm reads the cropper's geometry; any field left out keeps a whole-image default
func cropFromForm(r *http.Request, img *Image) error {
	fields := []struct {
		name string
		dst  *float64
	}{
		{"naturalWidth", &img.OriginalWidth},
		{"naturalHeight", &img.OriginalHeight},
		{"x", &img.Left},
		{"y", &img.Top},
		{"scale", &img.Scale},
		{"cropWidth", &img.CropWidth},
		{"cropHeight", &img.CropHeight},
	}
	for _, f := range fields {
		raw := r.FormValue(f.name)
		if raw == "" {
			continue
		}
		v, err := strconv.ParseFloat(raw, 64)
		if err != nil {
			return fmt.Errorf("%s: %w", f.name, err)
		}
		*f.dst = v
	}
	if img.Scale <= 0 {
		img.Scale = 1
	}
	if img.CropWidth <= 0 || img.CropHeight <= 0 {
		img.Left, img.Top, img.Scale = 0, 0, 1
		img.CropWidth, img.CropHeight = img.OriginalWidth, img.OriginalHeight
	}
	return nil
}

func (s *Service) getImage(w http.ResponseWriter, r *http.Request) {
	siteUlid, ok := s.site(w, r)
	if !ok {
		return
	}
	id, ok := ulidParam(w, r, "/image/")
	if !ok {
		return
	}
	img, err := s.LoadImage(r.Context(), siteUlid, id)
	if errors.Is(err, errNotFound) {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	if err != nil {
		s.serverError(w, "loading image", err)
		return
	}
	writeJSON(w, http.StatusOK, img)
}

func (s *Service) listImages(w http.ResponseWriter, r *http.Request) {
	siteUlid, ok := s.site(w, r)
	if !ok {
		return
	}
	page, limit := pageParams(r)
	ctx := r.Context()

	rows, err := s.db.Query(ctx, imageSelect+` WHERE site_ulid = $1 ORDER BY date_created DESC OFFSET $2 LIMIT $3`, siteUlid, (page-1)*limit, limit)
	if err != nil {
		s.serverError(w, "listing images", err)
		return
	}
	images, err := pgx.CollectRows(rows, scanImage)
	if err != nil {
		s.serverError(w, "listing images", err)
		return
	}
	out := Paged[*Image]{Records: images, Page: page, Limit: limit}
	if err := s.db.QueryRow(ctx, `SELECT count(*) FROM image WHERE site_ulid = $1`, siteUlid).Scan(&out.Total); err != nil {
		s.serverError(w, "counting images", err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Service) deleteImage(w http.ResponseWriter, r *http.Request) {
	siteUlid, ok := s.site(w, r)
	if !ok {
		return
	}
	id, ok := ulidParam(w, r, "/image/")
	if !ok {
		return
	}
	found, err := s.DeleteImage(r.Context(), siteUlid, id)
	if err != nil {
		s.serverError(w, "deleting image", err)
		return
	}
	if !found {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

const imageSelect = `SELECT image_ulid, coalesce(image, ''), coalesce(original_width, 0), coalesce(original_height, 0),
	coalesce("top", 0), coalesce("left", 0), coalesce(scale, 1), coalesce(crop_width, 0), coalesce(crop_height, 0),
	site_ulid, coalesce(date_created, now()), coalesce(date_modified, now()), is_processed, is_single, keeps_original, size FROM image`

func scanImage(row pgx.CollectableRow) (*Image, error) {
	i := &Image{}
	err := row.Scan(&i.ImageUlid, &i.Image, &i.OriginalWidth, &i.OriginalHeight, &i.Top, &i.Left, &i.Scale,
		&i.CropWidth, &i.CropHeight, &i.SiteUlid, &i.DateCreated, &i.DateModified, &i.IsProcessed, &i.IsSingle, &i.KeepsOriginal, &i.Size)
	return i.withSizes(), err
}

// LoadImage is exported for apps rendering images server side, e.g. in templ: img.Srcset()
func (s *Service) LoadImage(ctx context.Context, siteUlid, imageUlid string) (*Image, error) {
	rows, err := s.db.Query(ctx, imageSelect+` WHERE site_ulid = $1 AND image_ulid = $2`, siteUlid, imageUlid)
	if err != nil {
		return nil, err
	}
	img, err := pgx.CollectExactlyOneRow(rows, scanImage)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, errNotFound
	}
	return img, err
}

// LoadImages fetches several at once (missing ulids are skipped), keyed by ulid
func (s *Service) LoadImages(ctx context.Context, siteUlid string, imageUlids []string) (map[string]*Image, error) {
	rows, err := s.db.Query(ctx, imageSelect+` WHERE site_ulid = $1 AND image_ulid = ANY($2)`, siteUlid, imageUlids)
	if err != nil {
		return nil, err
	}
	images, err := pgx.CollectRows(rows, scanImage)
	if err != nil {
		return nil, err
	}
	out := make(map[string]*Image, len(images))
	for _, img := range images {
		out[img.ImageUlid] = img
	}
	return out, nil
}

// saveImage updates, falling back to an insert. Not ON CONFLICT: the primary key is image_ulid in
// scribe's database but (image_ulid, site_ulid) in site partitioned ones like cliq's.
func (s *Service) saveImage(ctx context.Context, i *Image) error {
	tag, err := s.db.Exec(ctx, `
	UPDATE image SET image = $3, original_width = $4, original_height = $5, "top" = $6, "left" = $7, scale = $8,
		crop_width = $9, crop_height = $10, date_modified = $11, is_processed = $12, is_single = $13, size = $14, keeps_original = $15
	WHERE image_ulid = $1 AND site_ulid = $2`,
		i.ImageUlid, i.SiteUlid, i.Image, i.OriginalWidth, i.OriginalHeight, i.Top, i.Left, i.Scale,
		i.CropWidth, i.CropHeight, i.DateModified, i.IsProcessed, i.IsSingle, i.Size, i.KeepsOriginal)
	if err != nil || tag.RowsAffected() > 0 {
		return err
	}
	_, err = s.db.Exec(ctx, `
	INSERT INTO image (image_ulid, site_ulid, image, original_width, original_height, "top", "left", scale, crop_width, crop_height, date_created, date_modified, is_processed, is_single, size, keeps_original)
	VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16)`,
		i.ImageUlid, i.SiteUlid, i.Image, i.OriginalWidth, i.OriginalHeight, i.Top, i.Left, i.Scale,
		i.CropWidth, i.CropHeight, i.DateCreated, i.DateModified, i.IsProcessed, i.IsSingle, i.Size, i.KeepsOriginal)
	return err
}

// DeleteImage removes the row and its files from disk
func (s *Service) DeleteImage(ctx context.Context, siteUlid, imageUlid string) (bool, error) {
	var original string
	err := s.db.QueryRow(ctx, `DELETE FROM image WHERE site_ulid = $1 AND image_ulid = $2 RETURNING coalesce(image, '')`, siteUlid, imageUlid).Scan(&original)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	s.removeImageFiles(ctx, original)
	return true, nil
}

// removeImageFiles deletes an original and every crop made from it, of either kind (a replaced
// original may have been processed before the image became single, or after it stopped)
// The row is the source of truth, so a crop that can't be removed is only wasted space: it's logged.
func (s *Service) removeImageFiles(ctx context.Context, original string) {
	key, ok := s.imageKey(original)
	if !ok {
		s.log.Warn("media: not removing an image its storage doesn't hold", "image", original)
		return
	}
	keys := []string{key}
	base := strings.TrimSuffix(key, path.Ext(key))
	for _, sz := range Sizes {
		keys = append(keys, cropKey(base, sz))
	}
	keys = append(keys, cropKey(base, SingleSize))
	if err := s.images.Delete(ctx, keys...); err != nil {
		s.log.Warn("media: removing image files", "image", original, "err", err)
	}
}

// cropKey is where a size's crop of the original at base (its key without the extension) is kept
func cropKey(base string, sz Size) string { return base + "_" + sz.Name + ".webp" }
