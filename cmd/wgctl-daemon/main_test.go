package main

import (
	"context"
	"encoding/base64"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestUpUsesFixedSystemctlStartAndRecordsLastOperation(t *testing.T) {
	fake := &fakeSystemctl{}
	d := testDaemon(fake)
	d.now = func() time.Time { return time.Date(2026, 5, 26, 12, 34, 56, 0, time.UTC) }

	req := httptest.NewRequest(http.MethodPost, "/wg1/up", nil)
	res := httptest.NewRecorder()

	d.ServeHTTP(res, req)

	if res.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", res.Code, res.Body.String())
	}
	assertCalls(t, fake.Calls(), [][]string{{"start", defaultSystemdService}})
	if !strings.Contains(res.Body.String(), `"action":"up"`) {
		t.Fatalf("response did not include last up operation: %s", res.Body.String())
	}
}

func TestDownUsesFixedSystemctlStop(t *testing.T) {
	fake := &fakeSystemctl{}
	d := testDaemon(fake)

	req := httptest.NewRequest(http.MethodPost, "/wg1/down", nil)
	res := httptest.NewRecorder()

	d.ServeHTTP(res, req)

	if res.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", res.Code, res.Body.String())
	}
	assertCalls(t, fake.Calls(), [][]string{{"stop", defaultSystemdService}})
}

func TestFailedActionDoesNotUpdateLastOperation(t *testing.T) {
	fake := &fakeSystemctl{err: errors.New("boom")}
	d := testDaemon(fake)

	req := httptest.NewRequest(http.MethodPost, "/wg1/up", nil)
	res := httptest.NewRecorder()

	d.ServeHTTP(res, req)

	if res.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, body = %s", res.Code, res.Body.String())
	}
	if d.lastOperation != nil {
		t.Fatalf("lastOperation was updated on failure: %#v", d.lastOperation)
	}
}

func TestStatusReturnsSystemdStateAndLastOperation(t *testing.T) {
	fake := &fakeSystemctl{out: []byte("active\n")}
	d := testDaemon(fake)
	d.lastOperation = &operation{
		Action: "down",
		Time:   time.Date(2026, 5, 26, 12, 34, 56, 0, time.UTC),
	}

	req := httptest.NewRequest(http.MethodGet, "/wg1/status", nil)
	res := httptest.NewRecorder()

	d.ServeHTTP(res, req)

	if res.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", res.Code, res.Body.String())
	}
	assertCalls(t, fake.Calls(), [][]string{{"is-active", defaultSystemdService}})
	for _, want := range []string{`"activeState":"active"`, `"action":"down"`} {
		if !strings.Contains(res.Body.String(), want) {
			t.Fatalf("response missing %s: %s", want, res.Body.String())
		}
	}
}

func TestStatusReturnsCurrentEndpointForConfiguredPeer(t *testing.T) {
	peerKey := validPeerPublicKey()
	systemctl := &fakeSystemctl{out: []byte("active\n")}
	wg := &fakeWG{out: []byte("other-key\t192.0.2.10:51820\n" + peerKey + "\tvpn.example.com:51820\n")}
	d := testDaemon(systemctl)
	d.wg = wg
	d.cfg.PeerPublicKey = peerKey

	req := httptest.NewRequest(http.MethodGet, "/wg1/status", nil)
	res := httptest.NewRecorder()

	d.ServeHTTP(res, req)

	if res.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", res.Code, res.Body.String())
	}
	assertCalls(t, systemctl.Calls(), [][]string{{"is-active", defaultSystemdService}})
	assertCalls(t, wg.Calls(), [][]string{{"show", "wg1", "endpoints"}})
	if !strings.Contains(res.Body.String(), `"endpoint":"vpn.example.com:51820"`) {
		t.Fatalf("response missing endpoint: %s", res.Body.String())
	}
}

