package main

import (
	"bytes"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func newTestServer(t *testing.T) (*httptest.Server, string) {
	t.Helper()
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { root.Close() })
	ts := httptest.NewServer((&server{root: root, maxUpload: 1 << 20}).routes())
	t.Cleanup(ts.Close)
	return ts, dir
}

func upload(t *testing.T, ts *httptest.Server, dir, name, content string) int {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	fw, _ := mw.CreateFormFile("file", name)
	io.WriteString(fw, content)
	mw.Close()
	res, err := http.Post(ts.URL+"/api/upload?path="+url.QueryEscape(dir), mw.FormDataContentType(), &buf)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	return res.StatusCode
}

func post(t *testing.T, ts *httptest.Server, endpoint string, body any) int {
	t.Helper()
	b, _ := json.Marshal(body)
	res, err := http.Post(ts.URL+endpoint, "application/json", bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	return res.StatusCode
}

func get(t *testing.T, ts *httptest.Server, endpoint string) (int, string) {
	t.Helper()
	res, err := http.Get(ts.URL + endpoint)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(b)
}

func list(t *testing.T, ts *httptest.Server, dir string) []entry {
	t.Helper()
	code, body := get(t, ts, "/api/list?path="+url.QueryEscape(dir))
	if code != http.StatusOK {
		t.Fatalf("list %q: %d %s", dir, code, body)
	}
	var out []entry
	if err := json.Unmarshal([]byte(body), &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestFileLifecycle(t *testing.T) {
	ts, _ := newTestServer(t)

	if c := upload(t, ts, "", "a.txt", "hello"); c != http.StatusOK {
		t.Fatalf("upload: %d", c)
	}
	if c := upload(t, ts, "", "a.txt", "again"); c != http.StatusConflict {
		t.Fatalf("duplicate upload: want 409, got %d", c)
	}
	if c, body := get(t, ts, "/api/download?path=a.txt"); c != http.StatusOK || body != "hello" {
		t.Fatalf("download: %d %q", c, body)
	}
	if c := post(t, ts, "/api/mkdir", map[string]string{"path": "docs"}); c != http.StatusNoContent {
		t.Fatalf("mkdir: %d", c)
	}
	if c := post(t, ts, "/api/move", map[string]string{"from": "a.txt", "to": "docs/b.txt"}); c != http.StatusNoContent {
		t.Fatalf("move: %d", c)
	}
	if e := list(t, ts, "docs"); len(e) != 1 || e[0].Name != "b.txt" || e[0].Size != 5 {
		t.Fatalf("list docs: %+v", e)
	}
	if c := post(t, ts, "/api/delete", map[string]string{"path": "docs"}); c != http.StatusNoContent {
		t.Fatalf("delete: %d", c)
	}
	if e := list(t, ts, ""); len(e) != 0 {
		t.Fatalf("root not empty after delete: %+v", e)
	}
}

func TestRejectsEscapes(t *testing.T) {
	ts, dir := newTestServer(t)
	outside := t.TempDir()
	os.WriteFile(filepath.Join(outside, "secret"), []byte("x"), 0o600)
	if err := os.Symlink(outside, filepath.Join(dir, "link")); err != nil {
		t.Skip("symlinks not supported:", err)
	}

	for _, p := range []string{"../secret", "link/secret"} {
		if c, _ := get(t, ts, "/api/download?path="+url.QueryEscape(p)); c == http.StatusOK {
			t.Errorf("download %q was allowed", p)
		}
	}
	if c := upload(t, ts, "link", "x.txt", "x"); c == http.StatusOK {
		t.Error("upload through a symlink was allowed")
	}
	if c := post(t, ts, "/api/delete", map[string]string{"path": ""}); c != http.StatusBadRequest {
		t.Errorf("delete root: want 400, got %d", c)
	}
}

func TestCrossOriginBlocked(t *testing.T) {
	ts, _ := newTestServer(t)
	req, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/mkdir", strings.NewReader(`{"path":"x"}`))
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusForbidden {
		t.Fatalf("cross-site POST: want 403, got %d", res.StatusCode)
	}
}
