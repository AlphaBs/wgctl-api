package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	defaultSocketPath     = "/run/wgctl/wgctl.sock"
	defaultInterfaceName  = "wg1"
	defaultSystemdService = "wg-quick@wg1.service"
)

type config struct {
	SocketPath     string
	InterfaceName  string
	SystemdService string
	PeerPublicKey  string
}

type operation struct {
	Action string    `json:"action"`
	Time   time.Time `json:"time"`
}

type daemon struct {
	mu            sync.RWMutex
	lastOperation *operation
	systemctl     systemctlRunner
	wg            wgRunner
	now           func() time.Time
	cfg           config
}

type systemctlRunner interface {
	Run(ctx context.Context, args ...string) ([]byte, error)
}

type realSystemctl struct{}

func (realSystemctl) Run(ctx context.Context, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "systemctl", args...)
	return cmd.CombinedOutput()
}

type wgRunner interface {
	Run(ctx context.Context, args ...string) ([]byte, error)
}

type realWG struct{}

func (realWG) Run(ctx context.Context, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "wg", args...)
	return cmd.CombinedOutput()
}

type endpointRequest struct {
	Endpoint string `json:"endpoint"`
}

func main() {
	if err := run(); err != nil {
		log.Fatal(err)
	}
}

func run() error {
	cfg := loadConfig(os.Getenv)
	logConfig(cfg)

	socketDir := filepath.Dir(cfg.SocketPath)
	if err := os.MkdirAll(socketDir, 0o750); err != nil {
		return fmt.Errorf("create socket dir: %w", err)
	}
	if err := os.Remove(cfg.SocketPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("remove stale socket: %w", err)
	}

	listener, err := net.Listen("unix", cfg.SocketPath)
	if err != nil {
		return fmt.Errorf("listen on unix socket: %w", err)
	}
	defer listener.Close()

	if err := os.Chmod(cfg.SocketPath, 0o660); err != nil {
		return fmt.Errorf("chmod socket: %w", err)
	}

	d := &daemon{
		systemctl: realSystemctl{},
		wg:        realWG{},
		now:       func() time.Time { return time.Now().UTC() },
		cfg:       cfg,
	}
	server := &http.Server{Handler: d}

	shutdownDone := make(chan struct{})
	go func() {
		signals := make(chan os.Signal, 1)
		signal.Notify(signals, os.Interrupt, syscall.SIGTERM)
		<-signals

		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := server.Shutdown(ctx); err != nil {
			log.Printf("shutdown failed: %v", err)
		}
		close(shutdownDone)
	}()

	log.Printf("wgctl daemon listening on %s", cfg.SocketPath)
	err = server.Serve(listener)
	if err != nil && !errors.Is(err, http.ErrServerClosed) {
		return fmt.Errorf("serve: %w", err)
	}
	<-shutdownDone
	_ = os.Remove(cfg.SocketPath)
	return nil
}

func loadConfig(getenv func(string) string) config {
	cfg := config{
		SocketPath:     envOrDefault(getenv, "WGCTL_SOCKET_PATH", defaultSocketPath),
		InterfaceName:  envOrDefault(getenv, "WGCTL_INTERFACE", defaultInterfaceName),
		SystemdService: envOrDefault(getenv, "WGCTL_SYSTEMD_SERVICE", defaultSystemdService),
		PeerPublicKey:  strings.TrimSpace(getenv("WGCTL_PEER_PUBLIC_KEY")),
	}
	return cfg
}

func envOrDefault(getenv func(string) string, key, fallback string) string {
	value := strings.TrimSpace(getenv(key))
	if value == "" {
		return fallback
	}
	return value
}

func logConfig(cfg config) {
	log.Printf("WGCTL_SOCKET_PATH=%s", cfg.SocketPath)
	log.Printf("WGCTL_INTERFACE=%s", cfg.InterfaceName)
	log.Printf("WGCTL_SYSTEMD_SERVICE=%s", cfg.SystemdService)
	if cfg.PeerPublicKey != "" {
		log.Printf("WGCTL_PEER_PUBLIC_KEY=configured")
	}
}

func (d *daemon) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")

	if r.URL.RawQuery != "" {
		writeError(w, http.StatusBadRequest, "query parameters are not allowed")
		return
	}
	switch {
	case r.Method == http.MethodPost && r.URL.Path == d.interfacePath("up"):
		if rejectBody(w, r) {
			return
		}
		d.handleAction(w, r, "up")
	case r.Method == http.MethodPost && r.URL.Path == d.interfacePath("down"):
		if rejectBody(w, r) {
			return
		}
		d.handleAction(w, r, "down")
	case r.Method == http.MethodPost && r.URL.Path == d.interfacePath("endpoint"):
		d.handleEndpoint(w, r)
	case r.Method == http.MethodGet && r.URL.Path == d.interfacePath("status"):
		if rejectBody(w, r) {
			return
		}
		d.handleStatus(w, r)
	default:
		writeError(w, http.StatusNotFound, "endpoint is not allowed")
	}
}

