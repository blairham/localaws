// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package awspack

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/blairham/stack-spec/engine"
)

// containerName is the gateway's container on a docker session.
const containerName = "localcloud-aws"

// The labels on the container record what it was installed with.
const (
	labelManaged  = "io.localcloud.managed-by"
	labelEndpoint = "io.localcloud.aws.endpoint"
	labelServices = "io.localcloud.aws.services"
	labelPort     = "io.localcloud.aws.port"
)

// dockerAPI is the Docker Engine API version the pack speaks: Docker 20.10
// and later.
const dockerAPI = "/v1.41"

// docker runs the gateway as a container through the Docker Engine API.
type docker struct {
	api  *http.Client
	gw   *http.Client
	base string
}

func newDocker(ep engine.DockerEndpoint) (*docker, error) {
	u, err := url.Parse(ep.Host)
	if err != nil {
		return nil, fmt.Errorf("awspack: Docker host %q: %w", ep.Host, err)
	}
	tr := &http.Transport{}
	scheme := "http"
	switch u.Scheme {
	case "unix":
		path := u.Path
		tr.DialContext = func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", path)
		}
		u.Host = "docker"
	case "tcp":
		if ep.TLS != nil {
			cfg, err := tlsConfig(ep.TLS)
			if err != nil {
				return nil, err
			}
			tr.TLSClientConfig = cfg
			scheme = "https"
		}
	default:
		return nil, fmt.Errorf("awspack: Docker host %q: the AWS pack reaches unix:// and tcp:// hosts", ep.Host)
	}
	return &docker{
		api:  &http.Client{Transport: tr},
		base: scheme + "://" + u.Host + dockerAPI,
		gw:   &http.Client{Timeout: 10 * time.Second},
	}, nil
}

func tlsConfig(t *engine.DockerTLS) (*tls.Config, error) {
	cfg := &tls.Config{MinVersion: tls.VersionTLS12}
	if len(t.CA) > 0 {
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(t.CA) {
			return nil, errors.New("awspack: the Docker endpoint's CA is not PEM")
		}
		cfg.RootCAs = pool
	}
	if len(t.Cert) > 0 || len(t.Key) > 0 {
		pair, err := tls.X509KeyPair(t.Cert, t.Key)
		if err != nil {
			return nil, fmt.Errorf("awspack: the Docker endpoint's client certificate: %w", err)
		}
		cfg.Certificates = []tls.Certificate{pair}
	}
	return cfg, nil
}

// call makes one Docker API request; a non-2xx answer is an apiError.
func (d *docker) call(ctx context.Context, method, path string, in, out any) error {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, d.base+path, body)
	if err != nil {
		return err
	}
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := d.api.Do(req)
	if err != nil {
		return fmt.Errorf("awspack: the Docker API: %w", err)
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
		return &apiError{Method: method, Path: path, Code: resp.StatusCode, Message: e.Message}
	}
	if out != nil && len(data) > 0 {
		return json.Unmarshal(data, out)
	}
	return nil
}

// apiError is a Docker API request that was refused.
type apiError struct {
	Method, Path, Message string
	Code                  int
}

func (e *apiError) Error() string {
	return fmt.Sprintf("awspack: Docker API %s %s: HTTP %d: %s", e.Method, e.Path, e.Code, e.Message)
}

func isNotFound(err error) bool {
	var e *apiError
	return errors.As(err, &e) && e.Code == http.StatusNotFound
}

type containerJSON struct {
	Config struct {
		Labels map[string]string `json:"Labels"`
		Image  string            `json:"Image"`
	} `json:"Config"`
	ID    string `json:"Id"`
	State struct {
		Running bool `json:"Running"`
	} `json:"State"`
}

func (d *docker) inspect(ctx context.Context) (*containerJSON, error) {
	var c containerJSON
	if err := d.call(ctx, http.MethodGet, "/containers/"+containerName+"/json", nil, &c); err != nil {
		return nil, err
	}
	return &c, nil
}

