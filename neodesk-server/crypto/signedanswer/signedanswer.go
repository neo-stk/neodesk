// Package signedanswer names what the server signs of an answer to a device
// (docs/signed-answers.md).
package signedanswer

// Answer is one answer and the request it answers.
type Answer struct {
	// Kind is the answer's name in the signature: "resource-policy".
	Kind     string
	DeviceID string
	// Nonce is the 32 bytes the request brought.
	Nonce []byte
	// Request is the request's JSON body, empty for a GET.
	Request []byte
	Status  int
	Body    []byte
}
