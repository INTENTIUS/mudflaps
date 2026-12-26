// Package docker is the docker backend: machines run as real containers on a
// Docker Engine, which mudflaps drives through the Engine HTTP API using the
// standard library only (no Docker SDK).
package docker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
)

// DefaultHost is the Docker Engine endpoint mudflaps uses unless told
// otherwise (MUDFLAPS_DOCKER_HOST, DOCKER_HOST).
const DefaultHost = "unix:///var/run/docker.sock"

// HostFromEnv returns the endpoint DOCKER_HOST names, as the docker CLI reads
// it, or DefaultHost. This client speaks plain HTTP: a tcp:// endpoint that
// DOCKER_TLS_VERIFY or DOCKER_TLS wants TLS for is an error, not a connection
// without it.
func HostFromEnv() (string, error) {
	host := os.Getenv("DOCKER_HOST")
	if host == "" {
		return DefaultHost, nil
	}
	if strings.HasPrefix(host, "tcp://") && (os.Getenv("DOCKER_TLS_VERIFY") != "" || os.Getenv("DOCKER_TLS") != "") {
		return "", fmt.Errorf("DOCKER_HOST %s asks for TLS, which mudflaps does not speak: set MUDFLAPS_DOCKER_HOST to a unix:// or a plain tcp:// endpoint", host)
	}
	return host, nil
}

// The Engine API versions this client speaks. 1.41 brings the platform
// parameter on container create, 1.42 the signal parameter on stop, 1.45
// volume subpaths, 1.48 the gateway priority of a network endpoint; the
// client negotiates the highest version both it and the daemon support.
const (
	MinAPIVersion = "1.41"
	MaxAPIVersion = "1.48"
)

// gwPriorityAPIVersion is the first API version with GwPriority.
const gwPriorityAPIVersion = "1.48"

// Client talks to a Docker Engine over its HTTP API.
type Client struct {
	http    *http.Client
	base    string // scheme://host, without the version
	version string // negotiated API version, e.g. "1.48"
}

// NewClient returns a client for host: "unix:///path/to/docker.sock",
// "tcp://host:port" or "http://host:port". It does not contact the daemon;
// call Negotiate before any other method.
func NewClient(host string) (*Client, error) {
	u, err := url.Parse(host)
	if err != nil {
		return nil, fmt.Errorf("docker host %q: %w", host, err)
	}
	switch u.Scheme {
	case "unix":
		socket := u.Path
		if socket == "" {
			return nil, fmt.Errorf("docker host %q: no socket path", host)
		}
		transport := &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				var d net.Dialer
				return d.DialContext(ctx, "unix", socket)
			},
		}
		return &Client{http: &http.Client{Transport: transport}, base: "http://docker"}, nil
	case "tcp", "http":
		if u.Host == "" {
			return nil, fmt.Errorf("docker host %q: no address", host)
		}
		return &Client{http: &http.Client{Transport: &http.Transport{}}, base: "http://" + u.Host}, nil
	default:
		return nil, fmt.Errorf("docker host %q: unsupported scheme (want unix://, tcp:// or http://)", host)
	}
}

// Version is the daemon's GET /version answer, as far as mudflaps needs it.
type Version struct {
	Version       string `json:"Version"`
	APIVersion    string `json:"ApiVersion"`
	MinAPIVersion string `json:"MinAPIVersion"`
	Os            string `json:"Os"`
	Arch          string `json:"Arch"`
}

// Negotiate checks that the daemon answers and picks the API version: the
// highest the client and the daemon both support. It fails when the daemon is
// unreachable or their ranges do not overlap.
func (c *Client) Negotiate(ctx context.Context) (Version, error) {
	resp, err := c.send(ctx, http.MethodGet, "/_ping", nil, nil, "")
	if err != nil {
		return Version{}, fmt.Errorf("docker daemon not reachable (set DOCKER_HOST or MUDFLAPS_DOCKER_HOST to its endpoint): %w", err)
	}
	_ = resp.Body.Close()
	resp, err = c.send(ctx, http.MethodGet, "/version", nil, nil, "")
	if err != nil {
		return Version{}, err
	}
	var v Version
	err = decodeBody(resp, &v)
	if err != nil {
		return Version{}, fmt.Errorf("docker version: %w", err)
	}
	server := v.APIVersion
	if compareVersions(server, MinAPIVersion) < 0 {
		return v, fmt.Errorf("docker daemon API %s is older than the %s mudflaps needs", server, MinAPIVersion)
	}
	if v.MinAPIVersion != "" && compareVersions(v.MinAPIVersion, MaxAPIVersion) > 0 {
		return v, fmt.Errorf("docker daemon API needs at least %s; mudflaps speaks up to %s", v.MinAPIVersion, MaxAPIVersion)
	}
	c.version = MaxAPIVersion
	if compareVersions(server, MaxAPIVersion) < 0 {
		c.version = server
	}
	return v, nil
}

