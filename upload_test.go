package media

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"image"
	"image/png"
	"io"
	"io/fs"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	xwebp "golang.org/x/image/webp"
)

// memDB holds one image row, enough for uploadImage: the select that loads it, and the update that saves it
type memDB struct {
	mu  sync.Mutex
	img *Image
}

func (m *memDB) Exec(_ context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	switch {
	case len(sql) > 10 && contains(sql, "UPDATE image SET image ="):
		if m.img == nil || m.img.ImageUlid != args[0] {
			return pgconn.NewCommandTag("UPDATE 0"), nil
		}
		m.img.Image = args[2].(string)
		m.img.OriginalWidth, m.img.OriginalHeight = args[3].(float64), args[4].(float64)
		m.img.Top, m.img.Left, m.img.Scale = args[5].(float64), args[6].(float64), args[7].(float64)
		m.img.CropWidth, m.img.CropHeight = args[8].(float64), args[9].(float64)
		m.img.DateModified, m.img.IsProcessed = args[10].(time.Time), args[11].(bool)
		m.img.IsSingle, m.img.Size = args[12].(bool), args[13].(int64)
		return pgconn.NewCommandTag("UPDATE 1"), nil
	case contains(sql, "INSERT INTO image"):
		m.img = &Image{
			ImageUlid: args[0].(string), SiteUlid: args[1].(string), Image: args[2].(string),
			OriginalWidth: args[3].(float64), OriginalHeight: args[4].(float64),
			Top: args[5].(float64), Left: args[6].(float64), Scale: args[7].(float64),
			CropWidth: args[8].(float64), CropHeight: args[9].(float64),
			DateCreated: args[10].(time.Time), DateModified: args[11].(time.Time), IsProcessed: args[12].(bool),
			IsSingle: args[13].(bool), Size: args[14].(int64),
		}
		return pgconn.NewCommandTag("INSERT 0 1"), nil
	case contains(sql, "SET is_processed = true"):
		if m.img != nil {
			m.img.IsProcessed, m.img.Size = true, args[3].(int64)
		}
	case contains(sql, "SET is_single ="):
		if m.img != nil {
			m.img.IsSingle = args[2].(bool)
		}
	case contains(sql, "SET size ="):
		if m.img != nil {
			m.img.Size = args[2].(int64)
		}
	}
	return pgconn.NewCommandTag("UPDATE 1"), nil
}

func contains(s, sub string) bool { return bytes.Contains([]byte(s), []byte(sub)) }

func (m *memDB) Query(_ context.Context, _ string, args ...any) (pgx.Rows, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.img == nil || (len(args) > 1 && m.img.ImageUlid != args[1]) {
		return &memRows{}, nil
	}
	cp := *m.img
	return &memRows{img: &cp}, nil
}

// QueryRow answers Usage's totals: the one image, and no files
func (m *memDB) QueryRow(_ context.Context, sql string, _ ...any) pgx.Row {
	m.mu.Lock()
	defer m.mu.Unlock()
	switch {
	case contains(sql, "FROM image") && m.img != nil:
		return totalsRow{1, m.img.Size}
	case contains(sql, "sum(size)"):
		return totalsRow{0, 0}
	}
	return errRow{}
}

type totalsRow struct{ count, sum int64 }

func (r totalsRow) Scan(dest ...any) error {
	*(dest[0].(*int64)), *(dest[1].(*int64)) = r.count, r.sum
	return nil
}

func (m *memDB) get() Image {
	m.mu.Lock()
	defer m.mu.Unlock()
	return *m.img
}

type memRows struct {
	img  *Image
	done bool
}

