package httpx

import (
	"bytes"
	"io"
)

// HeldBody is a request body that is in memory whole. ReadHeld takes it as it
// is: a piece of a recording is megabytes and passes several readers.
type HeldBody struct {
	bytes.Reader
	data []byte
}

// Held is data as a request's body.
func Held(data []byte) *HeldBody {
	b := &HeldBody{data: data}
	b.Reset(data)
	return b
}

func (b *HeldBody) Close() error { return nil }

// ReadHeld reads at most limit bytes of body. The memory for size of them is
// taken at once, so size is the Content-Length only of a request there is room
// for, and 0 of any other.
func ReadHeld(body io.Reader, size, limit int64) ([]byte, error) {
	if b, ok := body.(*HeldBody); ok && b.Len() == len(b.data) {
		data := b.data[:min(int64(len(b.data)), limit)]
		*b = HeldBody{}
		return data, nil
	}
	if size < 0 || size > limit {
		size = 0
	}
	buf := bytes.NewBuffer(make([]byte, 0, size+bytes.MinRead))
	_, err := buf.ReadFrom(io.LimitReader(body, limit))
	return buf.Bytes(), err
}
