# File and image uploads

This is how every nerdynz app (cliq, scribe, skeleton and anything started from skeleton) handles
uploads. The server side is this module, `github.com/nerdynz/media`. The browser side is satchel's
`ImageUpload` / `FileUpload` Vue components, or their `<image-upload>` / `<file-upload>` web
components for templ/htmx pages. Don't write per-app upload handlers. If something's missing, add
it here so every app gets it.

## Website and App images

What an app's images are for is `Config.Kind`, and it decides how they're served and processed:

|            | `media.Website` (the default): scribe, nerdy | `media.App`: cliq                                  |
|------------|----------------------------------------------|----------------------------------------------------|
| Who sees them | Anyone, search engines included           | The logged in site they belong to, nobody else     |
| Served     | Static files at `ImagePath`, or a CDN's own URLs | Only through `ImageServer`, which checks `Config.Site` against the site folder in the path: 401 with no session, 404 for another site's |
| Stored     | The original, and five sizes for `srcset` made from it in the background | One WebP, cropped and compressed before the upload answers. No original unless the upload asks to keep it |

Crops are WebP. JPEG uploads (photos) are written lossy at quality 80. PNG and GIF uploads
(screenshots, logos, line art, which lossy blurs) are written lossless, usually still smaller than
the PNG.

An App keeps as little as possible, so its upload is thrown away once it's compressed (rich text). A
recrop works from the stored WebP (so it's of what was kept, and a lossy one loses a little more
each time); to frame more than was kept, upload the image again. An upload with `keepOriginal`
(a logo that's recropped and printed) is kept as it was instead, with the WebP beside it as its
crop, and recrops are always from the original.

An App's images are behind its login, so they can't go anywhere a login can't follow: an email
body, for one. Attach them instead.

## Images vs files

|                 | Images (`/image`)                                   | Files (`/file`)                                 |
|-----------------|-----------------------------------------------------|-------------------------------------------------|
| For             | Anything shown on a page: heroes, avatars, logos    | Attachments: PDFs, documents, spreadsheets, ... |
| Accepted        | jpeg, png, gif, webp that actually decode           | `DefaultFileExtensions` (configurable)          |
| Max size        | 20MB (`MaxImageBytes`)                              | 50MB (`MaxFileBytes`)                           |
| Stored at       | `ImageRoot/<site>/<ulid>.<ext>`                     | `FileRoot/<site>/<ulid>/<filename>`             |
| Served          | By `Kind`, see above                                | Only through `GET /file/:ulid/download` (auth)  |
| Processing      | Cropped to WebP, by `Kind`                          | None; sha256 recorded                           |
| Table           | `image`                                             | `file`                                          |

A Website image is public once uploaded, because pages link to it straight off its storage.
Anything a customer wouldn't want on the open web is a file there, even if it's a jpeg. An App's
images are as private as its files.

SVG is accepted as a file, never as an image: it can carry script, and images are served from the
app's own origin.

## Routes

All routes need a session. `Config.Site` resolves the site from the request, and when it fails the
answer is `401`. Every query is scoped to that site, so a ulid from another site is a `404`. The
paths below are relative to `Config.RoutePrefix`.

| Method   | Path                    | Body / query                                | Response                    |
|----------|-------------------------|---------------------------------------------|-----------------------------|
| `POST`   | `/image`                | multipart, see below                        | `200` Image JSON            |
| `GET`    | `/image/:ulid`          |                                             | `200` Image JSON            |
| `DELETE` | `/image/:ulid`          |                                             | `204`, files removed        |
| `GET`    | `/images`               | `?page=1&limit=50` (limit max 200)          | `200` Paged Image JSON      |
| `POST`   | `/file`                 | multipart `file`                            | `200` File JSON             |
| `GET`    | `/file/:ulid`           |                                             | `200` File JSON             |
| `GET`    | `/file/:ulid/download`  | `?inline=1` to view PDFs/images in browser  | the file, as an attachment  |
| `DELETE` | `/file/:ulid`           |                                             | `204`, file removed         |
| `GET`    | `/files`                | `?page=1&limit=50`                          | `200` Paged File JSON       |

Errors are plain text with the usual status: `400` bad input, `401` no session, `404` not found or
another site's, `413` too big, `415` wrong type, `500` everything else (logged).

### `POST /image`

| Field           | Meaning                                                                              |
|-----------------|--------------------------------------------------------------------------------------|
| `file`          | The image. Leave it out to only recrop an existing one.                              |
| `ulid`          | An existing image. With `file`, its original is replaced; without, it's recropped.   |
| `naturalWidth`, `naturalHeight` | Natural size as the browser saw it.                                  |
| `scale`         | The cropper shows the image at `scale` times natural size.                           |
| `x`, `y`        | The image's offset inside the crop frame, in displayed pixels (negative once panned). |
| `cropWidth`, `cropHeight` | The crop frame, in displayed pixels.                                       |
| `keepOriginal`  | App only: `true` keeps the upload as the original, beside its WebP crop. `false` drops a kept one. Left out, an existing image stays as it is. |

Every crop field is optional. Leave them out, e.g. from a plain `<input type="file">` form, and the
whole image is used. Each save sets `isProcessed` to false and queues processing. An App's image
is made before the answer instead, so its JSON already has `isProcessed: true`, and `image` is the
stored WebP, under a fresh name on every save. Its crop fields are reset to that WebP, whole.

### Image JSON

```json
{
  "imageUlid": "01JBX...",
  "image": "/uploads/images/<site>/01JBY....jpg",
  "originalWidth": 4032, "originalHeight": 3024,
  "top": -120, "left": -40, "scale": 0.25, "cropWidth": 800, "cropHeight": 450,
  "siteUlid": "...",
  "dateCreated": "2026-11-01T21:04:05.123+13:00",
  "dateModified": "2026-11-01T21:04:05.123+13:00",
  "isProcessed": true,
  "isSingle": false,
  "size": 482113,
  "sizes": {
    "mobile": "/uploads/images/<site>/01JBY..._mobile.webp?v=1793520245",
    "tablet": "...", "desktop": "...", "widescreen": "...", "fullhd": "..."
  }
}
```

`sizes` only appears once processing has finished. Until then, show `image`, the original. An
App image's `sizes` is `{ "single": "/uploads/images/<site>/01JBY....webp?v=..." }`, its `image`
with a version, and its `isSingle` is true. One that `keepsOriginal` has the original as `image`
and its crop, `<original name>_single.webp`, as `sizes.single`.

`size` is every byte stored for the image: a Website's original plus its crops once processed, an
App's one WebP (plus its original when it's kept).

