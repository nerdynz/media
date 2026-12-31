# media

Shared upload module used by cliq, scribe and skeleton. `docs/uploads.md` is the contract those
apps and satchel's `ImageUpload` / `FileUpload` rely on. Change it whenever behaviour changes, and
keep the JSON field names stable: they match satchel's `ImageMeta` and the image proto the apps
used before.

- This is a library, so `go build ./...`, `go vet ./...` and `go test ./...` are fine here (use
  `GOWORK=off` if a parent workspace interferes). The apps' never-build rules still apply to them.
- SQL must work on both table shapes: scribe's (primary key `image_ulid`) and cliq's site
  partitioned one (primary key `(image_ulid, site_ulid)`). That's why `saveImage` does
  update-then-insert, not `ON CONFLICT`.
- Every query is scoped by `site_ulid`. Bytes only go through `Storage` (`Disk` by default), never
  `os` calls in the handlers, and every `Disk` path goes through `within`.
- Images are public and files are private. Don't add a static route for `FileRoot`.
