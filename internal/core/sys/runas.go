package sys

import (
	"context"
	"os"
	"os/exec"
	"os/signal"
	"os/user"
	"strconv"
	"syscall"
)

// userPath is the PATH of a command run as another account.
const userPath = "/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"

// UserEnv is the whole environment of a command run as the account name:
// nothing of the caller's is passed on.
func UserEnv(name, home string) []string {
	return []string{"PATH=" + userPath, "HOME=" + home, "USER=" + name}
}

// asAccount makes cmd run as account, with no group but its primary one.
func asAccount(cmd *exec.Cmd, c Cmd, account *user.User) error {
	uid, err := strconv.ParseUint(account.Uid, 10, 32)
	if err != nil {
		return err
	}
	gid, err := strconv.ParseUint(account.Gid, 10, 32)
	if err != nil {
		return err
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{
		Credential: &syscall.Credential{Uid: uint32(uid), Gid: uint32(gid), Groups: []uint32{uint32(gid)}},
		// A process on root's terminal can push keystrokes into its shell.
		Setsid: true,
	}
	if c.Env == nil {
		cmd.Env = UserEnv(c.User, account.HomeDir)
	}
	// The account may not be able to read where meow was started.
	if c.Dir == "" {
		cmd.Dir = "/"
	}
	return nil
}

// runDetached is cmd.Run in a new session. The terminal's signals do not reach
// it there, so they are passed on, and what the command leaves running in its
// group is killed: root goes on to work on files the account can change.
func runDetached(cmd *exec.Cmd) error {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Setsid = true
	killGroup := func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.Cancel = killGroup

	sigs := make(chan os.Signal, 1)
	for _, s := range []os.Signal{os.Interrupt, syscall.SIGTERM, syscall.SIGHUP} {
		if !signal.Ignored(s) { // nohup
			signal.Notify(sigs, s)
		}
	}
	defer signal.Stop(sigs)
	if err := cmd.Start(); err != nil {
		return err
	}
	done, interrupted := make(chan struct{}), make(chan bool, 1)
	go func() {
		select {
		case <-sigs:
			_ = killGroup()
			interrupted <- true
		case <-done:
			interrupted <- false
		}
	}()
	err := cmd.Wait()
	close(done)
	stopped := <-interrupted
	_ = killGroup() // usually nothing is left
	if stopped {
		return context.Canceled
	}
	return err
}
