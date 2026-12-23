// Package host runs commands and reads files in the node's root filesystem, which the agent sees at a mount point
// (/host in the DaemonSet). Commands run chrooted there, so they're the host's own apt, dnf and rpm, with its own
// configuration, never the container's.
package host

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
)

// Host is the node's root filesystem, and the commands in it.
type Host interface {
	// Run runs a command in the host's root. err is set only when it couldn't run at all, or was killed; a non-zero
	// exit is the caller's to judge, with Output.Err for its message.
	Run(ctx context.Context, name string, args ...string) (Output, error)
	// Exists says whether a path in the host's root exists.
	Exists(path string) bool
	// ModTimes matches a glob pattern in the host's root and returns the modification times of what it finds.
	ModTimes(pattern string) ([]int64, error)
}

// Output is what a command printed, and how it exited.
type Output struct {
	Stdout, Stderr string
	Exit           int
}

// Err describes a non-zero exit: the command, its status and the last line of what it printed on stderr.
func (o Output) Err(what string) error {
	msg := strings.TrimSpace(o.Stderr)
	if i := strings.LastIndex(msg, "\n"); i >= 0 {
		msg = msg[i+1:]
	}
	if msg == "" {
		return fmt.Errorf("%s exited %d", what, o.Exit)
	}
	return fmt.Errorf("%s exited %d: %s", what, o.Exit, msg)
}

// Root is a Host at a directory: "/" for the machine the agent runs on, "/host" in the DaemonSet.
type Root string

var env = []string{"PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin", "LANG=C", "LC_ALL=C"}

func (r Root) Run(ctx context.Context, name string, args ...string) (Output, error) {
	// Look the command up in the host's root: exec would look in the container's. An absolute path skips exec's own
	// lookup, and the child resolves it after its chroot.
	path, err := r.lookPath(name)
	if err != nil {
		return Output{Exit: -1}, err
	}
	cmd := exec.CommandContext(ctx, path, args...)
	cmd.Args[0] = name
	cmd.Env = env
	cmd.Dir = "/"
	if string(r) != "/" {
		cmd.SysProcAttr = &syscall.SysProcAttr{Chroot: string(r)}
	}
	var out, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &stderr
	err = cmd.Run()
	var exit *exec.ExitError
	o := Output{Stdout: out.String(), Stderr: stderr.String()}
	if errors.As(err, &exit) && exit.ExitCode() >= 0 {
		o.Exit = exit.ExitCode()
		return o, nil
	}
	if err != nil {
		o.Exit = -1
		return o, fmt.Errorf("%s: %w: %s", name, err, bytes.TrimSpace(stderr.Bytes()))
	}
	return o, nil
}

func (r Root) lookPath(name string) (string, error) {
	if filepath.IsAbs(name) {
		return name, nil
	}
	for _, dir := range []string{"/usr/local/sbin", "/usr/local/bin", "/usr/sbin", "/usr/bin", "/sbin", "/bin"} {
		if fi, err := os.Stat(filepath.Join(string(r), dir, name)); err == nil && fi.Mode().IsRegular() {
			return filepath.Join(dir, name), nil
		}
	}
	return "", fmt.Errorf("%s: not found in the host's root (%s)", name, string(r))
}

func (r Root) Exists(path string) bool {
	_, err := os.Lstat(filepath.Join(string(r), path))
	return err == nil
}

func (r Root) ModTimes(pattern string) ([]int64, error) {
	matches, err := filepath.Glob(filepath.Join(string(r), pattern))
	if err != nil {
		return nil, err
	}
	var times []int64
	for _, m := range matches {
		if fi, err := os.Stat(m); err == nil {
			times = append(times, fi.ModTime().Unix())
		}
	}
	return times, nil
}
