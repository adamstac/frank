package devcoord

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"frankgo.dev/frank/internal/buildidentity"
)

func TestIdentityFailureCombinedDecision(t *testing.T) {
	valid := buildidentity.Identity{Path: "frankgo.dev/frank", Version: "v1"}
	for _, test := range []struct {
		name      string
		cli       buildidentity.Identity
		cliErr    error
		target    buildidentity.Identity
		targetErr error
		code      Code
	}{
		{"CLI unavailable", buildidentity.Identity{}, buildidentity.ErrUnavailable, valid, nil, codeVersionUnavailable},
		{"target unavailable", valid, nil, buildidentity.Identity{}, buildidentity.ErrUnavailable, codeVersionUnavailable},
		{"both unavailable", buildidentity.Identity{}, buildidentity.ErrUnavailable, buildidentity.Identity{}, buildidentity.ErrUnavailable, codeVersionUnavailable},
		{"equal", valid, nil, valid, nil, ""},
		{"unequal", valid, nil, buildidentity.Identity{Path: "frankgo.dev/frank", Version: "v2"}, nil, codeVersionMismatch},
	} {
		t.Run(test.name, func(t *testing.T) {
			err := identityFailure(test.cli, test.cliErr, test.target, test.targetErr)
			if test.code == "" {
				if err != nil {
					t.Fatalf("error=%v", err)
				}
			} else if err == nil || err.Code != test.code {
				t.Fatalf("error=%#v want code=%q", err, test.code)
			}
		})
	}
}

func TestOwnedEnvironmentAndRandomFailure(t *testing.T) {
	env := ownedEnv([]string{"A=1", "FRANK_DEV_ADDR=bad", "FRANK_DEV_LISTENER_FD=9", "FRANK_DEV_READY_TOKEN=secret", "FRANK_DEV_VITE_URL=bad"}, map[string]string{"FRANK_DEV_ADDR": "addr", "FRANK_DEV_LISTENER_FD": "3", "FRANK_DEV_READY_TOKEN": "token", "FRANK_DEV_VITE_URL": "vite"})
	joined := strings.Join(env, "\n")
	for _, want := range []string{"A=1", "FRANK_DEV_ADDR=addr", "FRANK_DEV_LISTENER_FD=3", "FRANK_DEV_READY_TOKEN=token", "FRANK_DEV_VITE_URL=vite"} {
		if strings.Count(joined, want) != 1 {
			t.Fatalf("environment %q missing unique %q", joined, want)
		}
	}
	if strings.Contains(strings.Join(withoutEnv(env, "FRANK_DEV_LISTENER_FD"), "\n"), "FRANK_DEV_LISTENER_FD=") {
		t.Fatal("Vite environment retained listener marker")
	}
	if _, err := randomText(errorReader{}, 32); err == nil {
		t.Fatal("random failure accepted")
	}
}

type errorReader struct{}

func (errorReader) Read([]byte) (int, error) { return 0, errors.New("random unavailable") }

func TestSemanticServerProbeRejectsNearMatchRedirectAndOversize(t *testing.T) {
	token := strings.Repeat("x", 43)
	for name, handler := range map[string]http.HandlerFunc{
		"exact": func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/octet-stream")
			_, _ = io.WriteString(w, token)
		},
		"near": func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/octet-stream")
			_, _ = io.WriteString(w, token+"x")
		},
		"redirect": func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, "/other", http.StatusFound) },
	} {
		t.Run(name, func(t *testing.T) {
			s := httptest.NewServer(handler)
			defer s.Close()
			got := probeServer(context.Background(), s.URL, token)
			if got != (name == "exact") {
				t.Fatalf("probe=%v", got)
			}
		})
	}
}

func TestViteProbeRequiresExactBase(t *testing.T) {
	base := "/_frank/dev/current/"
	for name, body := range map[string]string{
		"exact":   `const base = "/_frank/dev/current/"; createHotContext(base); const protocol = "vite-hmr"`,
		"wrong":   `const base = "/_frank/dev/stale/"; createHotContext(base); const protocol = "vite-hmr"`,
		"generic": `const base = "/_frank/dev/current/"; console.log(base)`,
	} {
		t.Run(name, func(t *testing.T) {
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/javascript")
				_, _ = io.WriteString(w, body)
			}))
			defer s.Close()
			got := probeVite(context.Background(), s.URL, base)
			if got != (name == "exact") {
				t.Fatalf("probe=%v", got)
			}
		})
	}
}

func TestReadinessProbesUseOnlyOrdinaryOutboundDial(t *testing.T) {
	const token = "abcdefghijklmnopqrstuvwxyz0123456789ABCDEFG"
	const base = "/_frank/dev/current/"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/ready" {
			w.Header().Set("Content-Type", "application/octet-stream")
			_, _ = io.WriteString(w, token)
			return
		}
		w.Header().Set("Content-Type", "application/javascript")
		_, _ = io.WriteString(w, `const base="/_frank/dev/current/"; createHotContext(base); const protocol="vite-hmr"`)
	}))
	defer server.Close()
	wantAddress := strings.TrimPrefix(server.URL, "http://")
	var dials []string
	dialer := &net.Dialer{}
	dial := func(ctx context.Context, network, address string) (net.Conn, error) {
		dials = append(dials, network+" "+address)
		return dialer.DialContext(ctx, network, address)
	}
	if !probeServerWithDial(context.Background(), server.URL+"/ready", token, dial) {
		t.Fatal("server probe failed through ordinary outbound dial")
	}
	if !probeViteWithDial(context.Background(), server.URL+base+"@vite/client", base, dial) {
		t.Fatal("Vite probe failed through ordinary outbound dial")
	}
	if len(dials) != 2 {
		t.Fatalf("probe dials=%v", dials)
	}
	for _, got := range dials {
		if got != "tcp "+wantAddress {
			t.Fatalf("probe dial=%q want ordinary outbound %q", got, "tcp "+wantAddress)
		}
	}
}
