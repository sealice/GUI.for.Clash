//go:build windows

package bridge

import "os/exec"

func StartDetachedProcess(path string, args []string) error {
	cmd, err := StartManagedProcess(path, args)
	if err != nil {
		return err
	}
	go cmd.Wait()
	return nil
}

func StartManagedProcess(path string, args []string) (*exec.Cmd, error) {
	cmd := exec.Command(path, args...)
	SetCmdWindowHidden(cmd)
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	return cmd, nil
}
