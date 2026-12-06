package mojaloop

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os/exec"
	"slices"
	"strings"
)

const maxOperationLog = 64 * 1024
const maxLogLine = 4096

type operationLoggerKey struct{}

// Stream output from commands whose normal output is intended for operators.
// Other commands return data such as kubeconfig credentials, values, or API JSON.
func loggableCommand(program string, args []string) bool {
	if program == "sudo" && len(args) >= 3 && args[0] == "-n" && args[1] == "--" {
		program, args = args[2], args[3:]
	}
	switch program {
	case "apt-get", "install", "systemctl":
		return true
	case "env":
		return slices.Contains(args, "apt-get") || slices.Contains(args, "INSTALL_K3S_VERSION="+k3sVersion)
	case "helm":
		if len(args) >= 4 && args[0] == "--kubeconfig" && args[2] == "--kube-context" {
			args = args[4:]
		}
		return len(args) > 0 && (args[0] == "install" || args[0] == "upgrade" || args[0] == "uninstall")
	case "kubectl":
		return len(args) >= 6 && args[0] == "--kubeconfig" && args[5] == "wait"
	default:
		return false
	}
}

func commandWithLogs(cmd *exec.Cmd, program string, logLine func(string)) ([]byte, error) {
	var output bytes.Buffer
	var errorsShown strings.Builder
	stdout := commandLines{emit: logLine}
	stderr := commandLines{emit: func(line string) {
		logLine(line)
		if errorsShown.Len() < 1600 {
			remaining := 1600 - errorsShown.Len()
			errorsShown.WriteString(line[:min(remaining, len(line))])
			errorsShown.WriteByte('\n')
		}
	}}
	cmd.Stdout = io.MultiWriter(&output, &stdout)
	cmd.Stderr = &stderr
	err := cmd.Run()
	stdout.flush()
	stderr.flush()
	if err != nil {
		if message := strings.TrimSpace(errorsShown.String()); message != "" {
			return nil, fmt.Errorf("%s: %s", program, message)
		}
		return nil, fmt.Errorf("%s: %w", program, err)
	}
	return output.Bytes(), nil
}

type commandLines struct {
	emit    func(string)
	pending []byte
	clipped bool
}

func (l *commandLines) Write(p []byte) (int, error) {
	length := len(p)
	for len(p) > 0 {
		line, rest, done := bytes.Cut(p, []byte{'\n'})
		keep := min(len(line), maxLogLine-len(l.pending))
		l.pending = append(l.pending, line[:keep]...)
		l.clipped = l.clipped || keep != len(line)
		if done {
			l.flush()
		}
		p = rest
	}
	return length, nil
}

func (l *commandLines) flush() {
	line := strings.TrimSuffix(string(l.pending), "\r")
	if l.clipped {
		line += " …"
	}
	l.pending = l.pending[:0]
	l.clipped = false
	if strings.TrimSpace(line) != "" {
		l.emit(line)
	}
}

// The caller must hold the dashboard mutex when mutating a running operation.
func (o *operation) appendLog(line string) {
	o.Log += line + "\n"
	if len(o.Log) > maxOperationLog {
		tail := o.Log[len(o.Log)-maxOperationLog:]
		if i := strings.IndexByte(tail, '\n'); i >= 0 {
			tail = tail[i+1:]
		}
		o.Log = strings.Clone(tail)
		o.LogTruncated = true
	}
}

func operationLogger(ctx context.Context) func(string) {
	logLine, _ := ctx.Value(operationLoggerKey{}).(func(string))
	return logLine
}
