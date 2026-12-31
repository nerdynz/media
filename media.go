// Package media is the shared image and file upload standard for nerdynz apps (cliq, scribe,
// skeleton and anything started from skeleton). It owns the routes, the image and file tables,
// where uploads land on disk and the image processing job. docs/uploads.md is the contract.
package media

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"path"
	"regexp"
	"strings"
	"time"

	"github.com/cschleiden/go-workflows/backend"
	"github.com/cschleiden/go-workflows/client"
	"github.com/cschleiden/go-workflows/workflow"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

const (
	DefaultMaxImageBytes = 20 << 20
	DefaultMaxFileBytes  = 50 << 20
)

// DB is the slice of *pgxpool.Pool media uses, so a datastore's Pool can be passed straight in
type DB interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// Kind is what an app's images are for, which decides how they're served and processed
type Kind int

const (
	// Website images are public and end up on pages for anyone (and search engines): served
	// straight from storage (or its CDN), and cropped in the background to every size in Sizes for
	// srcset. scribe, nerdy.
	Website Kind = iota
	// App images are for an app behind a login: only served to the site they belong to, through
	// ImageServer, and given one compressed crop (SingleSize) before the upload answers. cliq.
	App
)

type Config struct {
	DB DB

	// Kind is Website unless set
	Kind Kind

	// Site returns the site a request belongs to, or an error when the request isn't allowed to
	// touch uploads (not logged in, etc), which is answered with a 401. Every query and every
	// folder on disk is scoped to it. Required: there's no way to mount these routes unauthenticated.
	Site func(*http.Request) (string, error)

	// RoutePrefix goes in front of every route, e.g. "/api" gives /api/image. Default "".
	RoutePrefix string

	// Images is where images and their processed crops are stored. Default a Disk at ImageRoot,
	// "./uploads/images". Set it for S3, Bunny etc. ImagePath is the URL ImageServer serves them
	// at, "/uploads/images": always for App images, and for Website images unless Images is a
	// PublicStorage, which serves them from its own URLs (a CDN).
	Images    Storage
	ImageRoot string
	ImagePath string

	// Files is where files are stored. It's never served directly; files only go out through the
	// authenticated download route. Default a Disk at FileRoot, "./uploads/files".
	Files    Storage
	FileRoot string

	MaxImageBytes int64 // default DefaultMaxImageBytes
	MaxFileBytes  int64 // default DefaultMaxFileBytes

	// FileExtensions are the extensions /file accepts (lower case, with the dot). Default
	// DefaultFileExtensions.
	FileExtensions []string

	// Workflows, when set, runs image processing as a go-workflows job on Queue, so it survives a
	// restart. Queue is required with it: apps sharing a database must each use their own, because
	// the job has to run in the app whose disk holds the image. Without Workflows images are
	// processed in a goroutine.
	Workflows backend.Backend
	Queue     workflow.Queue

	Logger *slog.Logger
}

type Service struct {
	cfg       Config
	db        DB
	images    Storage
	files     Storage
	log       *slog.Logger
	wfc       *client.Client
	fileTypes map[string]bool
}

func New(cfg Config) (*Service, error) {
	if cfg.DB == nil {
		return nil, errors.New("media: DB is required")
	}
	if cfg.Site == nil {
		return nil, errors.New("media: Site is required")
	}
	if cfg.Workflows != nil && cfg.Queue == "" {
		return nil, errors.New("media: Queue is required when Workflows is set")
	}
	cfg.RoutePrefix = strings.TrimSuffix(cfg.RoutePrefix, "/")
	cfg.ImageRoot = withDefault(cfg.ImageRoot, "./uploads/images")
	cfg.ImagePath = strings.TrimSuffix(withDefault(cfg.ImagePath, "/uploads/images"), "/")
	cfg.FileRoot = withDefault(cfg.FileRoot, "./uploads/files")
	if cfg.MaxImageBytes <= 0 {
		cfg.MaxImageBytes = DefaultMaxImageBytes
	}
	if cfg.MaxFileBytes <= 0 {
		cfg.MaxFileBytes = DefaultMaxFileBytes
	}
	if cfg.FileExtensions == nil {
		cfg.FileExtensions = DefaultFileExtensions
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}

	s := &Service{cfg: cfg, db: cfg.DB, images: cfg.Images, files: cfg.Files, log: cfg.Logger, fileTypes: map[string]bool{}}
	if s.images == nil {
		s.images = &Disk{Root: cfg.ImageRoot}
	}
	if s.files == nil {
		s.files = &Disk{Root: cfg.FileRoot}
	}
	for _, ext := range cfg.FileExtensions {
		s.fileTypes[strings.ToLower(ext)] = true
	}
	if cfg.Workflows != nil {
		s.wfc = client.New(cfg.Workflows)
		if err := s.startWorker(context.Background()); err != nil {
			return nil, fmt.Errorf("media: starting the image worker: %w", err)
		}
	}
	return s, nil
}

// Route is one upload endpoint. Path uses bone/mantra style params (":ulid"); the handlers read
// the ulid from the URL themselves, so any router that matches the path will do.
type Route struct {
	Method  string
	Path    string
	Handler http.Handler
}

func (s *Service) Routes() []Route {
	p := s.cfg.RoutePrefix
	return []Route{
		{http.MethodPost, p + "/image", http.HandlerFunc(s.uploadImage)},
		{http.MethodGet, p + "/images", http.HandlerFunc(s.listImages)},
		{http.MethodGet, p + "/image/:ulid", http.HandlerFunc(s.getImage)},
		{http.MethodDelete, p + "/image/:ulid", http.HandlerFunc(s.deleteImage)},
		{http.MethodPost, p + "/file", http.HandlerFunc(s.uploadFile)},
		{http.MethodGet, p + "/files", http.HandlerFunc(s.listFiles)},
		{http.MethodGet, p + "/file/:ulid", http.HandlerFunc(s.getFile)},
		{http.MethodGet, p + "/file/:ulid/download", http.HandlerFunc(s.downloadFile)},
		{http.MethodDelete, p + "/file/:ulid", http.HandlerFunc(s.deleteFile)},
	}
}

