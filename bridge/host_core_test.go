package bridge

import (
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"testing"
	"time"
)

func TestHostCoreProcessHelper(t *testing.T) {
	if os.Getenv("GUI_FOR_CLASH_TEST_CORE_HELPER") != "1" {
		return
	}
	for {
		time.Sleep(time.Second)
	}
}

func TestTrayHostStartsAndStopsManagedCore(t *testing.T) {
	originalEnv := Env
	dataDir := t.TempDir()
	Env.DataDir = dataDir
	defer func() { Env = originalEnv }()

	coreDir := filepath.Join(dataDir, "mihomo")
	if err := os.MkdirAll(coreDir, 0700); err != nil {
		t.Fatal(err)
	}
	testBinary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	binaryBytes, err := os.ReadFile(testBinary)
	if err != nil {
		t.Fatal(err)
	}
	binaryName := "mihomo"
	if runtime.GOOS == "windows" {
		binaryName += ".exe"
	}
	corePath := filepath.Join(coreDir, binaryName)
	if err := os.WriteFile(corePath, binaryBytes, 0700); err != nil {
		t.Fatal(err)
	}

	state := newTrayHostState(dataDir, trayHostConfig{GUIExitDelay: defaultGUIExitDelay})
	hostConn, guiConn := net.Pipe()
	defer hostConn.Close()
	defer guiConn.Close()
	state.registerGUI(hostConn)
	notifications := make(chan hostNotification, 1)
	go func() {
		var notification hostNotification
		if err := json.NewDecoder(guiConn).Decode(&notification); err != nil {
			return
		}
		_ = json.NewEncoder(guiConn).Encode(hostAcknowledgement{Version: hostProtocolVersion, OK: true})
		notifications <- notification
	}()
	options := ExecOptions{
		PidFile: "data/mihomo/pid.txt",
		LogFile: "data/mihomo/mihomo.log",
		Env:     map[string]string{"GUI_FOR_CLASH_TEST_CORE_HELPER": "1"},
	}
	pid, err := state.startCore(
		"data/mihomo/"+binaryName,
		[]string{"-test.run=^TestHostCoreProcessHelper$"},
		options,
		"core-exit-test",
	)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		state.coreMu.Lock()
		core := state.core
		state.coreMu.Unlock()
		if core != nil {
			_ = core.cmd.Process.Kill()
		}
	}()

	if pid <= 0 {
		t.Fatalf("invalid core PID %d", pid)
	}
	pidData, err := os.ReadFile(filepath.Join(coreDir, "pid.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if got := string(pidData); got != strconv.Itoa(pid) {
		t.Fatalf("PID file contains %q, want %d", got, pid)
	}
	if _, err := os.Stat(filepath.Join(coreDir, "mihomo.log")); err != nil {
		t.Fatalf("core log file was not created: %v", err)
	}

	if err := state.stopCore(pid, 1); err != nil {
		t.Fatal(err)
	}
	pidPath := filepath.Join(coreDir, "pid.txt")
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(pidPath); os.IsNotExist(err) {
			select {
			case notification := <-notifications:
				if notification.Action != "core-exit" || notification.Event != "core-exit-test" {
					t.Fatalf("unexpected core exit notification: %#v", notification)
				}
				return
			case <-time.After(3 * time.Second):
				t.Fatal("Host did not notify GUI when the core process exited")
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("Host did not remove the core PID file after stopping the process")
}
