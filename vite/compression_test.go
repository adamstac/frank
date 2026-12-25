package vite

import (
	"compress/gzip"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"frankgo.dev/frank"
)

type compressor struct {
	http.ResponseWriter
	gzip *gzip.Writer

	keepLength bool

	late bool

	skip        func(status int, header http.Header) bool
	wroteHeader bool
	compress    bool
}

func (w *compressor) WriteHeader(status int) {
	if w.wroteHeader {
		return
	}
	w.wroteHeader = true
	if w.skip == nil || !w.skip(status, w.Header()) {
		w.Header().Set("Content-Encoding", "gzip")
		if !w.keepLength {
			w.Header().Del("Content-Length")
		}
		w.compress = true
		if !w.late {
			w.gzip = gzip.NewWriter(w.ResponseWriter)
		}
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w *compressor) Write(data []byte) (int, error) {
	w.WriteHeader(http.StatusOK)
	if !w.compress {
		return w.ResponseWriter.Write(data)
	}
	if w.gzip == nil {
		w.gzip = gzip.NewWriter(w.ResponseWriter)
	}
	return w.gzip.Write(data)
}

func compressing(next http.Handler, prepare func(http.ResponseWriter, *http.Request) *compressor) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") {
			next.ServeHTTP(w, r)
			return
		}
		writer := prepare(w, r)
		next.ServeHTTP(writer, r)
		if writer.gzip != nil {
			_ = writer.gzip.Close()
		}
	})
}

var compressionMiddleware = map[string]func(http.Handler) http.Handler{
	"none": func(next http.Handler) http.Handler { return next },

	"by type": func(next http.Handler) http.Handler {
		return compressing(next, func(w http.ResponseWriter, _ *http.Request) *compressor {
			return &compressor{ResponseWriter: w, skip: func(_ int, header http.Header) bool {
				return !strings.HasPrefix(header.Get("Content-Type"), "text/")
			}}
		})
	},

	"everything": func(next http.Handler) http.Handler {
		return compressing(next, func(w http.ResponseWriter, r *http.Request) *compressor {
			w.Header().Set("Content-Encoding", "gzip")
			r.Header.Del("Accept-Encoding")
			return &compressor{ResponseWriter: w}
		})
	},

	"not partial": func(next http.Handler) http.Handler {
		return compressing(next, func(w http.ResponseWriter, _ *http.Request) *compressor {
			return &compressor{ResponseWriter: w, skip: func(status int, header http.Header) bool {
				return status == http.StatusPartialContent || header.Get("Content-Range") != ""
			}}
		})
	},

	"by hand": func(next http.Handler) http.Handler {
		return compressing(next, func(w http.ResponseWriter, _ *http.Request) *compressor {
			w.Header().Set("Content-Encoding", "gzip")
			return &compressor{ResponseWriter: w, keepLength: true}
		})
	},

	"by hand, late": func(next http.Handler) http.Handler {
		return compressing(next, func(w http.ResponseWriter, _ *http.Request) *compressor {
			return &compressor{ResponseWriter: w, keepLength: true, late: true}
		})
	},
}

func TestCompressionMiddlewareKeepsWorking(t *testing.T) {
	app := assetApp(t, rangeAssets(t))
	for name, middleware := range compressionMiddleware {
		handler := middleware(app)
		for path, content := range map[string]string{"/assets/main-A.js": "console.log(\"main\")\n", "/assets/clip-A.frankclip": clip, "/assets/empty-A.css": ""} {
			for _, method := range []string{http.MethodGet, http.MethodHead} {
				for _, byteRange := range []string{"", "bytes=2-5"} {
					for _, encoding := range []string{"gzip", "identity"} {
						t.Run(strings.Join([]string{name, path, method, byteRange, encoding}, " "), func(t *testing.T) {
							response, body, err := request(t, handler, method, path, byteRange, encoding)
							if err != nil {
								t.Fatalf("read body: %v", err)
							}
							status, want := http.StatusOK, content
							if byteRange != "" && encoding == "identity" && content != "" {
								status, want = http.StatusPartialContent, content[2:6]
							}
							if response.StatusCode != status {
								t.Errorf("status = %d, want %d", response.StatusCode, status)
							}
							compressed := response.Header.Get("Content-Encoding") != ""
							if compressed && response.StatusCode == http.StatusPartialContent {
								t.Error("a partial response is compressed")
							}
							if method == http.MethodHead {
								if body != "" {
									t.Errorf("HEAD body = %q", body)
								}
								return
							}
							if compressed {
								body = gunzip(t, body)
							}
							if body != want {
								t.Errorf("body = %q, want %q", body, want)
							}
						})
					}
				}
			}
		}
	}
}

