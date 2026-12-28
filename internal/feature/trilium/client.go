package trilium

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
)

// Client is a small ETAPI client for one Trilium instance. Trilium authenticates
// ETAPI with a raw token in the Authorization header; an instance running with
// authentication disabled accepts requests with no header at all.
type Client struct {
	baseURL string
	token   string
	http    *http.Client
}

// HTTPError is an ETAPI response outside the 2xx range, with the error body
// Trilium returned when it was JSON.
type HTTPError struct {
	Method  string
	Path    string
	Status  int
	Code    string
	Message string
	Body    string
}

func (e *HTTPError) Error() string {
	detail := e.Message
	if e.Code != "" {
		if detail != "" {
			detail = e.Code + ": " + detail
		} else {
			detail = e.Code
		}
	}
	if detail == "" {
		detail = strings.TrimSpace(e.Body)
	}
	if detail == "" {
		return fmt.Sprintf("%s %s: HTTP %d", e.Method, e.Path, e.Status)
	}
	return fmt.Sprintf("%s %s: HTTP %d: %s", e.Method, e.Path, e.Status, detail)
}

// NewClient validates a base URL and builds a client. An empty token is valid:
// it sends no Authorization header.
func NewClient(baseURL, token string) (*Client, error) {
	baseURL = strings.TrimSpace(baseURL)
	u, err := url.Parse(baseURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, fmt.Errorf("[trilium] url must be an absolute http(s) URL: %q", baseURL)
	}
	return &Client{
		baseURL: strings.TrimRight(baseURL, "/"),
		token:   strings.TrimSpace(token),
		http:    &http.Client{},
	}, nil
}

func (c *Client) request(ctx context.Context, method, path string, query url.Values, body []byte, contentType, accept string) ([]byte, string, error) {
	target := c.baseURL + "/etapi" + path
	if len(query) > 0 {
		target += "?" + query.Encode()
	}
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, target, reader)
	if err != nil {
		return nil, "", err
	}
	if c.token != "" {
		req.Header.Set("Authorization", c.token)
	}
	if accept != "" {
		req.Header.Set("Accept", accept)
	}
	if body != nil {
		req.Header.Set("Content-Type", contentType)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, "", fmt.Errorf("could not reach Trilium at %s: %w", c.baseURL, err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, "", fmt.Errorf("read %s %s response: %w", method, path, err)
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		httpErr := &HTTPError{
			Method: method,
			Path:   "/etapi" + path,
			Status: resp.StatusCode,
			Body:   string(data),
		}
		var parsed struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		}
		if json.Unmarshal(data, &parsed) == nil {
			httpErr.Code = parsed.Code
			httpErr.Message = parsed.Message
		}
		return nil, "", httpErr
	}
	return data, resp.Header.Get("Content-Type"), nil
}

func (c *Client) Search(ctx context.Context, params url.Values) ([]byte, error) {
	data, _, err := c.request(ctx, http.MethodGet, "/notes", params, nil, "", "application/json")
	return data, err
}

// CreateNote creates a text note under parentID and returns the ETAPI
// NoteWithBranch response.
func (c *Client) CreateNote(ctx context.Context, parentID, title, content string) ([]byte, error) {
	payload, err := json.Marshal(struct {
		ParentNoteID string `json:"parentNoteId"`
		Title        string `json:"title"`
		Type         string `json:"type"`
		Content      string `json:"content"`
	}{ParentNoteID: parentID, Title: title, Type: "text", Content: content})
	if err != nil {
		return nil, err
	}
	data, _, err := c.request(ctx, http.MethodPost, "/create-note", nil, payload, "application/json", "application/json")
	return data, err
}

func (c *Client) GetNote(ctx context.Context, noteID string) ([]byte, error) {
	data, _, err := c.request(ctx, http.MethodGet, "/notes/"+url.PathEscape(noteID), nil, nil, "", "application/json")
	return data, err
}

func (c *Client) GetNoteContent(ctx context.Context, noteID string) ([]byte, string, error) {
	return c.request(ctx, http.MethodGet, "/notes/"+url.PathEscape(noteID)+"/content", nil, nil, "", "*/*")
}

func (c *Client) PutNoteContent(ctx context.Context, noteID, content string) error {
	_, _, err := c.request(ctx, http.MethodPut, "/notes/"+url.PathEscape(noteID)+"/content", nil, []byte(content), "text/plain", "*/*")
	return err
}

func (c *Client) GetDayNote(ctx context.Context, date string) ([]byte, error) {
	data, _, err := c.request(ctx, http.MethodGet, "/calendar/days/"+url.PathEscape(date), nil, nil, "", "application/json")
	return data, err
}

func (c *Client) Import(ctx context.Context, parentID string, archive []byte) ([]byte, error) {
	data, _, err := c.request(ctx, http.MethodPost, "/notes/"+url.PathEscape(parentID)+"/import", nil, archive, "application/zip", "application/json")
	return data, err
}

func (c *Client) Export(ctx context.Context, noteID, format string) ([]byte, error) {
	query := url.Values{}
	query.Set("format", format)
	data, _, err := c.request(ctx, http.MethodGet, "/notes/"+url.PathEscape(noteID)+"/export", query, nil, "", "application/zip")
	return data, err
}
