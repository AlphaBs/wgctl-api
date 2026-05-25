package main

import (
	"context"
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
}

type operation struct {
	Action string    `json:"action"`
	Time   time.Time `json:"time"`
}

type daemon struct {
	mu            sync.RWMutex
	lastOperation *operation
	systemctl     systemctlRunner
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
}

func (d *daemon) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")

	if r.URL.RawQuery != "" {
		writeError(w, http.StatusBadRequest, "query parameters are not allowed")
		return
	}
	if bodyHasData(r.Body) {
		writeError(w, http.StatusBadRequest, "request body is not allowed")
		return
	}

	switch {
	case r.Method == http.MethodPost && r.URL.Path == d.interfacePath("up"):
		d.handleAction(w, r, "up")
	case r.Method == http.MethodPost && r.URL.Path == d.interfacePath("down"):
		d.handleAction(w, r, "down")
	case r.Method == http.MethodGet && r.URL.Path == d.interfacePath("status"):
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

	writeJSON(w, http.StatusOK, map[string]any{
		"interface":      d.cfg.InterfaceName,
		"systemdService": d.cfg.SystemdService,
		"activeState":    activeState,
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
