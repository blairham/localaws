// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package lambda

import (
	"archive/zip"
	"bytes"
	"context"
	"embed"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
)

// Spec is what an Executor needs to start an execution environment.
type Spec struct {
	Env       map[string]string
	Function  string
	Region    string
	Runtime   string
	Handler   string
	API       string
	Endpoint  string
	LogStream string
	Code      []byte
	Memory    int
}

// Process is a running execution environment.
type Process interface {
	Wait() error // blocks until the environment stops
	Kill()       // stops it at once
}

// Executor starts execution environments. Implementations decide where
// a function runs: as a process here, or as a pod in the cluster.
type Executor interface {
	// Listen makes the listener for one environment's Runtime API, where
	// that environment can reach it.
	Listen() (net.Listener, error)
	// Start starts an environment whose runtime polls spec.API, writing
	// the runtime's output to out.
	Start(spec Spec, out io.Writer) (Process, error)
	// Close releases what the executor holds; environments are stopped
	// by their pools first.
	Close() error
}

func context0() context.Context { return context.Background() }

//go:embed bootstrap
var bootstraps embed.FS

// ProcessExecutor runs functions as child processes of localaws: a
// provided runtime's bootstrap from the package, or Node.js and Python
// through localaws's own runtime clients and the interpreters on PATH.
type ProcessExecutor struct {
	onceErr error
	dir     string
	once    sync.Once
}

// NewProcessExecutor returns an executor that runs functions on this machine.
func NewProcessExecutor() *ProcessExecutor { return &ProcessExecutor{} }

// Listen listens on loopback: the runtimes run on this machine.
func (x *ProcessExecutor) Listen() (net.Listener, error) { return listenLoopback() }

// Close removes the runtime clients it wrote out.
func (x *ProcessExecutor) Close() error {
	if x.dir != "" {
		return os.RemoveAll(x.dir)
	}
	return nil
}

// clients writes the embedded runtime clients to a directory, once.
func (x *ProcessExecutor) clients() (string, error) {
	x.once.Do(func() {
		dir, err := os.MkdirTemp("", "localaws-lambda-runtime-")
		if err != nil {
			x.onceErr = err
			return
		}
		for _, name := range []string{"node.mjs", "python.py"} {
			b, err := bootstraps.ReadFile("bootstrap/" + name)
			if err == nil {
				err = os.WriteFile(filepath.Join(dir, name), b, 0o600)
			}
			if err != nil {
				x.onceErr = err
				return
			}
		}
		x.dir = dir
	})
	return x.dir, x.onceErr
}

// command is the runtime process for a function's runtime.
func (x *ProcessExecutor) command(runtime, task string) (*exec.Cmd, error) {
	switch {
	case strings.HasPrefix(runtime, "provided"):
		boot := filepath.Join(task, "bootstrap")
		if _, err := os.Stat(boot); err != nil {
			return nil, errors.New("the package has no bootstrap file at its root, which a provided runtime runs")
		}
		// Zip tools often drop the execute bit, and a bootstrap must have it.
		if err := os.Chmod(boot, 0o700); err != nil { //nolint:gosec // an executable, owner only
			return nil, err
		}
		return exec.CommandContext(context0(), boot), nil //nolint:gosec // running the function is the point
	case strings.HasPrefix(runtime, "nodejs"):
		dir, err := x.clients()
		if err != nil {
			return nil, err
		}
		node, err := exec.LookPath("node")
		if err != nil {
			return nil, fmt.Errorf("localaws runs %s functions with the node on this machine's PATH, and found none", runtime)
		}
		return exec.CommandContext(context0(), node, filepath.Join(dir, "node.mjs")), nil //nolint:gosec // as above
	case strings.HasPrefix(runtime, "python"):
		dir, err := x.clients()
		if err != nil {
			return nil, err
		}
		py, err := exec.LookPath("python3")
		if err != nil {
			if py, err = exec.LookPath("python"); err != nil {
				return nil, fmt.Errorf(
					"localaws runs %s functions with the python3 on this machine's PATH, and found none",
					runtime,
				)
			}
		}
		return exec.CommandContext(context0(), py, filepath.Join(dir, "python.py")), nil //nolint:gosec // as above
	}
	return nil, fmt.Errorf("runtime %s has no executor", runtime)
}