### File JSON

```json
{
  "fileUlid": "01JBX...",
  "siteUlid": "...",
  "filename": "Quote-2026-final.pdf",
  "contentType": "application/pdf",
  "size": 183224,
  "sha256": "9f2c...",
  "dateCreated": "...", "dateModified": "...",
  "url": "/file/01JBX.../download"
}
```

`filename` is the upload's name made safe: letters, digits, `.`, `-` and `_`, with spaces turned
into `-`. `contentType` comes from the extension. Downloads are always sent with
`Content-Disposition: attachment` (or `inline` for a short list of safe types with `?inline=1`),
`nosniff` and `Content-Security-Policy: sandbox`, so a hostile file can't run script on the app's
origin.

### Paged JSON

```json
{ "records": [ ... ], "total": 132, "page": 1, "limit": 50 }
```

## Image sizes

Processing crops the original to the stored frame, then writes one WebP per size beside it as
`<original name>_<size>.webp` (lossy or lossless by the original, see above):

| Size         | Width |
|--------------|-------|
| `mobile`     | 1024  |
| `tablet`     | 1216  |
| `desktop`    | 1600  |
| `widescreen` | 1920  |
| `fullhd`     | 2440  |

An App image is stored at most 1600 wide (`SingleSize`) instead: enough for a column of text on a
retina screen.

A crop is never scaled up, so a small original gives smaller files than these widths. Heights
follow the crop's aspect ratio. URLs carry `?v=<dateModified>` so a recrop isn't hidden by the
browser cache. The original keeps a fresh ulid name on each upload for the same reason.

When `Config.Workflows` is set, processing runs as the go-workflows job `ProcessMediaImageWorkflow`
on `Config.Queue`, with up to 3 attempts. Without it, processing runs in a goroutine and is lost if
the process restarts. A job only marks an image processed if nobody recropped it in the meantime.

**Known gap:** EXIF orientation is ignored, so a phone photo stored sideways (with an orientation
tag) is cropped as stored, while the browser showed it rotated.

## Rendering images

From Go (templ), load the image and use the helpers:

```go
img, err := mediaSvc.LoadImage(ctx, siteUlid, block.ImageUlid)
// or many at once: mediaSvc.LoadImages(ctx, siteUlid, ulids)
```

```templ
<img src={ img.URL("desktop") } srcset={ img.Srcset() } sizes="100vw" alt={ alt }/>
```

`URL` falls back to the original until the image is processed, and `Srcset` is empty until then.
For an App image (`isSingle`) `URL` gives the one crop whatever size is asked for, and `Srcset` is
always empty.

From the SPA, use `sizes` from the JSON.

## Wiring it into an app

```go
mediaSvc, err := media.New(media.Config{
	Kind: media.App,                        // behind a login; leave out for a website
	DB:   store.Pool,                       // anything with pgx's Exec/Query/QueryRow
	Site: func(r *http.Request) (string, error) {
		padlock, err := security.New(r)
		if err != nil || !padlock.IsLoggedIn() {
			return "", errors.New("not logged in")
		}
		return padlock.SiteULID()
	},
	ImageRoot: "./uploads/images", ImagePath: "/uploads/images", // the defaults
	FileRoot:  "./uploads/files",                                 // the default; never served
	Workflows: b,                // optional go-workflows backend
	Queue:     "myapp",          // required with Workflows, unique per app on a shared database
})
if err != nil { ... }

media.Mount(mediaSvc, r.Mux.Register)                          // bone / mantra
r.Mux.Handle(mediaSvc.ImagePath()+"/", mediaSvc.ImageServer()) // images (skip when ImagePath is "")
```