func (r *memRows) Close()                                       {}
func (r *memRows) Err() error                                   { return nil }
func (r *memRows) CommandTag() pgconn.CommandTag                { return pgconn.CommandTag{} }
func (r *memRows) FieldDescriptions() []pgconn.FieldDescription { return nil }
func (r *memRows) Values() ([]any, error)                       { return nil, nil }
func (r *memRows) RawValues() [][]byte                          { return nil }
func (r *memRows) Conn() *pgx.Conn                              { return nil }
func (r *memRows) Next() bool {
	if r.img == nil || r.done {
		return false
	}
	r.done = true
	return true
}
func (r *memRows) Scan(dest ...any) error {
	i := r.img
	*(dest[0].(*string)), *(dest[1].(*string)) = i.ImageUlid, i.Image
	*(dest[2].(*float64)), *(dest[3].(*float64)) = i.OriginalWidth, i.OriginalHeight
	*(dest[4].(*float64)), *(dest[5].(*float64)), *(dest[6].(*float64)) = i.Top, i.Left, i.Scale
	*(dest[7].(*float64)), *(dest[8].(*float64)) = i.CropWidth, i.CropHeight
	*(dest[9].(*string)) = i.SiteUlid
	*(dest[10].(*time.Time)), *(dest[11].(*time.Time)) = i.DateCreated, i.DateModified
	*(dest[12].(*bool)), *(dest[13].(*bool)) = i.IsProcessed, i.IsSingle
	*(dest[14].(*int64)) = i.Size
	return nil
}

const testSite = "01HZY0000000000000000000AA"

func newUploadService(t *testing.T) (*Service, *memDB) {
	t.Helper()
	return newKindService(t, Website)
}

func newKindService(t *testing.T, kind Kind) (*Service, *memDB) {
	t.Helper()
	db := &memDB{}
	s, err := New(Config{
		Kind:      kind,
		DB:        db,
		Site:      func(*http.Request) (string, error) { return testSite, nil },
		ImageRoot: t.TempDir(),
		ImagePath: "/uploads/images",
		FileRoot:  t.TempDir(),
	})
	if err != nil {
		t.Fatal(err)
	}
	return s, db
}

