package branding

import (
	"github.com/neo-stk/neodesk/neodesk-server/console/safepath"
	"github.com/neo-stk/neodesk/neodesk-server/internal/uverror"
)

// resolveChildPath is safepath.ResolveChild, whose error it throws.
func resolveChildPath(root, name string) string {
	target, err := safepath.ResolveChild(root, name)
	if err != nil {
		throw(err.Error())
	}
	return target
}

// fsError words a file error the way Node does, because some answers
// carry the text: "ENOTDIR: not a directory, scandir '/x'".
func fsError(err error, call, path string) error {
	if err == nil {
		return nil
	}
	return &Error{Name: "Error", Message: uverror.Message(err, call, path), Err: err}
}
