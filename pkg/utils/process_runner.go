package utils

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"sync"
	"time"
)

// ProcessRunner handles executing external commands and forwarding stdout/stderr to a callback.
type ProcessRunner struct {
	LogCallback func(string)
	// Timeout caps a single command. When unset, a generous default
	// (30 minutes) applies: a hung subprocess must fail the build,
	// not hang it forever. Set it lower only for commands known to be
	// quick; javac, R8 and the resolvers can legitimately take minutes.
	Timeout time.Duration
}

// defaultProcessTimeout is the cap applied when Timeout is unset.
const defaultProcessTimeout = 30 * time.Minute

// RunExecutable starts the specified executable with arguments and extra environment variables.
func (pr *ProcessRunner) RunExecutable(exe string, args []string, extraEnv []string) error {
	timeout := pr.Timeout
	if timeout <= 0 {
		timeout = defaultProcessTimeout
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, exe, args...)

	// Configure environment variables
	cmd.Env = os.Environ()
	cmd.Env = append(cmd.Env, extraEnv...)

	// Pipe output
	stdoutPipe, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	stderrPipe, err := cmd.StderrPipe()
	if err != nil {
		return err
	}

	if err := cmd.Start(); err != nil {
		return err
	}

	// Read output concurrently. cmd.Wait() only waits for the process to
	// exit, NOT for the pipes to drain — so wait for both readers to
	// finish too, or the last lines of output (often the actual error)
	// can be lost when the caller moves on.
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		pr.streamOutput(stdoutPipe)
	}()
	go func() {
		defer wg.Done()
		pr.streamOutput(stderrPipe)
	}()

	waitErr := cmd.Wait()
	wg.Wait()
	if ctx.Err() == context.DeadlineExceeded {
		return timeoutError(exe, timeout, waitErr)
	}
	return waitErr
}

// timeoutError builds the error for a command that hit its deadline.
// waitErr is the process's own exit error, which is nil when the
// process exited on its own right at the deadline — %w with a nil
// error prints "%!w(<nil>)", so it is only wrapped when non-nil.
func timeoutError(exe string, timeout time.Duration, waitErr error) error {
	if waitErr != nil {
		return fmt.Errorf("%s timed out after %s: %w", exe, timeout, waitErr)
	}
	return fmt.Errorf("%s timed out after %s", exe, timeout)
}

func (pr *ProcessRunner) streamOutput(r io.Reader) {
	scanner := bufio.NewScanner(r)
	// Compiler output lines can be very long (e.g. a full javac command);
	// the default 64 KB scanner limit would truncate them and log a stream
	// error instead. Allow lines up to 10 MB.
	scanner.Buffer(make([]byte, 1024*1024), 10*1024*1024)
	for scanner.Scan() {
		if pr.LogCallback != nil {
			pr.LogCallback(scanner.Text())
		}
	}
	err := scanner.Err()
	if err == nil {
		return
	}
	// A line longer than the cap stops the scanner — but the child may
	// still be writing. Drain the rest so it never blocks on a full
	// pipe (which would deadlock cmd.Wait), and say so once instead
	// of losing the tail silently.
	if errors.Is(err, bufio.ErrTooLong) {
		_, _ = io.Copy(io.Discard, r)
		if pr.LogCallback != nil {
			pr.LogCallback("Warning: an output line exceeded the 10 MB limit and was truncated.")
		}
		return
	}
	// A pipe closed by the child exiting (or by the timeout killing
	// it) is benign, not an error worth logging as one: it used to
	// print "Error reading stream: read |0: file already closed" in
	// otherwise successful builds.
	if errors.Is(err, io.ErrClosedPipe) || errors.Is(err, os.ErrClosed) {
		return
	}
	if pr.LogCallback != nil {
		pr.LogCallback("Error reading stream: " + err.Error())
	}
}
