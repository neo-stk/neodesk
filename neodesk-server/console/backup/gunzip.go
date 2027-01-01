package backup

import (
	"bytes"
	"compress/flate"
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
		if err := zr.Reset(in); errors.Is(err, gzip.ErrHeader) {
			return nil, errDamaged
		} else if err != nil {
			return nil, gunzipFailure(err)
		}
	}
}

var errDamaged = errors.New("the file is damaged")

// gunzipFailure says what is wrong with a file that can't be unpacked.
func gunzipFailure(err error) error {
	var damaged flate.CorruptInputError
	switch {
	case errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, io.EOF):
		return errors.New("the file ends too early, it may not have been copied whole")
	case errors.Is(err, gzip.ErrHeader):
		return errors.New("this is no gzip file")
	case errors.Is(err, gzip.ErrChecksum) || errors.As(err, &damaged):
		return errDamaged
	}
	return err
}
