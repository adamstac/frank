package devcoord

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const (
	readyToken  = "abcdefghijklmnopqrstuvwxyz0123456789ABCDEFG"
	currentBase = "/_frank/dev/current/"
	viteClient  = `const base = "/_frank/dev/current/" || "/"; new WebSocket(url, "vite-hmr"); export { createHotContext };`
)

func answer(status int, contentType, body string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		if contentType == "" {
			w.Header()["Content-Type"] = nil
		} else {
			w.Header().Set("Content-Type", contentType)
		}
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}
}

func withoutLength(contentType, body string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", contentType)
		_ = http.NewResponseController(w).Flush()
		_, _ = io.WriteString(w, body)
	}
}

func hang(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() }

func hangAfter(contentType, body string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", contentType)
		_, _ = io.WriteString(w, body)
		_ = http.NewResponseController(w).Flush()
		<-r.Context().Done()
	}
}

func redirectTo(right http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/right" {
			right(w, r)
			return
		}
		http.Redirect(w, r, "/right", http.StatusTemporaryRedirect)
	}
}

func checkProbe(t *testing.T, handler http.HandlerFunc, want bool, probe func(context.Context, string) bool) {
	t.Helper()
	server := httptest.NewServer(handler)
	defer server.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	got := probe(ctx, server.URL)
	for want && !got && ctx.Err() == nil {
		got = probe(ctx, server.URL)
	}
	if ctx.Err() != nil {
		t.Fatalf("no result within the limit; want ready = %v", want)
	}
	if got != want {
		t.Fatalf("ready = %v, want %v", got, want)
	}
}

func TestServerReadinessNeedsTheExactAnswer(t *testing.T) {
	t.Parallel()
	const octets = "application/octet-stream"
	right := answer(http.StatusOK, octets, readyToken)
	for _, tc := range []struct {
		name    string
		handler http.HandlerFunc
		want    bool
	}{
		{"right", right, true},
		{"right without a length", withoutLength(octets, readyToken), true},
		{"another success status", answer(http.StatusAccepted, octets, readyToken), false},
		{"unavailable", answer(http.StatusServiceUnavailable, octets, readyToken), false},
		{"another content type", answer(http.StatusOK, "text/plain", readyToken), false},
		{"content type with a parameter", answer(http.StatusOK, octets+"; charset=utf-8", readyToken), false},
		{"no content type", answer(http.StatusOK, "", readyToken), false},
		{"missing byte", answer(http.StatusOK, octets, readyToken[1:]), false},
		{"extra byte", answer(http.StatusOK, octets, readyToken+"x"), false},
		{"extra byte without a length", withoutLength(octets, readyToken+"x"), false},
		{"final newline", answer(http.StatusOK, octets, readyToken+"\n"), false},
		{"final newline without a length", withoutLength(octets, readyToken+"\n"), false},
		{"leading space", withoutLength(octets, " "+readyToken), false},
		{"another case", answer(http.StatusOK, octets, strings.ToUpper(readyToken)), false},
		{"another token", answer(http.StatusOK, octets, strings.Repeat("x", len(readyToken))), false},
		{"empty", answer(http.StatusOK, octets, ""), false},
		{"redirect to the right answer", redirectTo(right), false},
		{"declared length too long", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Length", strconv.Itoa(len(readyToken)+1))
			right(w, r)
		}, false},
		{"no answer", hang, false},
		{"unfinished answer", hangAfter(octets, readyToken), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			checkProbe(t, tc.handler, tc.want, func(ctx context.Context, url string) bool {
				return probeServer(ctx, url, readyToken)
			})
		})
	}
}

func TestViteReadinessNeedsThisRunsClient(t *testing.T) {
	t.Parallel()
	const script = "text/javascript"
	right := answer(http.StatusOK, script, viteClient)
	padding := func(size int) string { return "\n//" + strings.Repeat("x", size) }
	for _, tc := range []struct {
		name    string
		handler http.HandlerFunc
		want    bool
	}{
		{"text/javascript", right, true},
		{"application/javascript", answer(http.StatusOK, "application/javascript", viteClient), true},
		{"text/ecmascript", answer(http.StatusOK, "text/ecmascript", viteClient), true},
		{"application/ecmascript", answer(http.StatusOK, "application/ecmascript", viteClient), true},
		{"type with a charset", answer(http.StatusOK, "text/javascript; charset=utf-8", viteClient), true},
		{"client of real size", answer(http.StatusOK, script, viteClient+padding(300<<10)), true},
		{"client of real size without a length", withoutLength(script, viteClient+padding(300<<10)), true},
		{"HTML", answer(http.StatusOK, "text/html", viteClient), false},
		{"JSON", answer(http.StatusOK, "application/json", viteClient), false},
		{"no content type", answer(http.StatusOK, "", viteClient), false},
		{"not found", answer(http.StatusNotFound, script, viteClient), false},
		{"empty", answer(http.StatusOK, script, ""), false},
		{"too large", answer(http.StatusOK, script, viteClient+padding(4*maxBody)), false},
		{"too large without a length", withoutLength(script, viteClient+padding(4*maxBody)), false},
		{"redirect to the right client", redirectTo(right), false},
		{"another run's base", answer(http.StatusOK, script, strings.ReplaceAll(viteClient, "current", "stale")), false},
		{"root base", answer(http.StatusOK, script, strings.ReplaceAll(viteClient, currentBase, "/")), false},
		{"no hot context", answer(http.StatusOK, script, strings.ReplaceAll(viteClient, "createHotContext", "other")), false},
		{"no hot reload protocol", answer(http.StatusOK, script, strings.ReplaceAll(viteClient, "vite-hmr", "other")), false},
		{"no answer", hang, false},
		{"unfinished answer", hangAfter(script, viteClient), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			checkProbe(t, tc.handler, tc.want, func(ctx context.Context, url string) bool {
				return probeVite(ctx, url, currentBase)
			})
		})
	}
}

func TestReadinessRecoversFromWrongAndHangingAnswers(t *testing.T) {
	t.Parallel()
	right := answer(http.StatusOK, "application/octet-stream", readyToken)
	early := []http.HandlerFunc{
		answer(http.StatusServiceUnavailable, "application/octet-stream", readyToken),
		answer(http.StatusOK, "application/octet-stream", "another token"),
		redirectTo(right),
		hang,
	}
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Errorf("readiness request used %s", r.Method)
		}
		if n := int(requests.Add(1)); n <= len(early) {
			early[n-1](w, r)
			return
		}
		right(w, r)
	}))
	defer server.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	ready := make(chan serviceKind, 1)
	pollReadiness(ctx, serviceServer, func(ctx context.Context) bool {
		return probeServer(ctx, server.URL, readyToken)
	}, ready)
	select {
	case service := <-ready:
		if service != serviceServer {
			t.Fatalf("ready service = %q", service)
		}
	default:
		t.Fatalf("not ready after %d requests: %v", requests.Load(), ctx.Err())
	}
}