func pngBytes(t *testing.T, w, h int) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := png.Encode(&buf, image.NewRGBA(image.Rect(0, 0, w, h))); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// post sends POST /image: a file (nil for none) and the form fields
func post(t *testing.T, s *Service, file []byte, fields map[string]string) Image {
	t.Helper()
	var body bytes.Buffer
	form := multipart.NewWriter(&body)
	for k, v := range fields {
		form.WriteField(k, v)
	}
	if file != nil {
		part, _ := form.CreateFormFile("file", "x.png")
		part.Write(file)
	}
	form.Close()
	req := httptest.NewRequest(http.MethodPost, "/image", &body)
	req.Header.Set("Content-Type", form.FormDataContentType())
	rec := httptest.NewRecorder()
	s.uploadImage(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /image: %d %s", rec.Code, rec.Body.String())
	}
	var img Image
	if err := json.Unmarshal(rec.Body.Bytes(), &img); err != nil {
		t.Fatal(err)
	}
	// processing runs in a goroutine; let it finish before the temp folders go
	for range 100 {
		if db := s.db.(*memDB); db.get().IsProcessed {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	return img
}

type crop struct{ left, top, scale, w, h, natW, natH float64 }

func cropOf(i Image) crop {
	return crop{i.Left, i.Top, i.Scale, i.CropWidth, i.CropHeight, i.OriginalWidth, i.OriginalHeight}
}

// a cropped image that's replaced by a file of another size, with no crop fields, shows the whole new file:
// docs/uploads.md says a crop left out means the whole image
func TestReplacingAnImageUsesTheWholeNewFileWhenNoCropIsSent(t *testing.T) {
	s, db := newUploadService(t)
	first := post(t, s, pngBytes(t, 800, 600), map[string]string{"x": "-100", "y": "-50", "scale": "2", "cropWidth": "400", "cropHeight": "300"})
	if got, want := cropOf(first), (crop{-100, -50, 2, 400, 300, 800, 600}); got != want {
		t.Fatalf("setup: crop = %+v, want %+v", got, want)
	}

	post(t, s, pngBytes(t, 1000, 500), map[string]string{"ulid": first.ImageUlid})
	if got, want := cropOf(db.get()), (crop{0, 0, 1, 1000, 500, 1000, 500}); got != want {
		t.Errorf("after replacing with a 1000x500 file: crop = %+v, want the whole image %+v", got, want)
	}
}

func TestReplacingAnImageWithACropUsesIt(t *testing.T) {
	s, db := newUploadService(t)
	first := post(t, s, pngBytes(t, 800, 600), map[string]string{"x": "-100", "y": "-50", "scale": "2", "cropWidth": "400", "cropHeight": "300"})

	post(t, s, pngBytes(t, 1000, 500), map[string]string{"ulid": first.ImageUlid, "x": "-10", "y": "-20", "scale": "1", "cropWidth": "100", "cropHeight": "80"})
	if got, want := cropOf(db.get()), (crop{-10, -20, 1, 100, 80, 1000, 500}); got != want {
		t.Errorf("crop = %+v, want %+v", got, want)
	}
}

// with no file it's a recrop, and the image's own size and file stay
func TestRecroppingWithoutAFileStillWorks(t *testing.T) {
	s, db := newUploadService(t)
	first := post(t, s, pngBytes(t, 800, 600), nil)
	post(t, s, nil, map[string]string{"ulid": first.ImageUlid, "x": "-30", "y": "-40", "scale": "1", "cropWidth": "200", "cropHeight": "100"})
	got := db.get()
	if want := (crop{-30, -40, 1, 200, 100, 800, 600}); cropOf(got) != want {
		t.Errorf("crop = %+v, want %+v", cropOf(got), want)
	}
	if got.Image != first.Image {
		t.Errorf("a recrop changed the original: %q -> %q", first.Image, got.Image)
	}
}

// a recrop that sends no crop keeps the one it has
func TestRecroppingWithNoFieldsKeepsTheCrop(t *testing.T) {
	s, db := newUploadService(t)
	first := post(t, s, pngBytes(t, 800, 600), map[string]string{"x": "-100", "y": "-50", "scale": "2", "cropWidth": "400", "cropHeight": "300"})
	post(t, s, nil, map[string]string{"ulid": first.ImageUlid})
	if got, want := cropOf(db.get()), (crop{-100, -50, 2, 400, 300, 800, 600}); got != want {
		t.Errorf("crop = %+v, want %+v", got, want)
	}
}

func TestANewImageWithNoCropUsesTheWholeFile(t *testing.T) {
	s, db := newUploadService(t)
	post(t, s, pngBytes(t, 640, 480), nil)
	if got, want := cropOf(db.get()), (crop{0, 0, 1, 640, 480, 640, 480}); got != want {
		t.Errorf("crop = %+v, want %+v", got, want)
	}
}

// an App image is processed before the upload answers: one webp, no bigger than SingleSize, and none of Sizes
func TestAnAppImageGetsOneCompressedCrop(t *testing.T) {
	s, _ := newKindService(t, App)
	img := post(t, s, pngBytes(t, 2000, 1000), nil)
	if !img.IsSingle || !img.IsProcessed {
		t.Fatalf("isSingle = %v, isProcessed = %v, want both true in the upload's answer", img.IsSingle, img.IsProcessed)
	}
	if len(img.Sizes) != 1 || img.Sizes[SingleSize.Name] == "" {
		t.Fatalf("sizes = %v, want only %q", img.Sizes, SingleSize.Name)
	}

	key, ok := s.imageKey(img.Image)
	if !ok {
		t.Fatalf("%s isn't in the image storage", img.Image)
	}
	root := s.images.(*Disk).Root
	base := filepath.Join(root, strings.TrimSuffix(key, filepath.Ext(key)))
	f, err := os.Open(base + "_" + SingleSize.Name + ".webp")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	cfg, err := xwebp.DecodeConfig(f)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Width != SingleSize.Width || cfg.Height != SingleSize.Width/2 {
		t.Errorf("single crop is %dx%d, want %dx%d", cfg.Width, cfg.Height, SingleSize.Width, SingleSize.Width/2)
	}
	for _, sz := range Sizes {
		if _, err := os.Stat(base + "_" + sz.Name + ".webp"); err == nil {
			t.Errorf("a single image got the %s crop too", sz.Name)
		}
	}
}

// a website image gets every size, and isn't single
func TestAWebsiteImageGetsEverySize(t *testing.T) {
	s, db := newUploadService(t)
	post(t, s, pngBytes(t, 800, 600), nil)
	got := db.get()
	if got.IsSingle {
		t.Error("a website image was saved single")
	}
	if got.withSizes(); len(got.Sizes) != len(Sizes) {
		t.Errorf("sizes = %v, want all of Sizes", got.Sizes)
	}
}

// memStorage stands in for a CDN backed storage (S3, Bunny): no disk, absolute urls, no seeking
type memStorage struct {
	mu   sync.Mutex
	objs map[string][]byte
}

func (m *memStorage) Put(_ context.Context, key string, r io.Reader, _ string) error {
	b, err := io.ReadAll(r)
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.objs == nil {
		m.objs = map[string][]byte{}
	}
	m.objs[key] = b
	return err
}

func (m *memStorage) Open(_ context.Context, key string) (io.ReadCloser, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	b, ok := m.objs[key]
	if !ok {
		return nil, fs.ErrNotExist
	}
	return io.NopCloser(bytes.NewReader(b)), nil
}

func (m *memStorage) Delete(_ context.Context, keys ...string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, k := range keys {
		delete(m.objs, k)
	}
	return nil
}

func (m *memStorage) URL(key string) string { return "https://cdn.example.com/" + key }

func (m *memStorage) Key(url string) (string, bool) {
	return strings.CutPrefix(url, "https://cdn.example.com/")
}

func (m *memStorage) has(key string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	_, ok := m.objs[key]
	return ok
}

// website images on a cdn are saved, processed and deleted there, and linked to at its own urls
func TestWebsiteImagesOnACdn(t *testing.T) {
	store := &memStorage{}
	s, err := New(Config{
		DB:     &memDB{},
		Site:   func(*http.Request) (string, error) { return testSite, nil },
		Images: store,
	})
	if err != nil {
		t.Fatal(err)
	}
	img := post(t, s, pngBytes(t, 400, 300), nil)
	key, ok := store.Key(img.Image)
	if !ok || !strings.HasPrefix(key, testSite+"/") {
		t.Fatalf("image = %q, want it on the cdn under the site", img.Image)
	}
	mobile := cropKey(strings.TrimSuffix(key, filepath.Ext(key)), Sizes[0])
	if !store.has(key) || !store.has(mobile) {
		t.Fatalf("storage holds %v, want the original and its crops", store.objs)
	}
	if s.ImagePath() != "" {
		t.Errorf("ImagePath = %q, want none for a cdn", s.ImagePath())
	}

	s.removeImageFiles(context.Background(), img.Image)
	if store.has(key) || store.has(mobile) {
		t.Errorf("deleting left %v behind", store.objs)
	}
}

// app images on a cdn storage never get its urls: they're served by the app, to their own site
func TestAppImagesOnACdnStayPrivate(t *testing.T) {
	store := &memStorage{}
	s, err := New(Config{
		Kind:   App,
		DB:     &memDB{},
		Site:   func(*http.Request) (string, error) { return testSite, nil },
		Images: store,
	})
	if err != nil {
		t.Fatal(err)
	}
	img := post(t, s, pngBytes(t, 400, 300), nil)
	if !strings.HasPrefix(img.Image, "/uploads/images/"+testSite+"/") {
		t.Fatalf("image = %q, want the app's own path", img.Image)
	}
	rec := httptest.NewRecorder()
	s.ImageServer().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, img.Sizes[SingleSize.Name], nil))
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "image/webp" {
		t.Errorf("GET single crop: %d %q", rec.Code, rec.Header().Get("Content-Type"))
	}
}

