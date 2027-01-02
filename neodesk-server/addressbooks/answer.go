package addressbooks

import (
	"errors"
	"net/http"
)

// ChangeAnswer is the status and text that answer the error of an entry or
// tag change, on the server's API and on the console's. known is false for
// an error without an answer of its own, which the caller logs.
func ChangeAnswer(err error) (status int, msg string, known bool) {
	switch {
	case errors.Is(err, ErrNotFound):
		return http.StatusNotFound, "Address book not found", true
	case errors.Is(err, ErrEntryExists):
		return http.StatusConflict, "This ID is in the address book already", true
	case errors.Is(err, ErrNoEntry):
		return http.StatusNotFound, "This ID is not in the address book", true
	case errors.Is(err, ErrInvalidEntry):
		return http.StatusBadRequest, "Invalid address book entry", true
	case errors.Is(err, ErrInvalidTag):
		return http.StatusBadRequest, "Invalid tag", true
	case errors.Is(err, ErrTagExists):
		return http.StatusConflict, "This tag is in the address book already", true
	case errors.Is(err, ErrNoTag):
		return http.StatusNotFound, "This tag is not in the address book", true
	case errors.Is(err, ErrTooLarge):
		return http.StatusRequestEntityTooLarge, "Address book too large", true
	case errors.Is(err, ErrBusy):
		return http.StatusConflict, "The address book is busy, try again", true
	case errors.Is(err, ErrNoVault):
		return http.StatusServiceUnavailable, "The server cannot store passwords", true
	}
	return http.StatusInternalServerError, "Internal error", false
}
