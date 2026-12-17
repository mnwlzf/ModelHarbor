package web

import (
	"bytes"
	"compress/gzip"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// FR-UX-021: first-visit latency is dominated by uncompressed text assets on a
// remote link. These tests pin the compression contract.

func testDist(t *testing.T) fs.FS {
	t.Helper()
	dist, err := fs.Sub(embedded, "dist")
	if err != nil {
		t.Fatalf("embedded dist: %v", err)
	}
	return dist
}

func firstAsset(t *testing.T, ext string) string {
	t.Helper()
	entries, err := fs.ReadDir(testDist(t), "assets")
	if err != nil {
		t.Fatalf("read assets: %v", err)
	}
	for _, entry := range entries {
		if !entry.IsDir() && strings.HasSuffix(entry.Name(), ext) {
			return entry.Name()
		}
	}
	t.Fatalf("no %s asset in dist/assets", ext)
	return ""
}

func TestHandlerCompressesTextAssets(t *testing.T) {
	dist := testDist(t)
	name := firstAsset(t, ".js")
	raw, err := fs.ReadFile(dist, "assets/"+name)
	if err != nil {
		t.Fatalf("read asset: %v", err)
	}

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/assets/"+name, nil)
	req.Header.Set("Accept-Encoding", "gzip")
	Handler().ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	if got := rec.Header().Get("Content-Encoding"); got != "gzip" {
		t.Fatalf("Content-Encoding = %q, want gzip", got)
	}
	if rec.Header().Get("Content-Length") != "" {
		t.Errorf("Content-Length must be dropped for an encoded body")
	}
	if got := rec.Header().Get("Vary"); !strings.Contains(got, "Accept-Encoding") {
		t.Errorf("Vary = %q, want Accept-Encoding", got)
	}

	reader, err := gzip.NewReader(rec.Body)
	if err != nil {
		t.Fatalf("gzip reader: %v", err)
	}
	decoded, err := io.ReadAll(reader)
	if err != nil {
		t.Fatalf("read gzip body: %v", err)
	}
	if !bytes.Equal(decoded, raw) {
		t.Fatalf("decoded body differs from the embedded asset (%d vs %d bytes)", len(decoded), len(raw))
	}
	if rec.Body.Len() >= len(raw) {
		t.Errorf("encoded body (%d) is not smaller than the raw asset (%d)", rec.Body.Len(), len(raw))
	}
}

func TestHandlerSkipsCompressionWithoutAcceptEncoding(t *testing.T) {
	dist := testDist(t)
	name := firstAsset(t, ".js")
	raw, err := fs.ReadFile(dist, "assets/"+name)
	if err != nil {
		t.Fatalf("read asset: %v", err)
	}

	rec := httptest.NewRecorder()
	Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/assets/"+name, nil))

	if got := rec.Header().Get("Content-Encoding"); got != "" {
		t.Fatalf("Content-Encoding = %q, want empty", got)
	}
	if !bytes.Equal(rec.Body.Bytes(), raw) {
		t.Fatalf("body differs from the embedded asset")
	}
}

func TestHandlerKeepsHeadAndRangeUncompressed(t *testing.T) {
	name := firstAsset(t, ".js")

	head := httptest.NewRecorder()
	headReq := httptest.NewRequest(http.MethodHead, "/assets/"+name, nil)
	headReq.Header.Set("Accept-Encoding", "gzip")
	Handler().ServeHTTP(head, headReq)
	if got := head.Header().Get("Content-Encoding"); got != "" {
		t.Errorf("HEAD Content-Encoding = %q, want empty", got)
	}

	ranged := httptest.NewRecorder()
	rangeReq := httptest.NewRequest(http.MethodGet, "/assets/"+name, nil)
	rangeReq.Header.Set("Accept-Encoding", "gzip")
	rangeReq.Header.Set("Range", "bytes=0-15")
	Handler().ServeHTTP(ranged, rangeReq)
	if got := ranged.Header().Get("Content-Encoding"); got != "" {
		t.Errorf("Range Content-Encoding = %q, want empty", got)
	}
	if ranged.Code != http.StatusPartialContent {
		t.Errorf("Range status = %d, want 206", ranged.Code)
	}
}

func TestHandlerCompressesSPAShell(t *testing.T) {
	index, err := fs.ReadFile(testDist(t), "index.html")
	if err != nil {
		t.Fatalf("read index.html: %v", err)
	}

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/cost", nil)
	req.Header.Set("Accept-Encoding", "gzip")
	Handler().ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	if got := rec.Header().Get("Content-Encoding"); got != "gzip" {
		t.Fatalf("Content-Encoding = %q, want gzip", got)
	}
	reader, err := gzip.NewReader(rec.Body)
	if err != nil {
		t.Fatalf("gzip reader: %v", err)
	}
	decoded, err := io.ReadAll(reader)
	if err != nil {
		t.Fatalf("read gzip body: %v", err)
	}
	if !bytes.Equal(decoded, index) {
		t.Fatalf("decoded shell differs from index.html")
	}
}