// app images only go to a request from their own site
func TestAppImagesAreOnlyServedToTheirSite(t *testing.T) {
	db := &memDB{}
	s, err := New(Config{
		Kind: App,
		DB:   db,
		Site: func(r *http.Request) (string, error) {
			if site := r.Header.Get("X-Site"); site != "" {
				return site, nil
			}
			return "", errors.New("not logged in")
		},
		ImageRoot: t.TempDir(),
		FileRoot:  t.TempDir(),
	})
	if err != nil {
		t.Fatal(err)
	}
	var body bytes.Buffer
	form := multipart.NewWriter(&body)
	part, _ := form.CreateFormFile("file", "x.png")
	part.Write(pngBytes(t, 64, 64))
	form.Close()
	req := httptest.NewRequest(http.MethodPost, "/image", &body)
	req.Header.Set("Content-Type", form.FormDataContentType())
	req.Header.Set("X-Site", testSite)
	rec := httptest.NewRecorder()
	s.uploadImage(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("upload: %d %s", rec.Code, rec.Body.String())
	}
	var img Image
	json.Unmarshal(rec.Body.Bytes(), &img)

	for _, tc := range []struct {
		site string
		want int
	}{{testSite, http.StatusOK}, {"01HZY0000000000000000000BB", http.StatusNotFound}, {"", http.StatusUnauthorized}} {
		for _, url := range []string{img.Image, img.Sizes[SingleSize.Name]} {
			req := httptest.NewRequest(http.MethodGet, url, nil)
			if tc.site != "" {
				req.Header.Set("X-Site", tc.site)
			}
			rec := httptest.NewRecorder()
			s.ImageServer().ServeHTTP(rec, req)
			if rec.Code != tc.want {
				t.Errorf("site %q GET %s: %d, want %d", tc.site, url, rec.Code, tc.want)
			}
		}
	}
	// the site's folder itself isn't an image
	req = httptest.NewRequest(http.MethodGet, "/uploads/images/"+testSite+"/", nil)
	req.Header.Set("X-Site", testSite)
	rec = httptest.NewRecorder()
	s.ImageServer().ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Errorf("GET the site folder: %d, want 404", rec.Code)
	}
}

