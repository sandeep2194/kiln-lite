package llm

import (
	"net/http"
	"time"
)

// NewHTTPClient returns a client suited to streaming: a bounded wait for
// response headers and a generous ceiling on the whole stream.
func NewHTTPClient() *http.Client {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.ResponseHeaderTimeout = 60 * time.Second
	return &http.Client{Transport: tr, Timeout: 15 * time.Minute}
}
