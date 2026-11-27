//go:build windows

package bridge

import (
	"context"
	"errors"
	"fmt"
	"net"
	"time"

	"github.com/Microsoft/go-winio"
	"golang.org/x/sys/windows"
)

func trayHostPipeName(dataDir, instanceID string) string {
	return `\\.\pipe\GUI.for.Clash-` + hostEndpointName(dataDir, instanceID)
}

func listenTrayHost(dataDir, instanceID string) (net.Listener, func(), error) {
	mutexName, err := windows.UTF16PtrFromString(`Local\GUI.for.Clash-` + hostEndpointName(dataDir, instanceID))
	if err != nil {
		return nil, nil, fmt.Errorf("create tray host mutex name: %w", err)
	}
	mutex, err := windows.CreateMutex(nil, false, mutexName)
	if errors.Is(err, windows.ERROR_ALREADY_EXISTS) {
		_ = windows.CloseHandle(mutex)
		return nil, nil, fmt.Errorf("tray host already owns this data directory")
	}
	if err != nil {
		return nil, nil, fmt.Errorf("create tray host mutex: %w", err)
	}

	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		_ = windows.CloseHandle(mutex)
		return nil, nil, fmt.Errorf("get current user SID: %w", err)
	}
	sid := user.User.Sid.String()
	listener, err := winio.ListenPipe(trayHostPipeName(dataDir, instanceID), &winio.PipeConfig{
		SecurityDescriptor: "D:P(A;;GA;;;" + sid + ")",
	})
	if err != nil {
		_ = windows.CloseHandle(mutex)
		return nil, nil, err
	}
	return listener, func() {
		_ = listener.Close()
		_ = windows.CloseHandle(mutex)
	}, nil
}

func dialTrayHost(ctx context.Context, dataDir, instanceID string) (net.Conn, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return winio.DialPipeContext(ctx, trayHostPipeName(dataDir, instanceID))
}
