package frank_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"frankgo.dev/frank"
)

type reply struct {
	Status int
	Header http.Header
	Body   string
}

func fetch(t *testing.T, handler http.Handler, major int, method string) (reply, error) {
	t.Helper()
	var serverLog bytes.Buffer
	server := httptest.NewUnstartedServer(handler)
	server.Config.ErrorLog = log.New(&serverLog, "", 0)
	server.EnableHTTP2 = major == 2
	server.StartTLS()
	got, err := request(t, server, major, method)
	server.Close()
	if serverLog.Len() > 0 {
		t.Errorf("the server logged %q", serverLog.String())
	}
	return got, err
}

func request(t *testing.T, server *httptest.Server, major int, method string) (got reply, err error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	r, err := http.NewRequestWithContext(ctx, method, server.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	response, err := server.Client().Do(r)
	if err != nil {
		return reply{}, err
	}
	defer func() { err = errors.Join(err, response.Body.Close()) }()
	if response.ProtoMajor != major {
		t.Fatalf("protocol = %s, want HTTP/%d", response.Proto, major)
	}
	body, err := io.ReadAll(response.Body)
	response.Header.Del("Date")
	return reply{response.StatusCode, response.Header, string(body)}, err
}

func mustFetch(t *testing.T, handler http.Handler, major int, method string) reply {
	t.Helper()
	got, err := fetch(t, handler, major, method)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func eachRequest(t *testing.T, name string, test func(t *testing.T, major int, method string)) {
	t.Helper()
	for _, major := range []int{1, 2} {
		for _, method := range []string{http.MethodGet, http.MethodHead} {
			t.Run(fmt.Sprintf("%s/HTTP%d/%s", name, major, method), func(t *testing.T) { test(t, major, method) })
		}
	}
}

func fail(*frank.Ctx) error { return errPrivate }

func plain(next http.Handler) http.Handler { return next }

func timeout(next http.Handler) http.Handler { return http.TimeoutHandler(next, time.Minute, "") }

func mounted(t *testing.T) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return oneRoute(t, func(c *frank.Ctx) error {
			next.ServeHTTP(c.Response, c.Request)
			return nil
		})
	}
}

func logTo(logs *bytes.Buffer) frank.Option {
	return frank.WithLogger(slog.New(slog.NewJSONHandler(logs, nil)))
}

func writeStatus(status int) frank.Handler {
	return func(c *frank.Ctx) (err error) {
		defer func() {
			_ = recover()
			err = errPrivate
		}()
		c.Response.WriteHeader(status)
		return nil
	}
}

