package vite

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"frankgo.dev/frank"
)

const largeFile = "/assets/main-A.js"

func largeAssets(t *testing.T) (*Assets, string) {
	t.Helper()
	const outputDir = "testdata/large/dist"
	assets, err := NewProduction(fixtures, outputDir)
	if err != nil {
		t.Fatal(err)
	}
	content, err := fixtures.ReadFile(outputDir + largeFile)
	if err != nil {
		t.Fatal(err)
	}
	return assets, string(content)
}

func rawRequest(t *testing.T, server *httptest.Server, method, protocol string) (*http.Response, string, error) {
	t.Helper()
	conn, err := net.Dial("tcp", server.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	if err := conn.SetDeadline(time.Now().Add(30 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := fmt.Fprintf(conn, "%s %s %s\r\nHost: example.com\r\nAccept-Encoding: gzip\r\nConnection: close\r\n\r\n", method, largeFile, protocol); err != nil {
		t.Fatal(err)
	}
	reader := bufio.NewReader(conn)
	response, err := http.ReadResponse(reader, &http.Request{Method: method})
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(response.Body)
	if err != nil {
		return response, string(body), err
	}
	rest, err := io.ReadAll(reader)
	return response, string(body) + string(rest), err
}

type plainWriter struct{ http.ResponseWriter }

type unwrappingWriter struct{ http.ResponseWriter }

func (w unwrappingWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

type fullWriter struct {
	http.ResponseWriter
	io.ReaderFrom
	http.Hijacker
}

func (w fullWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

type unwrappingCompressor struct{ *compressor }

func (w unwrappingCompressor) Unwrap() http.ResponseWriter { return w.ResponseWriter }

type serverLikeCompressor struct {
	*compressor
	io.ReaderFrom
	http.Hijacker
}

func wrapping(wrap func(http.ResponseWriter) http.ResponseWriter) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { next.ServeHTTP(wrap(w), r) })
	}
}

func TestHTTP10LengthNeedsAnUnwrappedResponse(t *testing.T) {
	assets, content := largeAssets(t)
	app := assetApp(t, assets)
	size := strconv.Itoa(len(content))
	none := wrapping(func(w http.ResponseWriter) http.ResponseWriter { return w })
	for _, tc := range []struct {
		name, protocol string
		middleware     func(http.Handler) http.Handler
		length         string
	}{
		{"no middleware", "HTTP/1.0", none, size},
		{"no middleware, HTTP/1.1", "HTTP/1.1", none, ""},
		{"encoding already set", "HTTP/1.0", wrapping(func(w http.ResponseWriter) http.ResponseWriter {
			w.Header().Set("Content-Encoding", "gzip")
			return w
		}), ""},
		{"plain writer", "HTTP/1.0", wrapping(func(w http.ResponseWriter) http.ResponseWriter { return plainWriter{w} }), ""},
		{"writer with Unwrap", "HTTP/1.0", wrapping(func(w http.ResponseWriter) http.ResponseWriter { return unwrappingWriter{w} }), ""},
		{"writer with ReadFrom, Hijack and Unwrap", "HTTP/1.0", wrapping(func(w http.ResponseWriter) http.ResponseWriter {
			return &fullWriter{w, w.(io.ReaderFrom), w.(http.Hijacker)}
		}), ""},
		{"the same writer, not a pointer", "HTTP/1.0", wrapping(func(w http.ResponseWriter) http.ResponseWriter {
			return fullWriter{w, w.(io.ReaderFrom), w.(http.Hijacker)}
		}), ""},
		{"http.TimeoutHandler", "HTTP/1.0", func(next http.Handler) http.Handler { return http.TimeoutHandler(next, time.Minute, "") }, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(tc.middleware(app))
			defer server.Close()
			get, body, err := rawRequest(t, server, http.MethodGet, tc.protocol)
			if err != nil {
				t.Fatalf("read body: %v", err)
			}
			if body != content {
				t.Errorf("body has %d bytes, want the file's %d", len(body), len(content))
			}
			if got := get.Header.Get("Content-Length"); got != tc.length {
				t.Errorf("Content-Length = %q, want %q", got, tc.length)
			}
			head, body, err := rawRequest(t, server, http.MethodHead, tc.protocol)
			if err != nil || body != "" {
				t.Errorf("HEAD body = %q, error %v", body, err)
			}
			get.Header.Del("Date")
			head.Header.Del("Date")
			if !maps.EqualFunc(get.Header, head.Header, func(a, b []string) bool { return strings.Join(a, "\n") == strings.Join(b, "\n") }) {
				t.Errorf("GET headers %v, HEAD headers %v", get.Header, head.Header)
			}
		})
	}
}

func TestHTTP10KeepsLateCompressionWorking(t *testing.T) {
	assets, content := largeAssets(t)
	app := assetApp(t, assets)
	noApp := http.NewServeMux()
	noApp.HandleFunc("GET "+AssetPattern, func(w http.ResponseWriter, r *http.Request) {
		if err := assets.Handler()(&frank.Ctx{Response: w, Request: r}); err != nil {
			t.Errorf("serve asset: %v", err)
		}
	})
	withUnwrap := wrapping(func(w http.ResponseWriter) http.ResponseWriter {
		return unwrappingCompressor{w.(*compressor)}
	})
	likeGo := wrapping(func(w http.ResponseWriter) http.ResponseWriter {
		c := w.(*compressor)
		return &serverLikeCompressor{c, c.ResponseWriter.(io.ReaderFrom), c.ResponseWriter.(http.Hijacker)}
	})
	for name, next := range map[string]http.Handler{
		"writer without Unwrap":                           app,
		"writer with Unwrap":                              withUnwrap(app),
		"writer with ReadFrom and Hijack but no Unwrap":   likeGo(app),
		"writer with Unwrap, handler without a Frank app": withUnwrap(noApp),
		"http.TimeoutHandler inside":                      http.TimeoutHandler(app, time.Minute, ""),
	} {
		t.Run(name, func(t *testing.T) {
			server := httptest.NewServer(compressionMiddleware["by hand, late"](next))
			defer server.Close()
			response, body, err := rawRequest(t, server, http.MethodGet, "HTTP/1.0")
			if err != nil {
				t.Fatalf("read body: %v", err)
			}
			if response.Header.Get("Content-Encoding") != "gzip" {
				t.Fatalf("headers %v, want a compressed response", response.Header)
			}
			if got := gunzip(t, body); got != content {
				t.Errorf("body has %d bytes, want the file's %d", len(got), len(content))
			}
		})
	}
}

type dyingListener struct {
	net.Listener
	limit int
}

func (l dyingListener) Accept() (net.Conn, error) {
	conn, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	return &dyingConn{Conn: conn, left: l.limit}, nil
}

type dyingConn struct {
	net.Conn
	left int
}

func (c *dyingConn) Write(data []byte) (int, error) {
	n, err := c.Conn.Write(data[:min(c.left, len(data))])
	c.left -= n
	if err == nil && n < len(data) {
		err = errors.Join(net.ErrClosed, c.Close())
	}
	return n, err
}

func TestCutOffDownloadIsNoticed(t *testing.T) {
	assets, content := largeAssets(t)
	for _, protocol := range []string{"HTTP/1.0", "HTTP/1.1"} {
		t.Run(protocol, func(t *testing.T) {
			server := httptest.NewUnstartedServer(assetApp(t, assets))
			server.Listener = dyingListener{server.Listener, len(content) / 2}
			server.Start()
			defer server.Close()
			response, body, err := rawRequest(t, server, http.MethodGet, protocol)
			if !errors.Is(err, io.ErrUnexpectedEOF) {
				t.Errorf("status %d with %d of %d bytes and error %v, want %v", response.StatusCode, len(body), len(content), err, io.ErrUnexpectedEOF)
			}
			if body == "" || !strings.HasPrefix(content, body) {
				t.Errorf("body has %d bytes, want the start of the file", len(body))
			}
		})
	}
}
