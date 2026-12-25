package vite

import (
	"errors"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"frankgo.dev/frank"
)

const (
	clip       = "0123456789abcdefghij"
	cacheAYear = "public, max-age=31536000, immutable"
)

func rangeAssets(t *testing.T) *Assets {
	t.Helper()
	assets, err := NewProduction(fixtures, "testdata/ranges/dist")
	if err != nil {
		t.Fatal(err)
	}
	return assets
}

func request(t *testing.T, handler http.Handler, method, target, byteRange, encoding string) (*http.Response, string, error) {
	t.Helper()
	server := httptest.NewServer(handler)
	defer server.Close()
	outgoing, err := http.NewRequestWithContext(t.Context(), method, server.URL+target, nil)
	if err != nil {
		t.Fatal(err)
	}
	outgoing.Header.Set("Accept-Encoding", encoding)
	if byteRange != "" {
		outgoing.Header.Set("Range", byteRange)
	}
	response, err := server.Client().Do(outgoing)
	if err != nil {
		t.Fatal(err)
	}
	body, readErr := io.ReadAll(response.Body)
	if err := response.Body.Close(); err != nil {
		t.Fatal(err)
	}
	return response, string(body), readErr
}

func TestAssetLengthsAndRanges(t *testing.T) {
	app := assetApp(t, rangeAssets(t))
	const clipPath, empty = "/assets/clip-A.frankclip", "/assets/empty-A.css"
	for _, tc := range []struct {
		name, method, path, byteRange string
		status                        int
		body, length, contentRange    string
	}{
		{"whole file", "GET", clipPath, "", 200, clip, "20", ""},
		{"HEAD", "HEAD", clipPath, "", 200, "", "20", ""},
		{"range", "GET", clipPath, "bytes=2-5", 206, "2345", "4", "bytes 2-5/20"},
		{"open-ended range", "GET", clipPath, "bytes=15-", 206, "fghij", "5", "bytes 15-19/20"},
		{"last bytes", "GET", clipPath, "bytes=-3", 206, "hij", "3", "bytes 17-19/20"},
		{"end past the file", "GET", clipPath, "bytes=18-99", 206, "ij", "2", "bytes 18-19/20"},
		{"empty file", "GET", empty, "", 200, "", "0", ""},
		{"open-ended range of an empty file", "GET", empty, "bytes=0-", 200, "", "0", ""},
		{"range of an empty file", "GET", empty, "bytes=0-4", 200, "", "0", ""},
		{"last bytes of an empty file", "GET", empty, "bytes=-5", 200, "", "0", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			response, body, err := request(t, app, tc.method, tc.path, tc.byteRange, "identity")
			if err != nil {
				t.Fatal(err)
			}
			contentType := "application/octet-stream"
			if tc.path == empty {
				contentType = "text/css; charset=utf-8"
			}
			for header, want := range map[string]string{
				"Content-Type":           contentType,
				"Content-Length":         tc.length,
				"Content-Range":          tc.contentRange,
				"Accept-Ranges":          "bytes",
				"Cache-Control":          cacheAYear,
				"X-Content-Type-Options": "nosniff",
			} {
				if got := response.Header.Get(header); got != want {
					t.Errorf("%s = %q, want %q", header, got, want)
				}
			}
			if response.StatusCode != tc.status || body != tc.body {
				t.Errorf("status %d body %q, want %d %q", response.StatusCode, body, tc.status, tc.body)
			}
		})
	}
}

func TestUnsatisfiableRangeIsNotCached(t *testing.T) {
	response, _, err := request(t, assetApp(t, rangeAssets(t)), http.MethodGet, "/assets/clip-A.frankclip", "bytes=20-", "identity")
	if err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != http.StatusRequestedRangeNotSatisfiable || response.Header.Get("Content-Range") != "bytes */20" {
		t.Errorf("status %d, Content-Range %q", response.StatusCode, response.Header.Get("Content-Range"))
	}
	if cache := response.Header.Values("Cache-Control"); len(cache) != 1 || cache[0] != "no-store" {
		t.Errorf("Cache-Control = %q, want only no-store", cache)
	}
}

func TestSeveralRanges(t *testing.T) {

	t.Setenv("GODEBUG", "httpservecontentmaxranges=200")
	response, body, err := request(t, assetApp(t, rangeAssets(t)), http.MethodGet, "/assets/clip-A.frankclip", "bytes=0-1,10-12", "identity")
	if err != nil {
		t.Fatal(err)
	}
	mediaType, parameters, err := mime.ParseMediaType(response.Header.Get("Content-Type"))
	if err != nil || response.StatusCode != http.StatusPartialContent || mediaType != "multipart/byteranges" || response.Header.Get("Cache-Control") != cacheAYear || response.Header.Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("status %d headers %v error %v", response.StatusCode, response.Header, err)
	}
	parts := multipart.NewReader(strings.NewReader(body), parameters["boundary"])
	for _, want := range []struct{ contentRange, body string }{{"bytes 0-1/20", "01"}, {"bytes 10-12/20", "abc"}} {
		part, err := parts.NextPart()
		if err != nil {
			t.Fatal(err)
		}
		content, err := io.ReadAll(part)
		if err != nil {
			t.Fatal(err)
		}
		if string(content) != want.body || part.Header.Get("Content-Range") != want.contentRange || part.Header.Get("Content-Type") != "application/octet-stream" {
			t.Errorf("part %q headers %v, want %q %q", content, part.Header, want.body, want.contentRange)
		}
	}
	if _, err := parts.NextPart(); !errors.Is(err, io.EOF) {
		t.Errorf("after the last part: %v", err)
	}
}

type failingWriter struct {
	http.ResponseWriter
	limit int
	err   error
}

func (w *failingWriter) Write(data []byte) (int, error) {
	n := min(w.limit, len(data))
	w.limit -= n
	if n == len(data) {
		return n, nil
	}
	return n, w.err
}

func TestFailedBodyWritesAreReported(t *testing.T) {
	broken := errors.New("connection reset")
	for _, tc := range []struct {
		name, byteRange, encoding string
		err, want                 error
	}{
		{"failed", "", "", broken, broken},
		{"short", "", "", nil, io.ErrShortWrite},
		{"failed range", "bytes=0-9", "", broken, broken},
		{"failed ranges", "bytes=0-1,4-5", "", broken, broken},
		{"failed with compression accepted", "", "gzip", broken, broken},
		{"short with compression accepted", "", "gzip", nil, io.ErrShortWrite},
	} {
		t.Run(tc.name, func(t *testing.T) {
			incoming := httptest.NewRequest(http.MethodGet, "/assets/clip-A.frankclip", nil)
			incoming.SetPathValue("path", "clip-A.frankclip")
			if tc.byteRange != "" {
				incoming.Header.Set("Range", tc.byteRange)
			}
			if tc.encoding != "" {
				incoming.Header.Set("Accept-Encoding", tc.encoding)
			}
			writer := &failingWriter{ResponseWriter: httptest.NewRecorder(), limit: 4, err: tc.err}
			err := rangeAssets(t).Handler()(&frank.Ctx{Response: writer, Request: incoming})
			if viteCode(err) != CodeWriteFailed || !errors.Is(err, tc.want) {
				t.Errorf("error = %v, want %s wrapping %v", err, CodeWriteFailed, tc.want)
			}
		})
	}
}