func TestFailureBeforeStart(t *testing.T) {
	behindTimeout := func(next http.Handler) http.Handler { return timeout(mounted(t)(next)) }
	insideTimeout := func(next http.Handler) http.Handler { return mounted(t)(timeout(next)) }
	refusesBoth := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { next.ServeHTTP(refusingFlusher{w}, r) })
	}
	failedHijack := func(c *frank.Ctx) error {
		_, _, err := http.NewResponseController(c.Response).Hijack()
		return err
	}
	setHeaders := func(c *frank.Ctx) error {
		c.Response.Header().Set("Content-Length", "5")
		c.Response.Header().Set("Content-Encoding", "gzip")
		return errPrivate
	}
	for _, tc := range []struct {
		name    string
		wrap    func(http.Handler) http.Handler
		handler frank.Handler
	}{
		{"Flush, mounted behind TimeoutHandler", behindTimeout, flusherThenFail},
		{"FlushError, mounted behind TimeoutHandler", behindTimeout, flushThenFail},
		{"Flush, mounted in front of TimeoutHandler", insideTimeout, flusherThenFail},
		{"Flush, both methods", refusesBoth, flusherThenFail},
		{"103", plain, writeStatus(http.StatusEarlyHints)},
		{"103, mounted", mounted(t), writeStatus(http.StatusEarlyHints)},
		{"status 0", plain, writeStatus(0)},
		{"status 0, mounted", mounted(t), writeStatus(0)},
		{"status 99", plain, writeStatus(99)},
		{"status 1000", plain, writeStatus(1000)},
		{"body headers", plain, setHeaders},
		{"body headers, mounted", mounted(t), setHeaders},
		{"body headers through Unwrap", plain, func(c *frank.Ctx) error {
			c.Response.(interface{ Unwrap() http.ResponseWriter }).Unwrap().Header().Set("Content-Length", "5")
			return errPrivate
		}},
		{"body headers, then 103", plain, func(c *frank.Ctx) error {
			_ = setHeaders(c)
			return writeStatus(http.StatusEarlyHints)(c)
		}},
		{"refused Hijack", hideFlush, failedHijack},
	} {
		for hook, options := range map[string][]frank.Option{"default": nil, "error handler": {frank.WithErrorHandler(sorryHandler)}} {
			eachRequest(t, tc.name+"/"+hook, func(t *testing.T, major int, method string) {
				var logs bytes.Buffer
				want := mustFetch(t, oneRoute(t, fail, options...), major, method)
				got := mustFetch(t, tc.wrap(oneRoute(t, tc.handler, append(options[:len(options):len(options)], logTo(&logs))...)), major, method)
				if !reflect.DeepEqual(got, want) {
					t.Errorf("got  %+v\nwant %+v", got, want)
				}
				if got := events(t, &logs); len(got) != 1 || got[0]["committed"] != false {
					t.Errorf("events = %v, want one uncommitted handler_error", got)
				}
			})
		}
	}
}

func TestFailureKeepsOtherHeaders(t *testing.T) {
	outer := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Encoding", "outer")
			w.Header().Set("Content-Length", fmt.Sprint(len(unknownBody)))
			next.ServeHTTP(w, r)
		})
	}
	for name, change := range map[string]func(http.Header){
		"set": func(h http.Header) {
			h.Set("Content-Encoding", "gzip")
			h.Set("Content-Length", "5")
		},
		"in place": func(h http.Header) {
			h["Content-Encoding"][0] = "gzip"
			h["Content-Length"][0] = "5"
		},
		"delete": func(h http.Header) {
			h.Del("Content-Encoding")
			h.Del("Content-Length")
		},
		"untouched": func(http.Header) {},
	} {
		eachRequest(t, name, func(t *testing.T, major int, method string) {
			app, err := frank.New()
			if err != nil {
				t.Fatal(err)
			}
			if err := errors.Join(app.Use(outer), app.Get("/{$}", func(c *frank.Ctx) error {
				change(c.Response.Header())
				c.Response.Header().Set("Set-Cookie", "a=b")
				c.Response.Header().Set("Etag", `"x"`)
				return errPrivate
			}), app.Build()); err != nil {
				t.Fatal(err)
			}
			want := mustFetch(t, oneRoute(t, fail), major, method)
			want.Header.Set("Content-Encoding", "outer")
			want.Header.Set("Content-Length", fmt.Sprint(len(unknownBody)))
			want.Header.Set("Set-Cookie", "a=b")
			want.Header.Set("Etag", `"x"`)
			if got := mustFetch(t, app, major, method); !reflect.DeepEqual(got, want) {
				t.Errorf("got  %+v\nwant %+v", got, want)
			}
		})
	}
}