func TestStatusReturnsNullEndpointWhenPeerIsNotConfigured(t *testing.T) {
	systemctl := &fakeSystemctl{out: []byte("inactive\n")}
	wg := &fakeWG{}
	d := testDaemon(systemctl)
	d.wg = wg

	req := httptest.NewRequest(http.MethodGet, "/wg1/status", nil)
	res := httptest.NewRecorder()

	d.ServeHTTP(res, req)

	if res.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", res.Code, res.Body.String())
	}
	assertCalls(t, wg.Calls(), nil)
	if !strings.Contains(res.Body.String(), `"endpoint":null`) {
		t.Fatalf("response missing null endpoint: %s", res.Body.String())
	}
}

func TestEndpointSetsPeerEndpoint(t *testing.T) {
	systemctl := &fakeSystemctl{}
	wg := &fakeWG{}
	d := testDaemon(systemctl)
	d.wg = wg
	d.cfg.PeerPublicKey = validPeerPublicKey()

	req := httptest.NewRequest(http.MethodPost, "/wg1/endpoint", strings.NewReader(`{"endpoint":"vpn.example.com:51820"}`))
	res := httptest.NewRecorder()

	d.ServeHTTP(res, req)

	if res.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", res.Code, res.Body.String())
	}
	assertCalls(t, systemctl.Calls(), nil)
	assertCalls(t, wg.Calls(), [][]string{{"set", "wg1", "peer", d.cfg.PeerPublicKey, "endpoint", "vpn.example.com:51820"}})
	if !strings.Contains(res.Body.String(), `"endpoint":"vpn.example.com:51820"`) {
		t.Fatalf("response missing endpoint: %s", res.Body.String())
	}
	if d.lastOperation != nil {
		t.Fatalf("lastOperation was updated by endpoint: %#v", d.lastOperation)
	}
}

func TestEndpointRequiresConfiguredPeerPublicKey(t *testing.T) {
	d := testDaemon(&fakeSystemctl{})
	d.wg = &fakeWG{}

	req := httptest.NewRequest(http.MethodPost, "/wg1/endpoint", strings.NewReader(`{"endpoint":"vpn.example.com:51820"}`))
	res := httptest.NewRecorder()

	d.ServeHTTP(res, req)

	if res.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, body = %s", res.Code, res.Body.String())
	}
}

func TestEndpointRejectsInvalidRequest(t *testing.T) {
	tests := []struct {
		name string
		body string
	}{
		{name: "empty", body: ""},
		{name: "unknown field", body: `{"endpoint":"vpn.example.com:51820","peer":"x"}`},
		{name: "missing endpoint", body: `{}`},
		{name: "invalid endpoint", body: `{"endpoint":"vpn.example.com"}`},
		{name: "invalid port", body: `{"endpoint":"vpn.example.com:99999"}`},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			d := testDaemon(&fakeSystemctl{})
			d.wg = &fakeWG{}
			d.cfg.PeerPublicKey = validPeerPublicKey()
			req := httptest.NewRequest(http.MethodPost, "/wg1/endpoint", strings.NewReader(tt.body))
			res := httptest.NewRecorder()

			d.ServeHTTP(res, req)

			if res.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, body = %s", res.Code, res.Body.String())
			}
		})
	}
}

func TestRejectsQueryBodyAndUnknownEndpoints(t *testing.T) {
	tests := []struct {
		name   string
		method string
		target string
		body   string
	}{
		{name: "query", method: http.MethodGet, target: "/wg1/status?x=1"},
		{name: "body", method: http.MethodPost, target: "/wg1/up", body: "{}"},
		{name: "unknown", method: http.MethodPost, target: "/wg2/up"},
		{name: "wrong method", method: http.MethodGet, target: "/wg1/up"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			d := testDaemon(&fakeSystemctl{})
			req := httptest.NewRequest(tt.method, tt.target, strings.NewReader(tt.body))
			res := httptest.NewRecorder()

			d.ServeHTTP(res, req)

			if res.Code < 400 {
				t.Fatalf("status = %d, body = %s", res.Code, res.Body.String())
			}
		})
	}
}