// Ping checks that the daemon answers.
func (c *Client) Ping(ctx context.Context) error {
	resp, err := c.send(ctx, http.MethodGet, "/_ping", nil, nil, "")
	if err != nil {
		return err
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	return resp.Body.Close()
}

// APIVersion returns the negotiated API version ("" before Negotiate).
func (c *Client) APIVersion() string { return c.version }

// HasGwPriority reports whether the negotiated API version knows the gateway
// priority of a network endpoint.
func (c *Client) HasGwPriority() bool {
	return c.version != "" && compareVersions(c.version, gwPriorityAPIVersion) >= 0
}

// compareVersions compares two "major.minor" API versions.
func compareVersions(a, b string) int {
	am, an := splitVersion(a)
	bm, bn := splitVersion(b)
	if am != bm {
		return am - bm
	}
	return an - bn
}

func splitVersion(v string) (major, minor int) {
	ma, mi, _ := strings.Cut(v, ".")
	major, _ = strconv.Atoi(ma)
	minor, _ = strconv.Atoi(mi)
	return major, minor
}

// APIError is an error answer from the daemon.
type APIError struct {
	StatusCode int
	Message    string
}

// Error describes the daemon's answer.
func (e *APIError) Error() string {
	return fmt.Sprintf("docker: %s (HTTP %d)", e.Message, e.StatusCode)
}

// IsNotFound reports whether err is a 404 from the daemon.
func IsNotFound(err error) bool { return hasStatus(err, http.StatusNotFound) }

// IsConflict reports whether err is a 409 from the daemon.
func IsConflict(err error) bool { return hasStatus(err, http.StatusConflict) }

// IsRemovalInProgress reports whether err is the daemon's 409 for a container
// that another request is already removing.
func IsRemovalInProgress(err error) bool {
	var apiErr *APIError
	return errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusConflict &&
		strings.Contains(apiErr.Message, "already in progress")
}

func hasStatus(err error, code int) bool {
	var apiErr *APIError
	return errors.As(err, &apiErr) && apiErr.StatusCode == code
}

// send performs a request on the unversioned path and returns the response
// when its status is below 400; otherwise it returns an *APIError. The caller
// closes the body.
func (c *Client) send(ctx context.Context, method, path string, query url.Values, body io.Reader, contentType string) (*http.Response, error) {
	u := c.base + path
	if len(query) > 0 {
		u += "?" + query.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, method, u, body)
	if err != nil {
		return nil, err
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 400 {
		defer func() { _ = resp.Body.Close() }()
		raw, _ := io.ReadAll(resp.Body)
		var msg struct {
			Message string `json:"message"`
		}
		if json.Unmarshal(raw, &msg) != nil || msg.Message == "" {
			msg.Message = strings.TrimSpace(string(raw))
		}
		return nil, &APIError{StatusCode: resp.StatusCode, Message: msg.Message}
	}
	return resp, nil
}

// call performs a request on the versioned path with an optional JSON body.
func (c *Client) call(ctx context.Context, method, path string, query url.Values, in any) (*http.Response, error) {
	if c.version == "" {
		return nil, errors.New("docker client: API version not negotiated")
	}
	var body io.Reader
	contentType := ""
	if in != nil {
		raw, err := json.Marshal(in)
		if err != nil {
			return nil, err
		}
		body, contentType = bytes.NewReader(raw), "application/json"
	}
	return c.send(ctx, method, "/v"+c.version+path, query, body, contentType)
}

// do is call that decodes a JSON answer into out (nil discards the body).
func (c *Client) do(ctx context.Context, method, path string, query url.Values, in, out any) error {
	resp, err := c.call(ctx, method, path, query, in)
	if err != nil {
		return err
	}
	return decodeBody(resp, out)
}

// decodeBody decodes a JSON body into out (nil discards it) and closes it.
func decodeBody(resp *http.Response, out any) error {
	defer func() { _ = resp.Body.Close() }()
	if out == nil {
		_, err := io.Copy(io.Discard, resp.Body)
		return err
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

// labelFilters encodes the Engine API's filters parameter for label matches
// ("key=value" or "key") plus any other filters given.
func labelFilters(labels []string, more map[string][]string) url.Values {
	f := map[string][]string{}
	for k, v := range more {
		f[k] = v
	}
	if len(labels) > 0 {
		f["label"] = labels
	}
	q := url.Values{}
	if len(f) > 0 {
		raw, _ := json.Marshal(f)
		q.Set("filters", string(raw))
	}
	return q
}
