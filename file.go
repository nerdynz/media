package media

import (
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/oklog/ulid/v2"
)

// DefaultFileExtensions is what /file accepts unless Config.FileExtensions says otherwise.
// Executables, scripts and html are deliberately missing.
var DefaultFileExtensions = []string{
	".pdf", ".txt", ".csv", ".rtf", ".md",
	".doc", ".docx", ".xls", ".xlsx", ".ppt", ".pptx", ".odt", ".ods", ".odp", ".pages", ".numbers", ".key",
	".jpg", ".jpeg", ".png", ".gif", ".webp", ".heic", ".svg",
	".mp3", ".m4a", ".wav", ".mp4", ".mov", ".webm",
	".zip", ".eml", ".msg", ".ics", ".vcf",
}

// File is a row in the file table. Unlike images, files are private: they only go out through
// the authenticated download route, never as a static path.
type File struct {
	FileUlid string `json:"fileUlid"`
	SiteUlid string `json:"siteUlid"`
	// Filename is what the user uploaded, used as the download name
	Filename    string `json:"filename"`
	ContentType string `json:"contentType"`
	Size        int64  `json:"size"`
	Sha256      string `json:"sha256"`
	// path is its key in the file storage
	path         string
	DateCreated  time.Time `json:"dateCreated"`
	DateModified time.Time `json:"dateModified"`
	// URL is the download route
	URL string `json:"url"`
}

