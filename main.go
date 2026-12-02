package main

import (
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
	"sort"
	"strconv"
	"strings"
	"time"
)

//go:embed web
var webFS embed.FS

// partSuffix marks files that are still being uploaded; they are hidden from listings.
const partSuffix = ".filedock-part"

var errBadRequest = errors.New("bad request")

type server struct {
	root      *os.Root
	maxUpload int64
}

type entry struct {
	Name    string    `json:"name"`
	IsDir   bool      `json:"isDir"`
	Size    int64     `json:"size"`
	ModTime time.Time `json:"modTime"`
}

func main() {
	dataDir := getenv("DATA_DIR", "/data")
	addr := getenv("LISTEN_ADDR", ":8080")
	maxMB, err := strconv.ParseInt(getenv("MAX_UPLOAD_MB", "10240"), 10, 64)
	if err != nil || maxMB <= 0 {
		log.Fatal("MAX_UPLOAD_MB must be a positive number")
	}

	// os.Root confines every file operation to dataDir (no "..", no symlink escapes).
	root, err := os.OpenRoot(dataDir)
	if err != nil {
		log.Fatalf("open data dir: %v", err)
	}
	defer root.Close()

	s := &server{root: root, maxUpload: maxMB << 20}
	srv := &http.Server{
		Addr:              addr,
		Handler:           s.routes(),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       2 * time.Minute,
	}
	log.Printf("filedock listening on %s, data dir %s", addr, dataDir)
	log.Fatal(srv.ListenAndServe())
}

func (s *server) routes() http.Handler {
	static, _ := fs.Sub(webFS, "web")
	mux := http.NewServeMux()
	mux.Handle("GET /", http.FileServerFS(static))
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, "ok") })
	mux.HandleFunc("GET /api/list", s.handleList)
	mux.HandleFunc("GET /api/download", s.handleDownload)
	mux.HandleFunc("POST /api/upload", s.handleUpload)
	mux.HandleFunc("POST /api/mkdir", s.handleMkdir)
	mux.HandleFunc("POST /api/move", s.handleMove)
	mux.HandleFunc("POST /api/delete", s.handleDelete)
	return securityHeaders(http.NewCrossOriginProtection().Handler(mux))
}

func (s *server) handleList(w http.ResponseWriter, r *http.Request) {
	f, err := s.root.Open(cleanPath(r.URL.Query().Get("path")))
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
		if strings.HasSuffix(d.Name(), partSuffix) {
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
	writeJSON(w, out)
}

func (s *server) handleDownload(w http.ResponseWriter, r *http.Request) {
	f, err := s.root.Open(cleanPath(r.URL.Query().Get("path")))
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

func (s *server) handleUpload(w http.ResponseWriter, r *http.Request) {
	dir := cleanPath(r.URL.Query().Get("path"))
	r.Body = http.MaxBytesReader(w, r.Body, s.maxUpload)
	mr, err := r.MultipartReader()
	if err != nil {
		writeErr(w, fmt.Errorf("%w: %v", errBadRequest, err))
		return
	}
	saved := []string{}
	for {
		part, err := mr.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			writeErr(w, err)
			return
		}
		if part.FileName() == "" {
			continue
		}
		name, err := s.saveFile(dir, part.FileName(), part)
		if err != nil {
			writeErr(w, err)
			return
		}
		saved = append(saved, name)
	}
	writeJSON(w, saved)
}

// saveFile streams src to dir/filename via a temp file, refusing to overwrite.
func (s *server) saveFile(dir, filename string, src io.Reader) (string, error) {
	name, err := validName(filename)
	if err != nil {
		return "", err
	}
	target := path.Join(dir, name)
	if _, err := s.root.Lstat(target); err == nil {
		return "", fmt.Errorf("%w: %s already exists", fs.ErrExist, name)
	}
	tmp := target + partSuffix
	f, err := s.root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o644)
	if err != nil {
		return "", err
	}
	_, err = io.Copy(f, src)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = s.root.Rename(tmp, target)
	}
	if err != nil {
		s.root.Remove(tmp)
		return "", err
	}
	return name, nil
}

func (s *server) handleMkdir(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Path string `json:"path"`
	}
	if err := readJSON(r, &req); err != nil {
		writeErr(w, err)
		return
	}
	p, err := targetPath(req.Path)
	if err != nil {
		writeErr(w, err)
		return
	}
	if err := s.root.Mkdir(p, 0o755); err != nil {
		writeErr(w, err)
		return
	}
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
	from, err := targetPath(req.From)
	if err != nil {
		writeErr(w, err)
		return
	}
	to, err := targetPath(req.To)
	if err != nil {
		writeErr(w, err)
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
	p, err := targetPath(req.Path)
	if err != nil {
		writeErr(w, err)
		return
	}
	if err := s.root.RemoveAll(p); err != nil {
		writeErr(w, err)
		return
	}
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

// targetPath is cleanPath for paths that get created/changed: never the root itself.
func targetPath(p string) (string, error) {
	c := cleanPath(p)
	if c == "." {
		return "", fmt.Errorf("%w: the root folder cannot be changed", errBadRequest)
	}
	if _, err := validName(path.Base(c)); err != nil {
		return "", err
	}
	return c, nil
}

func validName(n string) (string, error) {
	n = path.Base(strings.ReplaceAll(n, "\\", "/"))
	if n == "." || n == ".." || n == "/" || strings.HasSuffix(n, partSuffix) {
		return "", fmt.Errorf("%w: invalid name %q", errBadRequest, n)
	}
	return n, nil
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
		next.ServeHTTP(w, r)
	})
}

func getenv(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}
