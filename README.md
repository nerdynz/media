# media

Shared image and file uploads for nerdynz apps: the routes, the `image` and `file` tables, where
uploads are stored (local disk, or any `Storage`: S3, a CDN), and the job that crops images into WebP sizes.

The standard, including routes, JSON, sizes, wiring and per-app settings, is in
[docs/uploads.md](docs/uploads.md).

```go
mediaSvc, err := media.New(media.Config{DB: store.Pool, Site: siteFromSession})
media.Mount(mediaSvc, r.Mux.Register)
r.Mux.Handle(mediaSvc.ImagePath()+"/", mediaSvc.ImageServer())
```

```sh
go test ./...
```
