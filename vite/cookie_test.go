package vite

import (
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"frankgo.dev/frank"
)

const listedFile, unlistedFile = "main-BmSn9yuu.js", "worker-Bdzg6A0f.js"

func withHeaders(headers ...string) frank.Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			for i := 0; i < len(headers); i += 2 {
				w.Header().Add(headers[i], headers[i+1])
			}
			next.ServeHTTP(w, r)
		})
	}
}

func TestSharedCachesCannotStoreAssetsWithACookie(t *testing.T) {
	const cookie = "sid=alice; Path=/; HttpOnly"
	app := assetApp(t, mustProduction(t, "testdata/vite7/workers"), withHeaders("Set-Cookie", cookie, "Cache-Control", "no-store"))
	for _, tc := range []struct{ name, file, encoding, cache string }{
		{"in the manifest", listedFile, "gzip", "private, max-age=31536000, immutable"},
		{"in the manifest, with a length", listedFile, "identity", "private, max-age=31536000, immutable"},
		{"named by a script", unlistedFile, "gzip", "private, no-cache"},
		{"named by a script, with a length", unlistedFile, "identity", "private, no-cache"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodGet, "/assets/"+tc.file, nil)
			request.Header.Set("Accept-Encoding", tc.encoding)
			response := httptest.NewRecorder()
			app.ServeHTTP(response, request)
			if response.Code != http.StatusOK || response.Header().Get("Set-Cookie") != cookie {
				t.Fatalf("status %d, headers %v", response.Code, response.Header())
			}
			if got := response.Header().Values("Cache-Control"); len(got) != 1 || got[0] != tc.cache {
				t.Errorf("Cache-Control = %q, want only %q", got, tc.cache)
			}
		})
	}
}

func TestAssetsWithoutACookieAreSentAsBefore(t *testing.T) {
	const (
		typeAndDate = "Content-Type: text/javascript; charset=utf-8\r\nDate: Fri, 25 Dec 2026 00:00:00 GMT\r\nX-Content-Type-Options: nosniff\r\n"
		wholeOnly   = "HTTP/1.1 200 OK\r\nCache-Control: %[1]s\r\n" + typeAndDate + "Content-Length: %[2]d\r\nConnection: close\r\n\r\n%[3]s"
		withRanges  = "HTTP/1.1 200 OK\r\nAccept-Ranges: bytes\r\nCache-Control: %[1]s\r\nContent-Length: %[2]d\r\n" + typeAndDate + "Connection: close\r\n\r\n%[3]s"
	)
	app := assetApp(t, mustProduction(t, "testdata/vite7/workers"), withHeaders("Date", "Fri, 25 Dec 2026 00:00:00 GMT", "Cache-Control", "no-store"))
	server := httptest.NewServer(app)
	defer server.Close()
	for _, tc := range []struct{ name, file, encoding, cache, response string }{
		{"in the manifest", listedFile, "gzip", cacheAYear, wholeOnly},
		{"in the manifest, with ranges", listedFile, "identity", cacheAYear, withRanges},
		{"named by a script", unlistedFile, "gzip", "no-cache", wholeOnly},
		{"named by a script, with ranges", unlistedFile, "identity", "no-cache", withRanges},
	} {
		t.Run(tc.name, func(t *testing.T) {
			content, err := fixtures.ReadFile("testdata/vite7/workers/assets/" + tc.file)
			if err != nil {
				t.Fatal(err)
			}
			conn, err := net.Dial("tcp", server.Listener.Addr().String())
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = conn.Close() }()
			if err := conn.SetDeadline(time.Now().Add(30 * time.Second)); err != nil {
				t.Fatal(err)
			}
			if _, err := fmt.Fprintf(conn, "GET /assets/%s HTTP/1.1\r\nHost: example.com\r\nAccept-Encoding: %s\r\nConnection: close\r\n\r\n", tc.file, tc.encoding); err != nil {
				t.Fatal(err)
			}
			got, err := io.ReadAll(conn)
			if err != nil {
				t.Fatal(err)
			}
			if want := fmt.Sprintf(tc.response, tc.cache, len(content), content); string(got) != want {
				t.Errorf("response = %q, want %q", got, want)
			}
		})
	}
}
