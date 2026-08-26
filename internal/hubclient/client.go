// Package hubclient is the one HTTP client every member-side component uses to
// talk to the hub: the daemon, the MCP server, the hooks and the CLI. Keeping
// it in a single package means the wire format is defined exactly once.
package hubclient

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/shreyash-lt/Hestia/internal/chatfmt"
	"github.com/shreyash-lt/Hestia/internal/config"
	"github.com/shreyash-lt/Hestia/internal/hub"
)

// ErrNotConfigured means no hub URL is set; the caller should tell the user to
// run `hestia config set hub_url <url>`.
var ErrNotConfigured = errors.New("no hub_url configured (run: hestia config set hub_url <url>)")

// Client talks to one hub.
type Client struct {
	BaseURL string
	Token   string
	HTTP    *http.Client
}

// New builds a client from member config.
func New(cfg *config.Config) (*Client, error) {
	if cfg.HubURL == "" {
		return nil, ErrNotConfigured
	}
	return &Client{
		BaseURL: strings.TrimRight(cfg.HubURL, "/"),
		Token:   cfg.AuthToken,
		// Generous: long-polling for a delegate answer runs on this client.
		HTTP: &http.Client{Timeout: 5 * time.Minute},
	}, nil
}

// APIError carries a non-2xx response from the hub.
type APIError struct {
	Status int
	Msg    string
}

func (e *APIError) Error() string { return fmt.Sprintf("hub returned %d: %s", e.Status, e.Msg) }

// IsNotFound reports whether an error is a 404 from the hub.
func IsNotFound(err error) bool {
	var ae *APIError
	return errors.As(err, &ae) && ae.Status == http.StatusNotFound
}

// IsUnauthorized reports whether an error is a 401 from the hub.
func IsUnauthorized(err error) bool {
	var ae *APIError
	return errors.As(err, &ae) && ae.Status == http.StatusUnauthorized
}

func (c *Client) url(path string, query url.Values) string {
	u := c.BaseURL + "/api/v1" + path
	if len(query) > 0 {
		u += "?" + query.Encode()
	}
	return u
}

// do performs a request and decodes a JSON response into out (may be nil).
func (c *Client) do(ctx context.Context, method, path string, query url.Values, body io.Reader, contentType string, out any) error {
	req, err := http.NewRequestWithContext(ctx, method, c.url(path, query), body)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.Token)
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return fmt.Errorf("%s %s: %w", method, path, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 300 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<10))
		msg := strings.TrimSpace(string(b))
		var e struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(b, &e) == nil && e.Error != "" {
			msg = e.Error
		}
		return &APIError{Status: resp.StatusCode, Msg: msg}
	}
	switch dst := out.(type) {
	case nil:
		_, err = io.Copy(io.Discard, resp.Body)
		return err
	case *[]byte:
		*dst, err = io.ReadAll(resp.Body)
		return err
	case *string:
		b, err := io.ReadAll(resp.Body)
		*dst = string(b)
		return err
	default:
		return json.NewDecoder(resp.Body).Decode(out)
	}
}

func (c *Client) postJSON(ctx context.Context, path string, in, out any) error {
	b, err := json.Marshal(in)
	if err != nil {
		return err
	}
	return c.do(ctx, http.MethodPost, path, nil, bytes.NewReader(b), "application/json", out)
}

// ---------------------------------------------------------------- sessions --

// Health checks that the hub is reachable and the token is accepted.
func (c *Client) Health(ctx context.Context) error {
	_, err := c.ListSessions(ctx)
	return err
}

// CreateSession makes a new team session.
func (c *Client) CreateSession(ctx context.Context, name string) (hub.Session, error) {
	var out hub.Session
	err := c.postJSON(ctx, "/sessions", map[string]string{"name": name}, &out)
	return out, err
}

// ListSessions returns all sessions known to the hub.
func (c *Client) ListSessions(ctx context.Context) ([]hub.SessionView, error) {
	var out []hub.SessionView
	err := c.do(ctx, http.MethodGet, "/sessions", nil, nil, "", &out)
	return out, err
}

// GetSession returns one session plus live presence.
func (c *Client) GetSession(ctx context.Context, id string) (hub.SessionView, error) {
	var out hub.SessionView
	err := c.do(ctx, http.MethodGet, "/sessions/"+id, nil, nil, "", &out)
	return out, err
}

// -------------------------------------------------------------------- chat --

// Chat returns messages after the given cursor.
func (c *Client) Chat(ctx context.Context, id, after string) ([]chatfmt.Message, error) {
	q := url.Values{}
	if after != "" {
		q.Set("after", after)
	}
	var out []chatfmt.Message
	err := c.do(ctx, http.MethodGet, "/sessions/"+id+"/chat", q, nil, "", &out)
	return out, err
}

// Post appends a message to the chat and returns it with its assigned ID.
func (c *Client) Post(ctx context.Context, id string, m hub.PostMessage) (chatfmt.Message, error) {
	var out chatfmt.Message
	err := c.postJSON(ctx, "/sessions/"+id+"/chat", m, &out)
	return out, err
}

// ---------------------------------------------------------- context, roles --

// Context returns the shared context.md.
func (c *Client) Context(ctx context.Context, id string) (string, error) {
	var out string
	err := c.do(ctx, http.MethodGet, "/sessions/"+id+"/context", nil, nil, "", &out)
	return out, err
}

