//go:build contract

package contract_test

import (
	"github.com/neo-stk/neodesk/neodesk-server/console/contract"
)

// Editing and deleting a ticket comment (PATCH and DELETE
// /api/tickets/{id}/comments/{cid}). The routes came with the Go console,
// so their goldens were recorded from Go (CONTRACT_RECORD_NEW).
//
// A group of its own after tickets: its tickets and comments would move
// the ids in that group's frozen goldens. In every turn admin opens two
// tickets and operator comments on the first; the role comments, edits
// and deletes its own comment and tries operator's (only operator, its
// author, may change it: admins get 403 too). Admin deletes both tickets.
func init() {
	contract.Group("tickets-comments",
		contract.Case{
			Name: "setup-ticket", Method: "POST", Path: "/api/tickets", As: "admin",
			Body: map[string]any{"title": "Comment cases"}, Capture: map[string]string{"ticket": "ticket.id"},
		},
		contract.Case{
			Name: "setup-other-ticket", Method: "POST", Path: "/api/tickets", As: "admin",
			Body: map[string]any{"title": "Another ticket"}, Capture: map[string]string{"other": "ticket.id"},
		},
		contract.Case{
			Name: "setup-operator-comment", Method: "POST", Path: "/api/tickets/{ticket}/comments", As: "operator",
			Body: map[string]any{"body": "Written by the operator"}, Capture: map[string]string{"theirs": "comment.id"},
		},
		contract.Case{
			Name: "add-own", Method: "POST", Path: "/api/tickets/{ticket}/comments",
			Body: map[string]any{"body": "Typo in my note"}, Capture: map[string]string{"mine": "comment.id"},
		},
		contract.Case{
			Name: "edit-own", Method: "PATCH", Path: "/api/tickets/{ticket}/comments/{mine}",
			Body: map[string]any{"body": "  Fixed my note  ", "is_internal": true},
		},
		contract.Case{Name: "edit-blank", Method: "PATCH", Path: "/api/tickets/{ticket}/comments/{mine}", Body: map[string]any{"body": "  "}},
		contract.Case{Name: "edit-number", Method: "PATCH", Path: "/api/tickets/{ticket}/comments/{mine}", Body: map[string]any{"body": 5}},
		contract.Case{Name: "edit-other-ticket", Method: "PATCH", Path: "/api/tickets/{other}/comments/{mine}", Body: map[string]any{"body": "x"}},
		contract.Case{Name: "edit-missing", Method: "PATCH", Path: "/api/tickets/{ticket}/comments/999999999", Body: map[string]any{"body": "x"}},
		contract.Case{Name: "edit-missing-ticket", Method: "PATCH", Path: "/api/tickets/999999999/comments/{mine}", Body: map[string]any{"body": "x"}},
		contract.Case{Name: "edit-without-csrf-token", Method: "PATCH", Path: "/api/tickets/{ticket}/comments/{mine}", Body: map[string]any{"body": "x"}, NoCSRF: true},
		contract.Case{Name: "edit-theirs", Method: "PATCH", Path: "/api/tickets/{ticket}/comments/{theirs}", Body: map[string]any{"body": "Not mine to change"}},
		contract.Case{Name: "read-after-edit", Path: "/api/tickets/{ticket}"},
		contract.Case{Name: "delete-theirs", Method: "DELETE", Path: "/api/tickets/{ticket}/comments/{theirs}"},
		contract.Case{Name: "delete-without-csrf-token", Method: "DELETE", Path: "/api/tickets/{ticket}/comments/{mine}", NoCSRF: true},
		contract.Case{Name: "delete-other-ticket", Method: "DELETE", Path: "/api/tickets/{other}/comments/{mine}"},
		contract.Case{Name: "delete-own", Method: "DELETE", Path: "/api/tickets/{ticket}/comments/{mine}"},
		contract.Case{Name: "delete-again", Method: "DELETE", Path: "/api/tickets/{ticket}/comments/{mine}"},
		contract.Case{Name: "comments-after-delete", Path: "/api/tickets/{ticket}/comments"},
		contract.Case{Name: "cleanup", Method: "DELETE", Path: "/api/tickets/{ticket}", As: "admin"},
		contract.Case{Name: "cleanup-other", Method: "DELETE", Path: "/api/tickets/{other}", As: "admin"},
	)
}
