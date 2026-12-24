package meshcentral

import (
	"testing"
	"time"
)

func TestRelayCookieReplayExpired(t *testing.T) {
	c, _ := NewCookieCodec("relay-test-secret-32chars-min")
	data := &RelayCookieData{RUserID: "u", ExpireMin: 1, IssuedAt: time.Now().Unix() - 3600}
	cookie, err := c.Encode(data, 1)
	if err != nil {
		t.Fatal(err)
	}
	_, err = c.Decode(cookie, 1)
	if err == nil {
		t.Fatal("expected expired cookie error")
	}
}
