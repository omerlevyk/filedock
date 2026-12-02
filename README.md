# Filedock

Small self-hosted file manager for the homelab: upload, browse, download, rename/move and
delete files and folders from the browser. Single Go binary (stdlib only) with an embedded UI.

## Features

- Two panes: an upload pane (destination, drop zone, folder picker, progress with speed) and a
  file browser (breadcrumbs, list with size and date, checkboxes for bulk actions).
- Chunked uploads (`CHUNK_SIZE_MB`, default 50 MB) for files of any size: each chunk is retried
  up to 3 times on network/server errors, and a failed batch keeps the remaining files so you can
  press Upload again.
- Upload files or whole folders (folder picker or drag-and-drop, including nested folders); drop
  on a folder row to upload straight into it.
- Shows free space and refuses uploads that do not fit (`507`).
- Download, new folder, rename, move and delete (bulk; folders recursively, with a strong confirm).
- Never overwrites: uploads/moves onto an existing name return `409`.

## Security model

- No built-in login. Run it **only** behind Cloudflare Access (or another auth proxy).
- All file access goes through `os.Root`, so paths cannot escape `DATA_DIR` (no `..`, no symlink escapes).
- New names are validated on the server (and in the UI): no leading `.`, `-` or space, no trailing
  `.` or space, no `/`, `\` or control characters. Unicode and brackets are allowed.
- Chunks are size-checked and flushed to disk before they are acknowledged; upload IDs are random.
- Cross-origin `POST`s are rejected (`http.CrossOriginProtection`).
- Downloads are always `Content-Disposition: attachment` + `application/octet-stream`; strict CSP on the UI.
- Container runs as `nonroot` (UID/GID `65532`) on distroless.

## Operations

- Uploads in progress are staged in `DATA_DIR/.filedock-uploads/` (hidden in the UI) and renamed
  into place when complete, so a file never appears half-written. That folder is cleared on start;
  uploads abandoned without an abort (closed tab) stay there until the next restart.
- Upload state is in memory: run a single replica, and a pod restart cancels running uploads.
- Created folders, moves, deletes and completed uploads are logged (paths only).
- Every response is sent with `Cache-Control: private, no-cache`, so Cloudflare never caches the
  app and a new image is never shown with an old cached `style.css`/`app.js`.

## Configuration

| Env var         | Default | Description                       |
|-----------------|---------|-----------------------------------|
| `DATA_DIR`      | `/data` | Folder that holds the files (must exist) |
| `LISTEN_ADDR`   | `:8080` | HTTP listen address               |
| `CHUNK_SIZE_MB` | `50`    | Upload chunk size; keep it under the proxy's request limit |

Health check: `GET /healthz` returns `ok`.

## Build and run (homeserver)

```sh
docker build -t filedock:1.2.0 .        # also runs `go test ./...`
docker run --rm -p 8080:8080 -v filedock-data:/data filedock:1.2.0
```

Without Docker (Go 1.25+): `go test ./... && go run .` with `DATA_DIR=./data` (create the folder first).

## Kubernetes notes

- Run it as a UID that can write `DATA_DIR` (for a fresh PVC: `securityContext.fsGroup`).
- Cloudflare limits request bodies to 100 MB on the Free plan; the 50 MB chunks stay under it,
  so large files work through the tunnel.

## API

| Method | Path                            | Body / result                                   |
|--------|---------------------------------|-------------------------------------------------|
| GET    | `/api/list?path=<dir>`          | `{entries: [...], freeBytes}`                   |
| GET    | `/api/download?path=<file>`     | file as attachment                              |
| POST   | `/api/mkdir`                    | `{"path": "a/new"}`                             |
| POST   | `/api/move`                     | `{"from": "a/x", "to": "b/y"}`                  |
| POST   | `/api/delete`                   | `{"path": "a/x"}`                               |
| POST   | `/api/upload/init`              | `{"dir", "subdir", "name", "size"}` -> `{id, chunkSize}` |
| POST   | `/api/upload/chunk?id=<id>&n=<n>` | raw bytes of chunk `n`                        |
| POST   | `/api/upload/complete`          | `{"id"}`                                        |
| POST   | `/api/upload/abort`             | `{"id"}`                                        |

## License

MIT, see [LICENSE](LICENSE).