func (s *Service) uploadFile(w http.ResponseWriter, r *http.Request) {
	siteUlid, ok := s.site(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	r.Body = http.MaxBytesReader(w, r.Body, s.cfg.MaxFileBytes+1<<20)
	if err := r.ParseMultipartForm(8 << 20); err != nil {
		http.Error(w, fmt.Sprintf("upload must be a multipart form under %dMB", s.cfg.MaxFileBytes>>20), http.StatusBadRequest)
		return
	}
	defer r.MultipartForm.RemoveAll()

	file, header, err := r.FormFile("file")
	if err != nil {
		http.Error(w, "file is required", http.StatusBadRequest)
		return
	}
	defer file.Close()
	if header.Size > s.cfg.MaxFileBytes {
		http.Error(w, fmt.Sprintf("files must be under %dMB", s.cfg.MaxFileBytes>>20), http.StatusRequestEntityTooLarge)
		return
	}

	filename := safeFilename(header.Filename)
	ext := strings.ToLower(filepath.Ext(filename))
	if !s.fileTypes[ext] {
		http.Error(w, "files of type "+ext+" can't be uploaded", http.StatusUnsupportedMediaType)
		return
	}
	contentType := mime.TypeByExtension(ext)
	if contentType == "" {
		contentType = "application/octet-stream"
	}

	f := &File{
		FileUlid:    ulid.Make().String(),
		SiteUlid:    siteUlid,
		Filename:    filename,
		ContentType: contentType,
		DateCreated: time.Now(),
	}
	f.DateModified = f.DateCreated
	// own folder per file, so the stored name can stay the readable one
	f.path = siteUlid + "/" + f.FileUlid + "/" + filename
	body := newHashing(file)
	if err := s.files.Put(ctx, f.path, body, contentType); err != nil {
		s.serverError(w, "saving file", err)
		return
	}
	f.Size, f.Sha256 = body.n, body.sum()

	_, err = s.db.Exec(ctx, `
	INSERT INTO file (file_ulid, site_ulid, filename, path, content_type, size, sha256, date_created, date_modified)
	VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)`,
		f.FileUlid, f.SiteUlid, f.Filename, f.path, f.ContentType, f.Size, f.Sha256, f.DateCreated, f.DateModified)
	if err != nil {
		s.files.Delete(ctx, f.path)
		s.serverError(w, "saving file", err)
		return
	}
	writeJSON(w, http.StatusOK, s.withURL(f))
}

func (s *Service) getFile(w http.ResponseWriter, r *http.Request) {
	siteUlid, ok := s.site(w, r)
	if !ok {
		return
	}
	id, ok := ulidParam(w, r, "/file/")
	if !ok {
		return
	}
	f, err := s.LoadFile(r.Context(), siteUlid, id)
	if errors.Is(err, errNotFound) {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	if err != nil {
		s.serverError(w, "loading file", err)
		return
	}
	writeJSON(w, http.StatusOK, f)
}

// inlineTypes are safe to show in the browser with ?inline=1; anything else always downloads
var inlineTypes = map[string]bool{
	"application/pdf": true, "image/jpeg": true, "image/png": true, "image/gif": true, "image/webp": true,
	"text/plain; charset=utf-8": true, "video/mp4": true, "audio/mpeg": true,
}

func (s *Service) downloadFile(w http.ResponseWriter, r *http.Request) {
	siteUlid, ok := s.site(w, r)
	if !ok {
		return
	}
	id, ok := ulidParam(w, r, "/file/")
	if !ok {
		return
	}
	f, err := s.LoadFile(r.Context(), siteUlid, id)
	if errors.Is(err, errNotFound) {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	if err != nil {
		s.serverError(w, "loading file", err)
		return
	}
	rc, err := s.files.Open(r.Context(), f.path)
	if err != nil {
		s.serverError(w, "opening file", err)
		return
	}
	defer rc.Close()

	disposition := "attachment"
	if r.URL.Query().Get("inline") == "1" && inlineTypes[f.ContentType] {
		disposition = "inline"
	}
	w.Header().Set("Content-Type", f.ContentType)
	w.Header().Set("Content-Disposition", mime.FormatMediaType(disposition, map[string]string{"filename": f.Filename}))
	w.Header().Set("X-Content-Type-Options", "nosniff")
	// whatever's in the file, it can't run script against the app's origin
	w.Header().Set("Content-Security-Policy", "sandbox")
	w.Header().Set("Cache-Control", "private, max-age=3600")
	// a storage that can seek (Disk) answers range requests, anything else streams it whole
	if rs, ok := rc.(io.ReadSeeker); ok {
		http.ServeContent(w, r, "", f.DateModified, rs)
		return
	}
	w.Header().Set("Content-Length", strconv.FormatInt(f.Size, 10))
	io.Copy(w, rc)
}

func (s *Service) listFiles(w http.ResponseWriter, r *http.Request) {
	siteUlid, ok := s.site(w, r)
	if !ok {
		return
	}
	page, limit := pageParams(r)
	ctx := r.Context()

	rows, err := s.db.Query(ctx, fileSelect+` WHERE site_ulid = $1 ORDER BY date_created DESC OFFSET $2 LIMIT $3`, siteUlid, (page-1)*limit, limit)
	if err != nil {
		s.serverError(w, "listing files", err)
		return
	}
	files, err := pgx.CollectRows(rows, s.scanFile)
	if err != nil {
		s.serverError(w, "listing files", err)
		return
	}
	out := Paged[*File]{Records: files, Page: page, Limit: limit}
	if err := s.db.QueryRow(ctx, `SELECT count(*) FROM file WHERE site_ulid = $1`, siteUlid).Scan(&out.Total); err != nil {
		s.serverError(w, "counting files", err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Service) deleteFile(w http.ResponseWriter, r *http.Request) {
	siteUlid, ok := s.site(w, r)
	if !ok {
		return
	}
	id, ok := ulidParam(w, r, "/file/")
	if !ok {
		return
	}
	found, err := s.DeleteFile(r.Context(), siteUlid, id)
	if err != nil {
		s.serverError(w, "deleting file", err)
		return
	}
	if !found {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

const fileSelect = `SELECT file_ulid, site_ulid, filename, path, content_type, size, sha256, date_created, date_modified FROM file`

func (s *Service) scanFile(row pgx.CollectableRow) (*File, error) {
	f := &File{}
	err := row.Scan(&f.FileUlid, &f.SiteUlid, &f.Filename, &f.path, &f.ContentType, &f.Size, &f.Sha256, &f.DateCreated, &f.DateModified)
	return s.withURL(f), err
}

func (s *Service) withURL(f *File) *File {
	f.URL = s.cfg.RoutePrefix + "/file/" + f.FileUlid + "/download"
	return f
}

func (s *Service) LoadFile(ctx context.Context, siteUlid, fileUlid string) (*File, error) {
	rows, err := s.db.Query(ctx, fileSelect+` WHERE site_ulid = $1 AND file_ulid = $2`, siteUlid, fileUlid)
	if err != nil {
		return nil, err
	}
	f, err := pgx.CollectExactlyOneRow(rows, s.scanFile)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, errNotFound
	}
	return f, err
}

// DeleteFile removes the row and the file from storage. The row is the source of truth, so a file
// that can't be removed is only wasted space: it's logged.
func (s *Service) DeleteFile(ctx context.Context, siteUlid, fileUlid string) (bool, error) {
	var rel string
	err := s.db.QueryRow(ctx, `DELETE FROM file WHERE site_ulid = $1 AND file_ulid = $2 RETURNING path`, siteUlid, fileUlid).Scan(&rel)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if err := s.files.Delete(ctx, rel); err != nil {
		s.log.Warn("media: removing file", "file", fileUlid, "err", err)
	}
	return true, nil
}
