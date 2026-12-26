# Recording for console/routes/auth

`flow.json` holds the Go console's answers to the sign-in flow of one
account, as a person goes through it. `TestSignInFlow` (`flow_test.go`,
build tag `authflow`) compares with it, and `AUTHFLOW_RECORD=1` makes the
test write it again from a fresh test instance: two-factor
enrolment, recovery codes, a password change, a second sign-in that ends
the first session, sign-out through the page, the lockout after ten wrong
passwords, the pro account, and the audit entries. CI runs the flow in the
contract job.
