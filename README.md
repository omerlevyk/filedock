<div align="center">

<img src="web/file-icon.webp" alt="Filedock logo" width="96">

# Filedock

**A fast, secure, self-hosted file manager in a single Go binary.**

Upload files of any size from the browser, then browse, download, rename, move and delete them,
with no database, no dependencies and no setup.

![Go](https://img.shields.io/badge/Go-1.25-00ADD8?logo=go&logoColor=white)
![Dependencies](https://img.shields.io/badge/dependencies-0-brightgreen)
![Image](https://img.shields.io/badge/image-distroless%20%C2%B7%20nonroot-4285F4?logo=docker&logoColor=white)
[![Docker Hub](https://img.shields.io/badge/Docker%20Hub-omerlevyk%2Ffiledock-2496ED?logo=docker&logoColor=white)](https://hub.docker.com/r/omerlevyk/filedock)
![Kubernetes](https://img.shields.io/badge/runs%20on-Kubernetes-326CE5?logo=kubernetes&logoColor=white)
![License](https://img.shields.io/badge/license-MIT-blue)

[Features](#features) · [Quick start](#quick-start) · [How it works](#how-it-works) ·
[Security](#security) · [Configuration](#configuration) · [API](#api)

</div>

<!-- Screenshot: add docs/screenshot.png and uncomment the line below.
![Filedock UI](docs/screenshot.png)
-->

---

## Why

I wanted a simple way to put files on my homelab server from any device: movies, backups,
whole project folders. Most file managers are either heavy (a database, a PHP stack, user
management) or break on large files behind a reverse proxy. Filedock does one job well:

- **One static binary** (Go standard library only). The UI is embedded, so there's nothing else to deploy.
- **Uploads that survive real networks.** Files are sent in chunks, each chunk is retried, and
  a file only shows up once it is complete.
- **Secure by default.** Paths can't escape the data folder, writes never overwrite, and the
  container is distroless and runs as non-root.

## Features

| | |
|---|---|
| **Chunked uploads** | Files of any size, in 50 MB chunks (configurable). Each chunk is retried up to 3 times; a failed batch keeps the remaining files so you can press *Upload* again. |
| **Folder uploads** | Pick a folder or drag and drop nested folders; the structure is recreated on the server. Drop on a folder row to upload straight into it. |
| **Live progress** | Progress bar with transfer speed for the whole batch. |
| **Free-space check** | Shows free disk space and refuses uploads that don't fit (`507 Insufficient Storage`) before any byte is sent. |
| **File management** | Breadcrumb navigation, sizes and dates, bulk select, new folder, rename, move, recursive delete (with a strong confirmation). |
| **Never overwrites** | Uploads and moves onto an existing name are rejected with `409 Conflict`. |
| **Atomic writes** | Uploads are staged in a hidden folder and renamed into place when complete, so a half-written file never appears. |
| **Tiny footprint** | Distroless image, no database, state in memory; health check at `/healthz`. |

## Quick start

### Run the prebuilt image (Docker Hub)

The image is published as [`omerlevyk/filedock`](https://hub.docker.com/r/omerlevyk/filedock),
so you don't need to build anything:

```sh
docker run -d --name filedock -p 8080:8080 -v filedock-data:/data omerlevyk/filedock:1.2.1
```

Open <http://localhost:8080>.

To manage an existing folder on the host instead, bind-mount it. The container runs as UID/GID
`65532`, so that user must be able to write to the folder:

```sh
sudo chown -R 65532:65532 /srv/files
docker run -d --name filedock -p 8080:8080 -v /srv/files:/data omerlevyk/filedock:1.2.1
```

Docker Compose:

```yaml
services:
  filedock:
    image: omerlevyk/filedock:1.2.1
    ports:
      - "8080:8080"
    volumes:
      - filedock-data:/data
    restart: unless-stopped

volumes:
  filedock-data:
```

### Build the image yourself

```sh
docker build -t filedock .          # the build also runs the test suite
docker run --rm -p 8080:8080 -v filedock-data:/data filedock
```

### From source (Go 1.25+)

```sh
mkdir -p data
go test ./...
DATA_DIR=./data go run .
```

> [!IMPORTANT]
> Filedock has **no built-in login**. Expose it only behind an authenticating proxy
> (for example Cloudflare Access, oauth2-proxy or Authelia). See [Security](#security).

## How it works

```mermaid
flowchart LR
    U([Browser]) -->|HTTPS| A[Auth proxy<br/>Cloudflare Access]
    A --> F[Filedock<br/>Go binary + embedded UI]
    F -->|os.Root| D[(DATA_DIR)]
    F -. staging .-> S[(DATA_DIR/.filedock-uploads)]
```

A file upload is split into chunks that are written straight to their offset in a staged
file, then renamed into place in one step:

```mermaid
sequenceDiagram
    participant B as Browser
    participant F as Filedock
    participant D as Disk
    B->>F: POST /api/upload/init {dir, name, size}
    F->>F: validate name, check free space, refuse existing target
    F-->>B: {id, chunkSize}
    loop each chunk (retried up to 3x)
        B->>F: POST /api/upload/chunk?id&n (raw bytes)
        F->>D: write at offset n × chunkSize, fsync
        F-->>B: 204 (only once the data is on disk)
    end
    B->>F: POST /api/upload/complete {id}
    F->>D: rename staged file -> target (atomic)
    F-->>B: 204
```

Design choices:

- **Chunks stay under proxy limits.** Cloudflare's free plan caps request bodies at 100 MB, so
  the 50 MB chunks let multi-GB files through the tunnel.
- **Rename on the same filesystem.** The staging folder sits inside `DATA_DIR`, so finishing an
  upload is a single atomic `rename`, never a copy.
- **No cache surprises.** Every response is `Cache-Control: private, no-cache`, so a new release
  is never served with an old cached `app.js` or `style.css`.
- **Startup cleanup.** Upload state lives in memory, so leftover staged data is cleared on start.

## Security

Filedock is built to be exposed to the internet behind an auth proxy, so every request is
treated as untrusted:

- **Path confinement:** all file access goes through Go's `os.Root`, so `..` and symlink
  escapes out of `DATA_DIR` are impossible at the OS level, not just filtered.
- **Name validation (server and UI):** no hidden names, no leading `-` (option injection), no
  leading/trailing spaces, no trailing dot, no `/`, `\` or control characters. Unicode is allowed.
- **CSRF protection:** cross-origin `POST`s are rejected (`http.CrossOriginProtection`).
- **No stored XSS:** downloads are always sent as `attachment` + `application/octet-stream`,
  never rendered inline. Every response sets a strict Content-Security-Policy
  (`default-src 'self'; frame-ancestors 'none'`), `X-Content-Type-Options: nosniff` and
  `Referrer-Policy: no-referrer`.
- **Upload integrity:** each chunk is size-checked with `MaxBytesReader` and flushed to disk
  before it is acknowledged. Upload IDs are random (`crypto/rand`).
- **Hardened container:** `distroless/static`, runs as `nonroot` (UID/GID 65532), static binary
  built with `-trimpath`.
- **Audit log:** created folders, moves, deletes and completed uploads are logged (paths only).

## Configuration

| Env var         | Default | Description |
|-----------------|---------|-------------|
| `DATA_DIR`      | `/data` | Folder that holds the files (must exist and be writable) |
| `LISTEN_ADDR`   | `:8080` | HTTP listen address |
| `CHUNK_SIZE_MB` | `50`    | Upload chunk size; keep it below your proxy's request-body limit |

## Deploying on Kubernetes

Filedock runs in my homelab on k3s, deployed by ArgoCD from a Helm chart and published through
a Cloudflare Tunnel with Cloudflare Access in front. Notes:

- Run **one replica**: upload state is in memory, and a pod restart cancels running uploads.
- Give the pod a UID that can write `DATA_DIR`; for a fresh PVC set `securityContext.fsGroup: 65532`.
- Use `GET /healthz` (returns `ok`) for liveness and readiness probes.
- Mount any existing volume as `DATA_DIR` to manage it, for example a shared media library.

## API

The UI uses a small JSON API, which is easy to script against:

| Method | Path | Body / result |
|--------|------|---------------|
| `GET`  | `/api/list?path=<dir>` | `{entries: [{name, isDir, size, modTime}], freeBytes}` |
| `GET`  | `/api/download?path=<file>` | the file, as an attachment |
| `POST` | `/api/mkdir` | `{"path": "a/new"}` |
| `POST` | `/api/move` | `{"from": "a/x", "to": "b/y"}` (also renames) |
| `POST` | `/api/delete` | `{"path": "a/x"}` (folders recursively) |
| `POST` | `/api/upload/init` | `{"dir", "subdir", "name", "size"}` → `{id, chunkSize}` |
| `POST` | `/api/upload/chunk?id=<id>&n=<n>` | raw bytes of chunk `n` |
| `POST` | `/api/upload/complete` | `{"id"}` |
| `POST` | `/api/upload/abort` | `{"id"}` |
| `GET`  | `/healthz` | `ok` |

Errors use meaningful status codes: `400` invalid input, `403` permission denied, `404` not found,
`409` already exists, `413` chunk too large, `507` not enough free space.

## Development

```text
.
├── main.go          # HTTP server, API handlers, upload engine, path validation
├── main_test.go     # end-to-end tests through the real HTTP handler
├── free_unix.go     # free-space lookup (statfs)
├── free_other.go    # fallback for other platforms
├── web/             # embedded UI: index.html, app.js (vanilla JS), style.css
└── Dockerfile       # multi-stage: test + build, then distroless runtime
```

The test suite covers chunked and folder uploads, chunk validation, abort and startup
cleanup, file operations, path-traversal attempts, cross-origin blocking, cache headers and
name validation:

```sh
go test ./...
```

## License

[MIT](LICENSE)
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
