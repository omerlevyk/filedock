package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const testChunk = 4

func newTestServer(t *testing.T) (*httptest.Server, string) {
	t.Helper()
	dir := t.TempDir()
	s, err := newServer(dir, testChunk)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.root.Close() })
	ts := httptest.NewServer(s.routes())
	t.Cleanup(ts.Close)
	return ts, dir
}

func do(t *testing.T, ts *httptest.Server, method, target, body string) (int, string) {
	t.Helper()
	req, err := http.NewRequest(method, ts.URL+target, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	res, err := ts.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(b)
}

func postJSON(t *testing.T, ts *httptest.Server, target string, v any) int {
	t.Helper()
	b, _ := json.Marshal(v)
	code, _ := do(t, ts, http.MethodPost, target, string(b))
	return code
}

func initUpload(t *testing.T, ts *httptest.Server, dir, subdir, name string, size int) string {
	t.Helper()
	b, _ := json.Marshal(map[string]any{"dir": dir, "subdir": subdir, "name": name, "size": size})
	code, body := do(t, ts, http.MethodPost, "/api/upload/init", string(b))
	if code != http.StatusOK {
		t.Fatalf("init %q: %d %s", name, code, body)
	}
	var res struct {
		ID        string `json:"id"`
		ChunkSize int64  `json:"chunkSize"`
	}
	if err := json.Unmarshal([]byte(body), &res); err != nil || res.ChunkSize != testChunk {
		t.Fatalf("init %q: bad response %s", name, body)
	}
	return res.ID
}

func sendChunk(t *testing.T, ts *httptest.Server, id string, n int, data string) int {
	t.Helper()
	code, _ := do(t, ts, http.MethodPost, fmt.Sprintf("/api/upload/chunk?id=%s&n=%d", url.QueryEscape(id), n), data)
	return code
}

func complete(t *testing.T, ts *httptest.Server, id string) int {
	t.Helper()
	return postJSON(t, ts, "/api/upload/complete", map[string]string{"id": id})
}

func uploadFile(t *testing.T, ts *httptest.Server, dir, name, content string) {
	t.Helper()
	id := initUpload(t, ts, dir, "", name, len(content))
	for n := 0; n*testChunk < len(content); n++ {
		if c := sendChunk(t, ts, id, n, content[n*testChunk:min((n+1)*testChunk, len(content))]); c != http.StatusNoContent {
			t.Fatalf("chunk %d of %q: %d", n, name, c)
		}
	}
	if c := complete(t, ts, id); c != http.StatusNoContent {
		t.Fatalf("complete %q: %d", name, c)
	}
}

func list(t *testing.T, ts *httptest.Server, dir string) []entry {
	t.Helper()
	code, body := do(t, ts, http.MethodGet, "/api/list?path="+url.QueryEscape(dir), "")
	if code != http.StatusOK {
		t.Fatalf("list %q: %d %s", dir, code, body)
	}
	var res struct {
		Entries []entry `json:"entries"`
	}
	if err := json.Unmarshal([]byte(body), &res); err != nil {
		t.Fatal(err)
	}
	return res.Entries
}

func TestChunkedUpload(t *testing.T) {
	ts, _ := newTestServer(t)
	id := initUpload(t, ts, "", "", "a.txt", 10)

	if c := sendChunk(t, ts, id, 0, "0123"); c != http.StatusNoContent {
		t.Fatalf("chunk 0: %d", c)
	}
	if c := sendChunk(t, ts, id, 2, "89"); c != http.StatusNoContent {
		t.Fatalf("chunk 2: %d", c)
	}
	if c := complete(t, ts, id); c != http.StatusBadRequest {
		t.Fatalf("complete with a missing chunk: want 400, got %d", c)
	}
	if c := sendChunk(t, ts, id, 1, "4567"); c != http.StatusNoContent {
		t.Fatalf("chunk 1: %d", c)
	}
	if c := complete(t, ts, id); c != http.StatusNoContent {
		t.Fatalf("complete: %d", c)
	}

	if c, body := do(t, ts, http.MethodGet, "/api/download?path=a.txt", ""); c != http.StatusOK || body != "0123456789" {
		t.Fatalf("download: %d %q", c, body)
	}
	if e := list(t, ts, ""); len(e) != 1 || e[0].Name != "a.txt" {
		t.Fatalf("list must show only a.txt (staging hidden): %+v", e)
	}
	if c := postJSON(t, ts, "/api/upload/init", map[string]any{"name": "a.txt", "size": 1}); c != http.StatusConflict {
		t.Fatalf("upload over an existing file: want 409, got %d", c)
	}
}

func TestChunkValidation(t *testing.T) {
	ts, _ := newTestServer(t)
	id := initUpload(t, ts, "", "", "b.bin", 6)

	cases := []struct {
		n    int
		data string
		want int
	}{
		{0, "01", http.StatusBadRequest},                 // too short
		{0, "01234", http.StatusRequestEntityTooLarge},   // too long
		{1, "456", http.StatusRequestEntityTooLarge},     // last chunk is 2 bytes
		{2, "x", http.StatusBadRequest},                  // only 2 chunks
		{-1, "x", http.StatusBadRequest},
		{1, "45", http.StatusNoContent},
	}
	for _, c := range cases {
		if got := sendChunk(t, ts, id, c.n, c.data); got != c.want {
			t.Errorf("chunk %d %q: want %d, got %d", c.n, c.data, c.want, got)
		}
	}
	if c := sendChunk(t, ts, "nope", 0, "0123"); c != http.StatusNotFound {
		t.Errorf("unknown upload: want 404, got %d", c)
	}
}

func TestFolderUpload(t *testing.T) {
	ts, _ := newTestServer(t)
	id := initUpload(t, ts, "", "Show/Season 1", "Show (2020) [x] - S01E01.mkv", 0)
	if c := complete(t, ts, id); c != http.StatusNoContent {
		t.Fatalf("complete: %d", c)
	}
	if e := list(t, ts, "Show/Season 1"); len(e) != 1 || e[0].Name != "Show (2020) [x] - S01E01.mkv" {
		t.Fatalf("list: %+v", e)
	}
}

func TestAbortAndStartupCleanup(t *testing.T) {
	ts, dir := newTestServer(t)
	id := initUpload(t, ts, "", "", "c.txt", 8)
	if c := sendChunk(t, ts, id, 0, "0123"); c != http.StatusNoContent {
		t.Fatalf("chunk 0: %d", c)
	}
	staged := filepath.Join(dir, stagingDir, id)
	if _, err := os.Stat(staged); err != nil {
		t.Fatalf("staged file missing: %v", err)
	}
	if c := postJSON(t, ts, "/api/upload/abort", map[string]string{"id": id}); c != http.StatusNoContent {
		t.Fatalf("abort: %d", c)
	}
	if _, err := os.Stat(staged); !os.IsNotExist(err) {
		t.Fatalf("staged file still there after abort: %v", err)
	}
	if c := sendChunk(t, ts, id, 1, "4567"); c != http.StatusNotFound {
		t.Fatalf("chunk after abort: want 404, got %d", c)
	}

	if err := os.WriteFile(filepath.Join(dir, stagingDir, "old"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	s, err := newServer(dir, testChunk)
	if err != nil {
		t.Fatal(err)
	}
	s.root.Close()
	if _, err := os.Stat(filepath.Join(dir, stagingDir)); !os.IsNotExist(err) {
		t.Fatalf("staging folder not cleared on startup: %v", err)
	}
}

func TestFileOperations(t *testing.T) {
	ts, _ := newTestServer(t)
	uploadFile(t, ts, "", "a.txt", "hello")

	if c := postJSON(t, ts, "/api/mkdir", map[string]string{"path": "docs"}); c != http.StatusNoContent {
		t.Fatalf("mkdir: %d", c)
	}
	if c := postJSON(t, ts, "/api/move", map[string]string{"from": "a.txt", "to": "docs/b.txt"}); c != http.StatusNoContent {
		t.Fatalf("move: %d", c)
	}
	if e := list(t, ts, "docs"); len(e) != 1 || e[0].Name != "b.txt" || e[0].Size != 5 {
		t.Fatalf("list docs: %+v", e)
	}
	if c := postJSON(t, ts, "/api/move", map[string]string{"from": "docs", "to": "docs/inner"}); c != http.StatusBadRequest {
		t.Fatalf("move a folder into itself: want 400, got %d", c)
	}
	if c := postJSON(t, ts, "/api/delete", map[string]string{"path": "docs"}); c != http.StatusNoContent {
		t.Fatalf("delete: %d", c)
	}
	if e := list(t, ts, ""); len(e) != 0 {
		t.Fatalf("root not empty after delete: %+v", e)
	}
}

func TestRejectsBadPaths(t *testing.T) {
	ts, dir := newTestServer(t)

	if c, _ := do(t, ts, http.MethodGet, "/api/list?path="+stagingDir, ""); c != http.StatusBadRequest {
		t.Errorf("list staging folder: want 400, got %d", c)
	}
	if c := postJSON(t, ts, "/api/delete", map[string]string{"path": ""}); c != http.StatusBadRequest {
		t.Errorf("delete root: want 400, got %d", c)
	}
	for _, req := range []map[string]any{
		{"name": "a/b", "size": 1},
		{"name": ".env", "size": 1},
		{"name": "ok.txt", "subdir": "../x", "size": 1},
		{"name": "ok.txt", "dir": stagingDir, "size": 1},
		{"name": "ok.txt", "size": -1},
	} {
		if c := postJSON(t, ts, "/api/upload/init", req); c != http.StatusBadRequest {
			t.Errorf("init %v: want 400, got %d", req, c)
		}
	}

	outside := t.TempDir()
	os.WriteFile(filepath.Join(outside, "secret"), []byte("x"), 0o600)
	if err := os.Symlink(outside, filepath.Join(dir, "link")); err != nil {
		t.Skip("symlinks not supported:", err)
	}
	for _, p := range []string{"../secret", "link/secret"} {
		if c, _ := do(t, ts, http.MethodGet, "/api/download?path="+url.QueryEscape(p), ""); c == http.StatusOK {
			t.Errorf("download %q was allowed", p)
		}
	}
	if c := postJSON(t, ts, "/api/upload/init", map[string]any{"dir": "link", "name": "x.txt", "size": 1}); c == http.StatusOK {
		t.Error("upload through a symlink was allowed")
	}
}

func TestStaticAssetsNotCached(t *testing.T) {
	ts, _ := newTestServer(t)
	for _, p := range []string{"/", "/style.css", "/app.js"} {
		res, err := ts.Client().Get(ts.URL + p)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != http.StatusOK || res.Header.Get("Cache-Control") != "private, no-cache" {
			t.Errorf("%s: status %d, Cache-Control %q", p, res.StatusCode, res.Header.Get("Cache-Control"))
		}
	}
}

func TestCrossOriginBlocked(t *testing.T) {
	ts, _ := newTestServer(t)
	req, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/mkdir", strings.NewReader(`{"path":"x"}`))
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	res, err := ts.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusForbidden {
		t.Fatalf("cross-site POST: want 403, got %d", res.StatusCode)
	}
}

func TestValidName(t *testing.T) {
	for _, n := range []string{"a", "Movie (2020).mkv", "[grp] Show - S01E01.mkv", "שלום.txt", "a.tar.gz"} {
		if err := validName(n); err != nil {
			t.Errorf("%q should be valid: %v", n, err)
		}
	}
	for _, n := range []string{"", ".", "..", ".env", "-rf", " x", "x ", "x.", "a/b", `a\b`, "a\x00b", "a\nb", strings.Repeat("x", 256)} {
		if validName(n) == nil {
			t.Errorf("%q should be invalid", n)
		}
	}
}