Then:

1. **Migrations.** Copy `migrations/image.*.sql` and `migrations/file.*.sql` into the app's
   `migrations/` with a fresh `<unix time>_create_<table>` name. For databases partitioned by site
   (cliq), use `migrations/partitioned/` instead. `image.up.sql` matches the table scribe already
   has, so it's a no-op there. An app whose image table predates `is_single` (v0.3.0) also needs
   `migrations/image_is_single.up.sql`, one from before `size` (v0.6.0) needs
   `migrations/image_size.up.sql`, and one from before `keeps_original` (v0.9.0) needs
   `migrations/image_keeps_original.up.sql`, for either shape: media selects the columns, so upgrading
   without them breaks every image route. Images saved before `size` count as 0 bytes until
   they're recropped or replaced.
2. **Git.** Add the upload folders (`uploads/`) to `.gitignore`.
3. **Deploys.** On the default `Disk` storage uploads live on disk, so `ImageRoot` and `FileRoot`
   must be on a persistent volume in production. See Storage below for putting them elsewhere.
4. **Front end.** Use satchel's components. They talk to `/image` and `/file` by default; pass `url`
   when `RoutePrefix` is set. When the SPA authenticates with a header rather than a cookie, pass
   it via `headers`.

## Usage

`mediaSvc.Usage(ctx, siteUlid)` totals a site's storage from the rows: images (originals and their
crops) and files, each as a count and bytes. A site's database rows are in its own partitions (in a
partitioned database like cliq's), so `pg_total_relation_size` over them gives the rest.

## Storage

Where the bytes go is `Config.Images` and `Config.Files`, each a `Storage`. Left out, each is a
`Disk` at `ImageRoot` / `FileRoot`, which is how every app runs today. Another backend (S3, Bunny
storage) only has to put, open and delete by key:

```go
type Storage interface {
	Put(ctx context.Context, key string, r io.Reader, contentType string) error
	Open(ctx context.Context, key string) (io.ReadCloser, error) // missing key: wraps fs.ErrNotExist
	Delete(ctx context.Context, keys ...string) error             // missing keys are ignored
}

type PublicStorage interface {
	Storage
	URL(key string) string         // where key is served, e.g. https://cdn.example.com/<key>
	Key(url string) (string, bool) // URL backwards
}
```

Keys are relative and slash separated: `<site>/<ulid>.<ext>` for an image (its crops beside it as
`<site>/<ulid>_<size>.webp`), `<site>/<file ulid>/<filename>` for a file. media builds and checks
every key, and keeps every record, size and sha256 itself, so a backend only moves bytes. Every
image and file still gets its row in `image` / `file` whatever the storage.

- A Website's images on a `PublicStorage` are linked to at its own `URL`s (the CDN), and
  `ImagePath` is `""`. Everything else (App images on any storage, Website images on a `Disk` or on
  a plain `Storage`) is served by `ImageServer` at `ImagePath`, App images to their own site only.
- An image's URL is what's saved in the image table, so pick a CDN's URLs once. Moving to another
  storage means copying the objects and rewriting `image.image`.
- Downloads answer range requests when `Open` returns something that seeks (`Disk` does), and
  stream the whole file otherwise.
- With `Workflows` the processing job can run on any instance once storage isn't local disk.

### Per-app settings

| App      | `Kind`    | `RoutePrefix` | `ImageRoot` / `ImagePath`  | `FileRoot`         | `Queue`    | Migrations   |
|----------|-----------|---------------|----------------------------|--------------------|------------|--------------|
| scribe   | `Website` | `""`          | `./static` / `/static`     | `./uploads/files`  | `scribe`   | plain        |
| nerdy    | `Website` | `""`          | `./static` / `/static`     | `./uploads/files`  | `nerdy`    | plain        |
| skeleton | `Website` | `""`          | defaults                   | default            | `skeleton` | plain        |
| cliq     | `App`     | `/api`        | defaults                   | default            | none       | partitioned  |

scribe and nerdy keep their old image folder, so images uploaded before media (`/static/foo.jpg`)
still resolve, crop and delete. New uploads go in a per-site subfolder of the same root. An App
only serves images under a site folder, so it has no such legacy images.

## Front-end components (satchel)

```vue
<ImageUpload v-model="record.imageUlid" aspect-ratio="16/9" />
<FileUpload v-model="record.fileUlid" accept=".pdf,.docx" />
```

```html
<!-- templ / htmx: carries the ulid in a hidden input named by `name` -->
<script type="module" src="/assets/js/satchel-image-upload.js"></script>
<script type="module" src="/assets/js/satchel-file-upload.js"></script>
<image-upload name="imageUlid" aspect-ratio="16/9" value="01JBX..."></image-upload>
<file-upload name="fileUlid" accept=".pdf" value="01JBX..."></file-upload>
```

Both store a single ulid. Records point at images and files by ulid (`image_ulid` / `file_ulid`
columns), never by path, so recrops and re-uploads don't touch them.
