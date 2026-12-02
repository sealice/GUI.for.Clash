//go:build darwin || linux

package bridge

import (
	"context"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

func trayHostPaths(dataDir, instanceID string) (string, string, error) {
	cacheDir, err := os.UserCacheDir()
	if err != nil {
		return "", "", fmt.Errorf("resolve user cache directory: %w", err)
	}
	hostDir := filepath.Join(cacheDir, "GUI.for.Clash", "host")
	if err := os.MkdirAll(hostDir, 0700); err != nil {
		return "", "", fmt.Errorf("create tray host directory: %w", err)
	}
	if err := os.Chmod(hostDir, 0700); err != nil {
		return "", "", fmt.Errorf("secure tray host directory: %w", err)
	}
	name := hostEndpointName(dataDir, instanceID)
	return filepath.Join(hostDir, name+".sock"), filepath.Join(hostDir, name+".lock"), nil
}

func listenTrayHost(dataDir, instanceID string) (net.Listener, func(), error) {
	socketPath, lockPath, err := trayHostPaths(dataDir, instanceID)
	if err != nil {
		return nil, nil, err
	}
	lockFile, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, nil, fmt.Errorf("open tray host lock: %w", err)
	}
	if err := lockFile.Chmod(0600); err != nil {
		_ = lockFile.Close()
		return nil, nil, fmt.Errorf("secure tray host lock: %w", err)
	}
	if err := syscall.Flock(int(lockFile.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = lockFile.Close()
		return nil, nil, fmt.Errorf("tray host already owns this data directory: %w", err)
	}

	if err := os.Remove(socketPath); err != nil && !os.IsNotExist(err) {
		_ = syscall.Flock(int(lockFile.Fd()), syscall.LOCK_UN)
		_ = lockFile.Close()
		return nil, nil, fmt.Errorf("remove stale tray host socket: %w", err)
	}
	listener, err := net.Listen("unix", socketPath)
	if err != nil {
		_ = syscall.Flock(int(lockFile.Fd()), syscall.LOCK_UN)
		_ = lockFile.Close()
		return nil, nil, fmt.Errorf("listen on tray host socket: %w", err)
	}
	if err := os.Chmod(socketPath, 0600); err != nil {
		_ = listener.Close()
		_ = os.Remove(socketPath)
		_ = syscall.Flock(int(lockFile.Fd()), syscall.LOCK_UN)
		_ = lockFile.Close()
		return nil, nil, fmt.Errorf("secure tray host socket: %w", err)
	}

	release := func() {
		_ = listener.Close()
		_ = os.Remove(socketPath)
		_ = syscall.Flock(int(lockFile.Fd()), syscall.LOCK_UN)
		_ = lockFile.Close()
	}
	return listener, release, nil
}

func dialTrayHost(ctx context.Context, dataDir, instanceID string) (net.Conn, error) {
	socketPath, _, err := trayHostPaths(dataDir, instanceID)
	if err != nil {
		return nil, err
	}
	dialer := net.Dialer{Timeout: 5 * time.Second}
	return dialer.DialContext(ctx, "unix", socketPath)
}

func taskbarThemedTrayIconPath(path string, useSystemTheme bool) (string, error) {
	return path, nil
}

func watchTaskbarTheme(stop <-chan struct{}, shouldWatch func() bool, onChange func()) {}