// png originals (screenshots, logos) are cropped lossless, jpegs (photos) lossy
func TestPngCropsAreLossless(t *testing.T) {
	s, _ := newKindService(t, App)
	img := post(t, s, pngBytes(t, 300, 200), nil)
	key, _ := s.imageKey(img.Image)
	crop, err := os.ReadFile(filepath.Join(s.images.(*Disk).Root, cropKey(strings.TrimSuffix(key, filepath.Ext(key)), SingleSize)))
	if err != nil {
		t.Fatal(err)
	}
	// a webp's first chunk says which: VP8L is lossless, "VP8 " lossy
	if len(crop) < 16 || string(crop[12:16]) != "VP8L" {
		t.Errorf("png crop chunk = %q, want VP8L (lossless)", crop[12:16])
	}
	if !isLossless("a/b.PNG") || !isLossless("a/b.gif") || isLossless("a/b.jpg") || isLossless("a/b.webp") {
		t.Error("isLossless picked the wrong originals")
	}
}

// website images on disk stay public static files: no session needed, folders not listed
func TestWebsiteImagesOnDiskArePublic(t *testing.T) {
	s, _ := newUploadService(t)
	img := post(t, s, pngBytes(t, 64, 64), nil)
	noSite, err := New(Config{
		DB:        &memDB{},
		Site:      func(*http.Request) (string, error) { return "", errors.New("not logged in") },
		ImageRoot: s.images.(*Disk).Root,
	})
	if err != nil {
		t.Fatal(err)
	}
	for url, want := range map[string]int{img.Image: http.StatusOK, "/uploads/images/" + testSite + "/": http.StatusNotFound} {
		rec := httptest.NewRecorder()
		noSite.ImageServer().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, url, nil))
		if rec.Code != want {
			t.Errorf("GET %s with no session: %d, want %d", url, rec.Code, want)
		}
	}
}

