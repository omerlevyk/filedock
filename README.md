# Filedock

Small self-hosted file manager for the homelab: upload, browse, download, rename/move and
delete files and folders from the browser. Single Go binary (stdlib only) with an embedded UI.

## Features

- Browse folders, create folders.
- Multi-file upload (file picker or drag-and-drop anywhere on the page), one request per file
  with a progress bar.
- Download, rename, move, delete (folders are deleted recursively).
- Never overwrites: uploads/moves onto an existing name return `409`.

## Security model

- No built-in login. Run it **only** behind Cloudflare Access (or another auth proxy).
- All file access goes through `os.Root`, so paths cannot escape `DATA_DIR` (no `..`, no symlink escapes).
- Cross-origin `POST`s are rejected (`http.CrossOriginProtection`).
- Downloads are always `Content-Disposition: attachment` + `application/octet-stream`; strict CSP on the UI.
- Container runs as `nonroot` (UID/GID `65532`) on distroless.

## Configuration

| Env var         | Default | Description                       |
|-----------------|---------|-----------------------------------|
| `DATA_DIR`      | `/data` | Folder that holds the files (must exist) |
| `LISTEN_ADDR`   | `:8080` | HTTP listen address               |
| `MAX_UPLOAD_MB` | `10240` | Max size of one upload request    |

Health check: `GET /healthz` returns `ok`.

## Build and run (homeserver)

```sh
docker build -t filedock:0.1.0 .        # also runs `go test ./...`
docker run --rm -p 8080:8080 -v filedock-data:/data filedock:0.1.0
```

Without Docker (Go 1.25+): `go test ./... && go run .` with `DATA_DIR=./data` (create the folder first).

## Kubernetes notes

- Mount a PVC at `/data` and set `securityContext.fsGroup: 65532` so the volume is writable.
- Cloudflare limits request bodies to 100 MB on the Free plan, so single files larger than that
  fail through the tunnel (upload them over LAN/Tailscale instead).

## API

| Method | Path                          | Body                       |
|--------|-------------------------------|----------------------------|
| GET    | `/api/list?path=<dir>`        |                            |
| GET    | `/api/download?path=<file>`   |                            |
| POST   | `/api/upload?path=<dir>`      | `multipart/form-data` files |
| POST   | `/api/mkdir`                  | `{"path": "a/new"}`        |
| POST   | `/api/move`                   | `{"from": "a/x", "to": "b/y"}` |
| POST   | `/api/delete`                 | `{"path": "a/x"}`          |

## License

MIT, see [LICENSE](LICENSE).
