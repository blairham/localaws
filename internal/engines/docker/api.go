// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package docker

import (
	"archive/tar"
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// apiVersion is the Docker Engine API version the driver speaks: Docker
// 20.10 and later.
const apiVersion = "/v1.41"

// api is a Docker Engine API client over a unix socket.
type api struct {
	http *http.Client
}

func newAPI(socket string) *api {
	tr := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", socket)
		},
		MaxIdleConns:    8,
		IdleConnTimeout: 30 * time.Second,
	}
	return &api{http: &http.Client{Transport: tr}}
}

// apiError is a Docker API request that was refused.
type apiError struct {
	Method, Path, Message string
	Code                  int
}

func (e *apiError) Error() string {
	return fmt.Sprintf("docker API %s %s: HTTP %d: %s", e.Method, e.Path, e.Code, e.Message)
}

func isStatus(err error, code int) bool {
	var e *apiError
	return errors.As(err, &e) && e.Code == code
}

func isNotFound(err error) bool { return isStatus(err, http.StatusNotFound) }

// do makes one request; a non-2xx answer is an apiError. The body is a
// JSON value, or for an io.Reader sent as it is (a tar archive).
func (a *api) do(ctx context.Context, method, path string, in, out any) error {
	var body io.Reader
	contentType := ""
	switch v := in.(type) {
	case nil:
	case io.Reader:
		body, contentType = v, "application/x-tar"
	default:
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body, contentType = bytes.NewReader(b), "application/json"
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://docker"+apiVersion+path, body)
	if err != nil {
		return err
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	resp, err := a.http.Do(req)
	if err != nil {
		return fmt.Errorf("the Docker API: %w", err)
	}
	defer resp.Body.Close() //nolint:errcheck // read to the end below
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return err
	}
	if resp.StatusCode/100 != 2 {
		var e struct {
			Message string `json:"message"`
		}
		_ = json.Unmarshal(data, &e) //nolint:errcheck // the status says enough without it
		if e.Message == "" {
			e.Message = strings.TrimSpace(string(data))
		}
		return &apiError{Method: method, Path: path, Code: resp.StatusCode, Message: e.Message}
	}
	if out != nil && len(data) > 0 {
		return json.Unmarshal(data, out)
	}
	return nil
}

// filters is the filters query parameter for labels.
func filters(labels ...string) string {
	b, _ := json.Marshal(map[string][]string{"label": labels}) //nolint:errcheck // strings always marshal
	return url.QueryEscape(string(b))
}

// container is what the driver reads from a container's inspection.
type container struct {
	NetworkSettings struct {
		Ports    map[string][]struct{ HostIP, HostPort string } `json:"Ports"`
		Networks map[string]struct {
			IPAddress string `json:"IPAddress"`
		} `json:"Networks"`
	} `json:"NetworkSettings"`
	Config struct {
		Labels   map[string]string `json:"Labels"`
		Hostname string            `json:"Hostname"`
		Image    string            `json:"Image"`
	} `json:"Config"`
	HostConfig struct {
		NetworkMode string `json:"NetworkMode"`
	} `json:"HostConfig"`
	ID    string `json:"Id"`
	Name  string `json:"Name"`
	State struct {
		Status   string `json:"Status"`
		Error    string `json:"Error"`
		ExitCode int    `json:"ExitCode"`
		Running  bool   `json:"Running"`
	} `json:"State"`
}

func (a *api) inspect(ctx context.Context, id string) (*container, error) {
	var c container
	if err := a.do(ctx, http.MethodGet, "/containers/"+url.PathEscape(id)+"/json", nil, &c); err != nil {
		return nil, err
	}
	return &c, nil
}

// list are the IDs of the containers, running or not, with every label.
func (a *api) list(ctx context.Context, labels ...string) ([]string, error) {
	var out []struct {
		ID string `json:"Id"`
	}
	if err := a.do(ctx, http.MethodGet, "/containers/json?all=1&filters="+filters(labels...), nil, &out); err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(out))
	for _, c := range out {
		ids = append(ids, c.ID)
	}
	return ids, nil
}

func (a *api) create(ctx context.Context, name string, body map[string]any) (string, error) {
	var out struct {
		ID string `json:"Id"`
	}
	err := a.do(ctx, http.MethodPost, "/containers/create?name="+url.QueryEscape(name), body, &out)
	return out.ID, err
}

func (a *api) start(ctx context.Context, id string) error {
	return a.do(ctx, http.MethodPost, "/containers/"+url.PathEscape(id)+"/start", nil, nil)
}

func (a *api) restart(ctx context.Context, id string) error {
	return a.do(ctx, http.MethodPost, "/containers/"+url.PathEscape(id)+"/restart?t=10", nil, nil)
}

// removeContainer removes a container, stopping it first; one that is
// gone already is no error.
func (a *api) removeContainer(ctx context.Context, id string) error {
	err := a.do(ctx, http.MethodDelete, "/containers/"+url.PathEscape(id)+"?force=1&v=1", nil, nil)
	if isNotFound(err) {
		return nil
	}
	return err
}

