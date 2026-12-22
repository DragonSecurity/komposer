package compose

import (
	"context"
	"os/exec"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestConsoleCmd(t *testing.T) {
	r := &Runner{Docker: "/usr/bin/docker"}
	cmd := r.ConsoleCmd("komposer-blog-web-1", []string{"TERM=xterm-256color"}, "sh", "-c", "x; touch /tmp/pwned")
	want := []string{"/usr/bin/docker", "exec", "-i", "-t", "-e", "TERM=xterm-256color", "komposer-blog-web-1", "sh", "-c", "x; touch /tmp/pwned"}
	if !slices.Equal(cmd.Args, want) {
		t.Errorf("args = %q, want %q", cmd.Args, want)
	}
}

func TestMissingShell(t *testing.T) {
	for out, want := range map[string]bool{
		`OCI runtime exec failed: exec failed: unable to start container process: exec: "sh": executable file not found in $PATH: unknown`: true,
		`OCI runtime exec failed: exec failed: unable to start container process: exec: "sh": stat sh: no such file or directory`:          true,
		`Error response from daemon: container 4f2a is not running`:                                                                        false,
		`exec: "psql": executable file not found in $PATH`:                                                                                 false,
	} {
		if got := missingShell(out); got != want {
			t.Errorf("missingShell(%q) = %v, want %v", out, got, want)
		}
	}
}

func TestReapRefuses(t *testing.T) {
	r := &Runner{Docker: "false"}
	if _, err := r.Reap(context.Background(), "c", 1, "HUP"); err == nil {
		t.Error("reaped session 1, the container's own")
	}
	if _, err := r.Reap(context.Background(), "c", 42, "TERM; rm -rf /"); err == nil {
		t.Error("accepted an arbitrary signal")
	}
}

// TestReapScript runs the script a container runs, against a real session on
// this host. It needs /proc, so it runs on Linux only.
func TestReapScript(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("needs /proc")
	}
	// A session leader with a background job and a foreground child, like a
	// shell running `sleep 300 &` and then `sleep 301`.
	leader := exec.Command("sh", "-c", "sleep 300 & sleep 301; wait")
	leader.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := leader.Start(); err != nil {
		t.Fatal(err)
	}
	sid := leader.Process.Pid
	exited := make(chan struct{})
	go func() { _ = leader.Wait(); close(exited) }()
	time.Sleep(300 * time.Millisecond)

	// An unrelated process in another session must survive.
	bystander := exec.Command("sleep", "302")
	bystander.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := bystander.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = bystander.Process.Kill(); _ = bystander.Wait() }()

	out, err := exec.Command("sh", "-c", reapScript, "sh", strconv.Itoa(sid), "HUP").Output()
	if err != nil {
		t.Fatal(err)
	}
	if n, _ := strconv.Atoi(strings.TrimSpace(string(out))); n != 3 {
		t.Errorf("signalled %s processes, want 3 (sh and both sleeps)", out)
	}
	select {
	case <-exited:
	case <-time.After(5 * time.Second):
		t.Fatal("the session leader survived")
	}
	time.Sleep(200 * time.Millisecond)
	if out, _ := exec.Command("sh", "-c", reapScript, "sh", strconv.Itoa(sid), "KILL").Output(); strings.TrimSpace(string(out)) != "0" {
		t.Errorf("after HUP, %s processes were left in the session", out)
	}
	if err := bystander.Process.Signal(syscall.Signal(0)); err != nil {
		t.Errorf("a process in another session was signalled: %v", err)
	}
}
