package media

import (
	"context"
	"image"
	"image/color"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/image/webp"
)

func TestCropRect(t *testing.T) {
	b := image.Rect(0, 0, 2000, 1000)
	tests := []struct {
		name string
		img  Image
		want image.Rectangle
	}{
		{"no crop uses everything", Image{}, b},
		{"whole image at scale 1", Image{Scale: 1, CropWidth: 2000, CropHeight: 1000, OriginalWidth: 2000}, b},
		// shown at half size, panned 100px left and 50px up, in a 400x300 frame
		{"panned and scaled", Image{Scale: 0.5, Left: -100, Top: -50, CropWidth: 400, CropHeight: 300, OriginalWidth: 2000}, image.Rect(200, 100, 1000, 700)},
		// browser reported 4000 wide but the decoded file is 2000, so everything halves
		{"natural size differs from decoded", Image{Scale: 0.5, Left: -100, Top: -50, CropWidth: 400, CropHeight: 300, OriginalWidth: 4000}, image.Rect(100, 50, 500, 350)},
		{"clamped to the image", Image{Scale: 1, Left: -1800, Top: 0, CropWidth: 400, CropHeight: 300, OriginalWidth: 2000}, image.Rect(1800, 0, 2000, 300)},
		{"entirely outside falls back", Image{Scale: 1, Left: -5000, CropWidth: 400, CropHeight: 300, OriginalWidth: 2000}, b},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := cropRect(&tt.img, b); got != tt.want {
				t.Errorf("got %v, want %v", got, tt.want)
			}
		})
	}
}

func TestWriteCropsNeverUpscales(t *testing.T) {
	src := image.NewRGBA(image.Rect(0, 0, 1300, 650))
	for x := range 1300 {
		for y := range 650 {
			src.Set(x, y, color.RGBA{uint8(x), uint8(y), 0, 255})
		}
	}
	root := t.TempDir()
	s := &Service{images: &Disk{Root: root}}
	if _, err := s.writeCrops(context.Background(), src, &Image{}, "pic", false); err != nil {
		t.Fatal(err)
	}
	for _, sz := range Sizes {
		f, err := os.Open(filepath.Join(root, cropKey("pic", sz)))
		if err != nil {
			t.Fatal(err)
		}
		cfg, err := webp.DecodeConfig(f)
		f.Close()
		if err != nil {
			t.Fatal(err)
		}
		wantW := min(sz.Width, 1300)
		if cfg.Width != wantW || cfg.Height != wantW/2 {
			t.Errorf("%s: got %dx%d, want %dx%d", sz.Name, cfg.Width, cfg.Height, wantW, wantW/2)
		}
	}
}

func TestWithin(t *testing.T) {
	root := filepath.Join(t.TempDir(), "root")
	for _, rel := range []string{"a/b.jpg", "../a.jpg", "a/../../b", "/etc/passwd"} {
		p, err := within(root, rel)
		if err != nil {
			t.Errorf("%q: %v", rel, err)
			continue
		}
		if !strings.HasPrefix(p, root+string(filepath.Separator)) {
			t.Errorf("%q escaped to %q", rel, p)
		}
	}
}

func TestImageKeyKeepsLegacyPaths(t *testing.T) {
	s := &Service{cfg: Config{ImagePath: "/static"}, images: &Disk{Root: "./static"}}
	if key, ok := s.imageKey("/static/old-upload.jpg"); !ok || key != "old-upload.jpg" {
		t.Fatalf("got %q %v", key, ok)
	}
	if _, ok := s.imageKey("/elsewhere/x.jpg"); ok {
		t.Fatal("expected a url outside ImagePath to be refused")
	}
}

// a file's own folder goes with it, the root never does
func TestDiskDeleteTidiesFolders(t *testing.T) {
	root := t.TempDir()
	d := &Disk{Root: root}
	ctx := context.Background()
	if err := d.Put(ctx, "site/01FILE/report.pdf", strings.NewReader("x"), "application/pdf"); err != nil {
		t.Fatal(err)
	}
	if err := d.Delete(ctx, "site/01FILE/report.pdf", "site/missing.pdf"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "site", "01FILE")); !os.IsNotExist(err) {
		t.Errorf("the file's folder is still there: %v", err)
	}
	if err := d.Put(ctx, "top.jpg", strings.NewReader("x"), "image/jpeg"); err != nil {
		t.Fatal(err)
	}
	d.Delete(ctx, "top.jpg")
	if _, err := os.Stat(root); err != nil {
		t.Errorf("deleting the last file removed the root: %v", err)
	}
}

func TestSafeFilename(t *testing.T) {
	tests := map[string]string{
		"Quote 2026 (final).pdf":    "Quote-2026-final.pdf",
		"../../etc/passwd":          "passwd",
		`C:\Users\me\report.docx`:   "report.docx",
		"...":                       "file",
		"résumé.pdf":                "résumé.pdf",
		"<script>alert(1)</script>": "script",
	}
	for in, want := range tests {
		if got := safeFilename(in); got != want {
			t.Errorf("safeFilename(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestImageURLs(t *testing.T) {
	img := &Image{Image: "/uploads/images/site/01ABC.jpg", DateModified: time.Unix(1700000000, 0)}
	if got := img.URL("mobile"); got != img.Image {
		t.Errorf("unprocessed image should fall back to the original, got %q", got)
	}
	img.IsProcessed = true
	if got := img.URL("mobile"); got != "/uploads/images/site/01ABC_mobile.webp?v=1700000000" {
		t.Errorf("got %q", got)
	}
	if !strings.Contains(img.Srcset(), "_fullhd.webp?v=1700000000 2440w") {
		t.Errorf("srcset missing fullhd: %q", img.Srcset())
	}
}

// a single image is its one stored webp, whatever size is asked for, and no srcset to choose from
func TestSingleImageURLs(t *testing.T) {
	img := &Image{Image: "/uploads/images/site/01ABC.webp", DateModified: time.Unix(1700000000, 0), IsProcessed: true, IsSingle: true}
	if got := img.URL("desktop"); got != "/uploads/images/site/01ABC.webp?v=1700000000" {
		t.Errorf("got %q", got)
	}
	if got := img.Srcset(); got != "" {
		t.Errorf("srcset = %q, want none", got)
	}
}

func TestRoutesRequireASite(t *testing.T) {
	s, err := New(Config{DB: nilDB{}, Site: func(*http.Request) (string, error) { return "", http.ErrNoCookie }})
	if err != nil {
		t.Fatal(err)
	}
	for _, rt := range s.Routes() {
		path := strings.ReplaceAll(rt.Path, ":ulid", "01HZY0000000000000000000AA")
		rec := httptest.NewRecorder()
		rt.Handler.ServeHTTP(rec, httptest.NewRequest(rt.Method, path, nil))
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("%s %s: got %d, want 401", rt.Method, rt.Path, rec.Code)
		}
	}
}

func TestNewRequiresDBAndSite(t *testing.T) {
	site := func(*http.Request) (string, error) { return "s", nil }
	if _, err := New(Config{DB: nilDB{}}); err == nil {
		t.Error("expected Site to be required")
	}
	if _, err := New(Config{Site: site}); err == nil {
		t.Error("expected DB to be required")
	}
}

func TestFileExtensionsRejectScripts(t *testing.T) {
	s, _ := New(Config{DB: nilDB{}, Site: func(*http.Request) (string, error) { return "s", nil }})
	for _, ext := range []string{".exe", ".html", ".htm", ".js", ".sh", ".php"} {
		if s.fileTypes[ext] {
			t.Errorf("%s should not be accepted by default", ext)
		}
	}
}