func TestStartedResponses(t *testing.T) {
	const flushed = "HTTP/1.1 200 OK\r\nDate: X\r\nConnection: close\r\nTransfer-Encoding: chunked\r\n\r\n0\r\n\r\n"
	for _, tc := range []struct {
		name    string
		handler frank.Handler
		want    string
	}{
		{"Flush", flusherThenFail, flushed},
		{"FlushError", func(c *frank.Ctx) error {
			if err := http.NewResponseController(c.Response).Flush(); err != nil {
				t.Errorf("flush: %v", err)
			}
			return errPrivate
		}, flushed},
		{"200", writeStatus(200), emptyOK},
		{"999", writeStatus(999), strings.Replace(emptyOK, "200 OK", "999 status code 999", 1)},
		{"101", writeStatus(101), "HTTP/1.1 101 Switching Protocols\r\nDate: X\r\nConnection: close\r\n\r\n"},
	} {
		for how, wrap := range map[string]func(http.Handler) http.Handler{"direct": plain, "mounted": mounted(t)} {
			t.Run(tc.name+"/"+how, func(t *testing.T) {
				var logs bytes.Buffer
				if got := rawResponse(t, wrap(oneRoute(t, tc.handler, logTo(&logs))), http.MethodGet, "/"); got != tc.want {
					t.Errorf("got  %q\nwant %q", got, tc.want)
				}
				if got := events(t, &logs); len(got) != 1 || got[0]["committed"] != true {
					t.Errorf("events = %v, want one committed handler_error", got)
				}
			})
		}
	}
}

func TestSuccessAfterAbandonedStart(t *testing.T) {
	for _, tc := range abandonedStarts {
		for _, write := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/write=%v", tc.name, write), func(t *testing.T) {
				app := oneRoute(t, func(c *frank.Ctx) error {
					_ = tc.handler(c)
					if !write {
						return nil
					}
					c.Response.Header().Set("Content-Encoding", "x")
					c.Response.Header().Set("Content-Length", "2")
					return ok(c)
				})
				want := tc.prefix + emptyOK
				if write {
					want = tc.prefix + "HTTP/1.1 200 OK\r\nContent-Encoding: x\r\nContent-Length: 2\r\nDate: X\r\nConnection: close\r\n\r\nok"
				}
				if got := rawResponse(t, tc.wrap(app), http.MethodGet, "/"); got != want {
					t.Errorf("got  %q\nwant %q", got, want)
				}
			})
		}
	}
}

func TestHijackThroughWrappers(t *testing.T) {
	const mine = "HTTP/1.1 200 OK\r\nContent-Length: 4\r\n\r\nmine"
	for name, wrap := range map[string]func(http.Handler) http.Handler{
		"direct":      plain,
		"one Unwrap":  unwrapOnly,
		"two Unwraps": func(next http.Handler) http.Handler { return unwrapOnly(unwrapOnly(next)) },
		"mounted":     func(next http.Handler) http.Handler { return unwrapOnly(mounted(t)(unwrapOnly(next))) },
		"mounted, and nothing below can flush": func(next http.Handler) http.Handler {
			return hijackOnly(mounted(t)(next))
		},
	} {
		t.Run(name, func(t *testing.T) {
			var logs bytes.Buffer
			app := oneRoute(t, func(c *frank.Ctx) error {
				conn, _, err := http.NewResponseController(c.Response).Hijack()
				if err != nil {
					t.Errorf("hijack: %v", err)
					return err
				}
				_, err = io.WriteString(conn, mine)
				return errors.Join(errPrivate, err, conn.Close())
			}, logTo(&logs))

			done := make(chan struct{})
			handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				defer close(done)
				wrap(app).ServeHTTP(w, r)
			})
			if got := rawResponse(t, handler, http.MethodGet, "/"); got != mine {
				t.Errorf("got  %q\nwant %q", got, mine)
			}
			<-done
			if got := events(t, &logs); len(got) != 1 || got[0]["committed"] != true {
				t.Errorf("events = %v, want one committed handler_error", got)
			}
		})
	}
	for name, wrap := range map[string]func(http.Handler) http.Handler{
		"direct":        hideFlush,
		"behind Unwrap": hideFlushBehindUnwrap,
		"mounted":       func(next http.Handler) http.Handler { return hideFlush(mounted(t)(next)) },
	} {
		t.Run("refused/"+name, func(t *testing.T) {
			app := oneRoute(t, func(c *frank.Ctx) error {
				want := noInterface("hijack", "struct { http.ResponseWriter }", "http.Hijacker")
				if _, _, err := c.Response.(http.Hijacker).Hijack(); !errors.Is(err, http.ErrNotSupported) || err.Error() != want {
					t.Errorf("got  %v\nwant %s", err, want)
				}
				return nil
			})
			wrap(app).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil))
		})
	}
}

