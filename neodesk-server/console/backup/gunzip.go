package backup

import (
	"bytes"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
)

// gunzip unpacks a gzip file of at most limit bytes unpacked. The members of
// the file are unpacked one after the other, up to a zero byte, which is
// padding at the end.
func gunzip(data []byte, limit int64) ([]byte, error) {
	in := bytes.NewReader(data)
	zr, err := gzip.NewReader(in)
	if err != nil {
		return nil, gunzipFailure(err)
	}
	var out bytes.Buffer
	for {
		zr.Multistream(false)
		if _, err := io.Copy(&out, io.LimitReader(zr, limit-int64(out.Len())+1)); err != nil {
			return nil, gunzipFailure(err)
		}
		if int64(out.Len()) > limit {
			return nil, fmt.Errorf("it is larger than %d bytes unpacked, the limit in BACKUP_MAX_DECOMPRESSED_BYTES", limit)
		}
		if rest := data[len(data)-in.Len():]; len(rest) == 0 || rest[0] == 0 {
			return out.Bytes(), nil
		}
		if err := zr.Reset(in); err != nil {
			return nil, gunzipFailure(err)
		}
	}
}

// gunzipFailure says of a file that ends early that it does.
func gunzipFailure(err error) error {
	if errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, io.EOF) {
		return errors.New("the file ends too early, it may not have been copied whole")
	}
	return err
}