// Mount registers every route, e.g. with bone: svc.Mount(r.Mux.Register)
func Mount[R any](s *Service, register func(method, path string, h http.Handler) R) {
	for _, r := range s.Routes() {
		register(r.Method, r.Path, r.Handler)
	}
}

// ImagePath is the URL ImageServer serves images at, for mounting it. "" when Website images are
// on a PublicStorage other than Disk: its CDN serves them.
func (s *Service) ImagePath() string {
	if s.cdn() != nil {
		return ""
	}
	return s.cfg.ImagePath
}

// cdn is the storage serving Website images from its own URLs, nil when ImageServer serves them
func (s *Service) cdn() PublicStorage {
	if s.cfg.Kind != Website {
		return nil
	}
	ps, _ := s.images.(PublicStorage)
	return ps
}

// imageURL is where the image at key is served: ImagePath, or a CDN's own URL
func (s *Service) imageURL(key string) string {
	if cdn := s.cdn(); cdn != nil {
		return cdn.URL(key)
	}
	return s.cfg.ImagePath + "/" + key
}

// imageKey is imageURL backwards. Records saved before media (e.g. scribe's "/static/foo.jpg")
// resolve the same way, as long as ImagePath matches.
func (s *Service) imageKey(url string) (string, bool) {
	if cdn := s.cdn(); cdn != nil {
		return cdn.Key(url)
	}
	return strings.CutPrefix(url, s.cfg.ImagePath+"/")
}

// ImageServer serves images at ImagePath; mount it at ImagePath + "/". Website images on Disk are
// public static files (they end up on pages, which is why /image only accepts files that decode as
// images). App images are only served to a request whose site (Config.Site) is the one in their
// path, from any Storage. Not found for everything when a CDN serves the images.
func (s *Service) ImageServer() http.Handler {
	if s.cfg.Kind == Website {
		if d, ok := s.images.(*Disk); ok {
			return http.StripPrefix(s.cfg.ImagePath+"/", d.Server())
		}
		if s.cdn() != nil {
			return http.NotFoundHandler()
		}
	}
	return http.HandlerFunc(s.serveImage)
}

// serveImage streams an image (or crop) from storage to the site it belongs to: its key starts with
// the site's folder
func (s *Service) serveImage(w http.ResponseWriter, r *http.Request) {
	siteUlid, ok := s.site(w, r)
	if !ok {
		return
	}
	key, ok := s.imageKey(r.URL.Path)
	if !ok || !strings.HasPrefix(key, siteUlid+"/") {
		http.NotFound(w, r)
		return
	}
	rc, err := s.images.Open(r.Context(), key)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer rc.Close()

	w.Header().Set("X-Content-Type-Options", "nosniff")
	// every upload gets a fresh name and crops are versioned (?v=), so a url never changes what it shows
	w.Header().Set("Cache-Control", "private, max-age=31536000, immutable")
	if ct := mime.TypeByExtension(path.Ext(key)); ct != "" {
		w.Header().Set("Content-Type", ct)
	}
	if rs, ok := rc.(io.ReadSeeker); ok {
		http.ServeContent(w, r, "", time.Time{}, rs)
		return
	}
	io.Copy(w, rc)
}

var (
	errNotFound = errors.New("not found")
	// ulids from security.ULID / oklog are upper case, the database's ulid() default may not be
	ulidPattern = regexp.MustCompile(`^[0-9A-Za-z]{26}$`)
	sitePattern = regexp.MustCompile(`^[0-9A-Za-z_-]{1,64}$`)
)

// site resolves and checks the request's site; it ends up in folder names, hence the pattern
func (s *Service) site(w http.ResponseWriter, r *http.Request) (string, bool) {
	siteUlid, err := s.cfg.Site(r)
	if err != nil || siteUlid == "" {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return "", false
	}
	if !sitePattern.MatchString(siteUlid) {
		s.log.Error("media: site ulid isn't safe to use", "site", siteUlid)
		http.Error(w, "invalid site", http.StatusInternalServerError)
		return "", false
	}
	return siteUlid, true
}

// ulidParam pulls the ulid out of /image/:ulid, /file/:ulid and /file/:ulid/download
func ulidParam(w http.ResponseWriter, r *http.Request, after string) (string, bool) {
	_, rest, ok := strings.Cut(r.URL.Path, after)
	ulid := strings.TrimSuffix(rest, "/download")
	if !ok || !ulidPattern.MatchString(ulid) {
		http.Error(w, "ulid is required", http.StatusBadRequest)
		return "", false
	}
	return ulid, true
}

type Paged[T any] struct {
	Records []T `json:"records"`
	Total   int `json:"total"`
	Page    int `json:"page"`
	Limit   int `json:"limit"`
}

func pageParams(r *http.Request) (page, limit int) {
	page, limit = 1, 50
	fmt.Sscan(r.URL.Query().Get("page"), &page)
	fmt.Sscan(r.URL.Query().Get("limit"), &limit)
	if page < 1 {
		page = 1
	}
	if limit < 1 || limit > 200 {
		limit = 50
	}
	return page, limit
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

func (s *Service) serverError(w http.ResponseWriter, msg string, err error) {
	s.log.Error("media: "+msg, "err", err)
	http.Error(w, msg, http.StatusInternalServerError)
}

func withDefault(v, def string) string {
	if v == "" {
		return def
	}
	return v
}