func hijackOnly(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		next.ServeHTTP(struct {
			http.ResponseWriter
			http.Hijacker
		}{w, w.(http.Hijacker)}, r)
	})
}

func flushErrorOnly(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		next.ServeHTTP(flushErrorWriter{w}, r)
	})
}

type statusWriter struct {
	http.ResponseWriter
	status int
}

func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *statusWriter) WriteHeader(status int) {
	if w.status == 0 {
		w.status = status
		w.ResponseWriter.WriteHeader(status)
	}
}

func (w *statusWriter) Write(p []byte) (int, error) {
	w.WriteHeader(http.StatusOK)
	return w.ResponseWriter.Write(p)
}

type statusFlusher struct{ *statusWriter }

func (w statusFlusher) Flush() {
	w.WriteHeader(http.StatusOK)
	w.ResponseWriter.(http.Flusher).Flush()
}

func recordStatus(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		recorder := &statusWriter{ResponseWriter: w}
		if _, ok := w.(http.Flusher); ok {
			next.ServeHTTP(statusFlusher{recorder}, r)
			return
		}
		next.ServeHTTP(recorder, r)
	})
}

func routeWith(t *testing.T, middleware frank.Middleware, h frank.Handler, options ...frank.Option) *frank.App {
	t.Helper()
	app, err := frank.New(options...)
	if err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(app.Use(middleware), app.Get("/{$}", h), app.Build()); err != nil {
		t.Fatal(err)
	}
	return app
}

func eachMount(t *testing.T, test func(t *testing.T, major int, mount func(http.Handler) http.Handler, canFlush bool)) {
	t.Helper()
	once := mounted(t)
	twice := func(next http.Handler) http.Handler {
		return once(routeWith(t, recordStatus, func(c *frank.Ctx) error {
			next.ServeHTTP(c.Response, c.Request)
			return nil
		}))
	}
	for _, below := range []struct {
		name     string
		wrap     func(http.Handler) http.Handler
		canFlush bool
	}{
		{"TimeoutHandler", timeout, false},
		{"no Unwrap", hideFlush, false},
		{"only a working FlushError", flushErrorOnly, true},
		{"direct", plain, true},
		{"Unwrap", unwrapOnly, true},
	} {
		for times, mount := range map[string]func(http.Handler) http.Handler{"once": once, "twice": twice} {
			for _, major := range []int{1, 2} {
				t.Run(fmt.Sprintf("%s/%s/HTTP%d", below.name, times, major), func(t *testing.T) {
					test(t, major, func(next http.Handler) http.Handler { return below.wrap(mount(next)) }, below.canFlush)
				})
			}
		}
	}
}

func TestMountedMiddlewareFailure(t *testing.T) {
	eachMount(t, func(t *testing.T, major int, mount func(http.Handler) http.Handler, canFlush bool) {
		for hook, options := range map[string][]frank.Option{"default": nil, "error handler": {frank.WithErrorHandler(sorryHandler)}} {
			for how, flush := range flushers {
				t.Run(hook+"/"+how, func(t *testing.T) {
					want := reply{Status: 200, Header: http.Header{}}
					if !canFlush {
						want = mustFetch(t, oneRoute(t, fail, options...), major, http.MethodGet)
					}
					var logs bytes.Buffer
					app := routeWith(t, recordStatus, func(c *frank.Ctx) error {
						_ = flush(c.Response)
						return errPrivate
					}, append(options[:len(options):len(options)], logTo(&logs))...)
					if got := mustFetch(t, mount(app), major, http.MethodGet); !reflect.DeepEqual(got, want) {
						t.Errorf("got  %+v\nwant %+v", got, want)
					}
					if got := events(t, &logs); len(got) != 1 || got[0]["committed"] != canFlush {
						t.Errorf("events = %v, want one handler_error with committed = %v", got, canFlush)
					}
				})
			}
		}
	})
}

