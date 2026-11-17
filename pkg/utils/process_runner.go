package utils

import (
	"bufio"
	"io"
	"os"
	"os/exec"
)

// ProcessRunner handles executing external commands and forwarding stdout/stderr to a callback.
type ProcessRunner struct {
	LogCallback func(string)
}

// RunExecutable starts the specified executable with arguments and extra environment variables.
func (pr *ProcessRunner) RunExecutable(exe string, args []string, extraEnv []string) error {
	cmd := exec.Command(exe, args...)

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

	// Read output concurrently
	go pr.streamOutput(stdoutPipe)
	go pr.streamOutput(stderrPipe)

	return cmd.Wait()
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
	if err := scanner.Err(); err != nil && pr.LogCallback != nil {
		pr.LogCallback("Error reading stream: " + err.Error())
	}
}
