package vite

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"runtime"
	"sync"
	"testing"

	"frankgo.dev/frank"
)

var encodings = []string{"gzip", "identity"}

func twoLargeAssets(t *testing.T) (*Assets, map[string]string) {
	t.Helper()
	assets, err := NewProduction(fixtures, "testdata/two-large/dist")
	if err != nil {
		t.Fatal(err)
	}
	files := map[string]string{}
	for _, name := range []string{"one.js", "two.js"} {
		data, err := fixtures.ReadFile("testdata/two-large/dist/assets/" + name)
		if err != nil {
			t.Fatal(err)
		}
		files[name] = string(data)
	}
	return assets, files
}

func largeRequest(w http.ResponseWriter, method, name, encoding string) *frank.Ctx {
	request := httptest.NewRequest(method, "/assets/"+name, nil)
	request.SetPathValue("path", name)
	request.Header.Set("Accept-Encoding", encoding)
	return &frank.Ctx{Response: w, Request: request}
}

type bodyLog struct {
	*httptest.ResponseRecorder
	sizes  []int
	failAt int
	kept   []byte
}

func (w *bodyLog) Write(p []byte) (int, error) {
	w.sizes = append(w.sizes, len(p))
	if len(w.sizes) == w.failAt {
		w.kept = p
		return 0, io.ErrClosedPipe
	}
	return w.ResponseRecorder.Write(p)
}

func TestLargeAssetsKeepTheirWrites(t *testing.T) {
	assets, files := twoLargeAssets(t)
	for _, encoding := range encodings {
		for name, want := range map[string]string{"one.js": "[32768 32768 4464]", "two.js": "[32768 7232]"} {
			writer := &bodyLog{ResponseRecorder: httptest.NewRecorder()}
			if err := assets.Handler()(largeRequest(writer, http.MethodGet, name, encoding)); err != nil {
				t.Fatal(err)
			}
			if got := fmt.Sprint(writer.sizes); got != want || writer.Body.String() != files[name] {
				t.Errorf("%s with %s: writes %s, want %s; %d bytes", name, encoding, got, want, writer.Body.Len())
			}
		}
	}
}

func TestFailedWriteKeepsItsBytes(t *testing.T) {
	assets, files := twoLargeAssets(t)
	for _, encoding := range encodings {
		for range 20 {
			writer := &bodyLog{ResponseRecorder: httptest.NewRecorder(), failAt: 1}
			if err := assets.Handler()(largeRequest(writer, http.MethodGet, "one.js", encoding)); !errors.Is(err, io.ErrClosedPipe) {
				t.Fatalf("error = %v, want %v", err, io.ErrClosedPipe)
			}
			if err := assets.Handler()(largeRequest(httptest.NewRecorder(), http.MethodGet, "two.js", encoding)); err != nil {
				t.Fatal(err)
			}
			if string(writer.kept) != files["one.js"][:32768] {
				t.Fatalf("%s: another response overwrote bytes that a failed write still held", encoding)
			}
		}
	}
}

func TestConcurrentAssetsStaySeparate(t *testing.T) {
	assets, files := twoLargeAssets(t)
	app, err := frank.New()
	if err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(app.Get(AssetPattern, assets.Handler()), app.Build()); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewUnstartedServer(app)
	server.EnableHTTP2 = true
	server.StartTLS()
	defer server.Close()
	var group sync.WaitGroup
	for name, want := range files {
		for i := range 8 {
			group.Go(func() {
				for range 10 {
					request, err := http.NewRequest(http.MethodGet, server.URL+"/assets/"+name, nil)
					if err != nil {
						t.Error(err)
						return
					}
					request.Header.Set("Accept-Encoding", encodings[i%2])
					response, err := server.Client().Do(request)
					if err != nil {
						t.Error(err)
						return
					}
					body, err := io.ReadAll(response.Body)
					if err := errors.Join(err, response.Body.Close()); err != nil || response.ProtoMajor != 2 || string(body) != want {
						t.Errorf("%s over %s: %d bytes, error %v", name, response.Proto, len(body), err)
					}
				}
			})
		}
	}
	group.Wait()
}

type nullWriter struct{ header http.Header }

func (w nullWriter) Header() http.Header       { return w.header }
func (nullWriter) WriteHeader(int)             {}
func (nullWriter) Write(p []byte) (int, error) { return len(p), nil }

func TestAssetsReuseTheirBuffer(t *testing.T) {
	assets, _ := twoLargeAssets(t)
	for _, encoding := range encodings {
		ctx := largeRequest(nullWriter{http.Header{}}, http.MethodGet, "one.js", encoding)
		const requests = 400
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		for range requests {
			if err := assets.Handler()(ctx); err != nil {
				t.Fatal(err)
			}
		}
		runtime.ReadMemStats(&after)

		if perRequest := (after.TotalAlloc - before.TotalAlloc) / requests; perRequest > copyBufferSize/2 {
			t.Errorf("%s: %d bytes allocated for each request", encoding, perRequest)
		}
	}
}

type heldWriter struct {
	nullWriter
	largest int
}

func (w *heldWriter) Write(p []byte) (int, error) {
	w.largest = max(w.largest, cap(p))
	return len(p), nil
}

func TestShortRangeGetsASmallBuffer(t *testing.T) {
	assets, _ := twoLargeAssets(t)
	writer := &heldWriter{nullWriter: nullWriter{http.Header{}}}
	ctx := largeRequest(writer, http.MethodGet, "one.js", "identity")
	ctx.Request.Header.Set("Range", "bytes=0-99")
	if err := assets.Handler()(ctx); err != nil {
		t.Fatal(err)
	}
	if writer.largest != 100 {
		t.Errorf("a 100-byte range held a buffer of %d bytes", writer.largest)
	}
}