func TestMountedMiddlewareStream(t *testing.T) {
	eachMount(t, func(t *testing.T, major int, mount func(http.Handler) http.Handler, canFlush bool) {
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		read := make(chan struct{})
		app := routeWith(t, recordStatus, func(c *frank.Ctx) error {
			if _, err := io.WriteString(c.Response, "early "); err != nil {
				return err
			}
			err := http.NewResponseController(c.Response).Flush()
			if canFlush && err != nil || !canFlush && !errors.Is(err, http.ErrNotSupported) {
				t.Errorf("Flush = %v, want it to work: %v", err, canFlush)
			}
			if canFlush {
				select {
				case <-read:
				case <-ctx.Done():
					t.Error("the client never got the first piece")
				}
			}
			_, err = io.WriteString(c.Response, "late")
			return err
		})
		server := httptest.NewUnstartedServer(mount(app))
		server.EnableHTTP2 = major == 2
		server.StartTLS()
		defer server.Close()
		response := open(t, ctx, server, major)
		early := make([]byte, len("early "))
		if _, err := io.ReadFull(response.Body, early); err != nil || string(early) != "early " {
			t.Errorf("read %q, %v", early, err)
		}
		close(read)
		if late, err := io.ReadAll(response.Body); err != nil || string(late) != "late" {
			t.Errorf("then read %q, %v", late, err)
		}
	})
}

func open(t *testing.T, ctx context.Context, server *httptest.Server, major int) *http.Response {
	t.Helper()
	r, err := http.NewRequestWithContext(ctx, http.MethodGet, server.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	response, err := server.Client().Do(r)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = response.Body.Close() })
	if response.ProtoMajor != major {
		t.Fatalf("protocol = %s, want HTTP/%d", response.Proto, major)
	}
	return response
}

func TestMountedMiddlewareWriter(t *testing.T) {
	type methods struct{ Flush, FlushError, CloseNotify, Hijack, Unwrap, ReadFrom bool }
	find := func(w http.ResponseWriter) (m methods) {
		_, m.Flush = w.(http.Flusher)
		_, m.FlushError = w.(interface{ FlushError() error })
		_, m.CloseNotify = w.(closeNotifier)
		_, m.Hijack = w.(http.Hijacker)
		_, m.Unwrap = w.(interface{ Unwrap() http.ResponseWriter })
		_, m.ReadFrom = w.(io.ReaderFrom)
		return m
	}
	eachMount(t, func(t *testing.T, major int, mount func(http.Handler) http.Handler, canFlush bool) {
		look := func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				want := methods{Flush: canFlush, FlushError: canFlush, CloseNotify: canFlush, Hijack: true, Unwrap: true}
				if got := find(w); got != want {
					t.Errorf("middleware found %+v, want %+v", got, want)
				}
				next.ServeHTTP(w, r)
			})
		}
		app := routeWith(t, look, func(c *frank.Ctx) error {
			want := methods{Flush: true, FlushError: true, CloseNotify: true, Hijack: true, Unwrap: true}
			if got := find(c.Response); got != want {
				t.Errorf("the handler found %+v, want %+v", got, want)
			}
			c.Response.(http.Flusher).Flush()
			return ok(c)
		})
		if got := mustFetch(t, mount(app), major, http.MethodGet); got.Status != 200 || got.Body != "ok" {
			t.Errorf("got %+v, want 200 ok", got)
		}
	})
}

type closeNotifier interface{ CloseNotify() <-chan bool }

func closeNotify(c *frank.Ctx) <-chan bool { return c.Response.(closeNotifier).CloseNotify() }

func signals(closed <-chan bool) (n int) {
	for {
		select {
		case <-closed:
			n++
		default:
			return n
		}
	}
}