func (d *daemon) handleAction(w http.ResponseWriter, r *http.Request, action string) {
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()

	args := []string{actionSystemctlVerb(action), d.cfg.SystemdService}
	if _, err := d.systemctl.Run(ctx, args...); err != nil {
		writeError(w, http.StatusInternalServerError, "systemctl "+action+" failed")
		return
	}

	op := &operation{Action: action, Time: d.now()}
	d.mu.Lock()
	d.lastOperation = op
	d.mu.Unlock()

	writeJSON(w, http.StatusOK, map[string]any{
		"ok":             true,
		"interface":      d.cfg.InterfaceName,
		"systemdService": d.cfg.SystemdService,
		"lastOperation":  op,
	})
}

func (d *daemon) handleEndpoint(w http.ResponseWriter, r *http.Request) {
	req, err := parseEndpointRequest(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := validateEndpoint(req.Endpoint); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := validatePeerPublicKey(d.cfg.PeerPublicKey); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()

	args := []string{"set", d.cfg.InterfaceName, "peer", d.cfg.PeerPublicKey, "endpoint", req.Endpoint}
	if _, err := d.wg.Run(ctx, args...); err != nil {
		writeError(w, http.StatusInternalServerError, "wg endpoint set failed")
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"ok":        true,
		"interface": d.cfg.InterfaceName,
		"endpoint":  req.Endpoint,
	})
}

func (d *daemon) handleStatus(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()

	output, err := d.systemctl.Run(ctx, "is-active", d.cfg.SystemdService)
	activeState := strings.TrimSpace(string(output))
	if activeState == "" {
		activeState = "unknown"
	}
	if err != nil && activeState == "unknown" {
		writeError(w, http.StatusInternalServerError, "systemctl status failed")
		return
	}

	d.mu.RLock()
	lastOperation := d.lastOperation
	d.mu.RUnlock()

	endpoint, err := d.currentEndpoint(ctx)
	if err != nil {
		log.Printf("read endpoint failed: %v", err)
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"interface":      d.cfg.InterfaceName,
		"systemdService": d.cfg.SystemdService,
		"activeState":    activeState,
		"endpoint":       endpoint,
		"lastOperation":  lastOperation,
	})
}

func (d *daemon) interfacePath(action string) string {
	return "/" + d.cfg.InterfaceName + "/" + action
}

func actionSystemctlVerb(action string) string {
	if action == "up" {
		return "start"
	}
	return "stop"
}

func (d *daemon) currentEndpoint(ctx context.Context) (*string, error) {
	if d.cfg.PeerPublicKey == "" {
		return nil, nil
	}
	output, err := d.wg.Run(ctx, "show", d.cfg.InterfaceName, "endpoints")
	if err != nil {
		return nil, err
	}
	endpoint := parsePeerEndpoint(string(output), d.cfg.PeerPublicKey)
	if endpoint == "" || endpoint == "(none)" {
		return nil, nil
	}
	return &endpoint, nil
}

func parsePeerEndpoint(output, peerPublicKey string) string {
	for _, line := range strings.Split(output, "\n") {
		fields := strings.Fields(line)
		if len(fields) != 2 {
			continue
		}
		if fields[0] == peerPublicKey {
			return fields[1]
		}
	}
	return ""
}

func parseEndpointRequest(r *http.Request) (endpointRequest, error) {
	if r.Body == nil {
		return endpointRequest{}, errors.New("request body is required")
	}
	defer r.Body.Close()

	var req endpointRequest
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	err := decoder.Decode(&req)
	if errors.Is(err, io.EOF) {
		return endpointRequest{}, errors.New("request body is required")
	}
	if err != nil {
		return endpointRequest{}, errors.New("invalid request body")
	}
	if decoder.Decode(&struct{}{}) != io.EOF {
		return endpointRequest{}, errors.New("invalid request body")
	}
	req.Endpoint = strings.TrimSpace(req.Endpoint)
	if req.Endpoint == "" {
		return endpointRequest{}, errors.New("endpoint is required")
	}
	return req, nil
}

func validateEndpoint(endpoint string) error {
	host, portValue, err := net.SplitHostPort(endpoint)
	if err != nil || host == "" || portValue == "" {
		return errors.New("endpoint must be host:port")
	}
	port, err := strconv.Atoi(portValue)
	if err != nil || port < 1 || port > 65535 {
		return errors.New("endpoint port must be between 1 and 65535")
	}
	for _, r := range host {
		if r <= 0x20 || r == 0x7f || strings.ContainsRune(`/\`, r) {
			return errors.New("endpoint host contains invalid characters")
		}
	}
	return nil
}

func validatePeerPublicKey(key string) error {
	if key == "" {
		return errors.New("WGCTL_PEER_PUBLIC_KEY is required when endpoint is set")
	}
	decoded, err := base64.StdEncoding.DecodeString(key)
	if err != nil || len(decoded) != 32 {
		return errors.New("WGCTL_PEER_PUBLIC_KEY must be a WireGuard public key")
	}
	return nil
}

func rejectBody(w http.ResponseWriter, r *http.Request) bool {
	if bodyHasData(r.Body) {
		writeError(w, http.StatusBadRequest, "request body is not allowed")
		return true
	}
	return false
}

func bodyHasData(body io.ReadCloser) bool {
	if body == nil {
		return false
	}
	defer body.Close()

	var one [1]byte
	n, _ := body.Read(one[:])
	return n > 0
}

func writeError(w http.ResponseWriter, status int, message string) {
	writeJSON(w, status, map[string]any{
		"error": message,
	})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(v); err != nil {
		log.Printf("write response failed: %v", err)
	}
}
