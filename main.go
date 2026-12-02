package main

import (
	"crypto/rand"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"mime"
	"net/http"
	"os"
	"path"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

//go:embed web
var webFS embed.FS

// stagingDir holds uploads in progress. It is inside DATA_DIR so finishing an upload is a
// rename on the same filesystem. It is hidden from the UI and cleared on startup.
const stagingDir = ".filedock-uploads"

var (
	errBadRequest = errors.New("bad request")
	errNoSpace    = errors.New("not enough free space")
)

type server struct {
	root      *os.Root
	dataDir   string
	chunkSize int64

	mu      sync.Mutex
	uploads map[string]*upload
}

// upload is one file being received in chunks of chunkSize (the last chunk may be shorter).
type upload struct {
	id     string
	target string // final path, relative to the root
	size   int64

	mu       sync.Mutex
	received []bool
}

func (u *upload) staging() string { return path.Join(stagingDir, u.id) }

type entry struct {
	Name    string    `json:"name"`
	IsDir   bool      `json:"isDir"`
	Size    int64     `json:"size"`
	ModTime time.Time `json:"modTime"`
}

func main() {
	dataDir := getenv("DATA_DIR", "/data")
	addr := getenv("LISTEN_ADDR", ":8080")
	chunkMB, err := strconv.ParseInt(getenv("CHUNK_SIZE_MB", "50"), 10, 64)
	if err != nil || chunkMB <= 0 {
		log.Fatal("CHUNK_SIZE_MB must be a positive number")
	}

	s, err := newServer(dataDir, chunkMB<<20)
	if err != nil {
		log.Fatal(err)
	}
	defer s.root.Close()

	srv := &http.Server{
		Addr:              addr,
		Handler:           s.routes(),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       2 * time.Minute,
	}
	log.Printf("filedock listening on %s, data dir %s, chunk size %d MB", addr, dataDir, chunkMB)
	log.Fatal(srv.ListenAndServe())
}

func newServer(dataDir string, chunkSize int64) (*server, error) {
	// os.Root confines every file operation to dataDir (no "..", no symlink escapes).
	root, err := os.OpenRoot(dataDir)
	if err != nil {
		return nil, fmt.Errorf("open data dir: %w", err)
	}
	// Uploads are tracked in memory only (single replica), so staged data from an earlier
	// run can never be completed.
	if err := root.RemoveAll(stagingDir); err != nil {
		log.Printf("cannot clear %s: %v", stagingDir, err)
	}
	return &server{root: root, dataDir: dataDir, chunkSize: chunkSize, uploads: map[string]*upload{}}, nil
}

func (s *server) routes() http.Handler {
	static, _ := fs.Sub(webFS, "web")
	mux := http.NewServeMux()
	mux.Handle("GET /", http.FileServerFS(static))
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, "ok") })
	mux.HandleFunc("GET /api/list", s.handleList)
	mux.HandleFunc("GET /api/download", s.handleDownload)
	mux.HandleFunc("POST /api/mkdir", s.handleMkdir)
	mux.HandleFunc("POST /api/move", s.handleMove)
	mux.HandleFunc("POST /api/delete", s.handleDelete)
	mux.HandleFunc("POST /api/upload/init", s.handleUploadInit)
	mux.HandleFunc("POST /api/upload/chunk", s.handleUploadChunk)
	mux.HandleFunc("POST /api/upload/complete", s.handleUploadComplete)
	mux.HandleFunc("POST /api/upload/abort", s.handleUploadAbort)
	return securityHeaders(http.NewCrossOriginProtection().Handler(mux))
}

func (s *server) handleList(w http.ResponseWriter, r *http.Request) {
	dir, err := dirPath(r.URL.Query().Get("path"))
	if err != nil {
		writeErr(w, err)
		return
	}
	f, err := s.root.Open(dir)
	if err != nil {
		writeErr(w, err)
		return
	}
	defer f.Close()
	des, err := f.ReadDir(-1)
	if err != nil {
		writeErr(w, err)
		return
	}
	out := make([]entry, 0, len(des))
	for _, d := range des {
		if dir == "." && d.Name() == stagingDir {
			continue
		}
		info, err := d.Info()
		if err != nil {
			continue
		}
		out = append(out, entry{Name: d.Name(), IsDir: d.IsDir(), Size: info.Size(), ModTime: info.ModTime()})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].IsDir != out[j].IsDir {
			return out[i].IsDir
		}
		return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name)
	})
	res := struct {
		Entries   []entry `json:"entries"`
		FreeBytes *int64  `json:"freeBytes"`
	}{Entries: out}
	if free, err := freeBytes(s.dataDir); err == nil {
		res.FreeBytes = &free
	}
	writeJSON(w, res)
}

