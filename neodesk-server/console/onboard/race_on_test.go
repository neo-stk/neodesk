//go:build race

package onboard_test

// manyCodes is how many expired codes the clean-up of a full pile gets.
// The race detector makes reading 40,000 of them take longer than the
// console waits for a code. These are still four times what the list takes.
const manyCodes = 2000