func TestCloseNotifySameChannel(t *testing.T) {
	app := oneRoute(t, func(c *frank.Ctx) error {
		got := make([]<-chan bool, 20)
		var calls sync.WaitGroup
		for i := range got {
			calls.Go(func() { got[i] = closeNotify(c) })
		}
		calls.Wait()
		for i := range got {
			if got[i] == nil || got[i] != closeNotify(c) {
				t.Errorf("call %d returned another channel", i)
			}
		}
		return nil
	})
	mustFetch(t, app, 1, http.MethodGet)
}

func TestCloseNotifyAfterReturn(t *testing.T) {
	var kept *frank.Ctx
	app := oneRoute(t, func(c *frank.Ctx) error { kept = c; return nil })
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	app.ServeHTTP(httptest.NewRecorder(), r.WithContext(ownContext{r.Context(), make(chan struct{})}))
	closed := closeNotify(kept)
	if n := signals(closed); n != 1 || closed != closeNotify(kept) {
		t.Errorf("%d signals, want 1 on the same channel every time", n)
	}
}

func TestCloseNotifyClientLeaves(t *testing.T) {
	for _, major := range []int{1, 2} {
		for how, wrap := range map[string]func(http.Handler) http.Handler{"direct": plain, "mounted": mounted(t)} {
			t.Run(fmt.Sprintf("HTTP%d/%s", major, how), func(t *testing.T) {
				ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
				defer cancel()
				flushed, handled := make(chan struct{}), make(chan struct{})
				server := httptest.NewUnstartedServer(wrap(oneRoute(t, func(c *frank.Ctx) error {
					defer close(handled)
					if n := signals(closeNotify(c)); n != 0 {
						t.Error("signaled while the client was waiting")
					}
					if err := http.NewResponseController(c.Response).Flush(); err != nil {
						t.Errorf("flush: %v", err)
					}
					close(flushed)
					select {
					case <-closeNotify(c):
					case <-ctx.Done():
						t.Error("no signal after the client left")
					}
					return nil
				})))
				server.EnableHTTP2 = major == 2
				server.StartTLS()
				defer server.Close()
				clientCtx, leave := context.WithCancel(ctx)
				defer leave()
				open(t, clientCtx, server, major)
				<-flushed
				leave()
				<-handled
			})
		}
	}
}

type ownContext struct {
	context.Context
	done chan struct{}
}

func (c ownContext) Done() <-chan struct{} { return c.done }
func (c ownContext) Err() error {
	select {
	case <-c.done:
		return context.Canceled
	default:
		return nil
	}
}

func TestCloseNotifyDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		deadline := func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				ctx, cancel := context.WithTimeout(r.Context(), time.Minute)
				defer cancel()
				next.ServeHTTP(w, r.WithContext(ctx))
			})
		}
		var closed <-chan bool
		app := routeWith(t, deadline, func(c *frank.Ctx) error {
			start := time.Now()
			closed = closeNotify(c)
			select {
			case <-closed:
				if after := time.Since(start); after != time.Minute {
					t.Errorf("signaled after %v, want 1m", after)
				}
			case <-time.After(time.Hour):
				t.Error("no signal after the deadline")
			}
			return nil
		})
		app.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil))
		synctest.Wait()
		if n := signals(closed); n != 0 {
			t.Errorf("%d more signals after the first", n)
		}
	})
}