func (s *server) handleDownload(w http.ResponseWriter, r *http.Request) {
	p, err := itemPath(r.URL.Query().Get("path"))
	if err != nil {
		writeErr(w, err)
		return
	}
	f, err := s.root.Open(p)
	if err != nil {
		writeErr(w, err)
		return
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		writeErr(w, err)
		return
	}
	if info.IsDir() {
		writeErr(w, fmt.Errorf("%w: %s is a folder", errBadRequest, info.Name()))
		return
	}
	// Always download, never render uploaded content inline in the app's origin.
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": info.Name()}))
	http.ServeContent(w, r, info.Name(), info.ModTime(), f)
}

// handleUploadInit starts a chunked upload of one file into dir, or into dir/subdir for
// folder uploads (the subfolders are created). It never overwrites an existing file.
func (s *server) handleUploadInit(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Dir    string `json:"dir"`
		Subdir string `json:"subdir"`
		Name   string `json:"name"`
		Size   int64  `json:"size"`
	}
	if err := readJSON(r, &req); err != nil {
		writeErr(w, err)
		return
	}
	dir, err := dirPath(req.Dir)
	if err == nil {
		err = validName(req.Name)
	}
	if err == nil && req.Size < 0 {
		err = fmt.Errorf("%w: invalid size", errBadRequest)
	}
	var subdirs []string
	if sub := strings.Trim(req.Subdir, "/"); err == nil && sub != "" {
		subdirs = strings.Split(sub, "/")
		for _, n := range subdirs {
			if err = validName(n); err != nil {
				break
			}
		}
	}
	if err != nil {
		writeErr(w, err)
		return
	}
	if free, err := freeBytes(s.dataDir); err == nil && req.Size > free {
		writeErr(w, fmt.Errorf("%w: %s needs %d MB, %d MB free", errNoSpace, req.Name, (req.Size+1<<20-1)>>20, free>>20))
		return
	}
	if dir, err = s.ensureDirs(dir, subdirs); err != nil {
		writeErr(w, err)
		return
	}
	target := path.Join(dir, req.Name)
	if _, err := s.root.Lstat(target); err == nil {
		writeErr(w, fmt.Errorf("%w: %s already exists", fs.ErrExist, target))
		return
	}

	u := &upload{
		id:       rand.Text(),
		target:   target,
		size:     req.Size,
		received: make([]bool, (req.Size+s.chunkSize-1)/s.chunkSize),
	}
	if err := s.root.Mkdir(stagingDir, 0o755); err != nil && !errors.Is(err, fs.ErrExist) {
		writeErr(w, err)
		return
	}
	f, err := s.root.Create(u.staging())
	if err != nil {
		writeErr(w, err)
		return
	}
	f.Close()
	s.mu.Lock()
	s.uploads[u.id] = u
	s.mu.Unlock()
	writeJSON(w, map[string]any{"id": u.id, "chunkSize": s.chunkSize})
}

// ensureDirs creates the subfolders of a folder upload under dir, one level at a time.
func (s *server) ensureDirs(dir string, names []string) (string, error) {
	if err := s.isDir(dir); err != nil {
		return "", err
	}
	for _, n := range names {
		dir = path.Join(dir, n)
		if err := s.root.Mkdir(dir, 0o755); err != nil && !errors.Is(err, fs.ErrExist) {
			return "", err
		}
		if err := s.isDir(dir); err != nil {
			return "", err
		}
	}
	return dir, nil
}

func (s *server) isDir(p string) error {
	info, err := s.root.Stat(p)
	if err == nil && !info.IsDir() {
		err = fmt.Errorf("%w: %s is not a folder", fs.ErrExist, p)
	}
	return err
}

