// Package client calls the Sagitta service over its Unix socket.
package client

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
	"time"

	"github.com/tangcent/sagitta/internal/core"
	"github.com/tangcent/sagitta/internal/service"
)

// Client is a service client.
type Client struct {
	Socket string
	http   *http.Client
}

// New returns a client for the socket at path.
func New(socket string) *Client {
	tr := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", socket)
		},
	}
	return &Client{Socket: socket, http: &http.Client{Transport: tr, Timeout: 15 * time.Minute}}
}

// ErrNotRunning means nothing is listening on the socket.
var ErrNotRunning = errors.New("the Sagitta service is not running")

// Do sends a request and decodes the JSON response into out. raw, if
// non-nil, receives the response body as is.
func (c *Client) Do(method, path string, query url.Values, body, out any) (json.RawMessage, error) {
	return c.DoContext(context.Background(), method, path, query, body, out)
}

// DoContext sends a request that can be canceled by the caller.
func (c *Client) DoContext(ctx context.Context, method, path string, query url.Values, body, out any) (json.RawMessage, error) {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		rd = bytes.NewReader(b)
	}
	u := "http://sagitta" + path
	if len(query) > 0 {
		u += "?" + query.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, method, u, rd)
	if err != nil {
		return nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		var op *net.OpError
		if errors.As(err, &op) {
			return nil, fmt.Errorf("%w (socket %s); check it with `sagitta service status`, or register it with `sagitta service install`", ErrNotRunning, c.Socket)
		}
		return nil, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 400 {
		var eb service.ErrorBody
		if json.Unmarshal(data, &eb) == nil && eb.Error.Message != "" {
			return data, &eb.Error
		}
		return data, &core.Error{Code: "internal", Message: fmt.Sprintf("service returned %s", resp.Status)}
	}
	if out != nil {
		if err := json.Unmarshal(data, out); err != nil {
			return data, err
		}
	}
	return data, nil
}