func (d *docker) ensure(ctx context.Context, sp spec) error {
	c, err := d.inspect(ctx)
	switch {
	case isNotFound(err):
	case err != nil:
		return err
	case c.Config.Image != sp.Image || c.Config.Labels[labelPort] != strconv.Itoa(sp.Port) ||
		c.Config.Labels[labelEndpoint] != sp.Endpoint:
		// Another image or port: start over.
		if err := d.remove(ctx); err != nil {
			return err
		}
	default:
		// The same gateway: record the services asked for, and start it if
		// it stopped. Docker cannot relabel a container, so the services are
		// the gateway's own, read from its health check.
		if !c.State.Running {
			return d.call(ctx, http.MethodPost, "/containers/"+containerName+"/start", nil, nil)
		}
		return nil
	}
	if err := d.pull(ctx, sp.Image); err != nil {
		return err
	}
	port := strconv.Itoa(containerPort) + "/tcp"
	create := map[string]any{
		"Image": sp.Image,
		"Cmd":   []string{"-listen", ":" + strconv.Itoa(containerPort), "-log-format", "json"},
		"Env":   []string{"LOCALAWS_SERVICES=" + strings.Join(sp.Services, ",")},
		"Labels": map[string]string{
			labelManaged:  managedBy,
			labelEndpoint: sp.Endpoint,
			labelServices: strings.Join(sp.Services, ","),
			labelPort:     strconv.Itoa(sp.Port),
		},
		"ExposedPorts": map[string]any{port: map[string]any{}},
		"HostConfig": map[string]any{
			"PortBindings": map[string]any{
				port: []map[string]string{{"HostIp": "127.0.0.1", "HostPort": strconv.Itoa(sp.Port)}},
			},
		},
	}
	if err := d.call(ctx, http.MethodPost, "/containers/create?name="+containerName, create, nil); err != nil {
		return err
	}
	return d.call(ctx, http.MethodPost, "/containers/"+containerName+"/start", nil, nil)
}

// pull fetches image unless the daemon has it: an image built on this
// machine is used as it is.
func (d *docker) pull(ctx context.Context, image string) error {
	err := d.call(ctx, http.MethodGet, "/images/"+url.PathEscape(image)+"/json", nil, nil)
	if err == nil || !isNotFound(err) {
		return err
	}
	ref, tag := image, "latest"
	if i := strings.LastIndex(image, ":"); i > strings.LastIndex(image, "/") {
		ref, tag = image[:i], image[i+1:]
	}
	q := url.Values{"fromImage": {ref}, "tag": {tag}}
	// The answer is a stream of progress lines, read to the end by call.
	if err := d.call(ctx, http.MethodPost, "/images/create?"+q.Encode(), nil, nil); err != nil {
		return fmt.Errorf("awspack: pulling %s: %w", image, err)
	}
	return nil
}

func (d *docker) installed(ctx context.Context) (spec, bool, error) {
	c, err := d.inspect(ctx)
	if isNotFound(err) {
		return spec{}, false, nil
	}
	if err != nil {
		return spec{}, false, err
	}
	if c.Config.Labels[labelManaged] != managedBy {
		return spec{}, false, fmt.Errorf(
			"awspack: a container named %s is there, and localcloud did not make it",
			containerName,
		)
	}
	port, _ := strconv.Atoi(c.Config.Labels[labelPort]) //nolint:errcheck // zero for a label that is not a number
	return spec{
		Image:    c.Config.Image,
		Endpoint: c.Config.Labels[labelEndpoint],
		Services: strings.Split(c.Config.Labels[labelServices], ","),
		Port:     port,
	}, true, nil
}

func (d *docker) control(ctx context.Context, method, path string, body []byte) ([]byte, int, error) {
	sp, ok, err := d.installed(ctx)
	if err != nil {
		return nil, 0, err
	}
	if !ok {
		return nil, 0, errors.New("awspack: the gateway is not installed")
	}
	req, err := http.NewRequestWithContext(
		ctx,
		method,
		"http://127.0.0.1:"+strconv.Itoa(sp.Port)+path,
		bytes.NewReader(body),
	)
	if err != nil {
		return nil, 0, err
	}
	resp, err := d.gw.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close() //nolint:errcheck // read to the end below
	data, err := io.ReadAll(resp.Body)
	return data, resp.StatusCode, err
}

func (d *docker) remove(ctx context.Context) error {
	c, err := d.inspect(ctx)
	if isNotFound(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if c.Config.Labels[labelManaged] != managedBy {
		return fmt.Errorf(
			"awspack: a container named %s is there, and localcloud did not make it; not removing it",
			containerName,
		)
	}
	err = d.call(ctx, http.MethodDelete, "/containers/"+containerName+"?force=true", nil, nil)
	if isNotFound(err) {
		return nil
	}
	return err
}