func TestLoadConfigUsesEnvironmentOverrides(t *testing.T) {
	values := map[string]string{
		"WGCTL_SOCKET_PATH":     "/tmp/wgctl-test.sock",
		"WGCTL_INTERFACE":       "wg-test",
		"WGCTL_SYSTEMD_SERVICE": "wg-quick@wg-test.service",
		"WGCTL_PEER_PUBLIC_KEY": validPeerPublicKey(),
	}

	cfg := loadConfig(func(key string) string {
		return values[key]
	})

	if cfg.SocketPath != "/tmp/wgctl-test.sock" {
		t.Fatalf("SocketPath = %q", cfg.SocketPath)
	}
	if cfg.InterfaceName != "wg-test" {
		t.Fatalf("InterfaceName = %q", cfg.InterfaceName)
	}
	if cfg.SystemdService != "wg-quick@wg-test.service" {
		t.Fatalf("SystemdService = %q", cfg.SystemdService)
	}
	if cfg.PeerPublicKey != values["WGCTL_PEER_PUBLIC_KEY"] {
		t.Fatalf("PeerPublicKey = %q", cfg.PeerPublicKey)
	}
}

func TestCustomInterfaceChangesAllowedEndpointAndSystemdService(t *testing.T) {
	fake := &fakeSystemctl{}
	d := testDaemon(fake)
	d.cfg.InterfaceName = "wg-test"
	d.cfg.SystemdService = "wg-quick@wg-test.service"

	req := httptest.NewRequest(http.MethodPost, "/wg-test/up", nil)
	res := httptest.NewRecorder()

	d.ServeHTTP(res, req)

	if res.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", res.Code, res.Body.String())
	}
	assertCalls(t, fake.Calls(), [][]string{{"start", "wg-quick@wg-test.service"}})
}

func assertCalls(t *testing.T, got, want [][]string) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("calls = %#v, want %#v", got, want)
	}
	for i := range want {
		if strings.Join(got[i], "\x00") != strings.Join(want[i], "\x00") {
			t.Fatalf("calls = %#v, want %#v", got, want)
		}
	}
}

func validPeerPublicKey() string {
	return base64.StdEncoding.EncodeToString(make([]byte, 32))
}

type fakeSystemctl struct {
	mu    sync.Mutex
	calls [][]string
	out   []byte
	err   error
}

func testDaemon(runner systemctlRunner) *daemon {
	return &daemon{
		systemctl: runner,
		wg:        &fakeWG{},
		now:       func() time.Time { return time.Now().UTC() },
		cfg: config{
			SocketPath:     defaultSocketPath,
			InterfaceName:  defaultInterfaceName,
			SystemdService: defaultSystemdService,
		},
	}
}

func (f *fakeSystemctl) Run(ctx context.Context, args ...string) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	copied := append([]string(nil), args...)
	f.calls = append(f.calls, copied)
	return append([]byte(nil), f.out...), f.err
}

func (f *fakeSystemctl) Calls() [][]string {
	return copyCalls(&f.mu, &f.calls)
}

type fakeWG struct {
	mu    sync.Mutex
	calls [][]string
	out   []byte
	err   error
}

func (f *fakeWG) Run(ctx context.Context, args ...string) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	copied := append([]string(nil), args...)
	f.calls = append(f.calls, copied)
	return append([]byte(nil), f.out...), f.err
}

func (f *fakeWG) Calls() [][]string {
	return copyCalls(&f.mu, &f.calls)
}

func copyCalls(mu *sync.Mutex, calls *[][]string) [][]string {
	mu.Lock()
	defer mu.Unlock()
	copied := make([][]string, len(*calls))
	for i := range *calls {
		copied[i] = append([]string(nil), (*calls)[i]...)
	}
	return copied
}