// diskBytes is everything under root, what an image's size should add up to
func diskBytes(t *testing.T, root string) int64 {
	t.Helper()
	var n int64
	filepath.WalkDir(root, func(_ string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			info, _ := d.Info()
			n += info.Size()
		}
		return err
	})
	return n
}

// an image's size is its original and its crops, and Usage adds them up
func TestImageSizeCountsTheOriginalAndCrops(t *testing.T) {
	for _, kind := range []Kind{Website, App} {
		s, db := newKindService(t, kind)
		post(t, s, pngBytes(t, 1300, 650), nil)
		root := s.images.(*Disk).Root
		if got, want := db.get().Size, diskBytes(t, root); got != want || got == 0 {
			t.Errorf("kind %d: size = %d, want %d on disk", kind, got, want)
		}
		u, err := s.Usage(context.Background(), testSite)
		if err != nil {
			t.Fatal(err)
		}
		if u.Images != 1 || u.ImageBytes != db.get().Size || u.Bytes() != u.ImageBytes {
			t.Errorf("kind %d: usage = %+v", kind, u)
		}
	}
}

// an image from before media knew sizes, with every size, in what's now an App: Reconcile makes it single,
// removes its five crops and gives it its size
func TestReconcileConvertsAnOldImage(t *testing.T) {
	website, db := newUploadService(t)
	post(t, website, pngBytes(t, 1300, 650), nil)
	root := website.images.(*Disk).Root
	db.mu.Lock()
	db.img.Size = 0
	db.mu.Unlock()

	app, err := New(Config{Kind: App, DB: db, Site: website.cfg.Site, ImageRoot: root, FileRoot: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if err := app.Reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}
	got := db.get()
	if !got.IsSingle {
		t.Error("still has every size")
	}
	key, _ := app.imageKey(got.Image)
	base := filepath.Join(root, strings.TrimSuffix(key, filepath.Ext(key)))
	for _, sz := range Sizes {
		if _, err := os.Stat(base + "_" + sz.Name + ".webp"); err == nil {
			t.Errorf("the old %s crop is still there", sz.Name)
		}
	}
	if _, err := os.Stat(base + "_" + SingleSize.Name + ".webp"); err != nil {
		t.Errorf("no single crop: %v", err)
	}
	if want := diskBytes(t, root); got.Size != want {
		t.Errorf("size = %d, want %d on disk", got.Size, want)
	}
}

// an image of the right kind with no size is only measured, not processed again
func TestReconcileMeasuresWithoutReprocessing(t *testing.T) {
	s, db := newUploadService(t)
	post(t, s, pngBytes(t, 800, 400), nil)
	want := db.get().Size
	db.mu.Lock()
	db.img.Size = 0
	db.mu.Unlock()
	root := s.images.(*Disk).Root
	before := map[string]time.Time{}
	filepath.WalkDir(root, func(p string, d fs.DirEntry, _ error) error {
		if !d.IsDir() {
			info, _ := d.Info()
			before[p] = info.ModTime()
		}
		return nil
	})
	if err := s.Reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := db.get().Size; got != want {
		t.Errorf("size = %d, want %d", got, want)
	}
	for p, mod := range before {
		if info, err := os.Stat(p); err != nil || !info.ModTime().Equal(mod) {
			t.Errorf("%s was rewritten", p)
		}
	}
}
