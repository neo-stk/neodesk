//go:build !race

package onboard_test

// manyCodes is how many expired codes the clean-up of a full pile gets:
// more than the 32,766 parameters SQLite takes in one statement.
const manyCodes = 40000
