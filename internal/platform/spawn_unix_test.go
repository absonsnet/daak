//go:build !windows

package platform

import (
	"errors"
	"os"
	"os/exec"
	"syscall"
	"testing"
	"time"
)

// TestStartAndReapHelperProcess is not a real test: it is the short-lived
// child process spawned by TestStartAndReapReapsChild (the standard Go
// helper-process pattern). It exits immediately.
func TestStartAndReapHelperProcess(t *testing.T) {
	if os.Getenv("DAAK_TEST_HELPER_PROCESS") != "1" {
		t.Skip("helper process only")
	}
	os.Exit(0)
}

// TestStartAndReapReapsChild proves a fire-and-forget child spawned through
// StartAndReap does not linger as a zombie: once it exits, its pid must stop
// existing (kill(pid, 0) reports ESRCH). A zombie would keep answering
// kill(pid, 0) successfully for as long as the parent lives.
func TestStartAndReapReapsChild(t *testing.T) {
	cmd := exec.Command(os.Args[0], "-test.run=TestStartAndReapHelperProcess")
	cmd.Env = append(os.Environ(), "DAAK_TEST_HELPER_PROCESS=1")
	if err := StartAndReap(cmd); err != nil {
		t.Fatalf("StartAndReap: %v", err)
	}
	pid := cmd.Process.Pid

	deadline := time.Now().Add(5 * time.Second)
	for {
		err := syscall.Kill(pid, 0)
		if errors.Is(err, syscall.ESRCH) {
			return // reaped: no zombie left behind
		}
		if time.Now().After(deadline) {
			t.Fatalf("child pid %d still exists 5s after exit (kill err=%v): zombie not reaped", pid, err)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// TestStartAndReapStartError proves a failed start still returns the error to
// the caller, exactly as cmd.Start did, so existing error handling (toasts,
// log lines) around the old Start calls is preserved.
func TestStartAndReapStartError(t *testing.T) {
	cmd := exec.Command("daak-no-such-binary-531")
	if err := StartAndReap(cmd); err == nil {
		t.Fatal("StartAndReap with a missing binary returned nil error")
	}
}
