package retry

import (
	"context"
	"net/http"
)

// AttemptObserver runs before each HTTP exchange, including retries and
// redirects. Its callback may wrap the response body before any caller
// reads it, including the retry loop's discard path. A nil callback only counts sends.
type AttemptObserver func(*http.Request, string) func(*http.Response, error)

type observerKey struct{}

func WithAttemptObserver(ctx context.Context, observer AttemptObserver) context.Context {
	return context.WithValue(ctx, observerKey{}, observer)
}

type observedTransport struct {
	base     http.RoundTripper
	provider string
	observe  AttemptObserver
}

func (t observedTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	finish := t.observe(req, t.provider)
	resp, err := t.base.RoundTrip(req)
	if finish != nil {
		finish(resp, err)
	}
	return resp, err
}

// Keep the shared client's transport unchanged. Requests without an observer
// use the original client, including its timeout and redirect policy.
func (c *Client) forRequest(ctx context.Context, provider string) *http.Client {
	observer, _ := ctx.Value(observerKey{}).(AttemptObserver)
	if observer == nil {
		return c.client
	}
	client := *c.client
	base := client.Transport
	if base == nil {
		base = http.DefaultTransport
	}
	client.Transport = observedTransport{base, provider, observer}
	return &client
}
