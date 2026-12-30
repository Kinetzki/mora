// Package client talks to a mora hub and keeps the local session file
// that records which hub a clone has joined.
package client

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"mora/internal/api"
)

// Error is a response the hub rejected, with its API error code.
type Error struct {
	Status  int
	Code    string
	Message string
}

func (e *Error) Error() string { return e.Message }

// ErrUnreachable wraps every failure to reach the hub at all.
var ErrUnreachable = errors.New("can't reach the mora hub")

// IsUnreachable reports whether err means the hub couldn't be reached.
func IsUnreachable(err error) bool { return errors.Is(err, ErrUnreachable) }

// IsSessionGone reports whether the hub no longer knows this guest: the
// session ended, the hub restarted, or the guest was removed.
func IsSessionGone(err error) bool {
	var e *Error
	return errors.As(err, &e) && (e.Status == http.StatusGone || e.Status == http.StatusUnauthorized)
}

// Client calls one hub as one guest.
type Client struct {
	BaseURL  string
	Token    string
	Agent    string        // the running agent the calls are for (api.AgentHeader); "" for the developer
	Ran      time.Duration // how long the shell command ran that a call reports on (api.RanHeader); 0 for none
	Wakes    bool          // that agent is started again once files it was denied are free (api.WakesHeader)
	Tree     string        // the linked work tree the calls are about (api.TreeHeader); "" for the clone itself
	Complete bool          // a call lists all files modified in that work tree (api.CompleteHeader)
	HTTP     *http.Client
}

// New returns a client whose every request is bounded by timeout.
func New(baseURL, token string, timeout time.Duration) *Client {
	return &Client{BaseURL: strings.TrimSuffix(baseURL, "/"), Token: token, HTTP: &http.Client{Timeout: timeout}}
}

// Do sends in as JSON (nil for no body) and decodes the reply into out.
func (c *Client) Do(ctx context.Context, method, path string, in, out any) error {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.BaseURL+path, body)
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(api.VersionHeader, api.Version)
	if c.Token != "" {
		req.Header.Set("Authorization", "Bearer "+c.Token)
	}
	if c.Agent != "" {
		req.Header.Set(api.AgentHeader, c.Agent)
	}
	if c.Ran > 0 {
		req.Header.Set(api.RanHeader, strconv.FormatInt(c.Ran.Milliseconds(), 10))
	}
	if c.Wakes {
		req.Header.Set(api.WakesHeader, "1")
	}
	if c.Tree != "" {
		req.Header.Set(api.TreeHeader, url.PathEscape(c.Tree))
	}
	if c.Complete {
		req.Header.Set(api.CompleteHeader, "1")
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return fmt.Errorf("%w at %s: %v", ErrUnreachable, c.BaseURL, err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, api.MaxBodyBytes))
	if err != nil {
		return fmt.Errorf("%w at %s: %v", ErrUnreachable, c.BaseURL, err)
	}
	if resp.StatusCode != http.StatusOK {
		var e api.ErrorBody
		if json.Unmarshal(data, &e) != nil || e.Error.Message == "" {
			e.Error.Message = fmt.Sprintf("hub answered %s", resp.Status)
		}
		return &Error{Status: resp.StatusCode, Code: e.Error.Code, Message: e.Error.Message}
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(data, out); err != nil {
		return fmt.Errorf("unexpected reply from the hub: %w", err)
	}
	return nil
}

// ParseInvite splits an invite link (http://host:port/j/CODE) into the hub's
// base URL and the invite code.
func ParseInvite(link string) (baseURL, code string, err error) {
	u, err := url.Parse(strings.TrimSpace(link))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "", "", fmt.Errorf("%q is not an invite link; it looks like http://192.168.1.20:7420/j/…", link)
	}
	rest, ok := strings.CutPrefix(u.Path, "/j/")
	if !ok || rest == "" || strings.Contains(rest, "/") {
		return "", "", fmt.Errorf("%q is not an invite link; it should end in /j/<code>", link)
	}
	return u.Scheme + "://" + u.Host, rest, nil
}
