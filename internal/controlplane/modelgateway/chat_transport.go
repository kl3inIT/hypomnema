package modelgateway

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"sync"
	"syscall"
)

// chatTransportError marks a network failure of the provider HTTP exchange.
// The reason can be returned without exposing the upstream address or URL.
type chatTransportError struct {
	error
	reason string
}

func (e *chatTransportError) Unwrap() error { return e.error }

type givenKey struct{}

// WithGiven has given called each time a chat request of ctx is given to a provider: it was written there, or answered.
// A model nobody serves, an account that rests, a provider that cannot be reached and a connection that breaks before
// the request is written are given nothing.
func WithGiven(ctx context.Context, given func()) context.Context {
	return context.WithValue(ctx, givenKey{}, given)
}

// Given calls what WithGiven asked for, for a stand-in of the gateway in tests.
func Given(ctx context.Context) {
	if given, ok := ctx.Value(givenKey{}).(func()); ok {
		given()
	}
}

// tellGiven has the request call what WithGiven asked for, at most once, as it has been written. The transport writes on
// a goroutine of its own, so answered, called as the exchange ends, tells it when the answer came first and leaves
// nothing to be told after it.
func tellGiven(req *http.Request) (_ *http.Request, answered func(bool)) {
	given, ok := req.Context().Value(givenKey{}).(func())
	if !ok {
		return req, func(bool) {}
	}

	var (
		mu   sync.Mutex
		over bool
	)

	tell := func(written, last bool) {
		mu.Lock()
		defer mu.Unlock()

		if written && !over {
			given()
		}

		over = over || written || last
	}

	return req.WithContext(httptrace.WithClientTrace(req.Context(), &httptrace.ClientTrace{
		WroteRequest: func(info httptrace.WroteRequestInfo) { tell(info.Err == nil, false) },
	})), func(came bool) { tell(came, true) }
}

// doChatHTTP classifies errors at the provider HTTP boundary, where request
// building, credential lookup and response conversion cannot produce them.
// It also strips the gateway-internal clientBodyHeader so an external provider
// cannot spoof a gateway-rewritten refusal body (issue #1671).
func doChatHTTP(client *http.Client, req *http.Request) (*http.Response, error) {
	req, answered := tellGiven(req)

	resp, err := client.Do(req)
	answered(resp != nil)

	if resp != nil {
		resp.Header.Del(clientBodyHeader)
	}
	if err == nil || resp != nil || req.Context().Err() != nil {
		return resp, err
	}

	if call, ok := errors.AsType[*url.Error](err); ok {
		if reason := chatNetworkReason(call.Err); reason != "" {
			err = &chatTransportError{error: err, reason: reason}
		}
	}

	return resp, err
}

func chatNetworkReason(err error) string {
	// net/http's private errors, from transport.go and internal/http2/transport.go.
	switch err.Error() {
	case "net/http: timeout awaiting response headers", "http2: timeout awaiting response headers":
		return "timeout awaiting response headers"
	case "http: server closed idle connection", "http2: client connection lost":
		return "connection closed"
	}

	if network, ok := errors.AsType[net.Error](err); ok && network.Timeout() {
		return "network timeout"
	}
	if _, ok := errors.AsType[*net.DNSError](err); ok {
		return "DNS lookup failed"
	}
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, net.ErrClosed) {
		return "connection closed"
	}
	for _, code := range [...]syscall.Errno{
		syscall.ECONNREFUSED, syscall.ECONNRESET, syscall.ECONNABORTED, syscall.EPIPE,
		syscall.ENETDOWN, syscall.ENETRESET, syscall.ENETUNREACH, syscall.EHOSTDOWN, syscall.EHOSTUNREACH,
		syscall.ETIMEDOUT,
	} {
		if errors.Is(err, code) {
			return code.Error()
		}
	}

	return ""
}
