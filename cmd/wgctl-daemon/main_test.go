package main

import (
	"context"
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

type fakeSystemctl struct {
	mu    sync.Mutex
	calls [][]string
	out   []byte
	err   error
}

func testDaemon(runner systemctlRunner) *daemon {
	return &daemon{
		systemctl: runner,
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
	f.mu.Lock()
	defer f.mu.Unlock()
	calls := make([][]string, len(f.calls))
	for i := range f.calls {
		calls[i] = append([]string(nil), f.calls[i]...)
	}
	return calls
}