// PutContext replaces context.md.
func (c *Client) PutContext(ctx context.Context, id, body string) error {
	return c.do(ctx, http.MethodPut, "/sessions/"+id+"/context", nil, strings.NewReader(body), "text/markdown", nil)
}

// Role returns roles/<role>.md.
func (c *Client) Role(ctx context.Context, id, role string) (string, error) {
	var out string
	err := c.do(ctx, http.MethodGet, "/sessions/"+id+"/roles/"+role, nil, nil, "", &out)
	return out, err
}

// PutRole replaces roles/<role>.md.
func (c *Client) PutRole(ctx context.Context, id, role, body string) error {
	return c.do(ctx, http.MethodPut, "/sessions/"+id+"/roles/"+role, nil, strings.NewReader(body), "text/markdown", nil)
}

// --------------------------------------------------------------- artifacts --

// Artifacts returns the artifact index.
func (c *Client) Artifacts(ctx context.Context, id string) ([]hub.Artifact, error) {
	var out []hub.Artifact
	err := c.do(ctx, http.MethodGet, "/sessions/"+id+"/artifacts", nil, nil, "", &out)
	return out, err
}

// PutArtifact uploads a file, optionally with a pre-computed summary.
func (c *Client) PutArtifact(ctx context.Context, id, name, description, uploadedBy string, content []byte, summary string) (hub.Artifact, error) {
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	fields := map[string]string{"name": name, "description": description, "uploaded_by": uploadedBy, "summary": summary}
	for k, v := range fields {
		if v == "" {
			continue
		}
		if err := mw.WriteField(k, v); err != nil {
			return hub.Artifact{}, err
		}
	}
	fw, err := mw.CreateFormFile("file", name)
	if err != nil {
		return hub.Artifact{}, err
	}
	if _, err := fw.Write(content); err != nil {
		return hub.Artifact{}, err
	}
	if err := mw.Close(); err != nil {
		return hub.Artifact{}, err
	}
	var out hub.Artifact
	err = c.do(ctx, http.MethodPost, "/sessions/"+id+"/artifacts", nil, &buf, mw.FormDataContentType(), &out)
	return out, err
}

// Artifact downloads one artifact; full=false prefers the distilled summary.
func (c *Client) Artifact(ctx context.Context, id, name string, full bool) ([]byte, error) {
	q := url.Values{}
	if full {
		q.Set("full", "true")
	}
	var out []byte
	err := c.do(ctx, http.MethodGet, "/sessions/"+id+"/artifacts/"+url.PathEscape(name), q, nil, "", &out)
	return out, err
}

// ------------------------------------------------------- digest and cursor --

// Digest returns a compact summary of what a member has not read yet.
func (c *Client) Digest(ctx context.Context, id, member, role, cursor string, maxLines int, advance bool) (hub.Digest, error) {
	q := url.Values{}
	q.Set("member", member)
	q.Set("role", role)
	if cursor != "" {
		q.Set("cursor", cursor)
	}
	if maxLines > 0 {
		q.Set("max_lines", strconv.Itoa(maxLines))
	}
	if !advance {
		q.Set("advance", "false")
	}
	var out hub.Digest
	err := c.do(ctx, http.MethodGet, "/sessions/"+id+"/digest", q, nil, "", &out)
	return out, err
}

// SetCursor records a member's last-read message.
func (c *Client) SetCursor(ctx context.Context, id, member, cursor string) error {
	return c.postJSON(ctx, "/sessions/"+id+"/cursors/"+url.PathEscape(member), map[string]string{"cursor": cursor}, nil)
}

// -------------------------------------------------------------- compaction --

// ClaimCompaction tries to take the compaction job. It returns the messages to
// fold, or claimed=false if another member got there first.
func (c *Client) ClaimCompaction(ctx context.Context, id, by string) (claimed bool, fold []chatfmt.Message, err error) {
	var out struct {
		Claimed bool              `json:"claimed"`
		Fold    []chatfmt.Message `json:"fold"`
	}
	err = c.postJSON(ctx, "/sessions/"+id+"/compaction/claim", map[string]string{"by": by}, &out)
	var ae *APIError
	if errors.As(err, &ae) && ae.Status == http.StatusConflict {
		return false, nil, nil
	}
	return out.Claimed, out.Fold, err
}

// CommitCompaction archives the messages that were distilled, up to and
// including throughID — the last message ClaimCompaction handed over. Anything
// posted since stays live and is folded by the next round.
func (c *Client) CommitCompaction(ctx context.Context, id, by, throughID string) (int, error) {
	var out struct {
		Folded int `json:"folded"`
	}
	err := c.postJSON(ctx, "/sessions/"+id+"/compaction/commit",
		map[string]string{"by": by, "through_id": throughID}, &out)
	return out.Folded, err
}

// WSURL builds the WebSocket URL for a session, carrying the token as a query
// parameter (the handshake cannot set headers from every client).
func (c *Client) WSURL(id, role, name string, viewer bool) string {
	u := c.BaseURL
	switch {
	case strings.HasPrefix(u, "https://"):
		u = "wss://" + strings.TrimPrefix(u, "https://")
	case strings.HasPrefix(u, "http://"):
		u = "ws://" + strings.TrimPrefix(u, "http://")
	}
	q := url.Values{"role": {role}, "name": {name}, "token": {c.Token}}
	if viewer {
		q.Set("viewer", "1")
	}
	return u + "/api/v1/sessions/" + id + "/ws?" + q.Encode()
}