func gunzip(t *testing.T, body string) string {
	t.Helper()
	reader, err := gzip.NewReader(strings.NewReader(body))
	if err != nil {
		t.Fatalf("open gzip body: %v", err)
	}
	content, err := io.ReadAll(reader)
	if err != nil {
		t.Fatalf("read gzip body: %v", err)
	}
	return string(content)
}

func TestRangesNeedARequestThatRefusesCompression(t *testing.T) {
	for _, tc := range []struct {
		name     string
		encoding []string
		ranges   bool
	}{
		{"missing", nil, true},
		{"empty", []string{""}, true},
		{"identity", []string{"identity"}, true},
		{"identity, others refused", []string{"identity;q=1, *;q=0"}, true},
		{"gzip refused", []string{"gzip;q=0"}, true},
		{"gzip refused, longest zero", []string{"GZIP ; Q=0.000"}, true},
		{"all refused", []string{"*;q=0"}, true},
		{"invalid weight", []string{"gzip;q=bad"}, false},
		{"no weight", []string{"gzip;q="}, false},
		{"small weight", []string{"gzip;q=0.001"}, false},
		{"other parameter", []string{"gzip;level=0"}, false},
		{"br", []string{"br"}, false},
		{"any", []string{"*"}, false},
		{"second line accepts", []string{"identity", "gzip"}, false},
		{"second line refuses", []string{"identity", "gzip;q=0"}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			incoming := httptest.NewRequest(http.MethodGet, "/assets/clip-A.frankclip", nil)
			incoming.SetPathValue("path", "clip-A.frankclip")
			incoming.Header.Set("Range", "bytes=2-5")
			incoming.Header["Accept-Encoding"] = tc.encoding
			response := httptest.NewRecorder()
			if err := rangeAssets(t).Handler()(&frank.Ctx{Response: response, Request: incoming}); err != nil {
				t.Fatal(err)
			}
			status, body, length, accepts := http.StatusOK, clip, "", ""
			if tc.ranges {
				status, body, length, accepts = http.StatusPartialContent, clip[2:6], "4", "bytes"
			}
			header := response.Header()
			if response.Code != status || response.Body.String() != body || header.Get("Content-Length") != length || header.Get("Accept-Ranges") != accepts {
				t.Errorf("status %d body %q headers %v, want %d %q with length %q and ranges %q", response.Code, response.Body, header, status, body, length, accepts)
			}
		})
	}
}

func TestHeadWritesNoBody(t *testing.T) {
	for _, encoding := range []string{"identity", "gzip"} {
		t.Run(encoding, func(t *testing.T) {
			incoming := httptest.NewRequest(http.MethodHead, "/assets/clip-A.frankclip", nil)
			incoming.SetPathValue("path", "clip-A.frankclip")
			incoming.Header.Set("Accept-Encoding", encoding)
			response := httptest.NewRecorder()
			if err := rangeAssets(t).Handler()(&frank.Ctx{Response: response, Request: incoming}); err != nil {
				t.Fatal(err)
			}
			if response.Code != http.StatusOK || response.Body.Len() != 0 {
				t.Errorf("status %d body %q, want 200 and no body", response.Code, response.Body)
			}
		})
	}
}