// handleUploadChunk writes chunk n of an upload at its offset in the staged file. A chunk can be
// sent again (retry); its size must match exactly.
func (s *server) handleUploadChunk(w http.ResponseWriter, r *http.Request) {
	u := s.lookup(r.URL.Query().Get("id"))
	if u == nil {
		writeErr(w, fmt.Errorf("%w: upload not found", fs.ErrNotExist))
		return
	}
	n, err := strconv.Atoi(r.URL.Query().Get("n"))
	if err != nil || n < 0 || n >= len(u.received) {
		writeErr(w, fmt.Errorf("%w: invalid chunk number", errBadRequest))
		return
	}
	want := min(s.chunkSize, u.size-int64(n)*s.chunkSize)
	if err := s.writeChunk(u, n, want, http.MaxBytesReader(w, r.Body, want)); err != nil {
		if isNoSpace(err) {
			s.abort(u)
		}
		writeErr(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *server) writeChunk(u *upload, n int, want int64, body io.Reader) error {
	f, err := s.root.OpenFile(u.staging(), os.O_WRONLY, 0)
	if err != nil {
		return err
	}
	written, err := io.Copy(io.NewOffsetWriter(f, int64(n)*s.chunkSize), body)
	if err == nil && written != want {
		err = fmt.Errorf("%w: chunk %d has %d bytes, expected %d", errBadRequest, n, written, want)
	}
	if err == nil {
		// Acknowledge only what is really on disk.
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	u.mu.Lock()
	u.received[n] = true
	u.mu.Unlock()
	return nil
}

// handleUploadComplete moves a fully received upload to its target.
func (s *server) handleUploadComplete(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ID string `json:"id"`
	}
	if err := readJSON(r, &req); err != nil {
		writeErr(w, err)
		return
	}
	u := s.lookup(req.ID)
	if u == nil {
		writeErr(w, fmt.Errorf("%w: upload not found", fs.ErrNotExist))
		return
	}
	u.mu.Lock()
	missing := slices.Index(u.received, false)
	u.mu.Unlock()
	if missing >= 0 {
		writeErr(w, fmt.Errorf("%w: chunk %d is missing", errBadRequest, missing))
		return
	}
	if _, err := s.root.Lstat(u.target); err == nil {
		writeErr(w, fmt.Errorf("%w: %s already exists", fs.ErrExist, u.target))
		return
	}
	if err := s.root.Rename(u.staging(), u.target); err != nil {
		writeErr(w, err)
		return
	}
	s.mu.Lock()
	delete(s.uploads, u.id)
	s.mu.Unlock()
	log.Printf("uploaded %s (%d bytes)", u.target, u.size)
	w.WriteHeader(http.StatusNoContent)
}

func (s *server) handleUploadAbort(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ID string `json:"id"`
	}
	if err := readJSON(r, &req); err != nil {
		writeErr(w, err)
		return
	}
	if u := s.lookup(req.ID); u != nil {
		s.abort(u)
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *server) lookup(id string) *upload {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.uploads[id]
}

// abort forgets an upload and deletes its staged data.
func (s *server) abort(u *upload) {
	s.mu.Lock()
	delete(s.uploads, u.id)
	s.mu.Unlock()
	if err := s.root.Remove(u.staging()); err != nil && !errors.Is(err, fs.ErrNotExist) {
		log.Printf("cannot remove staged upload %s: %v", u.id, err)
	}
}

func (s *server) handleMkdir(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Path string `json:"path"`
	}
	if err := readJSON(r, &req); err != nil {
		writeErr(w, err)
		return
	}
	p, err := newPath(req.Path)
	if err != nil {
		writeErr(w, err)
		return
	}
	if err := s.root.Mkdir(p, 0o755); err != nil {
		writeErr(w, err)
		return
	}
	log.Printf("created folder %s", p)
	w.WriteHeader(http.StatusNoContent)
}

// handleMove renames or moves a file/folder; it never overwrites an existing target.
func (s *server) handleMove(w http.ResponseWriter, r *http.Request) {
	var req struct {
		From string `json:"from"`
		To   string `json:"to"`
	}
	if err := readJSON(r, &req); err != nil {
		writeErr(w, err)
		return
	}
	from, err := itemPath(req.From)
	if err != nil {
		writeErr(w, err)
		return
	}
	to, err := newPath(req.To)
	if err != nil {
		writeErr(w, err)
		return
	}
	if strings.HasPrefix(to+"/", from+"/") {
		writeErr(w, fmt.Errorf("%w: cannot move %s into itself", errBadRequest, from))
		return
	}
	if _, err := s.root.Lstat(to); err == nil {
		writeErr(w, fmt.Errorf("%w: %s already exists", fs.ErrExist, to))
		return
	}
	if err := s.root.Rename(from, to); err != nil {
		writeErr(w, err)
		return
	}
	log.Printf("moved %s to %s", from, to)
	w.WriteHeader(http.StatusNoContent)
}

func (s *server) handleDelete(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Path string `json:"path"`
	}
	if err := readJSON(r, &req); err != nil {
		writeErr(w, err)
		return
	}
	p, err := itemPath(req.Path)
	if err != nil {
		writeErr(w, err)
		return
	}
	// RemoveAll deletes a symlink itself, never what it points to.
	if err := s.root.RemoveAll(p); err != nil {
		writeErr(w, err)
		return
	}
	log.Printf("deleted %s", p)
	w.WriteHeader(http.StatusNoContent)
}

