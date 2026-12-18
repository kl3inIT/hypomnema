package bridge

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
)

// PRBodyRequest is a worker's request to update its pull request's body through the node (issue #2833).
type PRBodyRequest struct {
	Body string `json:"body,omitempty"`
	Path string `json:"path,omitempty"`
}

// EnablePublishPRBody lets the worker's tools offer publish_pr_body.
func EnablePublishPRBody(dir string) error { return os.MkdirAll(filepath.Join(dir, "prbody"), 0o700) }

// PublishPRBodyEnabled reports whether a worker was offered publish_pr_body.
func PublishPRBodyEnabled(dir string) bool {
	info, err := os.Stat(filepath.Join(dir, "prbody"))
	return err == nil && info.IsDir()
}

// RequestPublishPRBody writes a publish_pr_body request atomically and returns its request id.
func RequestPublishPRBody(dir string, req PRBodyRequest) (string, error) {
	var raw [8]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}

	id := "request-" + hex.EncodeToString(raw[:])
	if err := writeFile(filepath.Join(dir, "prbody"), id, req); err != nil {
		return "", err
	}

	return id, nil
}

// PRBodyRequests lists pending publish_pr_body request ids.
func PRBodyRequests(dir string) ([]string, error) {
	entries, err := os.ReadDir(filepath.Join(dir, "prbody"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}

	var requests []string
	for _, entry := range entries {
		name := entry.Name()
		if strings.HasPrefix(name, "request-") && !strings.HasSuffix(name, ".tmp") && entry.Type().IsRegular() {
			requests = append(requests, name)
		}
	}

	return requests, nil
}

// ReadPRBodyRequest reads a pending publish_pr_body request.
func ReadPRBodyRequest(dir, id string) (PRBodyRequest, error) {
	data, err := os.ReadFile(filepath.Join(dir, "prbody", id)) //nolint:gosec // id is a bridge request filename
	if err != nil {
		return PRBodyRequest{}, err
	}

	var req PRBodyRequest
	if err := json.Unmarshal(data, &req); err != nil {
		return PRBodyRequest{}, err
	}

	return req, nil
}

// CompletePublishPRBody records the node's reply before clearing the request.
func CompletePublishPRBody(dir, id string, result PublishResult) error {
	if err := writeFile(filepath.Join(dir, "prbodied"), id, result); err != nil {
		return err
	}

	return os.Remove(filepath.Join(dir, "prbody", id))
}

// PublishedPRBody reads the node's reply to a publish_pr_body request, if available.
func PublishedPRBody(dir, id string) (PublishResult, bool, error) {
	data, err := os.ReadFile(filepath.Join(dir, "prbodied", id)) //nolint:gosec // id is a bridge request filename
	if errors.Is(err, os.ErrNotExist) {
		return PublishResult{}, false, nil
	}
	if err != nil {
		return PublishResult{}, false, err
	}

	var result PublishResult
	err = json.Unmarshal(data, &result)

	return result, err == nil, err
}