func TestCloseNotifyRequestEnds(t *testing.T) {
	for _, tc := range []struct {
		name    string
		context func(ctx context.Context, done chan struct{}) context.Context
		panics  bool
	}{
		{name: "context ends with the request"},
		{name: "context never ends", context: func(ctx context.Context, _ chan struct{}) context.Context { return context.WithoutCancel(ctx) }},
		{name: "context ends later", context: func(ctx context.Context, done chan struct{}) context.Context { return ownContext{ctx, done} }},
		{name: "panic", context: func(ctx context.Context, done chan struct{}) context.Context { return ownContext{ctx, done} }, panics: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				done := make(chan struct{})
				defer close(done)
				const requests = 100
				var channels []<-chan bool
				app := oneRoute(t, func(c *frank.Ctx) error {
					for range 10 {
						closeNotify(c)
					}
					channels = append(channels, closeNotify(c))
					if tc.panics {
						panic(http.ErrAbortHandler)
					}
					return nil
				})
				before := runtime.NumGoroutine()
				for range requests {
					func() {
						defer func() { _ = recover() }()
						ctx, cancel := context.WithCancel(context.Background())
						defer cancel()
						if tc.context != nil {
							ctx = tc.context(ctx, done)
						}
						app.ServeHTTP(httptest.NewRecorder(), httptest.NewRequestWithContext(ctx, http.MethodGet, "/", nil))
					}()
				}
				synctest.Wait()

				after := runtime.NumGoroutine()
				for i := 0; i < 1_000_000 && after > before; i++ {
					runtime.Gosched()
					after = runtime.NumGoroutine()
				}
				if after > before {
					t.Errorf("%d goroutines before the requests, %d after", before, after)
				}
				if len(channels) != requests {
					t.Fatalf("%d channels, want %d", len(channels), requests)
				}
				for i, closed := range channels {
					if n := signals(closed); n != 1 {
						t.Fatalf("request %d ended with %d signals, want 1", i, n)
					}
				}
			})
		})
	}
}

func TestAbortHandler(t *testing.T) {
	for _, major := range []int{1, 2} {
		for _, flush := range []bool{false, true} {
			for how, wrap := range map[string]func(http.Handler) http.Handler{"direct": plain, "mounted": mounted(t)} {
				t.Run(fmt.Sprintf("HTTP%d/flushed=%v/%s", major, flush, how), func(t *testing.T) {
					serve := func(logs *bytes.Buffer, end func() error) (reply, error) {
						return fetch(t, wrap(oneRoute(t, func(c *frank.Ctx) error {
							if _, err := io.WriteString(c.Response, "partial"); err != nil {
								return err
							}
							if flush {
								if err := http.NewResponseController(c.Response).Flush(); err != nil {
									t.Errorf("flush: %v", err)
								}
							}
							return end()
						}, logTo(logs))), major, http.MethodGet)
					}
					var logs bytes.Buffer
					if got, err := serve(&logs, func() error { panic(http.ErrAbortHandler) }); err == nil {
						t.Errorf("after the panic the client got a complete response: %+v", got)
					}
					if logs.Len() > 0 {
						t.Errorf("Frank logged the panic: %s", logs.String())
					}
					if got, err := serve(&logs, func() error { return errPrivate }); err != nil || got.Status != 200 || got.Body != "partial" {
						t.Errorf("after the error the client got %+v, %v; want the partial page", got, err)
					}
				})
			}
		}
	}
}

func TestMiddlewareReadsAppDuringBuild(t *testing.T) {
	for name, read := range map[string]func(*frank.App) error{
		"Routes": func(app *frank.App) error { _, err := app.Routes(); return err },
		"Path":   func(app *frank.App) error { _, err := app.Path("home", nil); return err },
	} {
		t.Run(name, func(t *testing.T) {
			app, err := frank.New()
			if err != nil {
				t.Fatal(err)
			}
			var during error
			if err := errors.Join(app.Use(func(next http.Handler) http.Handler {
				during = read(app)
				return next
			}), app.Get("/", ok, frank.Name("home"))); err != nil {
				t.Fatal(err)
			}
			built := make(chan error, 1)
			go func() { built <- app.Build() }()
			select {
			case err := <-built:
				if err != nil {
					t.Fatal(err)
				}
			case <-time.After(10 * time.Second):
				t.Fatal("Build deadlocked")
			}
			if code(during) != string(frank.StateGraphUnbuilt) {
				t.Errorf("during Build: %v, want graph_unbuilt", during)
			}
			if err := read(app); err != nil {
				t.Errorf("after Build: %v", err)
			}
		})
	}
}

