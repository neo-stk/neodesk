package api

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/console/limits"
)

// A registration with every field at its cap passes the client API port, also
// when JSON writes each character with two.
func TestARegistrationAtItsFieldCapsFitsThePort(t *testing.T) {
	req := EnrollmentRequest{DeviceID: strings.Repeat("1", 64)}
	for _, field := range enrollmentFieldCaps {
		// The field the getter reads is the one that changes it
		v := reflect.ValueOf(&req).Elem()
		for i := range v.NumField() {
			if f := v.Field(i); f.Kind() == reflect.String && f.String() == "" {
				f.SetString("x")
				if field.get(&req) == "x" {
					f.SetString(strings.Repeat(`"`, field.max))
					break
				}
				f.SetString("")
			}
		}
	}
	body, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	if size, limit := int64(len(body)), limits.BodyLimit("/api/devices/register"); size < 6000 || size > limit {
		t.Errorf("%d bytes, the port takes %d", size, limit)
	}
}
