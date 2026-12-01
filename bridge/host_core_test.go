package bridge

import (
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestHostCoreProcessHelper(t *testing.T) {
	if os.Getenv("GUI_FOR_CLASH_TEST_CORE_HELPER") != "1" {
		return
	}
	if os.Getenv("GUI_FOR_CLASH_TEST_CORE_MODE") == "crash" {
		if countPath := os.Getenv("GUI_FOR_CLASH_TEST_CORE_COUNT"); countPath != "" {
			file, err := os.OpenFile(countPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
			if err == nil {
				_, _ = fmt.Fprintln(file, "started")
				_ = file.Close()
			}
		}
		os.Exit(1)
	}
	for {
		time.Sleep(time.Second)
	}
}

func TestCoreRecoveryDelayIncreasesForEachAttempt(t *testing.T) {
	want := []time.Duration{time.Second, 2 * time.Second, 4 * time.Second}
	for attempt, delay := range want {
		if got := coreRecoveryDelay(attempt + 1); got != delay {
			t.Errorf("recovery delay for attempt %d = %s, want %s", attempt+1, got, delay)
		}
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
	binaryName := copyTestCoreBinary(t, coreDir)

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
			_ = core.process.Kill()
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

func TestTrayHostAdoptsAndStopsPersistedCore(t *testing.T) {
	originalEnv := Env
	dataDir := t.TempDir()
	Env.DataDir = dataDir
	defer func() { Env = originalEnv }()

	coreDir := filepath.Join(dataDir, "mihomo")
	if err := os.MkdirAll(coreDir, 0700); err != nil {
		t.Fatal(err)
	}
	binaryName := copyTestCoreBinary(t, coreDir)

	cmd := exec.Command(filepath.Join(coreDir, binaryName), "-test.run=^TestHostCoreProcessHelper$")
	SetCmdWindowHidden(cmd)
	cmd.Env = append(os.Environ(), "GUI_FOR_CLASH_TEST_CORE_HELPER=1")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	waited := false
	defer func() {
		_ = cmd.Process.Kill()
		if !waited {
			_ = cmd.Wait()
		}
	}()
	pidPath := filepath.Join(coreDir, "pid.txt")
	if err := os.WriteFile(pidPath, []byte(strconv.Itoa(cmd.Process.Pid)), 0600); err != nil {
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

	if err := state.adoptPersistedCore(); err != nil {
		t.Fatal(err)
	}
	running, pid := state.coreStatus()
	if !running || pid != cmd.Process.Pid {
		t.Fatalf("adopted core status = (%v, %d), want (true, %d)", running, pid, cmd.Process.Pid)
	}
	if err := state.stopCore(pid, 1); err != nil {
		t.Fatal(err)
	}
	_ = cmd.Wait()
	waited = true
	select {
	case notification := <-notifications:
		if notification.Action != "core-state" || notification.CoreRunning || notification.CorePID != pid {
			t.Fatalf("unexpected adopted core notification: %#v", notification)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Host did not notify GUI when the adopted core process exited")
	}
}

func TestTrayHostDoesNotAdoptUnrelatedProcess(t *testing.T) {
	dataDir := t.TempDir()
	coreDir := filepath.Join(dataDir, "mihomo")
	if err := os.MkdirAll(coreDir, 0700); err != nil {
		t.Fatal(err)
	}
	pidPath := filepath.Join(coreDir, "pid.txt")
	if err := os.WriteFile(pidPath, []byte(strconv.Itoa(os.Getpid())), 0600); err != nil {
		t.Fatal(err)
	}

	state := newTrayHostState(dataDir, trayHostConfig{GUIExitDelay: defaultGUIExitDelay})
	if err := state.adoptPersistedCore(); err == nil {
		t.Fatal("expected refusing to adopt an unrelated process")
	}
	if running, pid := state.coreStatus(); running || pid != 0 {
		t.Fatalf("unexpected managed core status after rejection: (%v, %d)", running, pid)
	}
	if _, err := os.Stat(pidPath); err != nil {
		t.Fatalf("unrelated PID record should be preserved: %v", err)
	}
}

func TestTrayHostAutomaticallyRetriesCoreCrashThreeTimes(t *testing.T) {
	originalEnv := Env
	dataDir := t.TempDir()
	Env.DataDir = dataDir
	defer func() { Env = originalEnv }()

	coreDir := filepath.Join(dataDir, "mihomo")
	if err := os.MkdirAll(coreDir, 0700); err != nil {
		t.Fatal(err)
	}
	binaryName := copyTestCoreBinary(t, coreDir)
	if err := os.WriteFile(filepath.Join(dataDir, "user.yaml"), []byte("autoRecoverKernel: true\n"), 0600); err != nil {
		t.Fatal(err)
	}

	state := newTrayHostState(dataDir, trayHostConfig{GUIExitDelay: defaultGUIExitDelay})
	state.recoveryDelay = func(int) time.Duration { return time.Millisecond }
	hostConn, guiConn := net.Pipe()
	defer hostConn.Close()
	defer guiConn.Close()
	state.registerGUI(hostConn)
	notifications := make(chan hostNotification, 16)
	go func() {
		decoder := json.NewDecoder(guiConn)
		encoder := json.NewEncoder(guiConn)
		for {
			var notification hostNotification
			if err := decoder.Decode(&notification); err != nil {
				return
			}
			_ = encoder.Encode(hostAcknowledgement{Version: hostProtocolVersion, OK: true})
			notifications <- notification
		}
	}()

	countPath := filepath.Join(dataDir, "core-start-count.txt")
	options := ExecOptions{
		PidFile: "data/mihomo/pid.txt",
		LogFile: "data/mihomo/mihomo.log",
		Env: map[string]string{
			"GUI_FOR_CLASH_TEST_CORE_HELPER": "1",
			"GUI_FOR_CLASH_TEST_CORE_MODE":   "crash",
			"GUI_FOR_CLASH_TEST_CORE_COUNT":  countPath,
		},
	}
	if _, err := state.startCore(
		"data/mihomo/"+binaryName,
		[]string{"-test.run=^TestHostCoreProcessHelper$"},
		options,
		"auto-recovery-test-exit",
	); err != nil {
		t.Fatal(err)
	}

	select {
	case notification := <-notifications:
		if notification.Action != "core-state" || notification.CoreRunning {
			t.Fatalf("unexpected notification before retries completed: %#v", notification)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Host did not begin recovery after the core crashed")
	}
	deadline := time.After(8 * time.Second)
	for {
		select {
		case notification := <-notifications:
			if notification.Action == "core-exit" {
				if notification.Event != "auto-recovery-test-exit" {
					t.Fatalf("unexpected terminal event: %#v", notification)
				}
				starts, err := os.ReadFile(countPath)
				if err != nil {
					t.Fatal(err)
				}
				if got := strings.Count(string(starts), "started\n"); got != coreRecoveryMaxAttempts+1 {
					t.Fatalf("core launched %d times, want initial launch plus %d retries", got, coreRecoveryMaxAttempts)
				}
				if running, pid := state.coreStatus(); running || pid != 0 {
					t.Fatalf("core should be stopped after exhausting retries, got (%v, %d)", running, pid)
				}
				return
			}
		case <-deadline:
			t.Fatal("Host did not finish the configured core recovery retries")
		}
	}
}

func TestTrayHostDoesNotRetryCoreCrashByDefault(t *testing.T) {
	originalEnv := Env
	dataDir := t.TempDir()
	Env.DataDir = dataDir
	defer func() { Env = originalEnv }()

	coreDir := filepath.Join(dataDir, "mihomo")
	if err := os.MkdirAll(coreDir, 0700); err != nil {
		t.Fatal(err)
	}
	binaryName := copyTestCoreBinary(t, coreDir)

	state := newTrayHostState(dataDir, trayHostConfig{GUIExitDelay: defaultGUIExitDelay})
	state.recoveryDelay = func(int) time.Duration { return time.Millisecond }
	hostConn, guiConn := net.Pipe()
	defer hostConn.Close()
	defer guiConn.Close()
	state.registerGUI(hostConn)
	notifications := make(chan hostNotification, 4)
	go func() {
		decoder := json.NewDecoder(guiConn)
		encoder := json.NewEncoder(guiConn)
		for {
			var notification hostNotification
			if err := decoder.Decode(&notification); err != nil {
				return
			}
			_ = encoder.Encode(hostAcknowledgement{Version: hostProtocolVersion, OK: true})
			notifications <- notification
		}
	}()

	countPath := filepath.Join(dataDir, "core-start-count.txt")
	options := ExecOptions{
		PidFile: "data/mihomo/pid.txt",
		LogFile: "data/mihomo/mihomo.log",
		Env: map[string]string{
			"GUI_FOR_CLASH_TEST_CORE_HELPER": "1",
			"GUI_FOR_CLASH_TEST_CORE_MODE":   "crash",
			"GUI_FOR_CLASH_TEST_CORE_COUNT":  countPath,
		},
	}
	if _, err := state.startCore(
		"data/mihomo/"+binaryName,
		[]string{"-test.run=^TestHostCoreProcessHelper$"},
		options,
		"auto-recovery-disabled-test-exit",
	); err != nil {
		t.Fatal(err)
	}

	deadline := time.After(5 * time.Second)
	for {
		select {
		case notification := <-notifications:
			if notification.Action != "core-exit" {
				continue
			}
			starts, err := os.ReadFile(countPath)
			if err != nil {
				t.Fatal(err)
			}
			if got := strings.Count(string(starts), "started\n"); got != 1 {
				t.Fatalf("core launched %d times with recovery disabled, want 1", got)
			}
			return
		case <-deadline:
			t.Fatal("Host did not report the crashed core")
		}
	}
}

func TestTrayHostGUIRegistrationReportsCoreState(t *testing.T) {
	state := newTrayHostState(t.TempDir(), trayHostConfig{GUIExitDelay: GUIExitDelay10Minutes})
	state.core = &managedCore{pid: 12345}
	hostConn, guiConn := net.Pipe()
	done := make(chan struct{})
	go func() {
		serveTrayHostConnection(hostConn, nil, nil, func() {}, state)
		close(done)
	}()
	defer guiConn.Close()
	if err := json.NewEncoder(guiConn).Encode(hostRequest{Version: hostProtocolVersion, Action: "gui-register"}); err != nil {
		t.Fatal(err)
	}
	var response hostResponse
	if err := json.NewDecoder(guiConn).Decode(&response); err != nil {
		t.Fatal(err)
	}
	if !response.OK || !response.CoreStateKnown || !response.CoreRunning || response.CorePID != 12345 {
		t.Fatalf("unexpected GUI registration state: %#v", response)
	}
	if response.GUIExitDelay != GUIExitDelay10Minutes {
		t.Fatalf("GUI exit delay = %q, want %q", response.GUIExitDelay, GUIExitDelay10Minutes)
	}
	var notification hostNotification
	if err := json.NewDecoder(guiConn).Decode(&notification); err != nil {
		t.Fatal(err)
	}
	if notification.Action != "core-state" || !notification.CoreRunning || notification.CorePID != 12345 {
		t.Fatalf("unexpected post-registration core state: %#v", notification)
	}
	if err := json.NewEncoder(guiConn).Encode(hostAcknowledgement{Version: hostProtocolVersion, OK: true}); err != nil {
		t.Fatal(err)
	}
	_ = guiConn.Close()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("Host did not close the GUI registration after disconnect")
	}
}

func TestTrayHostCoreStateQueryReportsManagedProcess(t *testing.T) {
	tests := []struct {
		name        string
		core        *managedCore
		wantRunning bool
		wantPID     int
	}{
		{name: "stopped"},
		{
			name:        "running",
			core:        &managedCore{pid: 12345},
			wantRunning: true,
			wantPID:     12345,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			state := newTrayHostState(t.TempDir(), trayHostConfig{GUIExitDelay: defaultGUIExitDelay})
			state.core = test.core
			hostConn, clientConn := net.Pipe()
			defer clientConn.Close()
			done := make(chan struct{})
			go func() {
				serveTrayHostConnection(hostConn, nil, nil, func() {}, state)
				close(done)
			}()
			if err := json.NewEncoder(clientConn).Encode(hostRequest{
				Version: hostProtocolVersion,
				Action:  "get-core-state",
			}); err != nil {
				t.Fatal(err)
			}
			var response hostResponse
			if err := json.NewDecoder(clientConn).Decode(&response); err != nil {
				t.Fatal(err)
			}
			<-done
			if !response.OK || !response.CoreStateKnown ||
				response.CoreRunning != test.wantRunning || response.CorePID != test.wantPID {
				t.Fatalf("unexpected core state response: %#v", response)
			}
		})
	}
}

func copyTestCoreBinary(t *testing.T, coreDir string) string {
	t.Helper()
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
	if err := os.WriteFile(filepath.Join(coreDir, binaryName), binaryBytes, 0700); err != nil {
		t.Fatal(err)
	}
	return binaryName
}
