package httpx

import (
	"bytes"
	"net/http"
)

// Buffered is a ResponseWriter that keeps the answer: the first status
// written, 0 before that, and the body. Head has to be set.
type Buffered struct {
	Head   http.Header
	Status int
	Body   bytes.Buffer
}

func (b *Buffered) Header() http.Header { return b.Head }

// WriteHeader keeps the first status.
func (b *Buffered) WriteHeader(status int) {
	if b.Status == 0 {
		b.Status = status
	}
}

func (b *Buffered) Write(p []byte) (int, error) {
	b.WriteHeader(http.StatusOK)
	return b.Body.Write(p)
}