// cleanPath turns a client path into a root-relative path ("." is the root).
func cleanPath(p string) string {
	c := strings.TrimPrefix(path.Clean("/"+p), "/")
	if c == "" {
		return "."
	}
	return c
}

// dirPath is a folder to read or upload into. The root is allowed, the staging folder is not.
func dirPath(p string) (string, error) {
	c := cleanPath(p)
	if c == stagingDir || strings.HasPrefix(c, stagingDir+"/") {
		return "", fmt.Errorf("%w: %s is reserved", errBadRequest, stagingDir)
	}
	return c, nil
}

// itemPath is an existing file or folder to download or change: never the root itself.
func itemPath(p string) (string, error) {
	c, err := dirPath(p)
	if err == nil && c == "." {
		err = fmt.Errorf("%w: the root folder cannot be changed", errBadRequest)
	}
	return c, err
}

// newPath is a path to create; its last element must be a valid new name.
func newPath(p string) (string, error) {
	c, err := itemPath(p)
	if err == nil {
		err = validName(path.Base(c))
	}
	return c, err
}

// validName is the rule for names filedock creates (mirrored by validName in web/app.js). It
// blocks hidden names, names that look like command-line options, leading/trailing spaces, a
// trailing dot, path separators and control characters. Unicode, brackets etc. are allowed.
func validName(n string) error {
	ok := n != "" && len(n) <= 255 && utf8.ValidString(n) &&
		!strings.ContainsAny(n[:1], ".- ") && !strings.ContainsAny(n[len(n)-1:], ". ")
	for _, c := range n {
		if c < 0x20 || c == 0x7f || c == '/' || c == '\\' {
			ok = false
		}
	}
	if !ok {
		return fmt.Errorf("%w: invalid name %q", errBadRequest, n)
	}
	return nil
}

func readJSON(r *http.Request, v any) error {
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(v); err != nil {
		return fmt.Errorf("%w: %v", errBadRequest, err)
	}
	return nil
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, err error) {
	var tooBig *http.MaxBytesError
	code := http.StatusInternalServerError
	switch {
	case errors.Is(err, errBadRequest):
		code = http.StatusBadRequest
	case errors.Is(err, fs.ErrNotExist):
		code = http.StatusNotFound
	case errors.Is(err, fs.ErrExist):
		code = http.StatusConflict
	case errors.Is(err, fs.ErrPermission):
		code = http.StatusForbidden
	case errors.As(err, &tooBig):
		code = http.StatusRequestEntityTooLarge
	case errors.Is(err, errNoSpace) || isNoSpace(err):
		code = http.StatusInsufficientStorage
	}
	if code == http.StatusInternalServerError {
		log.Printf("error: %v", err)
	}
	http.Error(w, err.Error(), code)
}

func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", "default-src 'self'; frame-ancestors 'none'")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		// Private app: shared caches (Cloudflare) must not store anything, and browsers must
		// revalidate, so a new image never runs with an old cached style.css/app.js.
		h.Set("Cache-Control", "private, no-cache")
		next.ServeHTTP(w, r)
	})
}

func getenv(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}