func TestMiddlewareReturnsNil(t *testing.T) {
	returnsNil := func(http.Handler) http.Handler { return nil }
	returnsNilFunc := func(http.Handler) http.Handler { return http.HandlerFunc(nil) }
	wraps := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { next.ServeHTTP(w, r) })
	}
	for _, tc := range []struct {
		name              string
		app, group, route frank.Middleware
		want              []int
	}{
		{"outermost", returnsNil, plain, plain, []int{1}},
		{"outermost func", returnsNilFunc, plain, plain, []int{1}},
		{"wrapped", wraps, returnsNil, plain, []int{2}},
		{"wrapped func", wraps, wraps, returnsNilFunc, []int{3}},
		{"several", returnsNil, wraps, returnsNil, []int{1, 3}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			app, err := frank.New()
			if err != nil {
				t.Fatal(err)
			}
			group, err := app.Group("/g", frank.GroupMiddleware(tc.group))
			if err != nil {
				t.Fatal(err)
			}
			_, _, line, _ := runtime.Caller(0)
			routeErr := group.Get("/{x}", ok, frank.RouteMiddleware(tc.route))
			if err := errors.Join(routeErr, app.Use(tc.app)); err != nil {
				t.Fatal(err)
			}
			var build *frank.BuildError
			if err := app.Build(); !errors.As(err, &build) || len(build.Diagnostics) != len(tc.want) {
				t.Fatalf("Build = %v, want %d diagnostics", err, len(tc.want))
			}
			for i, position := range tc.want {
				got := build.Diagnostics[i]
				message := fmt.Sprintf(`middleware %d of 3 (App.Use first, then the group's, then the route's) for route "GET /g/{x}" returned a nil handler; make it return an http.Handler`, position)
				if got.Code != string(frank.DiagnosticNilMiddleware) || got.Message != message || filepath.Base(got.Source.File) != "response_test.go" || got.Source.Line != line+1 || got.Order != 0 {
					t.Errorf("diagnostic = %+v, want nil_middleware at line %d: %s", got, line+1, message)
				}
			}
			if _, err := app.Routes(); code(err) != string(frank.StateGraphUnbuilt) {
				t.Errorf("Routes = %v, want graph_unbuilt", err)
			}
		})
	}
	t.Run("other faults are still found", func(t *testing.T) {
		app, err := frank.New()
		if err != nil {
			t.Fatal(err)
		}
		if err := errors.Join(app.Get("/{x}", ok, frank.RouteMiddleware(returnsNil)), app.Get("/{y}", ok)); err != nil {
			t.Fatal(err)
		}
		var build *frank.BuildError
		if err := app.Build(); !errors.As(err, &build) || len(build.Diagnostics) != 2 ||
			build.Diagnostics[0].Code != string(frank.DiagnosticNilMiddleware) || build.Diagnostics[1].Code != string(frank.DiagnosticRouteConflict) {
			t.Errorf("Build = %v, want nil_middleware and route_conflict", err)
		}
	})
}

func TestOptionsAreFrozenByBuild(t *testing.T) {
	var before, after bytes.Buffer
	app, err := frank.New()
	if err != nil {
		t.Fatal(err)
	}

	if err := errors.Join(logTo(&before)(app), app.Get("/{$}", fail), app.Build()); err != nil {
		t.Fatal(err)
	}
	for name, option := range map[string]frank.Option{
		"WithLogger":       logTo(&after),
		"WithErrorHandler": frank.WithErrorHandler(sorryHandler),
	} {
		if err := option(app); code(err) != string(frank.StateGraphFrozen) {
			t.Errorf("%s after Build = %v, want graph_frozen", name, err)
		}
	}
	if got := rawResponse(t, app, http.MethodGet, "/"); got != unknownHead+unknownBody {
		t.Errorf("the response changed: %q", got)
	}
	if got := events(t, &before); len(got) != 1 || after.Len() != 0 {
		t.Errorf("events: %v in the first logger, %q in the second", got, after.String())
	}
}