// Start unpacks the package into a directory of its own and runs the
// function's runtime there, in a process group of its own.
func (x *ProcessExecutor) Start(spec Spec, out io.Writer) (Process, error) {
	root, err := os.MkdirTemp("", "localaws-lambda-"+spec.Function+"-")
	if err != nil {
		return nil, err
	}
	task, tmp := filepath.Join(root, "task"), filepath.Join(root, "tmp")
	if err = unzip(spec.Code, task); err != nil {
		_ = os.RemoveAll(root) //nolint:errcheck // best effort
		return nil, err
	}
	if err = os.MkdirAll(tmp, 0o700); err != nil {
		_ = os.RemoveAll(root) //nolint:errcheck // best effort
		return nil, err
	}
	cmd, err := x.command(spec.Runtime, task)
	if err != nil {
		_ = os.RemoveAll(root) //nolint:errcheck // best effort
		return nil, &startError{err}
	}
	cmd.Dir, cmd.Stdout, cmd.Stderr = task, out, out
	cmd.Env = environment(spec, task, tmp)
	isolate(cmd)
	if err := cmd.Start(); err != nil {
		_ = os.RemoveAll(root) //nolint:errcheck // best effort
		return nil, &startError{err}
	}
	return &process{cmd: cmd, root: root}, nil
}

// startError is a function that could not start: the caller's problem to
// fix (a missing interpreter, a package without a bootstrap), reported as
// Lambda reports an unusable function.
type startError struct{ err error }

func (e *startError) Error() string { return e.err.Error() }

// environment is a function's environment: the host's, minus its AWS
// settings, then the function's variables, then what Lambda sets.
func environment(spec Spec, task, tmp string) []string {
	var env []string
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "AWS_") && !strings.HasPrefix(kv, "_HANDLER=") {
			env = append(env, kv)
		}
	}
	env = append(env, lambdaEnv(spec, task, task)...)
	return append(env, "TMPDIR="+tmp, "PYTHONUNBUFFERED=1")
}

// lambdaEnv is what Lambda puts in a function's environment: the
// function's own variables, then the ones Lambda sets, which win.
func lambdaEnv(spec Spec, task, runtimeDir string) []string {
	env := make([]string, 0, len(spec.Env)+20)
	for k, v := range spec.Env {
		env = append(env, k+"="+v)
	}
	return append(env,
		"AWS_LAMBDA_RUNTIME_API="+spec.API,
		"_HANDLER="+spec.Handler,
		"LAMBDA_TASK_ROOT="+task,
		"LAMBDA_RUNTIME_DIR="+runtimeDir,
		"AWS_EXECUTION_ENV=AWS_Lambda_"+spec.Runtime,
		"AWS_LAMBDA_FUNCTION_NAME="+spec.Function,
		"AWS_LAMBDA_FUNCTION_VERSION="+latest,
		"AWS_LAMBDA_FUNCTION_MEMORY_SIZE="+strconv.Itoa(spec.Memory),
		"AWS_LAMBDA_LOG_GROUP_NAME=/aws/lambda/"+spec.Function,
		"AWS_LAMBDA_LOG_STREAM_NAME="+spec.LogStream,
		"AWS_REGION="+spec.Region,
		"AWS_DEFAULT_REGION="+spec.Region,
		"AWS_ACCESS_KEY_ID=test",
		"AWS_SECRET_ACCESS_KEY=test",
		"AWS_SESSION_TOKEN=test",
		"AWS_ENDPOINT_URL="+spec.Endpoint,
		"TZ=:UTC",
	)
}

// unzip extracts a package into dir, refusing entries that escape it.
func unzip(code []byte, dir string) error {
	zr, err := zip.NewReader(bytes.NewReader(code), int64(len(code)))
	if err != nil {
		return err
	}
	clean := filepath.Clean(dir) + string(os.PathSeparator)
	for _, f := range zr.File {
		path := filepath.Join(dir, f.Name) //nolint:gosec // checked against dir below
		if !strings.HasPrefix(path, clean) {
			return fmt.Errorf("the package entry %q is outside the package", f.Name)
		}
		if f.FileInfo().IsDir() {
			if err := os.MkdirAll(path, 0o750); err != nil {
				return err
			}
			continue
		}
		if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
			return err
		}
		if err := extract(f, path); err != nil {
			return err
		}
	}
	return nil
}

func extract(f *zip.File, path string) error {
	rc, err := f.Open()
	if err != nil {
		return err
	}
	defer rc.Close() //nolint:errcheck // read-only
	mode := f.Mode().Perm() | 0o600
	w, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode) //nolint:gosec // inside the package dir
	if err != nil {
		return err
	}
	if _, err := io.Copy(w, io.LimitReader(rc, 1<<30)); err != nil { //nolint:gosec // bounded
		_ = w.Close() //nolint:errcheck // the copy error is the one to report
		return err
	}
	return w.Close()
}

type process struct {
	cmd  *exec.Cmd
	root string
}

func (p *process) Wait() error {
	err := p.cmd.Wait()
	_ = os.RemoveAll(p.root) //nolint:errcheck // best effort
	return err
}

func (p *process) Kill() { kill(p.cmd) }
