package subgraphtime

import (
	"io"
	"net/http"
	"strings"
)

// HTTPTransport times individual subgraph attempts below retries and circuit breakers.
type HTTPTransport struct {
	Base http.RoundTripper
}

func (t HTTPTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	tracker := FromContext(req.Context())
	if tracker == nil {
		return t.Base.RoundTrip(req)
	}

	tracker.begin()
	resp, err := t.Base.RoundTrip(req)
	tracker.end()
	if err != nil || resp == nil || resp.Body == nil || resp.Body == http.NoBody {
		return resp, err
	}

	// Preserve the writable body of an upgraded connection and avoid counting
	// time waiting for subscription events as a subgraph fetch.
	mediaType, _, _ := strings.Cut(resp.Header.Get("Content-Type"), ";")
	if resp.StatusCode != http.StatusSwitchingProtocols && !strings.EqualFold(strings.TrimSpace(mediaType), "text/event-stream") {
		resp.Body = &responseBody{ReadCloser: resp.Body, tracker: tracker}
	}
	return resp, nil
}

type responseBody struct {
	io.ReadCloser
	tracker *Tracker
}

// RoundTrip returns after the headers. Time reads separately so router work
// and retry backoff before the body is drained still count as overhead.
func (b *responseBody) Read(p []byte) (int, error) {
	b.tracker.begin()
	defer b.tracker.end()
	return b.ReadCloser.Read(p)
}
