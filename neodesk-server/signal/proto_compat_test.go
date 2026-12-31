package signal

import (
	"testing"

	pb "github.com/neodeskapp/neodesk/neodesk-server/proto"
)

// RustDesk 1.5 clients read this number.
func TestNotDeployedKeepsItsNumber(t *testing.T) {
	if pb.RegisterPkResponse_NOT_DEPLOYED != 8 {
		t.Fatalf("NOT_DEPLOYED enum = %d, want 8", pb.RegisterPkResponse_NOT_DEPLOYED)
	}
}
