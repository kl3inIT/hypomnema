package bridge

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"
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

// lastPRBody is the time in the newest request id this process gave.
var lastPRBody atomic.Int64

// nextPRBodyTime is the time now in nanoseconds, or just after the last one given when the clock has not moved past it.
func nextPRBodyTime() int64 {
	for {
		last := lastPRBody.Load()
		if next := max(time.Now().UnixNano(), last+1); lastPRBody.CompareAndSwap(last, next) {
			return next
		}
	}
}

// RequestPublishPRBody writes a publish_pr_body request atomically and returns its request id, which sorts
// by when it was asked.
func RequestPublishPRBody(dir string, req PRBodyRequest) (string, error) {
	var raw [8]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}

	id := fmt.Sprintf("request-%020d-%s", nextPRBodyTime(), hex.EncodeToString(raw[:]))
	if err := writeFile(filepath.Join(dir, "prbody"), id, req); err != nil {
		return "", err
	}

	return id, nil
}

// PRBodyRequests lists pending publish_pr_body request ids, oldest first (os.ReadDir sorts by name).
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
	data, err := readFile(filepath.Join(dir, "prbody", id))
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
	data, err := readFile(filepath.Join(dir, "prbodied", id))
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
