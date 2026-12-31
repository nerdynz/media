package media

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"io"
	"math"
	"path"
	"strings"
	"time"

	"github.com/cschleiden/go-workflows/client"
	"github.com/cschleiden/go-workflows/worker"
	"github.com/cschleiden/go-workflows/workflow"
	"github.com/gen2brain/webp"
	"github.com/oklog/ulid/v2"
	"golang.org/x/image/draw"
)

type Size struct {
	Name  string
	Width int
}

// webpQuality is the lossy quality photos (jpeg originals) are cropped at: at 80 they look the same
// as the original at a fraction of the size, and lossless came out bigger than the jpeg it was cut
// from. png and gif originals are screenshots, logos and line art, which lossy blurs, so they're
// cropped lossless instead (usually smaller than the png anyway).
const webpQuality = 80

// isLossless is whether an original's crops are written lossless, by its extension
func isLossless(original string) bool {
	switch strings.ToLower(path.Ext(original)) {
	case ".png", ".gif":
		return true
	}
	return false
}

// Sizes are the crops written beside every original as <name>_<size>.webp. A crop is never
// scaled up, so a small original gives smaller files than these widths.
var Sizes = []Size{
	{"mobile", 1024},
	{"tablet", 1216},
	{"desktop", 1600},
	{"widescreen", 1920},
	{"fullhd", 2440},
}

// SingleSize is how wide an App image (Image.IsSingle) is stored at most, enough for a column of text
// on a retina screen
var SingleSize = Size{"single", 1600}

func (s *Service) queueProcessing(ctx context.Context, img *Image) {
	if s.wfc == nil {
		go func() {
			if err := s.ProcessImage(context.Background(), img.SiteUlid, img.ImageUlid); err != nil {
				s.log.Error("media: processing image", "image", img.ImageUlid, "err", err)
			}
		}()
		return
	}
	_, err := s.wfc.CreateWorkflowInstance(ctx, client.WorkflowInstanceOptions{
		Queue:      s.cfg.Queue,
		InstanceID: "media-image-" + ulid.Make().String(),
	}, ProcessMediaImageWorkflow, img.SiteUlid, img.ImageUlid)
	if err != nil {
		s.log.Error("media: queueing image processing", "image", img.ImageUlid, "err", err)
	}
}

// ProcessImage writes every size for an image (or the one for a single image) and marks it processed
// with its size. Safe to rerun.
func (s *Service) ProcessImage(ctx context.Context, siteUlid, imageUlid string) error {
	img, err := s.LoadImage(ctx, siteUlid, imageUlid)
	if err != nil {
		return fmt.Errorf("loading image: %w", err)
	}
	// made whole when it was uploaded, there's nothing more to do
	if img.IsSingle {
		return nil
	}
	key, ok := s.imageKey(img.Image)
	if !ok {
		return fmt.Errorf("%s isn't in the image storage", img.Image)
	}
	rc, err := s.images.Open(ctx, key)
	if err != nil {
		return err
	}
	raw, err := io.ReadAll(rc)
	rc.Close()
	if err != nil {
		return err
	}
	src, _, err := image.Decode(bytes.NewReader(raw))
	if err != nil {
		return fmt.Errorf("decoding %s: %w", img.Image, err)
	}
	crops, err := s.writeCrops(ctx, src, img, strings.TrimSuffix(key, path.Ext(key)), isLossless(key))
	if err != nil {
		return err
	}
	// only if nobody recropped while this ran, otherwise their job marks it
	_, err = s.db.Exec(ctx, `UPDATE image SET is_processed = true, size = $4 WHERE site_ulid = $1 AND image_ulid = $2 AND date_modified = $3`,
		siteUlid, imageUlid, img.DateModified, int64(len(raw))+crops)
	return err
}

