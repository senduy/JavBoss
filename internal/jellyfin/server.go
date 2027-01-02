package jellyfin

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"javboss/internal/common/logging"
)

// ErrBindFailed indicates that binding the configured Jellyfin TCP port failed.
var ErrBindFailed = errors.New("jellyfin port bind failed")

// Manager owns the lifecycle of the optional Jellyfin-compatible HTTP listener.
type Manager struct {
	handler http.Handler
	listen  func(network, address string) (net.Listener, error)

	mu        sync.Mutex
	ctx       context.Context
	closed    bool
	cancelReq context.CancelFunc
	srv       *http.Server
	listener  net.Listener
	running   bool
	port      int
	lastError string
}

func NewManager(handler http.Handler) *Manager {
	return &Manager{
		handler: handler,
		listen:  net.Listen,
		port:    DefaultPort,
	}
}

// Start binds the Jellyfin listener if enabled; bind failures are recorded without aborting startup.
func (manager *Manager) Start(ctx context.Context, enabled bool, port int) {
	port = normalizePort(port)
	manager.mu.Lock()
	manager.ctx = ctx
	manager.port = port
	if ctx != nil && ctx.Err() != nil {
		manager.closed = true
		manager.mu.Unlock()
		return
	}
	if !enabled {
		manager.lastError = ""
		manager.mu.Unlock()
		return
	}
	if err := manager.startLocked(port); err != nil {
		manager.lastError = err.Error()
		logging.Error("jellyfin server start failed on port %d: %v", port, err)
	}
	manager.mu.Unlock()
}

// Update atomically starts, stops, or rebinds the Jellyfin listener and rolls back if save fails.
func (manager *Manager) Update(enabled bool, port int, save func() error) error {
	port = normalizePort(port)
	manager.mu.Lock()
	defer manager.mu.Unlock()

	if manager.closed || (manager.ctx != nil && manager.ctx.Err() != nil) {
		return http.ErrServerClosed
	}

	if !enabled {
		prevListener := manager.listener
		prevRunning := manager.running
		prevPort := manager.port
		if err := save(); err != nil {
			return err
		}
		manager.stopLocked()
		manager.port = port
		manager.lastError = ""
		if prevRunning && prevListener != nil {
			logging.Info("jellyfin server stopped (was port %d)", prevPort)
		}
		return nil
	}

	if manager.running && manager.port == port {
		if err := save(); err != nil {
			return err
		}
		manager.lastError = ""
		return nil
	}

	addr := fmt.Sprintf("0.0.0.0:%d", port)
	nextListener, err := manager.listen("tcp", addr)
	if err != nil {
		manager.lastError = err.Error()
		return fmt.Errorf("%w on %s: %w", ErrBindFailed, addr, err)
	}
	if err := save(); err != nil {
		_ = nextListener.Close()
		return err
	}

	manager.stopLocked()
	manager.serveLocked(nextListener, port)
	manager.lastError = ""
	return nil
}

// Close gracefully stops the running Jellyfin HTTP server.
func (manager *Manager) Close() {
	manager.mu.Lock()
	defer manager.mu.Unlock()
	manager.closed = true
	manager.stopLocked()
}

// Status reports whether the listener is active, its port, and the latest bind error.
func (manager *Manager) Status() (bool, int, string) {
	manager.mu.Lock()
	defer manager.mu.Unlock()
	return manager.running, normalizePort(manager.port), manager.lastError
}

func (manager *Manager) startLocked(port int) error {
	addr := fmt.Sprintf("0.0.0.0:%d", port)
	listener, err := manager.listen("tcp", addr)
	if err != nil {
		return fmt.Errorf("%w on %s: %w", ErrBindFailed, addr, err)
	}
	manager.serveLocked(listener, port)
	return nil
}

func (manager *Manager) serveLocked(listener net.Listener, port int) {
	parentCtx := manager.ctx
	if parentCtx == nil {
		parentCtx = context.Background()
	}
	reqCtx, cancelReq := context.WithCancel(parentCtx)
	srv := &http.Server{
		Addr:              listener.Addr().String(),
		Handler:           manager.handler,
		ReadHeaderTimeout: 10 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       120 * time.Second,
		BaseContext:       func(net.Listener) context.Context { return reqCtx },
	}
	manager.cancelReq = cancelReq
	manager.srv = srv
	manager.listener = listener
	manager.running = true
	manager.port = port
	logging.Info("jellyfin server listening on %s", listener.Addr().String())
	go func() {
		if err := srv.Serve(listener); err != nil && err != http.ErrServerClosed {
			manager.mu.Lock()
			if manager.srv == srv {
				manager.running = false
				manager.lastError = err.Error()
			}
			manager.mu.Unlock()
			logging.Error("jellyfin server serve error: %v", err)
		}
	}()
}

func (manager *Manager) stopLocked() {
	cancelReq := manager.cancelReq
	manager.cancelReq = nil
	if cancelReq != nil {
		cancelReq()
	}
	if manager.srv == nil {
		manager.running = false
		manager.listener = nil
		return
	}
	srv := manager.srv
	manager.srv = nil
	manager.listener = nil
	manager.running = false
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := srv.Shutdown(ctx); err != nil {
		_ = srv.Close()
	}
}

func normalizePort(port int) int {
	if port < 1 || port > 65535 {
		return DefaultPort
	}
	return port
}

// ParsePort parses a stored Jellyfin port string, defaulting to 8096.
func ParsePort(raw string) int {
	parsed, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil {
		return DefaultPort
	}
	return normalizePort(parsed)
}

// ParseEnabled parses a stored Jellyfin enable flag.
func ParseEnabled(raw string) bool {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "true", "1":
		return true
	default:
		return false
	}
}

// LANURLs returns sorted http://<ip>:<port> URLs for active IPv4 LAN interfaces, prioritizing private RFC1918 addresses.
func LANURLs(port int) []string {
	port = normalizePort(port)
	ifaces, err := net.Interfaces()
	if err != nil {
		return []string{}
	}
	seen := make(map[string]struct{})
	type candidate struct {
		ip      string
		private bool
	}
	var candidates []candidate
	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, addr := range addrs {
			var ip net.IP
			switch typed := addr.(type) {
			case *net.IPNet:
				ip = typed.IP
			case *net.IPAddr:
				ip = typed.IP
			}
			if ip == nil {
				continue
			}
			ip4 := ip.To4()
			if ip4 == nil || ip4.IsLoopback() || ip4.IsLinkLocalUnicast() || ip4.IsUnspecified() {
				continue
			}
			text := ip4.String()
			if _, exists := seen[text]; exists {
				continue
			}
			seen[text] = struct{}{}
			candidates = append(candidates, candidate{ip: text, private: ip4.IsPrivate()})
		}
	}
	sort.Slice(candidates, func(i, j int) bool {
		if candidates[i].private != candidates[j].private {
			return candidates[i].private
		}
		return candidates[i].ip < candidates[j].ip
	})
	urls := make([]string, len(candidates))
	for i, item := range candidates {
		urls[i] = fmt.Sprintf("http://%s:%d", item.ip, port)
	}
	return urls
}