// copyFile puts one file into a created container's directory dir.
func (a *api) copyFile(ctx context.Context, id, dir, name string, data []byte) error {
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(data))}); err != nil {
		return err
	}
	if _, err := tw.Write(data); err != nil {
		return err
	}
	if err := tw.Close(); err != nil {
		return err
	}
	return a.do(ctx, http.MethodPut, "/containers/"+url.PathEscape(id)+"/archive?path="+url.QueryEscape(dir), &buf, nil)
}

// exec runs cmd in a running container and returns its exit code.
func (a *api) exec(ctx context.Context, id string, cmd []string) (int, error) {
	var created struct {
		ID string `json:"Id"`
	}
	if err := a.do(ctx, http.MethodPost, "/containers/"+url.PathEscape(id)+"/exec",
		map[string]any{"Cmd": cmd}, &created); err != nil {
		return 0, err
	}
	if err := a.do(ctx, http.MethodPost, "/exec/"+created.ID+"/start", map[string]any{"Detach": true}, nil); err != nil {
		return 0, err
	}
	for {
		var st struct {
			Running  bool `json:"Running"`
			ExitCode int  `json:"ExitCode"`
		}
		if err := a.do(ctx, http.MethodGet, "/exec/"+created.ID+"/json", nil, &st); err != nil {
			return 0, err
		}
		if !st.Running {
			return st.ExitCode, nil
		}
		select {
		case <-ctx.Done():
			return 0, ctx.Err()
		case <-time.After(200 * time.Millisecond):
		}
	}
}

func (a *api) createVolume(ctx context.Context, name string, labels map[string]string) error {
	return a.do(ctx, http.MethodPost, "/volumes/create", map[string]any{"Name": name, keyLabels: labels}, nil)
}

// keyLabels is the labels' key in the API's create requests.
const keyLabels = "Labels"

// volumes are the names of the volumes with every label.
func (a *api) volumes(ctx context.Context, labels ...string) ([]string, error) {
	var out struct {
		Volumes []struct {
			Name string `json:"Name"`
		} `json:"Volumes"`
	}
	if err := a.do(ctx, http.MethodGet, "/volumes?filters="+filters(labels...), nil, &out); err != nil {
		return nil, err
	}
	names := make([]string, 0, len(out.Volumes))
	for _, v := range out.Volumes {
		names = append(names, v.Name)
	}
	return names, nil
}

func (a *api) removeVolume(ctx context.Context, name string) error {
	err := a.do(ctx, http.MethodDelete, "/volumes/"+url.PathEscape(name)+"?force=1", nil, nil)
	if isNotFound(err) {
		return nil
	}
	return err
}

type network struct {
	Labels map[string]string `json:"Labels"`
	ID     string            `json:"Id"`
	Name   string            `json:"Name"`
}

func (a *api) network(ctx context.Context, name string) (*network, error) {
	var n network
	if err := a.do(ctx, http.MethodGet, "/networks/"+url.PathEscape(name), nil, &n); err != nil {
		return nil, err
	}
	return &n, nil
}

func (a *api) createNetwork(ctx context.Context, name string, labels map[string]string) error {
	return a.do(ctx, http.MethodPost, "/networks/create",
		map[string]any{"Name": name, "Driver": "bridge", keyLabels: labels, "CheckDuplicate": true}, nil)
}

func (a *api) connect(ctx context.Context, netName, id string) error {
	return a.do(ctx, http.MethodPost, "/networks/"+url.PathEscape(netName)+"/connect",
		map[string]any{"Container": id}, nil)
}

func (a *api) disconnect(ctx context.Context, netName, id string) error {
	return a.do(ctx, http.MethodPost, "/networks/"+url.PathEscape(netName)+"/disconnect",
		map[string]any{"Container": id, "Force": true}, nil)
}

func (a *api) removeNetwork(ctx context.Context, name string) error {
	err := a.do(ctx, http.MethodDelete, "/networks/"+url.PathEscape(name), nil, nil)
	if isNotFound(err) {
		return nil
	}
	return err
}

// pull fetches image unless the daemon has it.
func (a *api) pull(ctx context.Context, image string) error {
	err := a.do(ctx, http.MethodGet, "/images/"+image+"/json", nil, nil)
	if err == nil || !isNotFound(err) {
		return err
	}
	ref, tag := image, "latest"
	if i := strings.LastIndex(image, ":"); i > strings.LastIndex(image, "/") {
		ref, tag = image[:i], image[i+1:]
	}
	q := url.Values{"fromImage": {ref}, "tag": {tag}}
	req, err := http.NewRequestWithContext(
		ctx,
		http.MethodPost,
		"http://docker"+apiVersion+"/images/create?"+q.Encode(),
		http.NoBody,
	)
	if err != nil {
		return err
	}
	resp, err := a.http.Do(req)
	if err != nil {
		return fmt.Errorf("pulling %s: %w", image, err)
	}
	defer resp.Body.Close() //nolint:errcheck // read to the end below
	if resp.StatusCode/100 != 2 {
		data, _ := io.ReadAll(resp.Body) //nolint:errcheck // the status says enough without it
		return fmt.Errorf("pulling %s: HTTP %d: %s", image, resp.StatusCode, strings.TrimSpace(string(data)))
	}
	// The answer is a stream of progress lines; a failure is a line with an
	// error, under a 200.
	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		var line struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(sc.Bytes(), &line) == nil && line.Error != "" {
			return fmt.Errorf("pulling %s: %s", image, line.Error)
		}
	}
	return sc.Err()
}