// writeCrops puts each of img's sizes beside its original, whose key without the extension is base,
// and gives the bytes written
func (s *Service) writeCrops(ctx context.Context, src image.Image, img *Image, base string, lossless bool) (int64, error) {
	var written int64
	crop := cropRect(img, src.Bounds())
	for _, sz := range img.sizes() {
		buf, err := encodeCrop(src, crop, sz.Width, lossless)
		if err != nil {
			return written, fmt.Errorf("encoding %s: %w", sz.Name, err)
		}
		written += int64(buf.Len())
		if err := s.images.Put(ctx, cropKey(base, sz), &buf.Buffer, "image/webp"); err != nil {
			return written, err
		}
	}
	return written, nil
}

// encoded is a webp, and the size it was drawn at
type encoded struct {
	bytes.Buffer
	bounds image.Rectangle
}

// encodeCrop draws crop (a rectangle on src) at most width wide, never scaled up, as a webp: lossless
// for screenshots and line art, lossy at webpQuality for photos
func encodeCrop(src image.Image, crop image.Rectangle, width int, lossless bool) (*encoded, error) {
	w := min(width, crop.Dx())
	h := max(1, int(math.Round(float64(w)*float64(crop.Dy())/float64(crop.Dx()))))
	dst := image.NewRGBA(image.Rect(0, 0, w, h))
	draw.CatmullRom.Scale(dst, dst.Rect, src, crop, draw.Src, nil)

	out := &encoded{bounds: dst.Rect}
	err := webp.Encode(&out.Buffer, dst, webp.Options{Quality: webpQuality, Lossless: lossless, Method: webp.DefaultMethod})
	return out, err
}

// cropRect turns the cropper's geometry into a rectangle on the decoded image. The cropper shows
// the image at Scale times its natural size, offset by Left/Top (negative once panned), inside a
// CropWidth x CropHeight frame. Natural size is what the browser reported, so it's rescaled to
// the decoded bounds in case they differ.
func cropRect(img *Image, b image.Rectangle) image.Rectangle {
	if img.Scale <= 0 || img.CropWidth <= 0 || img.CropHeight <= 0 {
		return b
	}
	k := 1.0
	if img.OriginalWidth > 0 {
		k = float64(b.Dx()) / img.OriginalWidth
	}
	toSrc := func(v float64) float64 { return v / img.Scale * k }

	r := image.Rect(
		int(math.Round(toSrc(-img.Left))),
		int(math.Round(toSrc(-img.Top))),
		int(math.Round(toSrc(-img.Left+img.CropWidth))),
		int(math.Round(toSrc(-img.Top+img.CropHeight))),
	).Add(b.Min).Intersect(b)
	if r.Empty() {
		return b
	}
	return r
}

// ProcessMediaImageWorkflow runs ProcessMediaImage on the app's queue. Exported because
// go-workflows registers workflows by function name.
func ProcessMediaImageWorkflow(ctx workflow.Context, siteUlid, imageUlid string) error {
	var a *activities
	opts := workflow.DefaultActivityOptions
	opts.RetryOptions.MaxAttempts = 3
	_, err := workflow.ExecuteActivity[bool](ctx, opts, a.ProcessMediaImage, siteUlid, imageUlid).Get(ctx)
	return err
}

type activities struct{ s *Service }

func (a *activities) ProcessMediaImage(ctx context.Context, siteUlid, imageUlid string) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	return true, a.s.ProcessImage(ctx, siteUlid, imageUlid)
}

func (s *Service) startWorker(ctx context.Context) error {
	opts := worker.DefaultOptions
	opts.WorkflowQueues = []workflow.Queue{s.cfg.Queue}
	opts.ActivityQueues = []workflow.Queue{s.cfg.Queue}
	w := worker.New(s.cfg.Workflows, &opts)
	if err := w.RegisterWorkflow(ProcessMediaImageWorkflow); err != nil {
		return err
	}
	if err := w.RegisterActivity(&activities{s}); err != nil {
		return err
	}
	return w.Start(ctx)
}
